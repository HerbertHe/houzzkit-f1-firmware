package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func ssdMigrationMount(ctx context.Context, state ssdMigration, mounts []ssdMount) (ssdMount, error) {
	binding, err := readSSDBinding(ssdBindingPath())
	if err != nil || binding.Pending || ssdBindingID(binding) != state.Binding {
		return ssdMount{}, errors.New("SSD 绑定已变化，无法确认迁移盘")
	}
	for _, mount := range mounts {
		if mountedUnder(mount.Target, ssdMigrationRoot) {
			return ssdMount{}, errors.New("SSD 迁移目录下存在独立挂载")
		}
	}
	target, err := uniqueSSDMount(mounts, ssdTarget)
	if err != nil || target.Target == "" {
		return ssdMount{}, errors.New("迁移所需的 SSD 尚未挂载，容器服务已暂停")
	}
	part, seq, err := findBoundSSD(ctx, binding, false)
	if err != nil || !ssdMountMatches(target, part) {
		return ssdMount{}, errors.New("SSD 挂载与已保存的数据盘身份不符")
	}
	file, err := openSSDDevice(part, seq)
	if err != nil {
		return ssdMount{}, err
	}
	defer file.Close()
	return target, ssdRequireExt4(ctx, file, binding)
}

func checkSSDStores(ctx context.Context, state ssdMigration, mounts []ssdMount) error {
	source, err := ssdMigrationMount(ctx, state, mounts)
	if err != nil {
		return err
	}
	session, err := readSSDMountSession()
	if err != nil {
		return err
	}
	sequence, err := ssdDeviceSequence(source.DevNumber)
	if err != nil || !session.matches(source, sequence) {
		return errors.New("SSD 容器挂载尚未核对或设备已经变化")
	}
	for _, name := range ssdStoreNames {
		mount, err := uniqueSSDMount(mounts, ssdStorePath(name))
		if err != nil || !ssdStoreMountMatches(state, source, mount, name) {
			return fmt.Errorf("%s 数据尚未从已绑定的 SSD 接入", name)
		}
	}
	return nil
}

func ssdRuntimeAllowed() error {
	state, err := readSSDMigration()
	if err != nil {
		return err
	}
	if state.State == "" {
		return nil
	}
	if state.blocksRuntime() {
		return errors.New("SSD 迁移正在停写，容器服务已暂停")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	mounts, err := readSSDMounts(ctx)
	if err != nil {
		return err
	}
	if state.State == "active" {
		return checkSSDStores(ctx, state, mounts)
	}
	for _, name := range ssdStoreNames {
		if mount, err := uniqueSSDMount(mounts, ssdStorePath(name)); err != nil || mount.Target != "" {
			return fmt.Errorf("默认 %s 目录存在独立挂载", name)
		}
	}
	return nil
}

func ssdDeviceSequence(device string) (uint64, error) {
	disk := filepath.Join("/sys/dev/block", device)
	path, err := filepath.EvalSymlinks(disk)
	if err != nil {
		return 0, err
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(path), "diskseq"))
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
}

// Reconcile the optional disk outside the normal boot and OTA health paths.
func watchSSDRuntime() error {
	state, err := readSSDMigration()
	if err != nil {
		return err
	}
	if state.State != "active" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pendingRestore, err := pendingSSDRestore()
		return errors.Join(err, reconcileOTAAppsSSD(ctx, pendingRestore))
	}
	unlock, err := lockSSDMount()
	if errors.Is(err, errMaintenanceBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	mounts, err := readSSDMounts(ctx)
	if err != nil {
		return err
	}
	source, err := uniqueSSDMount(mounts, ssdTarget)
	if err != nil {
		return err
	}
	present, ready, err := ssdRuntimeMountStatus(state, source, mounts)
	if err != nil {
		// Ambiguous store mounts are not safe to leave open.
		return errors.Join(err, stopLostSSDRuntime(ctx))
	}
	if source.Target != "" || present != 0 {
		session, err := readSSDMountSession()
		if err != nil {
			return errors.Join(err, stopLostSSDRuntime(ctx))
		}
		if source.Target == "" {
			return releaseLostSSD(ctx, state, mounts, session.Device, "")
		}
		sequence, err := ssdDeviceSequence(source.DevNumber)
		if errors.Is(err, os.ErrNotExist) {
			sequence, err = 0, nil
		}
		switch {
		case err != nil:
			return errors.Join(err, stopLostSSDRuntime(ctx))
		case ssdMountReplaced(session, source, sequence) && source.FSType == "ext4" && source.FSRoot == "/":
			return releaseLostSSD(ctx, state, mounts, source.DevNumber, source.Target)
		case sequence == 0 || source.FSType != "ext4" || source.FSRoot != "/" ||
			!ssdMountWritable(source) || present != ready:
			return stopLostSSDRuntime(ctx)
		case ready == len(ssdStoreNames):
			if !session.matches(source, sequence) {
				return stopLostSSDRuntime(ctx)
			}
			pendingRestore, err := pendingSSDRestore()
			if err == nil && pendingRestore {
				return queueSSDMount(ctx)
			}
			return err
		}
	}
	stopped, err := ssdEnginesStopped(ctx)
	if err != nil {
		return err
	}
	if !stopped {
		return stopLostSSDRuntime(ctx)
	}
	// Confirm the bound SSD has appeared before queueing the mount job.
	// The mount job repeats the identity and on-disk checks under its own lock.
	binding, err := readSSDBinding(ssdBindingPath())
	if err != nil {
		return err
	}
	if binding.Pending || ssdBindingID(binding) != state.Binding {
		return nil
	}
	if _, _, err := findBoundSSD(ctx, binding, false); err != nil {
		if errors.Is(err, errSSDBoundPartitionMissing) {
			return nil
		}
		return err
	}
	return queueSSDMount(ctx)
}

