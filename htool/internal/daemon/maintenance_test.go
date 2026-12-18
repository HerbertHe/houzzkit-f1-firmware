package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

func TestMaintenanceAuthentication(t *testing.T) {
	h := newWebHandler()
	request := httptest.NewRequest("GET", "https://houzzkit.local/api/v1/storage/tasks", nil)
	recorder := httptest.NewRecorder()
	h.maintain(recorder, request, "houzzkit.local", maintenanceRoutes[request.URL.Path])
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unexpected code %d", recorder.Code)
	}
}

func TestRecoverInterruptedDirectorySwitch(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target, old, stage := filepath.Join(root, "target"), filepath.Join(root, "old"), filepath.Join(root, "stage")
	if err := os.Mkdir(old, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "existing"), []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "transaction")
	tx := restoreTransaction{Changes: []restoreChange{{Target: target, Previous: old, Stage: stage, HadDirectory: true, Switching: true}}}
	if err := saveTransaction(file, tx); err != nil {
		t.Fatal(err)
	}
	if err := recoverTransaction(file); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "existing")); err != nil || string(data) != "previous" {
		t.Fatalf("restore recovery: %q %v", data, err)
	}
}

func TestRecoverInterruptedStorageFormat(t *testing.T) {
	m, err := newMaintenance(filepath.Join(t.TempDir(), "maintenance"))
	if err != nil {
		t.Fatal(err)
	}
	id, err := randomID()
	if err != nil {
		t.Fatal(err)
	}
	job := maintenanceJob{ID: id, Kind: "storage-format", State: "running", Detail: "/dev/sda · 正在重建分区表"}
	if err := m.save(job); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := m.recover(); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := m.jobs()
	if err != nil || len(jobs) != 1 || jobs[0].State != "interrupted" ||
		!strings.HasPrefix(jobs[0].Detail, job.Detail) || strings.Count(jobs[0].Detail, "格式化中断") != 1 {
		t.Fatalf("unexpected format recovery record: %+v (%v)", jobs, err)
	}
}

func TestClearOnlyManagedHistory(t *testing.T) {
	logs := maintenanceLogs{dir: t.TempDir()}
	logs.add("managed", "info", "task", "first event")
	logs.add("audit", "info", "", "important audit")
	cutoff := time.Now()
	logs.add("managed", "info", "task", "new event")
	count, _, err := logs.clear(cutoff, false)
	if err != nil || count != 1 {
		t.Fatalf("clear %d: %v", count, err)
	}
	if rows := readManaged(filepath.Join(logs.dir, "managed.jsonl")); len(rows) != 1 || rows[0].Message != "new event" {
		t.Fatalf("clear removed new entries: %v", rows)
	}
	if rows := readManaged(filepath.Join(logs.dir, "audit.jsonl")); len(rows) != 1 {
		t.Fatalf("audit removed: %v", rows)
	}
	if value := scrubLog("Authorization: Bearer hidden-value"); strings.Contains(value, "hidden-value") {
		t.Fatal("credential leaked")
	}
}

func TestPendingRuntimeRecordIsNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "paused-runtime.json")
	const data = "incomplete runtime journal"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := pauseApplications(context.Background(), dir, nil); err == nil {
		t.Fatal("new operation accepted with an unreadable pending runtime record")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != data {
		t.Fatalf("runtime record was changed: %q %v", got, err)
	}
}

func TestMaintenanceStopsOnlyRelatedPersistentContainers(t *testing.T) {
	const payload = `[
		{"Id":"business","Mounts":[{"Source":"/srv/app"}]},
		{"Id":"unrelated","HostConfig":{"AutoRemove":true},"Mounts":[{"Source":"/srv-other"}]},
		{"Id":"ephemeral","HostConfig":{"AutoRemove":true},"Mounts":[{"Source":"/srv/temp"}]}
	]`
	var containers []runningContainer
	if err := json.Unmarshal([]byte(payload), &containers); err != nil {
		t.Fatal(err)
	}
	sources := []backupSource{{Item: portable.Item{Status: "ready"}, path: "/srv"}}
	stop, err := containersToStop(containers[:2], sources, nil, nil)
	if err != nil || len(stop) != 1 || stop[0] != "business" {
		t.Fatalf("stop list %v, error %v", stop, err)
	}
	if stop, err := containersToStop(containers, sources, nil, nil); stop != nil || err == nil {
		t.Fatalf("automatic removal was not blocked: %v, %v", stop, err)
	}
	if !containerListed([]string{"abcdef0123456789"}, "abcdef012345") ||
		containerListed([]string{"abcdef0123456789"}, "123456789012") {
		t.Fatal("legacy or replaced ID not handled properly")
	}
}

