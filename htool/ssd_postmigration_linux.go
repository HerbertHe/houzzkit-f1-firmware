package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func previewSSDOperation(ctx context.Context, state ssdMigration, action string) (ssdMigrationPreview, error) {
	if action == "start" {
		return previewSSDMigration(ctx, state)
	}
	plan := ssdMigrationPreview{Binding: state.Binding + ":" + state.ID,
		Paths: map[string]string{"docker": ssdStorePath("docker"), "containerd": ssdStorePath("containerd")}}
	if state.State != "active" || state.Recovery || action != "return" && action != "cleanup" {
		return plan, errors.New("请先恢复 SSD 上的容器服务")
	}
	if err := ssdRuntimeAllowed(); err != nil {
		return plan, err
	}
	if err := checkSSDStockRuntime(ctx, action == "return"); err != nil {
		return plan, err
	}
	if err := checkSSDRunningMounts(ctx, state); err != nil {
		return plan, err
	}
	if _, err := checkSSDLowerMounts(ctx); err != nil {
		return plan, err
	}
	if action == "cleanup" {
		for _, name := range ssdStoreNames {
			size, err := ssdTreeSize(ctx, ssdHostPath(filepath.Join(ssdLowerData, name)))
			if err != nil {
				return plan, err
			}
			plan.Bytes += size
		}
		if state.OldCopyCleared {
			return plan, errors.New("eMMC 旧副本已清理")
		}
		if err := inspectSSDContainers(ctx, &plan, false); err != nil {
			return plan, err
		}
		refs := append(append([]string{}, plan.Binds...), plan.ProjectPaths...)
		volumes, err := localVolumes(ctx)
		if err != nil {
			return plan, err
		}
		for _, volume := range volumes {
			refs = append(refs, volume.Mountpoint, volume.Options["device"])
		}
		return plan, checkSSDLowerReferences(refs)
	}

	var err error
	plan.Bytes, plan.Available, err = checkSSDReturnSpace(ctx, state)
	if err != nil {
		return plan, err
	}
	if err := inspectSSDWorkloads(ctx, &plan); err != nil {
		return plan, err
	}
	return plan, checkSSDLowerReferences(append(append([]string{}, plan.Binds...), plan.ProjectPaths...))
}

func checkSSDReturnSpace(ctx context.Context, state ssdMigration) (bytes, available uint64, err error) {
	var inodes uint64
	for _, name := range ssdStoreNames {
		path := ssdHostPath(state.source(name))
		size, err := ssdTreeSize(ctx, path)
		if err != nil {
			return 0, 0, err
		}
		count, err := ssdTreeUsage(ctx, path, "--inodes")
		if err != nil {
			return 0, 0, err
		}
		bytes += size
		inodes += count
	}
	var space syscall.Statfs_t
	if err := syscall.Statfs(ssdHostPath(ssdLowerData), &space); err != nil {
		return 0, 0, err
	}
	available = uint64(space.Bavail) * uint64(space.Bsize)
	if !ssdReturnFits(bytes, inodes, available, space.Ffree) {
		return bytes, available, fmt.Errorf("eMMC 可用空间或 inode 不足。待复制 %d 字节、%d 个条目，可用 %d 字节、%d 个 inode，另需预留 64 MiB 和 128 个 inode",
			bytes, inodes, available, space.Ffree)
	}
	return bytes, available, nil
}

const ssdReturnReservePath = sharedIdentityRoot + "/ssd-return-reserve"

func holdSSDReturnReserve() error {
	file, err := os.OpenFile(ssdReturnReservePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = syscall.Fallocate(int(file.Fd()), 0, 0, ssdReturnReserve)
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close(), syncDirectory(sharedIdentityRoot))
}