func queueSSDMount(ctx context.Context) error {
	return ssdCommand(ctx, "", "/usr/bin/systemctl", "--no-block", "start", "htool-ssd.service")
}

func ssdEnginesStopped(ctx context.Context) (bool, error) {
	raw, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--property=ActiveState", "--value",
		"docker.service", "containerd.service").Output()
	if err != nil {
		return false, err
	}
	states := strings.Fields(string(raw))
	if len(states) != 2 {
		return false, errors.New("无法确认 Docker 和 containerd 均已停止")
	}
	for _, state := range states {
		if state != "inactive" && state != "failed" {
			return false, nil
		}
	}
	return true, nil
}

func stopLostSSDRuntime(ctx context.Context) error {
	return ssdCommand(ctx, "", "/usr/bin/systemctl", "--no-block", "stop",
		"docker.socket", "docker.service", "containerd.service")
}

func releaseLostSSD(ctx context.Context, state ssdMigration, mounts []ssdMount, device, top string) error {
	stopped, err := ssdEnginesStopped(ctx)
	if err != nil {
		return err
	}
	if !stopped {
		log.Print("SSD backing device disappeared; requesting container services to stop")
		return stopLostSSDRuntime(ctx)
	}

	var stale []string
	for _, name := range ssdStoreNames {
		store, err := uniqueSSDMount(mounts, ssdStorePath(name))
		if err != nil {
			return err
		}
		if store.Target == "" {
			continue
		}
		if !ssdStoreMountOwned(state, device, store, name) {
			return errors.New("容器存储存在未知挂载，未解除挂载")
		}
		stale = append(stale, store.Target)
	}
	if top != "" {
		stale = append(stale, top)
	}
	// A normal unmount refuses to detach live filesystems. Retry after Docker
	// shuts down instead of hiding a still-busy mount with lazy unmount.
	for _, target := range stale {
		if err := syscall.Unmount(target, 0); err != nil {
			return fmt.Errorf("无法解除失效的 SSD 挂载 %s: %w", target, err)
		}
	}
	return nil
}

func ssdPrepareRuntime(component string, checkOnly bool) error {
	if !slices.Contains(ssdStoreNames, component) {
		return errors.New("unknown runtime component")
	}
	if !checkOnly {
		if pending, err := pendingSSDRestore(); err != nil || pending {
			return errors.Join(err, errors.New("SSD 数据还原待收尾，容器服务保持暂停"))
		}
	}
	if !checkOnly && resetPending(otaAppsSSDRecord) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := ensureOTAAppsSSD(ctx)
		cancel()
		if err != nil {
			return err
		}
	}
	state, err := readSSDMigration()
	if err != nil {
		return err
	}
	if state.State == "active" {
		// OTA health is for the eMMC system. An absent SSD may hold the
		// container services, but must not prevent OTA confirmation.
		if checkOnly {
			return nil
		}
		return ssdRuntimeAllowed()
	}
	if state.blocksRuntime() {
		return errors.New("SSD migration is still in progress")
	}
	mode := "--prepare-userdata"
	if checkOnly {
		mode = "--check-userdata"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return ssdCommand(ctx, "", "/usr/local/libexec/houzzkit-containerd", mode, component)
}

