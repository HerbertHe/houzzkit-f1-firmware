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
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

const oldRestoreKind = "restore"
const recoveredKind = "recovered"

func oldRestoreCopy(jobID, itemID, path string) bool {
	return opaqueID.MatchString(jobID) && rooted(path) &&
		filepath.Base(path) == ".htool-old-"+jobID+"-"+itemID &&
		resetCopyPattern.MatchString(filepath.Base(path))
}

func (m *maintenance) restoreOutput(job maintenanceJob, kind string) map[string]string {
	if job.Kind != "restore" || (job.State != "complete" && job.State != "committed-warning") {
		return nil
	}
	paths := make(map[string]string)
	for itemID, path := range job.Paths {
		if kind == oldRestoreKind && oldRestoreCopy(job.ID, itemID, path) {
			paths[itemID] = path
		}
		if kind == recoveredKind && opaqueID.MatchString(job.ID) && portable.ValidItemID(itemID) &&
			path == filepath.Join(m.dir, recoveredKind, job.ID, itemID) {
			paths[itemID] = path
		}
	}
	return paths
}

func (m *maintenance) hasRestoreOutput(job maintenanceJob) bool {
	return len(m.restoreOutput(job, oldRestoreKind)) != 0 || len(m.restoreOutput(job, recoveredKind)) != 0
}

type restoreCopy struct {
	ID              string `json:"id"`
	Path            string `json:"path"`
	Identity        string `json:"identity"`
	StorageIdentity string `json:"storageIdentity,omitempty"`
}

func restoreCopyMount(path string, mounts []resetMount) error {
	if err := maintenancePathMount(path, mounts); err != nil {
		return err
	}
	return restoreCopyAliases(path, mounts, false)
}

func restoreCopyAliases(path string, mounts []resetMount, onSSD bool) error {
	origin := coveringMount(path, mounts)
	relative, err := filepath.Rel(origin.Target, path)
	if err != nil || !filepath.IsAbs(origin.FSRoot) || origin.Source == "" {
		return errors.New("无法核对还原产物在文件系统中的位置")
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
		// The directory-OTA boot path exposes its physical filesystem here.
		// Other bind aliases can keep a parent of the cleanup path in use.
		internalRoot := mount.Target == "/run/houzzkit/sysroot" && mount.FSRoot == "/"
		// The mounted SSD root is the physical backing of the verified
		// Docker store. Other aliases and all nested mounts remain protected.
		backingSSD := onSSD && origin.Target == managedDockerRoot &&
			mount.Target == ssdTarget && mount.FSRoot == "/" && mount.Device != "" && mount.Device == origin.Device
		if !internalRoot && !backingSSD && mount.Target != "" && mount.Target != origin.Target && mount.Fstype == origin.Fstype &&
			mountSource(mount) == source && filepath.IsAbs(mount.FSRoot) &&
			(mountedUnder(mount.FSRoot, subtree) || mountedUnder(subtree, mount.FSRoot)) {
			return fmt.Errorf("还原产物仍被挂载：%s", mount.Target)
		}
	}
	return nil
}

func restoreCopyStorage(ctx context.Context, copy restoreCopy, mounts []resetMount) (string, error) {
	return checkedRestoreCopyStorage(copy, mounts, func(target string) (string, string, error) {
		return restoreStorage(ctx, target, mounts)
	})
}

func checkedRestoreCopyStorage(copy restoreCopy, mounts []resetMount, verify func(string) (string, string, error)) (string, error) {
	parent := filepath.Dir(copy.Path)
	if copy.StorageIdentity == "" {
		needsSSDRecord := parent == ssdTarget
		if managedDockerVolume(copy.Path) {
			state, err := readSSDMigration()
			if err != nil {
				return "", err
			}
			needsSSDRecord = state.State == "active"
		}
		if needsSSDRecord {
			return "", errors.New("缺少 SSD 旧副本的设备记录，继续保留副本")
		}
		return "", restoreCopyMount(copy.Path, mounts)
	}
	var target, mountTarget string
	switch {
	case parent == ssdTarget:
		target, mountTarget = otaAppsSSDPath, ssdTarget
	case managedDockerVolume(copy.Path):
		target, mountTarget = filepath.Join(parent, "_data"), managedDockerRoot
	default:
		return "", errors.New("SSD 旧副本路径不受管理")
	}
	identity, mountID, err := verify(target)
	if err != nil {
		return "", err
	}
	if identity != copy.StorageIdentity || mountID == "" {
		return "", errors.New("请接回此次还原使用的 SSD，旧副本将继续保留")
	}
	origin := coveringMount(copy.Path, mounts)
	if origin != coveringMount(target, mounts) || origin.Target != mountTarget || origin.Fstype != "ext4" {
		return "", errors.New("SSD 旧副本不在已核对的挂载上")
	}
	if err := rejectNestedStorage(copy.Path, mounts); err != nil {
		return "", err
	}
	return mountID, restoreCopyAliases(copy.Path, mounts, true)
}