func releaseSSDReturnReserve() error {
	if err := os.Remove(ssdReturnReservePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return syncDirectory(sharedIdentityRoot)
}

func checkSSDRunningMounts(ctx context.Context, state ssdMigration) error {
	host, err := readSSDMounts(ctx)
	if err != nil {
		return err
	}
	source, err := uniqueSSDMount(host, ssdTarget)
	if err != nil {
		return err
	}
	for _, name := range ssdStoreNames {
		daemon := name
		if name == "docker" {
			daemon = "dockerd"
		}
		proc := runningServiceProcess(ctx, name+".service", daemon)
		if proc == "" {
			return fmt.Errorf("无法核对 %s 进程", name)
		}
		mounts, err := readSSDProcessMounts(ctx, filepath.Base(proc))
		if err != nil {
			return err
		}
		actual, err := uniqueSSDMount(mounts, ssdStorePath(name))
		if err != nil || !ssdStoreMountMatches(state, source, actual, name) {
			return fmt.Errorf("%s 进程实际未使用已绑定的 SSD", name)
		}
	}
	return nil
}

func checkSSDLowerReferences(paths []string) error {
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			continue
		}
		resolved, _ := filepath.EvalSymlinks(path)
		if referencesSSDLower(path) || referencesSSDLower(resolved) {
			return fmt.Errorf("容器、卷或 Compose 路径 %s 引用了 eMMC 旧副本", path)
		}
	}
	return nil
}

// The directory OTA initramfs exposes the same eMMC userdata through its
// physical mount. This alias does not follow the SSD overlay on /userdata.
func checkSSDLowerMounts(ctx context.Context) (ssdMount, error) {
	mounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil {
		return ssdMount{}, err
	}
	root, data, err := resetFilesystem(mounts)
	physical := coveringMount(ssdLowerData, mounts)
	dev, _, _ := strings.Cut(data.Source, "[")
	if err != nil || !sharedDirectoryData(root, data) || physical.Target != filepath.Dir(ssdLowerData) ||
		physical.FSRoot != "/" || physical.Fstype != "ext4" || physical.Source != dev ||
		!strings.Contains(","+physical.Options+",", ",rw,") {
		return ssdMount{}, errors.New("无法确认 eMMC 旧副本所在的物理挂载")
	}
	host, err := readSSDMounts(ctx)
	if err != nil {
		return ssdMount{}, err
	}
	lower, err := uniqueSSDMount(host, physical.Target)
	if err != nil || lower.ID == "" || lower.DevNumber == "" || lower.FSRoot != "/" || lower.FSType != "ext4" ||
		!strings.Contains(","+lower.VFSOptions+",", ",rw,") {
		return ssdMount{}, errors.New("无法唯一确认 eMMC 物理挂载")
	}
	userdata, err := uniqueSSDMount(host, data.Target)
	if err != nil || userdata.FSRoot != "/userdata" || userdata.DevNumber != lower.DevNumber {
		return ssdMount{}, errors.New("无法唯一确认 eMMC 物理挂载")
	}
	for _, name := range ssdStoreNames {
		path := filepath.Join(ssdLowerData, name)
		if err := ensureSSDDirectory(ssdHostPath(path), false); err != nil {
			return ssdMount{}, err
		}
		store := ssdStorePath(name)
		for _, mount := range host {
			// The canonical userdata and physical sysroot mounts are
			// expected. Other aliases exposing an ancestor are unsafe
			// as well as bindings of the store itself and its children.
			alias := mount.DevNumber == lower.DevNumber &&
				(mountedUnder(mount.FSRoot, store) || mountedUnder(store, mount.FSRoot)) &&
				mount.Target != physical.Target && mount.Target != data.Target
			if mountedUnder(mount.Target, path) || alias {
				return ssdMount{}, fmt.Errorf("eMMC 旧副本存在独立挂载或绑定：%s", mount.Target)
			}
		}
	}
	return lower, nil
}

func checkSSDStockRuntime(ctx context.Context, willStop bool) error {
	if runningServiceProcess(ctx, "docker.service", "dockerd") == "" || containerdRoot(ctx) != ssdStorePath("containerd") {
		return errors.New("请先恢复 Docker 和 containerd")
	}
	format, expected := "{{.DockerRootDir}}", ssdStorePath("docker")
	if willStop {
		format += " {{.LiveRestoreEnabled}} {{.Swarm.LocalNodeState}}"
		expected += " false inactive"
	}
	info, err := docker(ctx, "info", "--format", format)
	if err != nil || strings.TrimSpace(string(info)) != expected {
		return errors.New("请核对 Docker 默认数据目录，迁移时需关闭 live-restore 和 Swarm")
	}
	return nil
}