func mountSSDStores(ctx context.Context) error {
	state, err := readSSDMigration()
	if err != nil {
		return err
	}
	if state.State != "active" {
		pending, err := pendingSSDRestore()
		if err != nil {
			return err
		}
		if pending {
			if err := recoverMountedSSDRestore(); err != nil {
				return err
			}
			// A restore on a bound but unregistered applications disk also
			// held Docker during the early boot check.
			return ssdCommand(ctx, "", "/usr/bin/systemctl", "--no-block", "start",
				"containerd.service", "docker.socket", "docker.service", "htool-ssd-resume.service")
		}
		return resumeOTAAppsSSD(ctx)
	}
	mounts, err := readSSDMounts(ctx)
	if err != nil {
		return err
	}
	source, err := ssdMigrationMount(ctx, state, mounts)
	if err != nil {
		return err
	}
	sequence, err := ssdDeviceSequence(source.DevNumber)
	if err != nil || sequence == 0 {
		return errors.New("无法确认已挂载 SSD 的设备序号")
	}
	session := ssdMountSession{MountID: source.ID.String(), Device: source.DevNumber, DiskSeq: sequence}
	previous, err := readSSDMountSession()
	if err != nil {
		return err
	}
	if ssdMountReplaced(previous, source, sequence) {
		return errors.New("SSD 仍有上一次接入的挂载，等待后台解除后再重试")
	}
	present, ready, err := ssdRuntimeMountStatus(state, source, mounts)
	if err != nil {
		return err
	}
	if present != ready {
		return errors.New("容器存储存在其他挂载或只读挂载，未接入 SSD")
	}
	if ready != len(ssdStoreNames) {
		stopped, err := ssdEnginesStopped(ctx)
		if err != nil {
			return err
		}
		if !stopped {
			return errors.Join(errors.New("正在暂停容器服务，请等待 SSD 挂载恢复"), stopLostSSDRuntime(ctx))
		}
	}
	raw, err := json.Marshal(session)
	if err != nil {
		return err
	}
	if err := atomicWrite(ssdMountSessionPath, raw); err != nil {
		return err
	}
	rootMounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil {
		return err
	}
	if _, userdata, err := resetFilesystem(rootMounts); err != nil || userdata.Target != "/userdata" {
		return errors.New("无法核对 eMMC 挂载，未接入 SSD 存储")
	}
	var mounted []string
	result := func() error {
		for _, name := range ssdStoreNames {
			target := ssdStorePath(name)
			current, err := uniqueSSDMount(mounts, target)
			if err != nil {
				return err
			}
			if ssdStoreMountMatches(state, source, current, name) {
				continue
			}
			if current.Target != "" {
				return fmt.Errorf("%s 已有其他挂载，容器服务保持暂停", target)
			}
			if err := checkSSDStagePath(state, name, ssdHostPath(ssdTarget), false); err != nil {
				return err
			}
			if err := ensureSSDDirectory(target, false); err != nil {
				return err
			}
			if err := syscall.Mount(state.source(name), target, "", syscall.MS_BIND, ""); err != nil {
				return err
			}
			mounted = append(mounted, target)
		}
		actual, err := readSSDMounts(ctx)
		if err != nil {
			return err
		}
		return checkSSDStores(ctx, state, actual)
	}()
	if result != nil {
		for i := len(mounted) - 1; i >= 0; i-- {
			result = errors.Join(result, syscall.Unmount(mounted[i], 0))
		}
		return result
	}
	if err := recoverMountedSSDRestore(); err != nil {
		return err
	}
	if len(mounted) != 0 {
		// A disappearing device may exhaust Docker's start rate limit.
		// Reset it once when the verified data stores are reattached.
		if err := ssdCommand(ctx, "", "/usr/bin/systemctl", "reset-failed", "containerd.service", "docker.service"); err != nil {
			return err
		}
	}
	return ssdCommand(ctx, "", "/usr/bin/systemctl", "--no-block", "start",
		"containerd.service", "docker.socket", "docker.service", "htool-ssd-resume.service")
}

func ensureSSDDirectory(path string, create bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && create {
		return os.Mkdir(path, 0700)
	}
	if err != nil {
		return err
	}
	if !ssdRootOwnedDirectory(info) {
		return fmt.Errorf("不安全的迁移目录：%s", path)
	}
	return nil
}

func checkSSDStagePath(state ssdMigration, name, root string, create bool) error {
	stage := filepath.Join(root, filepath.Base(ssdMigrationRoot))
	transaction := filepath.Join(stage, state.ID)
	for _, path := range []string{stage, transaction, filepath.Join(transaction, name)} {
		if err := ensureSSDDirectory(path, create); err != nil {
			return err
		}
	}
	return nil
}

func coverSSDStoreSource(path string, mounts []resetMount, userdata resetMount) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path || coveringMount(path, mounts) != userdata {
		return fmt.Errorf("%s 必须位于 eMMC userdata", path)
	}
	for _, mount := range mounts {
		if mount.Target == path || strings.HasPrefix(mount.Target, path+"/") {
			return fmt.Errorf("%s 仍存在子挂载：%s", path, mount.Target)
		}
	}
	return ensureSSDDirectory(path, false)
}

type ssdMigrationPreview struct {
	Token        string            `json:"token"`
	Bytes        uint64            `json:"bytes"`
	Available    uint64            `json:"available"`
	Volumes      []string          `json:"volumes"`
	Binds        []string          `json:"binds"`
	ProjectPaths []string          `json:"project_paths,omitempty"`
	Containers   []string          `json:"containers"`
	Running      []string          `json:"running"`
	Panels       []string          `json:"panels"`
	Binding      string            `json:"binding"`
	Paths        map[string]string `json:"paths"`
}

func previewSSDMigration(ctx context.Context, state ssdMigration) (ssdMigrationPreview, error) {
	plan := ssdMigrationPreview{Volumes: []string{}, Binds: []string{}, Running: []string{}, Panels: []string{},
		Paths: map[string]string{"docker": ssdStorePath("docker"), "containerd": ssdStorePath("containerd")}}
	if !usesUserdataProfile() || state.State == "active" || state.blocksRuntime() {
		return plan, errors.New("当前系统或存储状态不支持从 eMMC 迁移")
	}
	if state.Recovery {
		return plan, errors.New("上次暂停的容器尚未恢复，请先启动 Docker 并查看日志")
	}
	binding, err := readSSDBinding(ssdBindingPath())
	if err != nil || binding.Pending {
		return plan, errors.New("请先初始化或复用并挂载 SSD")
	}
	plan.Binding = ssdBindingID(binding)
	if state.State == "interrupted" && state.Binding != plan.Binding {
		return plan, errors.New("中断任务属于另一块 SSD，请接回原盘")
	}
	mounts, err := readSSDMounts(ctx)
	if err != nil {
		return plan, err
	}
	mount, err := ssdMigrationMount(ctx, ssdMigration{Binding: plan.Binding}, mounts)
	if err != nil {
		return plan, err
	}
	if err := checkSSDStockRuntime(ctx, true); err != nil {
		return plan, err
	}
	rawMounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil {
		return plan, err
	}
	_, userdata, err := resetFilesystem(rawMounts)
	if err != nil || userdata.Target == "" {
		return plan, errors.New("无法确认 eMMC userdata")
	}
	for _, name := range ssdStoreNames {
		path := plan.Paths[name]
		if resolved, err := filepath.EvalSymlinks(path); err != nil || resolved != path || coveringMount(path, rawMounts) != userdata {
			return plan, fmt.Errorf("%s 未使用默认 eMMC 数据目录", path)
		}
	}
	plan.Bytes, plan.Available, err = checkSSDForwardSpace(ctx, state, mount, state.State == "interrupted")
	if err != nil {
		return plan, err
	}
	err = inspectSSDWorkloads(ctx, &plan)
	return plan, err
}

