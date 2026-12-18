package daemon

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestCleanupInventoryTotalsExcludeProtectedAndUnknown(t *testing.T) {
	bytes := uint64(1024)
	plan := cleanupInventory{Totals: map[string]uint64{}}
	for _, item := range []cleanupItem{
		{State: "ready", Device: "emmc", Bytes: &bytes},
		{State: "review", Device: "emmc", Bytes: &bytes},
		{State: "protected", Device: "ssd", Bytes: &bytes},
		{State: "ready", Device: "ssd"},
		{State: "ready", Bytes: &bytes},
	} {
		plan.add(item)
	}
	if len(plan.Items) != 5 || plan.Totals["emmc"] != bytes || plan.Totals["ssd"] != 0 || len(plan.Totals) != 1 {
		t.Fatalf("incorrect cleanup totals: %+v", plan)
	}
}

func TestCleanupDockerUsageIsReadOnlyInventory(t *testing.T) {
	raw := []byte("{\"Type\":\"Images\",\"TotalCount\":\"2\",\"Active\":\"1\",\"Size\":\"1.25GB\",\"Reclaimable\":\"1GB (80%)\"}\n" +
		"{\"Type\":\"Containers\",\"TotalCount\":\"3\",\"Active\":\"1\",\"Size\":\"0B\"}\n" +
		"{\"Type\":\"Build Cache\",\"TotalCount\":\"1\",\"Size\":\"N/A\"}\n")
	rows, err := parseCleanupDockerUsage(raw)
	if err != nil || len(rows) != 3 {
		t.Fatalf("invalid Docker inventory: %+v, %v", rows, err)
	}
	if rows[0].Bytes == nil || *rows[0].Bytes != 1_250_000_000 ||
		rows[1].Detail != "3 项，其中 2 个未运行" || rows[2].Bytes != nil {
		t.Fatalf("incorrect Docker usage: %+v", rows)
	}
}

func TestRestoreCopyMountRejectsDirectAndAliasMounts(t *testing.T) {
	const copyPath = "/srv/.htool-old-example"
	base := resetMount{Target: "/", Source: "/dev/mmcblk0p7", Fstype: "ext4", FSRoot: "/deployments/9"}
	alias := resetMount{Target: "/mnt/live", Source: "/dev/mmcblk0p7[/deployments/9/srv/.htool-old-example/subdir]",
		Fstype: "ext4", FSRoot: "/deployments/9/srv/.htool-old-example/subdir"}
	nested := resetMount{Target: copyPath + "/subdir", Source: "/dev/sda1", Fstype: "ext4", FSRoot: "/"}
	if err := restoreCopyMount(copyPath, []resetMount{base}); err != nil {
		t.Fatalf("unmounted old copy rejected: %v", err)
	}
	parentAlias := resetMount{Target: "/mnt/shared", Source: "/dev/mmcblk0p7[/deployments/9/srv]",
		Fstype: "ext4", FSRoot: "/deployments/9/srv"}
	for _, mount := range []resetMount{alias, nested, parentAlias} {
		if err := restoreCopyMount(copyPath, []resetMount{base, mount}); err == nil {
			t.Fatalf("accepted a copy referenced by %s", mount.Target)
		}
	}
	physicalRoot := resetMount{Target: "/run/houzzkit/sysroot", Source: base.Source, Fstype: base.Fstype, FSRoot: "/"}
	if err := restoreCopyMount(copyPath, []resetMount{base, physicalRoot}); err != nil {
		t.Fatalf("firmware's underlying filesystem mount should not block cleanup: %v", err)
	}
	physicalRoot.Target = "/mnt/shared-emmc"
	if err := restoreCopyMount(copyPath, []resetMount{base, physicalRoot}); err == nil {
		t.Fatal("accepted an external alias to the physical filesystem")
	}
	alias.Source = "/dev/mmcblk0p8[/deployments/9/srv/.htool-old-example/subdir]"
	if err := restoreCopyMount(copyPath, []resetMount{base, alias}); err != nil {
		t.Fatalf("confused a different partition with the old copy: %v", err)
	}
}

func TestRestoreDockerReferencesProtectsStoppedContainerSources(t *testing.T) {
	const old = "/userdata/houzzkit/srv/.htool-old-app"
	copies := []restoreCopy{{Path: old}}
	for configured, actual := range map[string]string{
		old:                   old,
		"/srv/restore-source": old + "/db",
		"/srv":                "/userdata/houzzkit/srv",
	} {
		if err := checkRestoreDockerReferences(copies, map[string]string{configured: actual}); err == nil {
			t.Fatalf("accepted Docker reference %q to %q", configured, actual)
		}
	}
	other := old + "-other"
	if err := checkRestoreDockerReferences(copies, map[string]string{other: other}); err != nil {
		t.Fatalf("unrelated path with matching prefix rejected: %v", err)
	}
}

