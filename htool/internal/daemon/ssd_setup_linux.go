package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const ssdSys = "/sys/class/block"

var errSSDBoundPartitionMissing = errors.New("未找到匹配已保存标识的 NVMe 分区")

func ssdCommand(ctx context.Context, stdin, program string, args ...string) error {
	cmd := exec.CommandContext(ctx, program, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w: %s", filepath.Base(program), err, strings.TrimSpace(string(output)))
	}
	return nil
}

func openSSDDevice(block removableBlock, seq uint64) (*os.File, error) {
	return openSSDDeviceWithFlags(block, seq, 0)
}

func openSSDDeviceWithFlags(block removableBlock, seq uint64, flags int) (*os.File, error) {
	path := filepath.Join("/dev", block.Name)
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|flags, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	var actual uint64
	const blkGetDiskSeq = 0x80081280 // BLKGETDISKSEQ
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), blkGetDiskSeq, uintptr(unsafe.Pointer(&actual)))
	if err != nil || info.Mode()&os.ModeDevice == 0 || info.Mode()&os.ModeCharDevice != 0 ||
		!sameDeviceNumber(info, block.DevNumber) || errno != 0 || actual != seq || seq == 0 {
		file.Close()
		return nil, errors.New("SSD 设备已变化，请刷新后重试")
	}
	return file, nil
}

func ssdDeviceCommand(ctx context.Context, file *os.File, input, program string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.ExtraFiles = []*os.File{file}
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	output, err := cmd.Output()
	if err != nil {
		var status *exec.ExitError
		if errors.As(err, &status) && len(status.Stderr) > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(status.Stderr)))
		}
	}
	return output, err
}

const ssdDeviceFD = "/proc/self/fd/3"

func ssdRequireBlank(ctx context.Context, file *os.File) error {
	raw, err := ssdDeviceCommand(ctx, file, "", "/usr/sbin/wipefs", "--no-act", "--noheadings", "--output", "TYPE", ssdDeviceFD)
	if err != nil {
		return fmt.Errorf("无法探测设备签名：%w", err)
	}
	if len(strings.TrimSpace(string(raw))) != 0 {
		return errors.New("盘上存在分区表、文件系统或其他已知数据签名，已拒绝格式化")
	}
	return nil
}

func ssdProbePartition(ctx context.Context, file *os.File, binding ssdBinding) (bool, error) {
	raw, err := ssdDeviceCommand(ctx, file, "", "/usr/sbin/blkid", "-p", "-o", "export", ssdDeviceFD)
	if err != nil {
		return false, fmt.Errorf("无法直接核对 SSD 分区与文件系统：%w", err)
	}
	return ssdPartitionState(string(raw), binding)
}

func ssdRequireExt4(ctx context.Context, file *os.File, binding ssdBinding) error {
	formatted, err := ssdProbePartition(ctx, file, binding)
	if err != nil {
		return err
	}
	if !formatted {
		return errors.New("未检测到已绑定的 ext4 文件系统")
	}
	return nil
}

func ssdCheckFstab(ctx context.Context, part removableBlock) error {
	raw, err := exec.CommandContext(ctx, "/usr/bin/findmnt", "--fstab", "--evaluate", "--list",
		"--json", "--output", "TARGET,SOURCE").Output()
	if err != nil {
		// findmnt exits 1 when no entries match (including an empty fstab).
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(exit.Stderr) != 0 {
			return errors.New("无法核对系统挂载配置")
		}
		return nil
	}
	var table struct{ Filesystems []ssdMount }
	if err := json.Unmarshal(raw, &table); err != nil {
		return errors.New("无法解析系统挂载配置")
	}
	for _, mount := range table.Filesystems {
		if mount.Target == ssdTarget || strings.HasPrefix(mount.Target, ssdTarget+"/") {
			return errors.New("/mnt/ssd 已由系统挂载配置管理")
		}
		if part.DevNumber != "" && strings.HasPrefix(mount.Source, "/dev/") {
			if info, err := os.Stat(mount.Source); err == nil && sameDeviceNumber(info, part.DevNumber) {
				return errors.New("目标分区已由系统挂载配置管理")
			}
		}
	}
	return nil
}

func ssdCanMountAtTarget() error {
	parent, err := os.Lstat(filepath.Dir(ssdTarget))
	if err != nil || !ssdRootOwnedDirectory(parent) {
		return errors.New("/mnt 不是 root 管理的安全目录")
	}
	info, err := os.Lstat(ssdTarget)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !ssdRootOwnedDirectory(info) {
		return errors.New("/mnt/ssd 不是 root 管理的安全目录")
	}
	entries, err := os.ReadDir(ssdTarget)
	if err != nil || len(entries) != 0 {
		return errors.New("/mnt/ssd 已有文件，请先检查该目录")
	}
	return nil
}