func checkSSDForwardSpace(ctx context.Context, state ssdMigration, mount ssdMount, reuse bool) (bytes, available uint64, err error) {
	available, freeInodes, ok := ssdMountCapacity(mount)
	if !ok {
		return 0, 0, errors.New("无法确认 SSD 可用空间和 inode")
	}
	var inodes uint64
	for _, name := range ssdStoreNames {
		size, entries, err := ssdStoreUsage(ctx, ssdHostPath(ssdStorePath(name)))
		if err != nil {
			return 0, 0, err
		}
		bytes += size
		inodes += entries
		if !reuse {
			continue
		}
		// Only include files from this same interrupted transaction.
		root := ssdHostPath(ssdTarget)
		if err := checkSSDStagePath(state, name, root, false); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return 0, 0, err
		}
		path := ssdHostPath(state.source(name))
		size, entries, err = ssdStoreUsage(ctx, path)
		if err != nil {
			return 0, 0, err
		}
		available += size
		freeInodes += entries
	}
	if !ssdCopyFits(bytes, inodes, available, freeInodes) {
		return bytes, available, fmt.Errorf("SSD 可用空间或 inode 不足。待复制 %d 字节、%d 个条目，可用 %d 字节、%d 个 inode，另需预留 64 MiB 和 128 个 inode",
			bytes, inodes, available, freeInodes)
	}
	return bytes, available, nil
}

func ssdStoreUsage(ctx context.Context, path string) (uint64, uint64, error) {
	bytes, err := ssdTreeSize(ctx, path)
	if err != nil {
		return 0, 0, err
	}
	inodes, err := ssdTreeUsage(ctx, path, "--inodes")
	return bytes, inodes, err
}

func inspectSSDWorkloads(ctx context.Context, plan *ssdMigrationPreview) error {
	volumes, err := localVolumes(ctx)
	if err != nil {
		return err
	}
	for _, volume := range volumes {
		if volume.Driver != "local" || len(volume.Options) != 0 {
			return fmt.Errorf("卷 %q 使用外部驱动或挂载选项，无法安全迁移", volume.Name)
		}
		plan.Volumes = append(plan.Volumes, volume.Name)
	}
	if err := inspectSSDContainers(ctx, plan, true); err != nil {
		return err
	}
	for _, panel := range []string{"1panel.service", "1panel-core.service", "1panel-agent.service"} {
		raw, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "is-active", panel).Output()
		if err == nil && strings.TrimSpace(string(raw)) == "active" {
			plan.Panels = append(plan.Panels, panel)
		}
	}
	return nil
}

func inspectSSDContainers(ctx context.Context, plan *ssdMigrationPreview, willStop bool) error {
	raw, err := docker(ctx, "ps", "-aq", "--no-trunc")
	if err != nil {
		return err
	}
	ids := strings.Fields(string(raw))
	plan.Containers = append([]string{}, ids...)
	slices.Sort(plan.Containers)
	var binds, projects []string
	for start := 0; start < len(ids); start += 64 {
		batch := ids[start:min(start+64, len(ids))]
		raw, err := docker(ctx, append([]string{"inspect", "--type", "container"}, batch...)...)
		var items []struct {
			ID         string
			State      struct{ Running, Paused bool }
			HostConfig struct{ AutoRemove bool }
			Config     struct{ Labels map[string]string }
			Mounts     []struct{ Type, Source string }
		}
		if err != nil || json.Unmarshal(raw, &items) != nil || len(items) != len(batch) {
			return errors.New("无法核对所有 Docker 容器")
		}
		for _, item := range items {
			if !ssdContainerID.MatchString(item.ID) {
				return errors.New("容器标识无效")
			}
			if willStop && (item.State.Paused || item.State.Running && item.HostConfig.AutoRemove) {
				return errors.New("请先处理已暂停或停止后会自动删除的容器")
			}
			if item.State.Running {
				plan.Running = append(plan.Running, item.ID)
			}
			workingDir := item.Config.Labels["com.docker.compose.project.working_dir"]
			paths := strings.Split(item.Config.Labels["com.docker.compose.project.config_files"], ",")
			for _, path := range append(paths, workingDir) {
				path = strings.TrimSpace(path)
				if path == "" {
					continue
				}
				if !filepath.IsAbs(path) {
					path = filepath.Join(workingDir, path)
				}
				if filepath.IsAbs(path) && !slices.Contains(projects, path) {
					projects = append(projects, path)
				}
			}
			for _, mount := range item.Mounts {
				if mount.Type == "bind" && !slices.Contains(binds, mount.Source) {
					binds = append(binds, mount.Source)
				}
			}
		}
	}
	slices.Sort(binds)
	slices.Sort(projects)
	plan.ProjectPaths = projects
	slices.Sort(plan.Running)
	slices.Sort(plan.Volumes)
	plan.Binds = append(plan.Binds, binds...)
	return nil
}

