package daemon

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

// Older task retention could remove the record while leaving the extracted
// files. Rediscover only item directories in the private recovery workspace.
// The caller holds the maintenance lock and has ruled out a restore journal.
func (m *maintenance) reconcileRecoveredFiles(jobs []maintenanceJob) (bool, error) {
	root := filepath.Join(m.dir, recoveredKind)
	if !realDirectory(root) {
		return false, nil
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return false, err
	}
	byID := make(map[string]maintenanceJob, len(jobs))
	for _, job := range jobs {
		byID[job.ID] = job
	}
	anyChanged := false
	for _, dir := range dirs {
		id := dir.Name()
		job, exists := byID[id]
		if !dir.IsDir() || !opaqueID.MatchString(id) || exists && job.Kind != "restore" {
			continue
		}
		parent := filepath.Join(root, id)
		items, err := os.ReadDir(parent)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return anyChanged, err
		}
		if !exists {
			job = maintenanceJob{ID: id, Kind: "restore"}
		}
		if job.Paths == nil {
			job.Paths = make(map[string]string)
		}
		changed := false
		for _, item := range items {
			if item.IsDir() && portable.ValidItemID(item.Name()) && job.Paths[item.Name()] == "" {
				job.Paths[item.Name()] = filepath.Join(parent, item.Name())
				changed = true
			}
		}
		if !changed {
			continue
		}
		if job.State != "complete" {
			job.State = "committed-warning"
			job.Detail = "在设备上找到取回的文件，请核对后转存或清理。"
		}
		if err := m.save(job); err != nil {
			return anyChanged, err
		}
		anyChanged = true
	}
	return anyChanged, nil
}
