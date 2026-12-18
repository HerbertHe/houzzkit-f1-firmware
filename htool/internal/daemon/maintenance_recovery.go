package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const retryRestoreURL = "/api/v1/storage/restore/retry"
const uploadNeedsReview = "archive-review"

var errRestorePending = errors.New("有还原事务待恢复，请在维护任务中重试")

func (m *maintenance) restoreJournal() string {
	return filepath.Join(m.dir, "restore-transaction.json")
}

func isStagedUpload(job maintenanceJob) bool {
	return job.Kind == "upload" && (job.State == "ready" || job.State == uploadNeedsReview)
}

// A final archive name can survive a crash before the ready task is saved.
// Re-register it for preview or discard. The usual preview verifies the archive.
func (m *maintenance) reconcileUploads(jobs []maintenanceJob) (map[string]bool, error) {
	dir := filepath.Join(m.dir, "uploads")
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]maintenanceJob, len(jobs))
	for _, job := range jobs {
		byID[job.ID] = job
	}
	keep := make(map[string]bool)
	for _, file := range files {
		if !file.Type().IsRegular() {
			continue
		}
		if strings.HasPrefix(file.Name(), ".upload-") {
			if err := os.Remove(filepath.Join(dir, file.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			continue
		}
		id, ok := strings.CutSuffix(file.Name(), ".tar.gz")
		if !ok || !opaqueID.MatchString(id) {
			continue
		}
		job, exists := byID[id]
		if exists && job.Kind != "upload" {
			continue
		}
		if !isStagedUpload(job) {
			job = maintenanceJob{ID: id, Kind: "upload", State: uploadNeedsReview,
				Detail: "发现已落盘的暂存归档，可重新核验或清理。"}
			if err := m.save(job); err != nil {
				return nil, err
			}
		}
		if job.State == uploadNeedsReview {
			keep[id] = true
		}
	}
	for _, job := range jobs {
		if !isStagedUpload(job) {
			continue
		}
		path := filepath.Join(dir, job.ID+".tar.gz")
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			// Removal can be durable even if the task update was interrupted.
			if err := m.save(maintenanceJob{ID: job.ID, Kind: "upload", State: "discarded"}); err != nil {
				return nil, err
			}
			keep[job.ID] = true
		}
	}
	return keep, nil
}

func (m *maintenance) discardUpload(id string) error {
	path := filepath.Join(m.dir, "uploads", id+".tar.gz")
	if err := os.Remove(path); errors.Is(err, os.ErrNotExist) {
		data, err := os.ReadFile(filepath.Join(m.dir, "jobs", id+".json"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		var job maintenanceJob
		if err := json.Unmarshal(data, &job); err != nil {
			return err
		}
		if job.ID != id || !isStagedUpload(job) {
			return nil
		}
	} else if err != nil {
		return err
	}
	if err := syncDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	return m.save(maintenanceJob{ID: id, Kind: "upload", State: "discarded"})
}

type visibleMaintenanceTask struct {
	maintenanceJob
	RecoveredFiles bool `json:"recoveredFiles,omitempty"`
}

func (m *maintenance) visibleTasks(jobs []maintenanceJob) []visibleMaintenanceTask {
	visible := make([]visibleMaintenanceTask, 0, min(len(jobs), 50)+1)
	m.mu.Lock()
	restoreActive := m.restoreActive
	m.mu.Unlock()
	var pendingID string
	if !restoreActive {
		tx, err := readTransaction(m.restoreJournal())
		if !errors.Is(err, os.ErrNotExist) {
			pendingID = tx.ID
			detail := "还原未收尾。请确认 Docker 可用后重试。"
			if err != nil {
				detail = "无法读取待恢复的还原记录。请查看设备日志。"
			}
			visible = append(visible, visibleMaintenanceTask{maintenanceJob: maintenanceJob{
				ID: pendingID, Kind: "restore", State: "recovery-pending", Detail: detail,
			}})
		}
	}
	for i, job := range jobs {
		if job.ID != pendingID && (i < 50 || m.hasRestoreOutput(job) || isStagedUpload(job)) {
			visible = append(visible, visibleMaintenanceTask{maintenanceJob: job,
				RecoveredFiles: len(m.restoreOutput(job, recoveredKind)) > 0})
		}
	}
	return visible
}

func (m *maintenance) retryRestore(w http.ResponseWriter, r *http.Request) {
	unlock, err := m.lockData()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	defer unlock()
	if !resetPending(m.restoreJournal()) {
		maintenanceError(w, errors.New("没有待恢复的还原事务"))
		return
	}
	if err := recoverTransaction(m.restoreJournal()); err != nil {
		maintenanceError(w, err)
		return
	}
	m.resumeMaintenanceRuntime()
	maintenanceJSON(w, map[string]string{"detail": "还原记录已处理，请核对应用服务状态。"})
}

func (m *maintenance) resumeMaintenanceRuntime() {
	if err := recoverSSDMigration(); err != nil {
		log.Printf("maintenance: recover SSD migration: %v", err)
	}
	cleanupRecovery, err := queueCleanupDockerRecovery(m.dir)
	if err != nil {
		log.Printf("maintenance: queue Docker cleanup recovery: %v", err)
	}
	if cleanupRecovery || err != nil {
		return
	}
	if state, _ := readSSDMigration(); state.State == "active" {
		// The normal startup unit can have skipped application recovery
		// while the restore journal was still present.
		if state.Recovery || resetPending(filepath.Join(m.dir, otarecovery.PausedRuntimeName)) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-block", "start", "htool-ssd-resume.service").Run(); err != nil {
				log.Printf("maintenance: queue SSD application recovery: %v", err)
			}
		}
	} else if err := resumeApplications(m.dir); err != nil {
		log.Printf("maintenance: resume services: %v", err)
	}
}