func TestRestoreCleanupMatchesOnlyJobOldCopies(t *testing.T) {
	id := strings.Repeat("a", 32)
	item := "srv-1"
	tests := map[string]bool{
		"/data/.htool-old-" + id + "-" + item:   true,
		"/data/.htool-stage-" + id + "-" + item: false,
		"/data/.htool-old-" + id + "-different": false,
		"/data/recovered/" + id + "/" + item:    false,
	}
	for path, want := range tests {
		if got := oldRestoreCopy(id, item, path); got != want {
			t.Errorf("%s: got %t, want %t", path, got, want)
		}
	}
}

func TestLogExportReportsLimitInArchive(t *testing.T) {
	logs := maintenanceLogs{dir: t.TempDir()}
	now := time.Now().UTC()
	rows := make([]maintenanceEvent, 1501)
	for i := range rows {
		rows[i] = maintenanceEvent{Time: now, Source: "managed", Message: "maintenance event"}
	}
	if err := writeManaged(filepath.Join(logs.dir, "managed.jsonl"), rows, now); err != nil {
		t.Fatal(err)
	}
	manifest, sources, err := logs.archive(context.Background(), logFilter{Source: "managed"})
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if partial, err, resumeErr := writeBackup(context.Background(), logs.dir, &archive, manifest, sources, nil); !partial || err != nil || resumeErr != nil {
		t.Fatalf("partial %t, archive error %v, resume error %v", partial, err, resumeErr)
	}
	report, err := portable.Read(&archive, nil)
	if err != nil || report.Complete || len(report.Issues) != 1 {
		t.Fatalf("limit was not written to archive: %v, %v", report.Issues, err)
	}
}

