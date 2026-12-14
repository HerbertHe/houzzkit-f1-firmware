package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func oldRestoreCopy(jobID, itemID, path string) bool {
	return opaqueID.MatchString(jobID) && rooted(path) &&
		filepath.Base(path) == ".htool-old-"+jobID+"-"+itemID &&
		resetCopyPattern.MatchString(filepath.Base(path))
}

func hasRestoreCopies(job maintenanceJob) bool {
	if job.Kind != "restore" || (job.State != "complete" && job.State != "committed-warning") {
		return false
	}
	for itemID, path := range job.Paths {
		if oldRestoreCopy(job.ID, itemID, path) {
			return true
		}
	}
	return false
}

type restoreCopy struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Identity string `json:"identity"`
}

func (m *maintenance) restoreCopies(ctx context.Context, id string) (maintenanceJob, []restoreCopy, error) {
	var job maintenanceJob
	data, err := os.ReadFile(filepath.Join(m.dir, "jobs", id+".json"))
	if err != nil {
		return job, nil, err
	}
	if err := json.Unmarshal(data, &job); err != nil || job.ID != id || !hasRestoreCopies(job) {
		return job, nil, errors.New("该任务没有可清理的旧副本")
	}
	mounts, err := readResetMounts(ctx)
	if err != nil {
		return job, nil, err
	}
	copies := make([]restoreCopy, 0)
	for itemID, path := range job.Paths {
		if !oldRestoreCopy(id, itemID, path) {
			continue
		}
		if err := maintenancePathMount(path, mounts); err != nil {
			return job, nil, err
		}
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			delete(job.Paths, itemID)
			continue
		} else if err != nil {
			return job, nil, err
		}
		identity := directoryIdentity(path)
		if identity == "" || !realDirectory(path) {
			return job, nil, fmt.Errorf("旧副本目录已变化：%s", path)
		}
		copies = append(copies, restoreCopy{ID: itemID, Path: path, Identity: identity})
	}
	slices.SortFunc(copies, func(a, b restoreCopy) int { return strings.Compare(a.ID, b.ID) })
	return job, copies, nil
}

func (m *maintenance) cleanupRestoreCopies(w http.ResponseWriter, r *http.Request, owner string) {
	id := r.URL.Query().Get("id")
	if !opaqueID.MatchString(id) {
		maintenanceError(w, errors.New("无效的还原任务编号"))
		return
	}
	if r.Method == http.MethodPost {
		unlock, err := m.lockData()
		if err != nil {
			maintenanceError(w, err)
			return
		}
		defer unlock()
		if resetPending(filepath.Join(m.dir, "restore-transaction.json")) {
			maintenanceError(w, errors.New("有未收尾的还原事务，请先完成恢复"))
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	job, copies, err := m.restoreCopies(ctx, id)
	if err != nil {
		maintenanceError(w, err)
		return
	}
	encoded, err := json.Marshal(copies)
	if err != nil {
		maintenanceError(w, err)
		return
	}
	revision := string(encoded)
	if r.Method == http.MethodGet {
		key, err := m.newGrant(maintenanceGrant{owner: owner, kind: "restore-cleanup", job: id, revision: revision})
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, map[string]any{"confirmation": key, "copies": copies})
		return
	}

	grant, ok := m.useGrant(r.URL.Query().Get("key"), "restore-cleanup", owner)
	if !ok || grant.job != id || grant.revision != revision {
		maintenanceError(w, errors.New("旧副本已变化或预览已过期，请重新核对"))
		return
	}
	removed := 0
	for _, copy := range copies {
		if !realDirectory(filepath.Dir(copy.Path)) || directoryIdentity(copy.Path) != copy.Identity {
			err = fmt.Errorf("旧副本目录已变化：%s", copy.Path)
			break
		}
		if err = os.RemoveAll(copy.Path); err != nil {
			break
		}
		if err = syncDirectory(filepath.Dir(copy.Path)); err != nil {
			break
		}
		delete(job.Paths, copy.ID)
		removed++
	}
	err = errors.Join(err, m.save(job))
	m.logs.add("audit", "info", id, fmt.Sprintf("已清理 %d 个还原旧副本", removed))
	if err != nil {
		maintenanceError(w, fmt.Errorf("已清理 %d 个旧副本，剩余项目请重新预览：%w", removed, err))
		return
	}
	maintenanceJSON(w, map[string]int{"removed": removed})
}