func ssdTreeSize(ctx context.Context, path string) (uint64, error) {
	return ssdTreeUsage(ctx, path, "--block-size=1")
}

func ssdTreeUsage(ctx context.Context, path, units string) (uint64, error) {
	raw, err := exec.CommandContext(ctx, "/usr/bin/du", "-sx", units, "--", path).Output()
	if err != nil {
		return 0, fmt.Errorf("无法读取 %s 的数据量：%w", path, err)
	}
	value, _, _ := strings.Cut(string(raw), "\t")
	return strconv.ParseUint(value, 10, 64)
}

func (plan ssdMigrationPreview) revision() string {
	// Space is calculated again on confirmation. Bind paths, volume names,
	// the target identity and services to be paused must still match.
	plan.Bytes, plan.Available = 0, 0
	data, _ := json.Marshal(plan)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func ssdHostPath(path string) string { return filepath.Join("/proc/1/root", path) }

func waitForSSDSource(ctx context.Context, state ssdMigration) (*os.File, ssdMount, error) {
	mounts, err := readSSDMounts(ctx)
	if err != nil {
		return nil, ssdMount{}, err
	}
	mount, err := ssdMigrationMount(ctx, state, mounts)
	if err != nil {
		return nil, ssdMount{}, err
	}
	file, err := openSSDPinnedDir(ssdTarget, mount.ID.String())
	return file, mount, err
}

func openSSDPinnedDir(path, mountID string) (*os.File, error) {
	return openSSDDir(ssdHostPath(path), mountID)
}

func openSSDDir(path, mountID string) (*os.File, error) {
	if mountID == "" {
		return nil, errors.New("无法确认复制目录的挂载")
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := os.ReadFile("/proc/self/fdinfo/" + strconv.Itoa(fd))
	if err != nil || !ssdMountIDMatches(string(info), mountID) {
		file.Close()
		return nil, fmt.Errorf("目录 %s 已离开已核对的挂载", path)
	}
	return file, nil
}

func ssdBackupMountID(ctx context.Context, expected resetMount) (string, error) {
	current, err := readSSDProcessMounts(ctx, strconv.Itoa(os.Getpid()))
	if err != nil {
		return "", err
	}
	session, err := readSSDMountSession()
	if err != nil || session.Device == "" || session.DiskSeq == 0 {
		return "", errors.New("无法确认宿主机活动 SSD 卷")
	}
	mount, err := uniqueSSDMount(current, expected.Target)
	if err != nil || mount.ID == "" || mount.DevNumber != session.Device || mount.FSRoot != expected.FSRoot ||
		mount.FSType != expected.Fstype || mount.Source != expected.Source {
		return "", errors.New("维护服务未看到活动 SSD 卷")
	}
	return mount.ID.String(), nil
}

func pinSSDBackupDir(path, mountID string) (*os.File, string, error) {
	file, err := openSSDDir(path, mountID)
	if err != nil {
		return nil, "", err
	}
	return file, ssdPinnedPath(file) + "/.", nil
}

func ssdPinnedPath(file *os.File) string {
	// Use the maintenance process' descriptor so rsync subprocesses all
	// see the same directory, even after a path is remounted.
	return fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), file.Fd())
}

func stopSSDRuntimes(ctx context.Context, panels []string) error {
	if len(panels) != 0 {
		if err := ssdCommand(ctx, "", "/usr/bin/systemctl", append([]string{"stop"}, panels...)...); err != nil {
			return err
		}
	}
	if err := ssdCommand(ctx, "", "/usr/bin/systemctl", "stop", "docker.socket", "docker.service"); err != nil {
		return err
	}
	raw, err := exec.CommandContext(ctx, "/usr/bin/ctr", "namespaces", "list", "-q").Output()
	if err != nil {
		return fmt.Errorf("无法检查 containerd 命名空间：%w", err)
	}
	for _, namespace := range strings.Fields(string(raw)) {
		tasks, err := exec.CommandContext(ctx, "/usr/bin/ctr", "--namespace", namespace, "tasks", "list", "-q").Output()
		if err != nil || len(strings.TrimSpace(string(tasks))) != 0 {
			return fmt.Errorf("containerd 命名空间 %q 仍有任务或无法确认已停写", namespace)
		}
	}
	return ssdCommand(ctx, "", "/usr/bin/systemctl", "stop", "containerd.service")
}

func copySSDStore(ctx context.Context, state ssdMigration, name string, userdata resetMount, mounts []resetMount, emmc, ssd ssdMount, root *os.File) error {
	source := ssdStorePath(name)
	if err := coverSSDStoreSource(source, mounts, userdata); err != nil {
		return err
	}
	for _, mount := range mounts {
		if mountedUnder(mount.Target, ssdMigrationRoot) {
			return fmt.Errorf("迁移目录下存在独立挂载：%s", mount.Target)
		}
	}
	if err := checkSSDStagePath(state, name, ssdPinnedPath(root), true); err != nil {
		return err
	}
	return syncSSDStore(ctx, name, source, state.source(name), emmc, ssd)
}

