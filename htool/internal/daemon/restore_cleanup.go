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
	"strconv"
	"strings"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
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

func restoreCopyMount(path string, mounts []resetMount) error {
	if err := maintenancePathMount(path, mounts); err != nil {
		return err
	}
	origin := coveringMount(path, mounts)
	relative, err := filepath.Rel(origin.Target, path)
	if err != nil || !filepath.IsAbs(origin.FSRoot) || origin.Source == "" {
		return errors.New("无法核对旧副本在文件系统中的位置")
	}
	mountSource := func(mount resetMount) string {
		source := strings.TrimSuffix(mount.Source, "["+mount.FSRoot+"]")
		if strings.HasPrefix(source, "/dev/") {
			if resolved, err := filepath.EvalSymlinks(source); err == nil {
				return resolved
			}
		}
		return source
	}
	source := mountSource(origin)
	subtree := filepath.Join(origin.FSRoot, relative)
	for _, mount := range mounts {
		if mount.Target != "" && mount.Target != origin.Target && mount.Fstype == origin.Fstype &&
			mountSource(mount) == source &&
			filepath.IsAbs(mount.FSRoot) && mountedUnder(mount.FSRoot, subtree) {
			return fmt.Errorf("旧副本仍被挂载：%s", mount.Target)
		}
	}
	return nil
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
		if err := restoreCopyMount(path, mounts); err != nil {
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

// Docker's snapshot lists host sources for both running and stopped containers,
// as well as local volumes. Reject aliases and binds that cover a whole copy.
func checkRestoreDockerReferences(copies []restoreCopy, paths map[string]string) error {
	for _, copy := range copies {
		for original, resolved := range paths {
			if mountedUnder(original, copy.Path) || mountedUnder(resolved, copy.Path) ||
				mountedUnder(copy.Path, resolved) {
				return fmt.Errorf("Docker 容器或卷仍引用旧副本 %s（%s）", copy.Path, original)
			}
		}
	}
	return nil
}

// Check dormant projects independently of Docker, so this works both
// during preview and again after the daemon has stopped.
func checkRestoreComposeReferences(ctx context.Context, copies []restoreCopy, scan func(*otaComposeScan)) error {
	if len(copies) == 0 {
		return nil
	}
	return checkComposeCleanupReferences(ctx, scan, func(path string, bind bool) string {
		resolved, _ := filepath.EvalSymlinks(path)
		for _, copy := range copies {
			if overlapsCleanupPath(path, resolved, copy.Path, bind) {
				return copy.Path
			}
		}
		return ""
	})
}

func overlapsCleanupPath(path, resolved, old string, bind bool) bool {
	return mountedUnder(path, old) || bind && mountedUnder(old, path) ||
		resolved != "" && (mountedUnder(resolved, old) || bind && mountedUnder(old, resolved))
}

func checkComposeCleanupReferences(ctx context.Context, scan func(*otaComposeScan), referencedOldPath func(string, bool) string) error {
	var blocker error
	projectScan := newOTAComposeScan(ctx, func(name, path string, _, bind bool) bool {
		if old := referencedOldPath(path, bind); old != "" {
			if blocker == nil {
				blocker = fmt.Errorf("%s 仍引用待清理数据 %s", name, old)
			}
			return false
		}
		return true
	}, func(item otaDockerData) {
		if item.State == "review" && blocker == nil {
			blocker = fmt.Errorf("无法核对 %s 的项目引用：%s", item.Name, item.Detail)
		}
	})
	scan(projectScan)
	return errors.Join(blocker, ctx.Err())
}

func checkDormantDeploymentReferences(ctx context.Context, retained []string) error {
	if len(retained) == 0 || len(retained) > 16 {
		return errors.New("无效的旧部署清单")
	}
	roots := make([]string, 0, len(retained))
	boots := make([]string, 0, len(retained))
	for _, id := range retained {
		seq, err := strconv.ParseUint(id, 10, 64)
		if err != nil || seq == 0 || strconv.FormatUint(seq, 10) != id {
			return errors.New("无效的旧部署编号")
		}
		roots = append(roots, filepath.Join("/run/houzzkit/sysroot/deployments", id))
		boots = append(boots, filepath.Join("/boot/deployments", id))
	}
	return checkComposeCleanupReferences(ctx, (*otaComposeScan).scanDefaultProjects, func(path string, bind bool) string {
		resolved, err := filepath.EvalSymlinks(path)
		for _, boot := range boots {
			if overlapsCleanupPath(path, resolved, boot, bind) {
				return boot
			}
		}
		return retainedComposeSource(path, resolved, bind, errors.Is(err, os.ErrNotExist), roots)
	})
}

func retainedComposeSource(path, resolved string, bind, missing bool, roots []string) string {
	for _, root := range roots {
		if overlapsCleanupPath(path, resolved, root, bind) {
			return root
		}
		if missing {
			// A project can still refer to an absolute path that only existed
			// when this deployment was mounted as /.
			old := filepath.Join(root, strings.TrimPrefix(path, "/"))
			if _, err := os.Lstat(old); !errors.Is(err, os.ErrNotExist) {
				return old
			}
		}
	}
	return ""
}

func restoreCleanupDockerSnapshot(ctx context.Context, copies []restoreCopy) (otarecovery.DockerReferences, error) {
	if len(copies) == 0 {
		return otarecovery.DockerReferences{}, nil
	}
	// Devices without a Docker installation or existing Docker stores can
	// clean up restore copies without trying to start an engine.
	dockerPresent := false
	for _, path := range []string{"/usr/bin/dockerd", "/run/docker.sock", managedDockerRoot, "/var/lib/docker"} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			dockerPresent = true
			break
		}
	}
	if !dockerPresent {
		return otarecovery.DockerReferences{}, nil
	}
	snapshot, err := otarecovery.ReadDockerCleanupSnapshot(ctx)
	if err != nil {
		return snapshot, fmt.Errorf("无法确认 Docker 旧数据引用，继续保留副本：%w", err)
	}
	return snapshot, checkRestoreDockerReferences(copies, snapshot.Paths)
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
		if pendingOTAOrRestore(m.dir) {
			maintenanceError(w, errors.New("有未收尾的升级或还原事务，请先完成恢复"))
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
	const stale = "旧副本或停写范围已变化，请重新预览"
	run, stop := context.WithTimeout(context.WithoutCancel(r.Context()), 90*time.Second)
	defer stop()
	snapshotCtx := ctx
	var grant maintenanceGrant
	if r.Method == http.MethodPost {
		var ok bool
		grant, ok = m.useGrant(r.URL.Query().Get("key"), "restore-cleanup", owner)
		if !ok || grant.job != id {
			maintenanceError(w, errors.New(stale))
			return
		}
		snapshotCtx = run
	}
	if err := checkRestoreComposeReferences(snapshotCtx, copies, (*otaComposeScan).scanDefaultProjects); err != nil {
		maintenanceError(w, err)
		return
	}
	snapshot, err := restoreCleanupDockerSnapshot(snapshotCtx, copies)
	if err != nil {
		maintenanceError(w, err)
		return
	}
	pausesDocker := snapshot.Digest != ""
	encoded, err := json.Marshal(struct {
		Copies       []restoreCopy
		PausesDocker bool
	}{copies, pausesDocker})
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
		maintenanceJSON(w, map[string]any{"confirmation": key, "copies": copies, "pausesDocker": pausesDocker})
		return
	}
	if grant.revision != revision {
		maintenanceError(w, errors.New(stale))
		return
	}

	removed := 0
	remove := func() error {
		if err := checkRestoreComposeReferences(run, copies, (*otaComposeScan).scanDefaultProjects); err != nil {
			return err
		}
		for _, copy := range copies {
			check, cancel := context.WithTimeout(run, 5*time.Second)
			mounts, mountErr := readResetMounts(check)
			cancel()
			if mountErr != nil {
				err = mountErr
				break
			}
			if err = restoreCopyMount(copy.Path, mounts); err != nil {
				break
			}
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
		return errors.Join(err, m.save(job))
	}
	if pausesDocker {
		err = otarecovery.WithDockerStopped(run, m.dir, snapshot, remove)
	} else {
		err = remove()
	}
	m.logs.add("audit", "info", id, fmt.Sprintf("已清理 %d 个还原旧副本", removed))
	if err != nil {
		maintenanceError(w, fmt.Errorf("已清理 %d 个旧副本，剩余项目请重新预览：%w", removed, err))
		return
	}
	maintenanceJSON(w, map[string]int{"removed": removed})
}