func TestRestoreCleanupProtectsDormantComposeReferences(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	projects := filepath.Join(root, "compose")
	old := filepath.Join(root, ".htool-old-0123456789abcdef0123456789abcdef-srv")
	linked := filepath.Join(root, "linked-project")
	for _, path := range []string{projects, old, linked} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(projects, "compose.yaml")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func() error {
		return checkRestoreComposeReferences(context.Background(), []restoreCopy{{Path: old}}, func(scan *otaComposeScan) {
			scan.scanProjectTree(projects, 1)
		})
	}
	write(file, "services:\n  app:\n    volumes:\n      - "+old+":/data\n")
	if err := check(); err == nil {
		t.Fatal("a project at the root with no containers did not protect its bind source")
	}
	write(file, "services:\n  app:\n    volumes:\n      - ./unrelated:/data\n")
	if err := os.Symlink(linked, filepath.Join(projects, "linked-project")); err != nil {
		t.Fatal(err)
	}
	linkedFile := filepath.Join(linked, "compose.yaml")
	write(linkedFile, "services:\n  app:\n    volumes:\n      - "+old+"/db:/data\n")
	if err := check(); err == nil {
		t.Fatal("a discovered symlinked project did not protect its old data")
	}
	write(linkedFile, "volumes:\n  data:\n    driver: local\n    driver_opts:\n      type: none\n      o: bind\n      device: "+root+"\n")
	if err := check(); err == nil {
		t.Fatal("a local volume binding the parent did not protect the old data")
	}
	write(linkedFile, "services:\n  app:\n    volumes:\n      - ${DATA_PATH}:/data\n")
	if err := check(); err == nil {
		t.Fatal("an unresolved bind source allowed cleanup")
	}
	write(linkedFile, "services:\n  app:\n    volumes:\n      - ./new-data:/data\n")
	if err := check(); err != nil {
		t.Fatalf("unrelated projects blocked cleanup: %v", err)
	}
}

func TestDormantComposeRetainsOnlyCopyInOldDeployment(t *testing.T) {
	root := t.TempDir()
	path := "/opt/legacy/data"
	old := filepath.Join(root, "opt/legacy/data")
	if err := os.MkdirAll(old, 0700); err != nil {
		t.Fatal(err)
	}
	if got := retainedComposeSource(path, "", true, true, []string{root}); got != old {
		t.Fatalf("lost old deployment source: got %q, want %q", got, old)
	}
	if got := retainedComposeSource(path, "/userdata/data", true, false, []string{root}); got != "" {
		t.Fatalf("relocated source still blocked cleanup: %q", got)
	}
	if got := retainedComposeSource("/opt/missing", "", true, true, []string{root}); got != "" {
		t.Fatalf("missing source that also does not exist in old deployment blocked cleanup: %q", got)
	}
}

func TestRecoveredCleanupTracksOnlyTaskOutputs(t *testing.T) {
	m, err := newMaintenance(filepath.Join(t.TempDir(), "maintenance"))
	if err != nil {
		t.Fatal(err)
	}
	const id = "10000000000000000000000000000000"
	parent := filepath.Join(m.dir, recoveredKind, id)
	recovered := filepath.Join(parent, "archive-item")
	old := filepath.Join(m.dir, ".htool-old-"+id+"-old")
	job := maintenanceJob{ID: id, Kind: "restore", State: "complete", Paths: map[string]string{
		"old": old, "archive-item": recovered, "wrong-name": recovered,
		"outside": filepath.Join(m.dir, "outside"), "../escape": filepath.Join(parent, "../escape"),
	}}
	files := m.restoreOutput(job, recoveredKind)
	previous := m.restoreOutput(job, oldRestoreKind)
	if len(files) != 1 || files["archive-item"] != recovered || len(previous) != 1 || previous["old"] != old {
		t.Fatalf("incorrect cleanup scope: files=%+v old=%+v", files, previous)
	}
	rows := m.visibleTasks([]maintenanceJob{job})
	if len(rows) != 1 || !rows[0].RecoveredFiles {
		t.Fatalf("recovered output is missing from tasks: %+v", rows)
	}
}

