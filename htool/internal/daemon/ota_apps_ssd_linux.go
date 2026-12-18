package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const otaAppsSSDRecord = sharedIdentityRoot + "/ota-apps-ssd"

func verifiedOTAAppsSSD(ctx context.Context, registered bool) error {
	binding, err := readSSDBinding(ssdBindingPath())
	if err != nil || binding.Pending {
		return errors.New("请先绑定并挂载 SSD")
	}
	if registered {
		if err := trustedIdentityRecord(otaAppsSSDRecord, true); err != nil {
			return err
		}
		id, err := os.ReadFile(otaAppsSSDRecord)
		if err != nil || strings.TrimSpace(string(id)) != ssdBindingID(binding) {
			return errors.New("应用 SSD 与登记的绑定不符")
		}
	}
	part, _, err := findBoundSSD(ctx, binding, false)
	if err != nil {
		return err
	}
	if err := verifySSDMount(ctx, part, "应用 SSD 未就绪"); err != nil {
		return err
	}
	if registered && !realDirectory(otaAppsSSDPath) {
		return errors.New("SSD 应用目录不可用")
	}
	return nil
}

func registerOTAAppsSSD(ctx context.Context) error {
	if err := verifiedOTAAppsSSD(ctx, false); err != nil {
		return err
	}
	mounts, err := readSSDMounts(ctx)
	if err != nil {
		return err
	}
	target, ok := ssdTargetMount(mounts)
	if !ok {
		return errors.New("无法核对 SSD 挂载")
	}
	binding, err := readSSDBinding(ssdBindingPath())
	if err != nil {
		return err
	}
	disk, _, err := findBoundSSD(ctx, binding, false)
	if err != nil || !ssdMountMatches(target, disk) {
		return errors.New("SSD 已变化，请重新核对")
	}
	id := ssdBindingID(binding)
	if err := trustedIdentityRecord(otaAppsSSDRecord, true); err == nil {
		raw, err := os.ReadFile(otaAppsSSDRecord)
		if err != nil || strings.TrimSpace(string(raw)) != id {
			return errors.New("已登记另一块应用 SSD，请先接回原盘")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	pinned, err := openSSDPinnedDir(ssdTarget, target.ID.String())
	if err != nil {
		return err
	}
	defer pinned.Close()
	if err := unix.Mkdirat(int(pinned.Fd()), "apps", 0750); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	fd, err := unix.Openat(int(pinned.Fd()), "apps", unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errors.New("SSD 应用目录不可用或包含符号链接")
	}
	unix.Close(fd)

	if err := verifiedOTAAppsSSD(ctx, false); err != nil {
		return err
	}
	return atomicWrite(otaAppsSSDRecord, []byte(id+"\n"))
}

func otaAppsSSDMount(ctx context.Context, mounts []resetMount) (resetMount, error) {
	if !resetPending(otaAppsSSDRecord) {
		return resetMount{}, nil
	}
	if err := verifiedOTAAppsSSD(ctx, true); err != nil {
		return resetMount{}, err
	}
	// Accept the top-level verified mount only. Individual nested mounts
	// do not inherit the applications directory's trust.
	mount := coveringMount(otaAppsSSDPath, mounts)
	if mount.Target != ssdTarget || mount.Fstype != "ext4" {
		return resetMount{}, errors.New("无法核对 SSD 应用目录的挂载")
	}
	return mount, nil
}

func ensureOTAAppsSSD(ctx context.Context) error {
	if !resetPending(otaAppsSSDRecord) {
		return nil
	}
	return verifiedOTAAppsSSD(ctx, true)
}

func resumeOTAAppsSSD(ctx context.Context) error {
	if !resetPending(otaAppsSSDRecord) || resetPending("/etc/htool/ota-runtime-hold.json") {
		return nil
	}
	if err := ensureOTAAppsSSD(ctx); err != nil {
		return err
	}
	if runningServiceProcess(ctx, "docker.service", "dockerd") != "" {
		return nil
	}
	return exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-block", "start", "containerd.service", "docker.socket", "docker.service").Run()
}

func reconcileOTAAppsSSD(ctx context.Context, pendingRestore bool) error {
	registered := resetPending(otaAppsSSDRecord)
	if !registered && !pendingRestore {
		return nil
	}
	if registered && ensureOTAAppsSSD(ctx) != nil && runningServiceProcess(ctx, "docker.service", "dockerd") != "" {
		if err := stopLostSSDRuntime(ctx); err != nil {
			return err
		}
	}
	if !pendingRestore && (runningServiceProcess(ctx, "docker.service", "dockerd") != "" ||
		resetPending("/etc/htool/ota-runtime-hold.json")) {
		return nil
	}
	binding, err := readSSDBinding(ssdBindingPath())
	if errors.Is(err, os.ErrNotExist) || err == nil && binding.Pending {
		return nil
	}
	if err != nil {
		return err
	}
	if _, _, err := findBoundSSD(ctx, binding, false); err != nil {
		if errors.Is(err, errSSDBoundPartitionMissing) {
			return nil
		}
		return err
	}
	return queueSSDMount(ctx)
}

func isOTAAppsPath(path string) bool { return mountedUnder(filepath.Clean(path), otaAppsSSDPath) }

func ssdAppsBackupExpected() bool {
	return resetPending(otaAppsSSDRecord)
}

func ssdAppsBackupMount(ctx context.Context, parent string, expected resetMount) (string, string, error) {
	if expected.Target != parent || expected.Fstype != "ext4" {
		return "", "", errors.New("请先挂载待备份或还原的 SSD")
	}
	if err := verifiedOTAAppsSSD(ctx, false); err != nil {
		return "", "", err
	}
	binding, err := readSSDBinding(ssdBindingPath())
	if err != nil || binding.Pending {
		return "", "", errors.New("无法核对已绑定的应用 SSD")
	}
	if ssdAppsBackupExpected() {
		if err := trustedIdentityRecord(otaAppsSSDRecord, true); err != nil {
			return "", "", err
		}
		id, err := os.ReadFile(otaAppsSSDRecord)
		if err != nil || strings.TrimSpace(string(id)) != ssdBindingID(binding) {
			return "", "", errors.New("应用 SSD 与登记的绑定不符")
		}
	}
	mounts, err := readSSDProcessMounts(ctx, strconv.Itoa(os.Getpid()))
	if err != nil {
		return "", "", err
	}
	mount, err := uniqueSSDMount(mounts, parent)
	if err != nil || mount.ID == "" || mount.DevNumber != expected.Device ||
		mount.FSRoot != expected.FSRoot || mount.FSType != expected.Fstype || mount.Source != expected.Source {
		return "", "", errors.New("维护服务未看到已核对的应用 SSD")
	}
	return ssdBindingID(binding), mount.ID.String(), nil
}