func syncSSDStore(ctx context.Context, name, source, target string, from, to ssdMount) error {
	src, err := openSSDPinnedDir(source, from.ID.String())
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := openSSDPinnedDir(target, to.ID.String())
	if err != nil {
		return err
	}
	defer dst.Close()

	args := []string{"-aHAXSx", "--numeric-ids", "--delete-before", "--", ssdPinnedPath(src) + "/", ssdPinnedPath(dst) + "/"}
	if raw, err := runSSDRsync(ctx, args...); err != nil {
		return fmt.Errorf("%s 离线复制失败：%w %s", name, err, strings.TrimSpace(string(raw)))
	}
	verify := append([]string{"--dry-run", "--checksum", "--itemize-changes"}, args...)
	raw, err := runSSDRsync(ctx, verify...)
	if err != nil || len(strings.TrimSpace(string(raw))) != 0 {
		return fmt.Errorf("%s 离线副本核验未通过：%v %s", name, err, strings.TrimSpace(string(raw)))
	}
	return ssdCommand(ctx, "", "/usr/bin/sync", "-f", ssdPinnedPath(dst))
}

func runSSDRsync(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/rsync", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Local rsync starts worker processes. Stop the whole group before a
	// failed copy allows either container runtime to resume.
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	return cmd.CombinedOutput()
}

func queueSSDRuntimes(ctx context.Context, wait bool) error {
	args := []string{"start", "containerd.service", "docker.socket", "docker.service"}
	if !wait {
		args = append([]string{"--no-block"}, args...)
	}
	return ssdCommand(ctx, "", "/usr/bin/systemctl", args...)
}

func recoverSSDMigration() error {
	state, err := readSSDMigration()
	if err != nil || !state.blocksRuntime() {
		return err
	}
	wasReturning := state.State == "returning"
	if wasReturning {
		if err := releaseSSDReturnReserve(); err != nil {
			return err
		}
	}
	if err := saveSSDMigration(state.afterInterruption()); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if wasReturning {
		// Even if Docker never stopped, explicitly queue the recovery.
		return ssdCommand(ctx, "", "/usr/bin/systemctl", "--no-block", "start",
			"htool-ssd.service", "htool-ssd-resume.service")
	}
	return ssdCommand(ctx, "", "/usr/bin/systemctl", "--no-block", "start",
		"containerd.service", "docker.socket", "docker.service", "htool-ssd-resume.service")
}

func resumeSSDMigrationApplications() error {
	state, err := readSSDMigration()
	paused := filepath.Join(maintenanceDir, "paused-runtime.json")
	if err != nil || state.blocksRuntime() {
		return err
	}
	if !state.Recovery && state.State != "active" && !resetPending(paused) {
		return nil
	}
	if state.State == "active" && !state.Recovery && !resetPending(paused) && !resetPending(panelRootMarker) {
		return nil
	}
	// Docker's ExecStartPost only queues us. A browser migration may hold
	// the maintenance lock while starting Docker and checking the result.
	deadline := time.Now().Add(45 * time.Second)
	var unlock func()
	for {
		m := maintenance{dir: maintenanceDir}
		unlock, err = m.lockData()
		if err == nil {
			break
		}
		if !errors.Is(err, errMaintenanceBusy) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(time.Second)
	}
	defer unlock()
	if resetPending(filepath.Join(maintenanceDir, "restore-transaction.json")) {
		return nil
	}
	state, err = readSSDMigration()
	if err != nil || state.blocksRuntime() {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// An OTA trial can leave Docker skipped by ExecCondition. Avoid
	// activating its socket or consuming a record before confirmation.
	if exec.CommandContext(ctx, "/usr/bin/systemctl", "is-active", "--quiet", "docker.service").Run() != nil {
		return nil
	}
	if err := ssdRuntimeAllowed(); err != nil {
		return err
	}
	if state.State == "active" {
		if err := checkSSDRunningMounts(ctx, state); err != nil {
			return err
		}
	}
	if state.State == "active" && resetPending(panelRootMarker) {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			if err := ssdCommand(ctx, "", "/usr/bin/systemctl", "--no-block", "start", "htool-ota-panel.service"); err != nil {
				log.Printf("queue SSD OTA panel: %v", err)
			}
		}()
	}
	var pausedErr error
	if resetPending(paused) {
		pausedErr = resumeApplications(maintenanceDir)
	}
	if !state.Recovery {
		return pausedErr
	}
	raw, err := docker(ctx, "ps", "-aq", "--no-trunc")
	if err != nil {
		return errors.Join(pausedErr, err)
	}
	known := strings.Fields(string(raw))
	var failures []error
	var pending []string
	for _, id := range state.Running {
		if !slices.Contains(known, id) {
			continue
		}
		if _, err := docker(ctx, "start", id); err != nil {
			pending = append(pending, id)
			failures = append(failures, fmt.Errorf("无法恢复容器 %.12s：%w", id, err))
		}
	}
	state.Running = pending
	pending = nil
	for _, unit := range state.Panels {
		if err := ssdCommand(ctx, "", "/usr/bin/systemctl", "start", unit); err != nil {
			raw, inspectErr := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--property=LoadState", "--value", unit).Output()
			if inspectErr == nil && strings.TrimSpace(string(raw)) == "not-found" {
				continue
			}
			pending = append(pending, unit)
			failures = append(failures, err)
		}
	}
	state.Panels = pending
	state.Recovery = len(failures) != 0 || pausedErr != nil
	return errors.Join(pausedErr, errors.Join(failures...), saveSSDMigration(state))
}