func TestReconcileRecoveredFilesWaitsForRestoreAndPreservesOrphan(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := newMaintenance(filepath.Join(root, "maintenance"))
	if err != nil {
		t.Fatal(err)
	}
	const id = "10000000000000000000000000000000"
	parent := filepath.Join(m.dir, recoveredKind, id)
	data := filepath.Join(parent, "volume-data")
	if err := os.MkdirAll(data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(data, filepath.Join(parent, "linked-data")); err != nil {
		t.Fatal(err)
	}
	if err := saveTransaction(m.restoreJournal(), restoreTransaction{ID: id}); err != nil {
		t.Fatal(err)
	}
	if err := m.recoverJobs(); err != nil {
		t.Fatal(err)
	}
	if jobs, err := m.jobs(); err != nil || len(jobs) != 0 {
		t.Fatalf("published data from a pending restore: %+v (%v)", jobs, err)
	}
	if err := os.Remove(m.restoreJournal()); err != nil {
		t.Fatal(err)
	}
	if err := m.recoverJobs(); err != nil {
		t.Fatal(err)
	}
	jobs, err := m.jobs()
	if err != nil || len(jobs) != 1 || jobs[0].Paths["volume-data"] != data || len(jobs[0].Paths) != 1 {
		t.Fatalf("failed to rediscover the orphan directory: %+v (%v)", jobs, err)
	}
	if err := m.recoverJobs(); err != nil {
		t.Fatal(err)
	}
	again, err := m.jobs()
	if err != nil || len(again) != 1 || !again[0].Updated.Equal(jobs[0].Updated) {
		t.Fatalf("reconciliation was not idempotent: %+v (%v)", again, err)
	}
}

func TestBackupReportsDataAndAliasesSeparately(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(root, "userdata", "srv")
	project := filepath.Join(tree, "project")
	outside := filepath.Join(root, "outside")
	for _, path := range []string{project, outside} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"absolute": project, "relative": "project", "escape": outside} {
		if err := os.Symlink(target, filepath.Join(tree, name)); err != nil {
			t.Fatal(err)
		}
	}
	fifo := filepath.Join(tree, "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	sources := []backupSource{pathSource("srv", "business files", tree)}
	for _, tc := range []struct {
		path, resolved string
		covered, alias bool
	}{
		{project, project, true, true},
		{filepath.Join(root, "external-alias"), project, true, false},
		{filepath.Join(tree, "absolute"), project, true, false},
		{filepath.Join(tree, "relative"), project, true, true},
		{filepath.Join(tree, "escape"), outside, false, false},
		{fifo, fifo, false, false},
	} {
		covered, alias := backupDockerPathCoverage(tc.path, tc.resolved, sources, nil)
		if covered != tc.covered || alias != tc.alias {
			t.Errorf("coverage of %q is (%t, %t), want (%t, %t)", tc.path, covered, alias, tc.covered, tc.alias)
		}
	}
	sources[0].Status = "unavailable"
	if covered, _ := backupDockerPathCoverage(project, project, sources, nil); covered {
		t.Fatal("unavailable source reported as included")
	}
}

func TestRestoreSSDCopyChecksOriginalStorageAndMountReferences(t *testing.T) {
	const jobID = "0123456789abcdef0123456789abcdef"
	const itemID = "ssd-apps-test"
	physical := resetMount{Target: ssdTarget, Source: "/dev/nvme0n1p1", Device: "259:1", FSRoot: "/", Fstype: "ext4"}
	mounts := []resetMount{{Target: "/", Source: "/dev/mmcblk0p5", Device: "179:5", FSRoot: "/deployments/f1", Fstype: "ext4"}, physical}
	copy := restoreCopy{
		ID: itemID, Path: filepath.Join(ssdTarget, ".htool-old-"+jobID+"-"+itemID),
		StorageIdentity: "original-ssd",
	}
	verify := func(target string) (string, string, error) {
		if target != otaAppsSSDPath {
			t.Fatalf("unexpected target: %s", target)
		}
		return "original-ssd", "101", nil
	}
	if mountID, err := checkedRestoreCopyStorage(copy, mounts, verify); err != nil || mountID != "101" {
		t.Fatalf("verified SSD old copy could not be cleaned: %q %v", mountID, err)
	}
	if _, err := checkedRestoreCopyStorage(copy, mounts[:1], verify); err == nil {
		t.Fatal("accepted an eMMC path when the SSD mount was absent")
	}
	if _, err := checkedRestoreCopyStorage(copy, mounts, func(string) (string, string, error) {
		return "replacement", "201", nil
	}); err == nil {
		t.Fatal("accepted a replacement SSD")
	}
	nested := resetMount{Target: filepath.Join(copy.Path, "db"), Source: "/dev/sda1", Device: "8:1", FSRoot: "/", Fstype: "ext4"}
	if _, err := checkedRestoreCopyStorage(copy, append(mounts, nested), verify); err == nil {
		t.Fatal("accepted a nested mount in the old copy")
	}
	tx := restoreTransaction{Committed: true, CommittedPaths: map[string]string{itemID: copy.Path},
		Changes: []restoreChange{{ID: itemID, Previous: copy.Path, StorageIdentity: copy.StorageIdentity}}}
	if got := tx.ssdCopies()[itemID]; got != copy.StorageIdentity {
		t.Fatalf("restore job lost its SSD identity: %q", got)
	}

	copy.Path = filepath.Join(managedDockerRoot, "volumes", "myvol", ".htool-old-"+jobID+"-volume-test")
	dockerStore := physical
	dockerStore.Target, dockerStore.FSRoot = managedDockerRoot, "/.managed/docker"
	mounts = append(mounts, dockerStore)
	verifyVolume := func(target string) (string, string, error) {
		if target != filepath.Join(managedDockerRoot, "volumes", "myvol", "_data") {
			t.Fatalf("unexpected volume target: %s", target)
		}
		return "original-ssd", "102", nil
	}
	if _, err := checkedRestoreCopyStorage(copy, mounts, verifyVolume); err != nil {
		t.Fatalf("the verified SSD backing mount should not block cleanup: %v", err)
	}
	alias := dockerStore
	alias.Target = "/other-bind"
	if _, err := checkedRestoreCopyStorage(copy, append(mounts, alias), verifyVolume); err == nil {
		t.Fatal("accepted a second bind alias to the old copy")
	}
}