func ssdRootOwnedDirectory(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.IsDir() && st.Uid == 0 && info.Mode().Perm()&0022 == 0
}

func lockSSDMount() (func(), error) {
	file, err := os.OpenFile("/run/htool-ssd.lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, errMaintenanceBusy
	}
	return func() { _ = file.Close() }, nil
}

func applySSDAction(ctx context.Context, action, id string) error {
	var interruptedMigration bool
	if action == "forget" || action == "detach" {
		state, err := readSSDMigration()
		if err != nil {
			return err
		}
		if !ssdBindingCanBeForgotten(state.State, state.Recovery) {
			return errors.New("当前 SSD 正在使用或容器尚未恢复，保留绑定以供数据恢复")
		}
		interruptedMigration = state.State != ""
		unlock, err := lockSSDMount()
		if err != nil {
			return err
		}
		defer unlock()
	}
	path := ssdBindingPath()
	binding, err := readSSDBinding(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if (action == "retry" || action == "forget" || action == "detach") && ssdBindingID(binding) != id {
		return errors.New("SSD 绑定已变化，请刷新后重试")
	}
	if action == "retry" {
		if binding.Disk == "" || binding.Pending {
			return errors.New("没有可重试挂载的 SSD")
		}
		return startSSDMount(ctx, binding)
	}
	mounts, err := readSSDMounts(ctx)
	if err != nil {
		return errors.New("无法核对当前挂载，未执行操作")
	}
	if action == "detach" {
		if binding.Pending || binding.Disk == "" {
			return errors.New("没有可卸载的已绑定 SSD")
		}
		part, _, err := findBoundSSD(ctx, binding, false)
		mount, occupied := ssdTargetMount(mounts)
		if err != nil || !occupied || !ssdMountMatches(mount, part) {
			return errors.New("无法确认已绑定 SSD 的挂载")
		}
		for _, current := range mounts {
			if current.DevNumber == mount.DevNumber && current.ID != mount.ID {
				return errors.New("SSD 仍有其他挂载，请解除占用后重试")
			}
		}
		if err := checkFormatContainerReferences(ctx, storageFormatPlan{disk: part, target: part}, mounts); err != nil {
			return err
		}
		// Maintenance has a private mount namespace. Unmount in PID 1's
		// namespace after verifying the exact source and all runtime binds.
		if err := ssdCommand(ctx, "", "/usr/bin/nsenter", "--mount=/proc/1/ns/mnt", "--",
			"/usr/bin/umount", "--", ssdTarget); err != nil {
			return errors.New("SSD 仍被使用，未卸载或清除绑定")
		}
		mounts, err = readSSDMounts(ctx)
		if err != nil {
			return err
		}
	}
	if _, occupied := ssdTargetMount(mounts); occupied {
		return errors.New("/mnt/ssd 已有挂载，未执行操作")
	}
	if action == "forget" || action == "detach" {
		if interruptedMigration {
			// eMMC is authoritative again. Drop only the uncommitted
			// record, leaving any staged files on the disconnected SSD.
			if err := os.Remove(ssdMigrationState); err != nil {
				return err
			}
			if err := syncDirectory(filepath.Dir(ssdMigrationState)); err != nil {
				return err
			}
		}
		if binding.Disk == "" {
			return nil
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		return syncDirectory(filepath.Dir(path))
	}
	if err := ssdCanMountAtTarget(); err != nil {
		return err
	}
	blocks, err := readSSDBlocks(ctx)
	if err != nil {
		return errors.New("无法核对 SSD 设备")
	}
	for _, selected := range ssdSelections(blocks, mounts, binding, ssdSys) {
		if selected.Action == action && selected.ID == id {
			if err := ssdCheckFstab(ctx, selected.part); err != nil {
				return err
			}
			if action == "reuse" {
				device, err := openSSDDevice(selected.part, selected.seq)
				if err != nil {
					return err
				}
				defer device.Close()
				binding = ssdBinding{Disk: selected.key, Partition: strings.ToLower(selected.part.PartUUID),
					UUID: strings.ToLower(selected.part.UUID)}
				if err := ssdRequireExt4(ctx, device, binding); err != nil {
					return err
				}
			} else {
				binding, err = initializeSSD(ctx, path, selected, binding)
				if err != nil {
					return err
				}
			}
			if err := writeSSDBinding(path, binding); err != nil {
				return err
			}
			return startSSDMount(ctx, binding)
		}
	}
	return errors.New("目标 SSD 已变化或正在使用，请刷新后重试")
}

func createSSDPartition(ctx context.Context, path string, selected ssdSelection, binding ssdBinding) (ssdBinding, error) {
	// Keep the kernel's exclusive claim through the write and partition scan.
	disk, err := openSSDDeviceWithFlags(selected.disk, selected.seq, syscall.O_RDWR|syscall.O_EXCL)
	if err != nil {
		return binding, fmt.Errorf("无法独占 SSD，已停止创建分区：%w", err)
	}
	defer disk.Close()
	if err := ssdRequireBlank(ctx, disk); err != nil {
		return binding, err
	}
	if !binding.Pending {
		partition, err := newSSDUUID()
		if err != nil {
			return binding, err
		}
		uuid, err := newSSDUUID()
		if err != nil {
			return binding, err
		}
		binding = ssdBinding{Disk: selected.key, Partition: partition, UUID: uuid, Pending: true}
		if err := writeSSDBinding(path, binding); err != nil {
			return binding, err
		}
	}

	// sfdisk opens the same device node for writing. Only our original
	// descriptor owns the exclusive claim and can safely rescan the disk.
	script := "label: gpt\nunit: sectors\n\ntype=0FC63DAF-8483-4772-8E79-3D69D8477DE4, uuid=" + binding.Partition + "\n"
	if _, err := ssdDeviceCommand(ctx, disk, script, "/usr/sbin/sfdisk",
		"--no-reread", "--no-tell-kernel", "--lock=yes", "--wipe", "never", "--wipe-partitions", "never", ssdDeviceFD); err != nil {
		return binding, fmt.Errorf("创建 SSD 分区失败：%w", err)
	}
	const blkRereadPart = 0x125f // BLKRRPART
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, disk.Fd(), blkRereadPart, 0)
	if errno != 0 {
		return binding, fmt.Errorf("分区表已写入，内核未能重读。请重启后继续初始化：%w", errno)
	}
	return binding, nil
}

func initializeSSD(ctx context.Context, path string, selected ssdSelection, binding ssdBinding) (ssdBinding, error) {
	if selected.part.Name == "" {
		var err error
		binding, err = createSSDPartition(ctx, path, selected, binding)
		if err != nil {
			return binding, err
		}
		settle, stop := context.WithTimeout(ctx, 8*time.Second)
		defer stop()
		_ = ssdCommand(settle, "", "/usr/bin/udevadm", "settle", "--timeout=6")
	}
	part, seq, err := findBoundSSD(ctx, binding, true)
	if err != nil || seq != selected.seq {
		return binding, errors.New("未能确认本次创建的 SSD 分区，请刷新后重试")
	}
	if err := ssdCheckFstab(ctx, part); err != nil {
		return binding, err
	}
	mounts, err := readSSDMounts(ctx)
	if err != nil || !ssdBlockAvailable(part, mounts, ssdSys) {
		return binding, errors.New("SSD 分区已在使用，已停止初始化")
	}
	file, err := openSSDDevice(part, seq)
	if err != nil {
		return binding, err
	}
	defer file.Close()
	formatted, err := ssdProbePartition(ctx, file, binding)
	if err != nil {
		return binding, err
	}
	if !formatted {
		if err := ssdRequireBlank(ctx, file); err != nil {
			return binding, err
		}
		if _, err := ssdDeviceCommand(ctx, file, "", "/usr/sbin/mkfs.ext4",
			"-U", binding.UUID, "-L", "HOUZZKIT_SSD", ssdDeviceFD); err != nil {
			return binding, fmt.Errorf("创建 ext4 文件系统失败：%w", err)
		}
		if err := ssdRequireExt4(ctx, file, binding); err != nil {
			return binding, err
		}
	} else {
		// A pending transaction can have the expected superblock even if
		// power was lost before mkfs finished writing filesystem metadata.
		if _, err := ssdDeviceCommand(ctx, file, "", "/usr/sbin/e2fsck",
			"-f", "-n", ssdDeviceFD); err != nil {
			return binding, fmt.Errorf("中断后的 ext4 未通过只读检查，已保留现场：%w", err)
		}
	}
	// Refresh filesystem metadata used by the workbench after mkfs.
	refresh, stop := context.WithTimeout(ctx, 4*time.Second)
	defer stop()
	_ = ssdCommand(refresh, "", "/usr/bin/udevadm", "trigger", "--action=change",
		"--subsystem-match=block", "--sysname-match="+part.Name)
	binding.Pending = false
	return binding, nil
}

func findBoundSSD(ctx context.Context, binding ssdBinding, initializing bool) (removableBlock, uint64, error) {
	blocks, err := readSSDBlocks(ctx)
	if err != nil {
		return removableBlock{}, 0, err
	}
	var found removableBlock
	var seq uint64
	for _, disk := range blocks {
		if !isSSDDisk(disk) || disk.ReadOnly {
			continue
		}
		key, _, diskSeq := ssdIdentity(disk, ssdSys)
		if key != binding.Disk || diskSeq == 0 {
			continue
		}
		part, ok := ssdOwnedPartition(disk, binding)
		if !ok || part.ReadOnly || len(part.Children) > 0 ||
			(initializing && len(disk.Children) != 1) {
			continue
		}
		if found.Name != "" {
			return removableBlock{}, 0, errors.New("检测到重复的 SSD 标识")
		}
		found, seq = part, diskSeq
	}
	if found.Name == "" {
		return removableBlock{}, 0, errSSDBoundPartitionMissing
	}
	return found, seq, nil
}

func waitForBoundSSD(ctx context.Context, binding ssdBinding) (removableBlock, uint64, error) {
	discovery, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	tick := time.NewTicker(400 * time.Millisecond)
	defer tick.Stop()
	for {
		part, seq, err := findBoundSSD(discovery, binding, false)
		if discovery.Err() != nil {
			return removableBlock{}, 0, errSSDBoundPartitionMissing
		}
		if !errors.Is(err, errSSDBoundPartitionMissing) {
			return part, seq, err
		}
		select {
		case <-discovery.Done():
			return removableBlock{}, 0, errSSDBoundPartitionMissing
		case <-tick.C:
		}
	}
}

func startSSDMount(ctx context.Context, binding ssdBinding) error {
	if err := ssdCommand(ctx, "", "/usr/bin/systemctl", "start", "htool-ssd.service"); err != nil {
		return errors.New("SSD 绑定已保存，挂载失败。请检查 SSD 和系统日志后重试")
	}
	// A start request can join the timer's existing activation. Verify
	// the resulting mount independently of that activation's exit status.
	part, _, err := findBoundSSD(ctx, binding, false)
	if err != nil {
		return err
	}
	return verifySSDMount(ctx, part, "SSD 绑定已保存，但挂载未能确认，请重试")
}

func verifySSDMount(ctx context.Context, part removableBlock, message string) error {
	mounts, err := readSSDMounts(ctx)
	if err != nil {
		return err
	}
	if mount, ok := ssdTargetMount(mounts); !ok || !ssdMountMatches(mount, part) {
		return errors.New(message)
	}
	return nil
}

func mountConfiguredSSD() error {
	unlock, err := lockSSDMount()
	if err != nil {
		return err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	state, err := readSSDMigration()
	if err != nil {
		return err
	}
	if state.State == "returned" {
		if err := finalizeSSDReturn(ctx, state); err != nil {
			return err
		}
	}
	binding, err := readSSDBinding(ssdBindingPath())
	if errors.Is(err, os.ErrNotExist) || (err == nil && binding.Pending) {
		return nil
	}
	if err != nil {
		return err
	}
	part, seq, err := waitForBoundSSD(ctx, binding)
	if errors.Is(err, errSSDBoundPartitionMissing) {
		log.Printf("optional SSD mount skipped: %v", err)
		return nil
	}
	if err != nil {
		return err
	}
	file, err := openSSDDevice(part, seq)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := ssdRequireExt4(ctx, file, binding); err != nil {
		return err
	}
	mounts, err := readSSDMounts(ctx)
	if err != nil {
		return err
	}
	if mount, ok := ssdTargetMount(mounts); ok {
		if ssdMountMatches(mount, part) {
			return mountSSDStores(ctx)
		}
		return errors.New("/mnt/ssd 已有其他挂载或挂载为只读")
	}
	if !ssdBlockAvailable(part, mounts, ssdSys) {
		return errors.New("SSD 已挂载在其他位置或正在使用")
	}
	if err := ssdCheckFstab(ctx, part); err != nil {
		return err
	}
	if err := ssdCanMountAtTarget(); err != nil {
		return err
	}
	if err := os.Mkdir(ssdTarget, 0755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	// Keep the validated block device open until after mounting. Its live
	// kernel device number identifies it even if the NVMe name changes.
	// Record a udev block path in mountinfo instead of a short-lived child FD.
	source := filepath.Join("/dev/block", part.DevNumber)
	info, err := os.Stat(source)
	if err != nil || info.Mode()&os.ModeDevice == 0 || info.Mode()&os.ModeCharDevice != 0 ||
		!sameDeviceNumber(info, part.DevNumber) {
		return errors.New("SSD 块设备链接尚未就绪，请重试挂载")
	}
	if err := ssdCommand(ctx, "", "/usr/bin/mount", "--internal-only", "--no-canonicalize",
		"-t", "ext4", "-o", "rw,nodev,nosuid", source, ssdTarget); err != nil {
		return fmt.Errorf("挂载 SSD 失败：%w", err)
	}
	if err := verifySSDMount(ctx, part, "SSD 已尝试挂载，但无法核对实际设备及读写状态"); err != nil {
		return err
	}
	log.Printf("SSD UUID=%s mounted on %s", binding.UUID, ssdTarget)
	return mountSSDStores(ctx)
}