func TestReadCleanupRecoveryWithoutRunningContainers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "paused-runtime.json")
	if err := os.WriteFile(path, []byte(`{"RestartDocker":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	state, err := readPausedRuntime(dir)
	if err != nil || !state.RestartDocker || len(state.Containers) != 0 {
		t.Fatalf("lost Docker restart obligation: %+v, %v", state, err)
	}
	if err := os.WriteFile(path, []byte(`{"Containers":["legacy-id"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	state, err = readPausedRuntime(dir)
	if err != nil || state.RestartDocker || len(state.Containers) != 1 || state.Containers[0] != "legacy-id" {
		t.Fatalf("changed existing maintenance recovery behavior: %+v, %v", state, err)
	}
}

func TestMaintenanceTasksRemainVisibleWithPendingRestore(t *testing.T) {
	m, err := newMaintenance(filepath.Join(t.TempDir(), "maintenance"))
	if err != nil {
		t.Fatal(err)
	}
	const id = "10000000000000000000000000000000"
	if err := m.save(maintenanceJob{ID: id, Kind: "restore", State: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := saveTransaction(m.restoreJournal(), restoreTransaction{ID: id,
		Resources: []restoreResource{{Kind: "volume"}}}); err != nil {
		t.Fatal(err)
	}
	// An incomplete volume record makes recovery fail without contacting Docker.
	if err := recoverTransaction(m.restoreJournal()); err == nil {
		t.Fatal("expected the restore to remain pending")
	}
	if err := m.recoverJobs(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/storage/tasks", nil)
	request.Header.Set("X-Htool-Owner", strings.Repeat("a", 64))
	recorder := httptest.NewRecorder()
	m.ServeHTTP(recorder, request)
	var tasks []maintenanceJob
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &tasks) != nil ||
		len(tasks) != 1 || tasks[0].ID != id || tasks[0].State != "recovery-pending" {
		t.Fatalf("pending restore task response: %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestMaintenanceReconcilesLandedUpload(t *testing.T) {
	m, err := newMaintenance(filepath.Join(t.TempDir(), "maintenance"))
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"10000000000000000000000000000000", "20000000000000000000000000000000"}
	if err := m.save(maintenanceJob{ID: ids[0], Kind: "upload", State: "running"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := os.WriteFile(filepath.Join(m.dir, "uploads", id+".tar.gz"), []byte("archive"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	partial := filepath.Join(m.dir, "uploads", ".upload-partial")
	if err := os.WriteFile(partial, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := m.recoverJobs(); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := m.jobs()
	if err != nil || len(jobs) != 2 {
		t.Fatalf("reconciled jobs = %+v (%v)", jobs, err)
	}
	for _, job := range jobs {
		if job.State != uploadNeedsReview || !isStagedUpload(job) {
			t.Fatalf("landed archive unavailable for cleanup: %+v", job)
		}
	}
	// A further restart must leave the original recovered records in place.
	if err := m.recoverJobs(); err != nil {
		t.Fatal(err)
	}
	again, err := m.jobs()
	if err != nil || len(again) != len(jobs) {
		t.Fatalf("registration changed across restart: %+v (%v)", again, err)
	}
	for i, job := range again {
		if job.ID != jobs[i].ID || !job.Updated.Equal(jobs[i].Updated) {
			t.Fatalf("archive record was rewritten on restart: %+v", job)
		}
	}
	// Loss of power after unlink can leave a ready job with no file.
	if err := os.Remove(filepath.Join(m.dir, "uploads", ids[1]+".tar.gz")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(partial); !os.IsNotExist(err) {
		t.Fatalf("partial upload remains: %v", err)
	}
	// A pending volume rollback does not own the already landed upload.
	const pending = "30000000000000000000000000000000"
	if err := saveTransaction(m.restoreJournal(), restoreTransaction{ID: pending,
		Resources: []restoreResource{{Kind: "volume", Name: "example"}}}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/storage/discard?id="+ids[0], nil)
	request.Header.Set("X-Htool-Owner", strings.Repeat("a", 64))
	recorder := httptest.NewRecorder()
	m.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("discard response: %d %s", recorder.Code, recorder.Body.String())
	}
	if _, err := os.Stat(filepath.Join(m.dir, "uploads", ids[0]+".tar.gz")); !os.IsNotExist(err) {
		t.Fatalf("discarded upload remains: %v", err)
	}
	if err := m.recoverJobs(); err != nil {
		t.Fatal(err)
	}
	jobs, err = m.jobs()
	if err != nil || len(jobs) != 2 {
		t.Fatalf("discarded archives changed on restart: %+v (%v)", jobs, err)
	}
	for _, job := range jobs {
		if job.State != "discarded" {
			t.Fatalf("discarded archive was re-registered: %+v", job)
		}
	}
}

func TestRestoreResourceRetryUsesCompletedDirectoryCheckpoint(t *testing.T) {
	m, err := newMaintenance(filepath.Join(t.TempDir(), "maintenance"))
	if err != nil {
		t.Fatal(err)
	}
	const id = "10000000000000000000000000000000"
	if err := m.save(maintenanceJob{ID: id, Kind: "restore", State: "running"}); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(m.dir, "stage")
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	tx := restoreTransaction{ID: id, Changes: []restoreChange{{Stage: stage}},
		Resources: []restoreResource{{Kind: "volume", Name: "example"}}}
	if err := saveTransaction(m.restoreJournal(), tx); err != nil {
		t.Fatal(err)
	}
	unavailable := errors.New("Docker unavailable")
	if err := recoverRestoreTransaction(m.restoreJournal(), func(restoreTransaction) error { return unavailable }); !errors.Is(err, unavailable) {
		t.Fatalf("wanted a retryable failure: %v", err)
	}
	pending, err := readTransaction(m.restoreJournal())
	if err != nil || len(pending.Changes) != 0 || len(pending.Resources) != 1 {
		t.Fatalf("directory checkpoint missing: %+v (%v)", pending, err)
	}
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatalf("rollback stage was not cleared: %v", err)
	}
	err = recoverRestoreTransaction(m.restoreJournal(), func(pending restoreTransaction) error {
		if len(pending.Changes) != 0 || len(pending.Resources) != 1 || pending.Resources[0].Name != "example" {
			t.Fatalf("retried the wrong phase: %+v", pending)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.restoreJournal()); !os.IsNotExist(err) {
		t.Fatalf("restore journal remains after retry: %v", err)
	}
	jobs, err := m.jobs()
	if err != nil || len(jobs) != 1 || jobs[0].State != "interrupted" {
		t.Fatalf("unexpected restore status after retry: %+v (%v)", jobs, err)
	}
}