func ssdMigrationStage(ctx context.Context, state ssdMigration, update func(string)) error {
	unlock, err := lockSSDMount()
	if err != nil {
		return err
	}
	defer unlock()
	pin, target, err := waitForSSDSource(ctx, state)
	if err != nil {
		return err
	}
	defer pin.Close()
	sequence, err := ssdDeviceSequence(target.DevNumber)
	if err != nil || sequence == 0 {
		return errors.New("无法确认迁移盘的设备序号")
	}

	update("正在停止 Docker、containerd 和关联应用")
	if err := stopSSDRuntimes(ctx, state.Panels); err != nil {
		return err
	}
	mounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil {
		return err
	}
	_, userdata, err := resetFilesystem(mounts)
	if err != nil || userdata.Target != "/userdata" {
		return errors.New("无法确认 eMMC userdata 数据源")
	}
	actual, err := readSSDMounts(ctx)
	if err != nil {
		return err
	}
	emmc, err := uniqueSSDMount(actual, userdata.Target)
	if err != nil || emmc.ID == "" || emmc.FSType != "ext4" || emmc.Source != userdata.Source {
		return errors.New("无法唯一确认 eMMC 数据源挂载")
	}
	for _, name := range ssdStoreNames {
		if err := coverSSDStoreSource(ssdStorePath(name), mounts, userdata); err != nil {
			return err
		}
	}
	if _, _, err := checkSSDForwardSpace(ctx, state, target, true); err != nil {
		return err
	}
	for _, name := range ssdStoreNames {
		update("正在复制并校验 " + name)
		if err := copySSDStore(ctx, state, name, userdata, mounts, emmc, target, pin); err != nil {
			return err
		}
	}
	actual, err = readSSDMounts(ctx)
	if err != nil {
		return err
	}
	current, err := ssdMigrationMount(ctx, state, actual)
	liveSeq, seqErr := ssdDeviceSequence(target.DevNumber)
	if err != nil || current.ID != target.ID || seqErr != nil || liveSeq != sequence {
		return errors.New("复制期间 SSD 挂载或设备发生变化，已保留 eMMC 数据")
	}
	update("正在提交存储切换")
	state.State = "active"
	return saveSSDMigration(state)
}

func startMigratedDocker(ctx context.Context) error {
	if err := ssdCommand(ctx, "", "/usr/bin/systemctl", "start", "htool-ssd.service"); err != nil {
		return err
	}
	if err := ssdRuntimeAllowed(); err != nil {
		return err
	}
	if err := queueSSDRuntimes(ctx, true); err != nil {
		return err
	}
	raw, err := docker(ctx, "info", "--format", "{{.DockerRootDir}}")
	if err != nil || strings.TrimSpace(string(raw)) != ssdStorePath("docker") ||
		containerdRoot(ctx) != ssdStorePath("containerd") {
		return errors.New("已持久化 SSD 切换，但运行中的容器存储尚未核对成功")
	}
	state, err := readSSDMigration()
	if err != nil {
		return err
	}
	if err := checkSSDRunningMounts(ctx, state); err != nil {
		return err
	}
	return ssdCommand(ctx, "", "/usr/bin/systemctl", "--no-block", "start", "htool-ssd-resume.service")
}

// The OTA caller already holds the same maintenance lock. Do not take it
// again here, and never open Docker's socket during boot confirmation.
func ssdOTARuntime(action string) error {
	state, err := readSSDMigration()
	if err != nil {
		return err
	}
	if action == "snapshot" {
		var ids []string
		if state.State == "active" {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := checkSSDRunningMounts(ctx, state); err != nil {
				return fmt.Errorf("OTA 前需恢复 SSD 上的容器服务：%w", err)
			}
			raw, err := docker(ctx, "ps", "--filter", "status=running", "-q", "--no-trunc")
			if err != nil {
				return err
			}
			ids = strings.Fields(string(raw))
			if err := state.addRunning(ids); err != nil {
				return err
			}
		}
		return json.NewEncoder(os.Stdout).Encode(ids)
	}
	if action != "restore" || state.State != "active" {
		return errors.New("无法恢复 OTA 前的 SSD 容器状态")
	}
	var ids []string
	dec := json.NewDecoder(io.LimitReader(os.Stdin, 64<<10))
	if err := dec.Decode(&ids); err != nil {
		return err
	}
	if err := state.addRunning(ids); err != nil {
		return err
	}
	return saveSSDMigration(state)
}

func verifySSDCopiedInventory(ctx context.Context, plan ssdMigrationPreview) error {
	raw, err := docker(ctx, "ps", "-aq", "--no-trunc")
	if err != nil {
		return err
	}
	actual := strings.Fields(string(raw))
	for _, id := range plan.Containers {
		if !slices.Contains(actual, id) {
			return fmt.Errorf("SSD 上的容器清单缺少 %.12s", id)
		}
	}
	volumes, err := localVolumes(ctx)
	if err != nil {
		return err
	}
	for _, name := range plan.Volumes {
		if !slices.ContainsFunc(volumes, func(volume dockerVolume) bool { return volume.Name == name }) {
			return fmt.Errorf("SSD 上的卷清单缺少 %q", name)
		}
	}
	return nil
}