func removeRestoreCopy(ctx context.Context, copy restoreCopy) error {
	mounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil {
		return err
	}
	mountID, err := restoreCopyStorage(ctx, copy, mounts)
	if err != nil {
		return err
	}
	path, parent := copy.Path, filepath.Dir(copy.Path)
	if !realDirectory(parent) {
		return fmt.Errorf("还原产物父目录已变化：%s", path)
	}
	if mountID != "" {
		file, pinned, err := pinSSDBackupDir(parent, mountID)
		if err != nil {
			return err
		}
		defer file.Close()
		parent, path = pinned, filepath.Join(pinned, filepath.Base(path))
	}
	if directoryIdentity(path) != copy.Identity {
		return fmt.Errorf("还原产物目录已变化：%s", copy.Path)
	}
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	return syncDirectory(parent)
}

func (m *maintenance) restoreCopies(ctx context.Context, id, kind string) (maintenanceJob, []restoreCopy, error) {
	var job maintenanceJob
	data, err := os.ReadFile(filepath.Join(m.dir, "jobs", id+".json"))
	if err != nil {
		return job, nil, err
	}
	if err := json.Unmarshal(data, &job); err != nil || job.ID != id {
		return job, nil, errors.New("无法读取还原任务")
	}
	paths := m.restoreOutput(job, kind)
	if len(paths) == 0 {
		return job, nil, errors.New("该任务没有这类可清理的文件")
	}
	mounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil {
		return job, nil, err
	}
	copies := make([]restoreCopy, 0)
	for itemID, path := range paths {
		copy := restoreCopy{ID: itemID, Path: path, StorageIdentity: job.SSDCopies[itemID]}
		if _, err := restoreCopyStorage(ctx, copy, mounts); err != nil {
			return job, nil, err
		}
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			delete(job.Paths, itemID)
			delete(job.SSDCopies, itemID)
			continue
		} else if err != nil {
			return job, nil, err
		}
		identity := directoryIdentity(path)
		if identity == "" || !realDirectory(path) {
			return job, nil, fmt.Errorf("还原产物目录已变化：%s", path)
		}
		copy.Identity = identity
		copies = append(copies, copy)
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
	kind := r.URL.Query().Get("kind")
	if kind == "" {
		kind = oldRestoreKind
	}
	if kind != oldRestoreKind && kind != recoveredKind {
		maintenanceError(w, errors.New("无效的还原清理类型"))
		return
	}
	grantKind := "restore-cleanup:" + kind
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
	job, copies, err := m.restoreCopies(ctx, id, kind)
	if err != nil {
		maintenanceError(w, err)
		return
	}
	const stale = "清理文件或停写范围已变化，请重新预览"
	run, stop := context.WithTimeout(context.WithoutCancel(r.Context()), 90*time.Second)
	defer stop()
	snapshotCtx := ctx
	var grant maintenanceGrant
	if r.Method == http.MethodPost {
		var ok bool
		grant, ok = m.useGrant(r.URL.Query().Get("key"), grantKind, owner)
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
		key, err := m.newGrant(maintenanceGrant{owner: owner, kind: grantKind, job: id, revision: revision})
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
			err = removeRestoreCopy(check, copy)
			cancel()
			if err != nil {
				break
			}
			delete(job.Paths, copy.ID)
			delete(job.SSDCopies, copy.ID)
			removed++
		}
		parent := filepath.Join(m.dir, recoveredKind, id)
		if err == nil && kind == recoveredKind && len(copies) != 0 && realDirectory(parent) {
			// Remove the task directory only if it is empty. Any unlisted
			// file remains available for inspection.
			if dirErr := os.Remove(parent); dirErr == nil {
				err = syncDirectory(filepath.Dir(parent))
			} else if !errors.Is(dirErr, os.ErrNotExist) && !errors.Is(dirErr, syscall.ENOTEMPTY) && !errors.Is(dirErr, syscall.EEXIST) {
				err = dirErr
			}
		}
		return errors.Join(err, m.save(job))
	}
	if pausesDocker {
		err = otarecovery.WithDockerStopped(run, m.dir, snapshot, remove)
	} else {
		err = remove()
	}
	m.logs.add("audit", "info", id, fmt.Sprintf("已清理 %d 个已确认的还原产物", removed))
	if err != nil {
		maintenanceError(w, fmt.Errorf("已清理 %d 个项目，剩余项目请重新预览：%w", removed, err))
		return
	}
	maintenanceJSON(w, map[string]int{"removed": removed})
}