func cleanupSSDLower(ctx context.Context, state ssdMigration) error {
	unlock, err := lockSSDMount()
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := previewSSDOperation(ctx, state, "cleanup"); err != nil {
		return err
	}
	lower, err := checkSSDLowerMounts(ctx)
	if err != nil {
		return err
	}
	for _, name := range ssdStoreNames {
		path := ssdHostPath(filepath.Join(ssdLowerData, name))
		fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		dir := os.NewFile(uintptr(fd), path)
		err = clearSSDLowerDirectory(ctx, dir, lower.ID.String())
		if err := errors.Join(err, dir.Close()); err != nil {
			return err
		}
	}
	if err := ssdCommand(ctx, "", "/usr/bin/sync", "-f", ssdHostPath(ssdLowerData)); err != nil {
		return err
	}
	state.OldCopyCleared = true
	return saveSSDMigration(state)
}

// Traverse from pinned descriptors and refuse all mount crossings,
// including a same-device bind mount. Symlinks are unlinked as entries.
func clearSSDLowerDirectory(ctx context.Context, dir *os.File, mountID string) error {
	fd := strconv.FormatUint(uint64(dir.Fd()), 10)
	info, err := os.ReadFile("/proc/self/fdinfo/" + fd)
	if err != nil || !ssdMountIDMatches(string(info), mountID) {
		return errors.New("清理范围内发现独立挂载，已停止")
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		path := filepath.Join("/proc/self/fd", fd, name)
		child, err := syscall.Openat(int(dir.Fd()), name,
			syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
		switch {
		case err == nil:
			subdir := os.NewFile(uintptr(child), name)
			err = clearSSDLowerDirectory(ctx, subdir, mountID)
			err = errors.Join(err, subdir.Close())
		case errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.ELOOP):
			err = nil
		}
		if err == nil {
			err = os.Remove(path)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func returnSSDStores(ctx context.Context, state ssdMigration, update func(string)) error {
	unlock, err := lockSSDMount()
	if err != nil {
		return err
	}
	defer unlock()
	if err := stopSSDRuntimes(ctx, state.Panels); err != nil {
		return err
	}
	mounts, err := readSSDMounts(ctx)
	if err != nil {
		return err
	}
	if err := checkSSDStores(ctx, state, mounts); err != nil {
		return err
	}
	emmc, err := checkSSDLowerMounts(ctx)
	if err != nil {
		return err
	}
	source, err := uniqueSSDMount(mounts, ssdTarget)
	if err != nil || source.ID == "" {
		return errors.New("无法唯一确认 SSD 数据源挂载")
	}
	if _, _, err := checkSSDReturnSpace(ctx, state); err != nil {
		return err
	}
	if err := holdSSDReturnReserve(); err != nil {
		return err
	}
	for _, name := range ssdStoreNames {
		for _, mount := range mounts {
			if mount.Target != ssdStorePath(name) && mountedUnder(mount.Target, ssdStorePath(name)) {
				return fmt.Errorf("容器数据仍有子挂载：%s", mount.Target)
			}
		}
		update("正在迁回并校验 " + name)
		if err := syncSSDStore(ctx, name, state.source(name), filepath.Join(ssdLowerData, name), source, emmc); err != nil {
			return err
		}
	}
	actual, err := readSSDMounts(ctx)
	if err != nil {
		return err
	}
	if err := checkSSDStores(ctx, state, actual); err != nil {
		return err
	}
	current, err := checkSSDLowerMounts(ctx)
	if err != nil || current.ID != emmc.ID {
		return errors.New("复制期间 eMMC 挂载发生变化，已保留 SSD 数据")
	}
	if err := releaseSSDReturnReserve(); err != nil {
		return err
	}
	state.State = "returned"
	return saveSSDMigration(state)
}

// Runs in the host mount namespace. Once returned is committed, the guard
// prevents Docker starting until both SSD bind mounts have been removed.
func finalizeSSDReturn(ctx context.Context, state ssdMigration) error {
	mounts, err := readSSDMounts(ctx)
	if err != nil {
		return err
	}
	source, err := uniqueSSDMount(mounts, ssdTarget)
	if err != nil {
		return err
	}
	device := source.DevNumber
	if source.Target == "" {
		// The top-level SSD mount can vanish independently of its bind
		// mounts. Only detach a bind matching the recorded boot session.
		session, err := readSSDMountSession()
		if err != nil {
			return err
		}
		device = session.Device
	}
	for _, name := range ssdStoreNames {
		current, err := uniqueSSDMount(mounts, ssdStorePath(name))
		if err != nil {
			return err
		}
		if current.Target == "" {
			continue
		}
		if device == "" || current.DevNumber != device ||
			current.FSType != "ext4" || current.FSRoot != state.expectedRoot(name) {
			return errors.New("发现未知的容器存储挂载，请检查后重试")
		}
		if err := syscall.Unmount(current.Target, 0); err != nil {
			return err
		}
	}
	return nil
}

func startReturnedDocker(ctx context.Context) error {
	if err := ssdRuntimeAllowed(); err != nil {
		// The SSD service runs in PID 1's mount namespace. Its optional
		// SSD mount can fail after removing the runtime bind mounts.
		mountErr := ssdCommand(ctx, "", "/usr/bin/systemctl", "start", "htool-ssd.service")
		if err := ssdRuntimeAllowed(); err != nil {
			return errors.Join(err, mountErr)
		}
	}
	if err := queueSSDRuntimes(ctx, true); err != nil {
		return err
	}
	raw, err := docker(ctx, "info", "--format", "{{.DockerRootDir}}")
	if err != nil || strings.TrimSpace(string(raw)) != ssdStorePath("docker") ||
		containerdRoot(ctx) != ssdStorePath("containerd") {
		return errors.New("已迁回 eMMC，但 Docker 尚未恢复，请重试")
	}
	return ssdCommand(ctx, "", "/usr/bin/systemctl", "--no-block", "start", "htool-ssd-resume.service")
}

func (m *maintenance) runSSDPostMigration(w http.ResponseWriter, state ssdMigration, plan ssdMigrationPreview, action string, unlock func()) {
	if action == "return" {
		state.State, state.Recovery, state.OldCopyCleared = "returning", true, false
		state.Running, state.Panels = plan.Running, plan.Panels
		if err := saveSSDMigration(state); err != nil {
			unlock()
			maintenanceError(w, err)
			return
		}
	}
	job := maintenanceJob{ID: state.ID, Kind: "ssd-migration", State: "running"}
	update := func(detail string) {
		job.Detail = detail
		if err := m.save(job); err != nil {
			m.logs.add("managed", "warning", job.ID, scrubLog(err.Error()))
		}
	}
	go func() {
		defer unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Minute)
		defer cancel()
		var err error
		detail := "已清理 eMMC 旧副本，SSD 容器继续运行"
		if action == "cleanup" {
			update("正在清理 eMMC 旧副本")
			err = cleanupSSDLower(ctx, state)
		} else {
			update("正在停止 Docker、containerd 和关联应用")
			err = returnSSDStores(ctx, state, update)
			if err != nil {
				err = errors.Join(err, recoverSSDMigration())
			}
			saved, readErr := readSSDMigration()
			err = errors.Join(err, readErr)
			if readErr == nil && saved.State == "returned" {
				update("正在启动 eMMC 上的容器运行时")
				restart, stop := context.WithTimeout(context.Background(), 2*time.Minute)
				defer stop()
				startErr := startReturnedDocker(restart)
				if startErr == nil {
					startErr = verifySSDCopiedInventory(restart, plan)
				}
				err = errors.Join(err, startErr)
			}
			detail = "容器数据已迁回 eMMC，SSD 副本保留"
		}
		job.State = "complete"
		level := "info"
		if err != nil {
			job.State, level, detail = "failed", "warning", scrubLog(err.Error())
		}
		update(detail)
		m.logs.add("managed", level, job.ID, detail)
	}()
	maintenanceJSON(w, map[string]string{"job": job.ID})
}