func (m *maintenance) handleSSDMigration(w http.ResponseWriter, r *http.Request, owner string) {
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	if r.Method == http.MethodGet {
		state, err := readSSDMigration()
		if err != nil {
			maintenanceError(w, err)
			return
		}
		action := r.URL.Query().Get("action")
		if action == "" {
			action = "start"
		}
		plan, err := previewSSDOperation(ctx, state, action)
		if err != nil {
			maintenanceError(w, err)
			return
		}
		plan.Token, err = m.newGrant(maintenanceGrant{owner: owner, kind: "ssd-migration:" + action, revision: plan.revision()})
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, plan)
		return
	}
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	var request struct {
		Token  string `json:"token"`
		Action string `json:"action"`
	}
	if !readJSON(w, r, &request) {
		return
	}
	unlock, err := m.lockData()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	if resetPending("/userdata/.houzzkit-ota-control/task.json") || resetPending(filepath.Join(m.dir, "restore-transaction.json")) {
		maintenanceError(w, errMaintenanceBusy)
		return
	}
	state, err := readSSDMigration()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	if request.Action == "retry" {
		retry, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 75*time.Second)
		defer cancel()
		if state.State != "active" && (state.State != "returned" && state.State != "interrupted" || !state.Recovery) {
			maintenanceError(w, errors.New("没有待恢复的容器存储"))
			return
		}
		if state.State == "active" {
			err = startMigratedDocker(retry)
		} else if state.State == "returned" {
			err = startReturnedDocker(retry)
		} else {
			err = queueSSDRuntimes(retry, true)
			if err == nil {
				err = ssdCommand(retry, "", "/usr/bin/systemctl", "--no-block", "start", "htool-ssd-resume.service")
			}
		}
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, map[string]bool{"ok": true})
		return
	}
	grant, ok := m.useGrant(request.Token, "ssd-migration:"+request.Action, owner)
	if !ok {
		maintenanceError(w, errors.New("迁移确认已过期，请重新预览"))
		return
	}
	plan, err := previewSSDOperation(ctx, state, request.Action)
	if err != nil || plan.revision() != grant.revision {
		if err == nil {
			err = errors.New("迁移范围已变化，请重新预览")
		}
		maintenanceError(w, err)
		return
	}
	if request.Action != "start" {
		finish := unlock
		unlock = nil
		m.runSSDPostMigration(w, state, plan, request.Action, finish)
		return
	}
	if state.State == "returned" {
		state = ssdMigration{}
	}
	if state.ID == "" {
		state.ID, err = randomID()
		if err != nil {
			maintenanceError(w, err)
			return
		}
		pin, _, err := waitForSSDSource(ctx, ssdMigration{Binding: plan.Binding})
		if err != nil {
			maintenanceError(w, err)
			return
		}
		stage := filepath.Join(ssdPinnedPath(pin), filepath.Base(ssdMigrationRoot))
		err = ensureSSDDirectory(stage, true)
		if err == nil {
			err = os.Mkdir(filepath.Join(stage, state.ID), 0700)
		}
		pin.Close()
		if err != nil {
			maintenanceError(w, err)
			return
		}
	}
	state.State, state.Binding, state.Recovery = "copying", plan.Binding, true
	state.Running, state.Panels = plan.Running, plan.Panels
	if err := saveSSDMigration(state); err != nil {
		maintenanceError(w, err)
		return
	}
	job := maintenanceJob{ID: state.ID, Kind: "ssd-migration", State: "running"}
	update := func(detail string) {
		job.Detail = detail
		if err := m.save(job); err != nil {
			log.Printf("SSD migration job %s: %v", job.ID, err)
		}
	}
	// Transfer ownership and the lock to a durable background task. A
	// browser refresh or network loss does not terminate the copy.
	finish := unlock
	unlock = nil
	go func() {
		defer finish()
		work, cancel := context.WithTimeout(context.Background(), 90*time.Minute)
		defer cancel()
		err := ssdMigrationStage(work, state, update)
		restart, stop := context.WithTimeout(context.Background(), 2*time.Minute)
		defer stop()
		if err != nil {
			err = errors.Join(err, recoverSSDMigration())
		}
		saved, readErr := readSSDMigration()
		if readErr == nil && saved.State == "active" {
			update("正在启动容器服务并检查数据位置")
			startErr := startMigratedDocker(restart)
			if startErr == nil {
				startErr = verifySSDCopiedInventory(restart, plan)
			}
			err = errors.Join(err, startErr)
		}
		err = errors.Join(err, readErr)
		job.State = "complete"
		if err != nil {
			job.State = "failed"
			update(scrubLog(err.Error()))
			m.logs.add("managed", "warning", job.ID, scrubLog(err.Error()))
			return
		}
		update("已使用 SSD 数据，原 eMMC 副本保留")
		m.logs.add("managed", "info", job.ID, job.Detail)
	}()
	maintenanceJSON(w, map[string]string{"job": state.ID})
}
