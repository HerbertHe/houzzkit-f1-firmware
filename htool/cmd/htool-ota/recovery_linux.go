//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const rollbackDir = sharedControlDir + "/rollback"
const recoveryRoot = "/run/houzzkit-ota/rootfs"

var errNoRecoveryTask = errors.New("no pending OTA task")

func stagedManifest() (otabundle.Manifest, [32]byte, error) {
	var empty [32]byte
	if err := ownedStage(); err != nil {
		return otabundle.Manifest{}, empty, err
	}
	var ready struct {
		Format   int    `json:"format"`
		Version  string `json:"version"`
		Sequence uint64 `json:"release_sequence"`
		Hash     string `json:"manifest_sha256"`
	}
	if err := readTrustedJSON(filepath.Join(stagingPath, readyName), true, &ready); err != nil {
		return otabundle.Manifest{}, empty, err
	}
	path := filepath.Join(stagingPath, manifestName)
	if err := trustedFile(path, true); err != nil {
		return otabundle.Manifest{}, empty, err
	}
	raw, err := readSmall(path, otabundle.MaxManifest)
	if err != nil {
		return otabundle.Manifest{}, empty, err
	}
	manifest, err := otabundle.Parse(raw)
	digest := sha256.Sum256(raw)
	if err != nil || ready.Format != 1 || ready.Version != manifest.Version ||
		ready.Sequence != manifest.ReleaseSequence || ready.Hash != hex.EncodeToString(digest[:]) {
		return otabundle.Manifest{}, empty, errors.New("staged OTA verification record does not match the manifest")
	}
	return manifest, digest, nil
}

func checkOTAIdentity(ctx context.Context) error {
	return checkOTAIdentityCommand(ctx, "check-ota-identity")
}

func checkOTAIdentityCommand(ctx context.Context, command string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/local/bin/htoold", command).CombinedOutput()
	if err != nil {
		if len(out) == 0 {
			return fmt.Errorf("OTA 账号、网络或数据预检失败: %w", err)
		}
		return errors.New(string(out))
	}
	return nil
}

func panelRecoveryBytes(ctx context.Context) (uint64, error) {
	var status struct {
		State string `json:"state"`
		Bytes uint64 `json:"bytes"`
	}
	out, err := exec.CommandContext(ctx, "/usr/local/bin/htoold", "ota-panel-status").Output()
	if err != nil || json.Unmarshal(out, &status) != nil {
		return 0, errors.New("无法检查 1Panel 恢复所需空间")
	}
	if status.State != "supported" {
		return 0, nil
	}
	if status.Bytes == 0 || status.Bytes > 384<<20 {
		return 0, errors.New("1Panel 恢复空间不符合范围")
	}
	return status.Bytes, nil
}

func requestInstall(version string) (resultErr error) {
	var installed fwcheck.Metadata
	if err := readTrustedJSON(firmwareMetadata, false, &installed); err != nil {
		return err
	}
	if installed.Layout == otabundle.DirectoryLayout {
		return directoryInstall(installed, version)
	}
	unlock, err := lockOTAMaintenance()
	if err != nil {
		return err
	}
	defer unlock()
	if installed.Layout != recoveryLayout {
		return errors.New("OTA installation requires a Recovery OTA baseline")
	}
	if _, err := fwcheck.ReleaseSequence(version, installed.Flavor); err != nil {
		return err
	}
	if _, err := os.Lstat(otaTask); !errors.Is(err, os.ErrNotExist) {
		return errors.New("the previous OTA task must be reconciled before installation")
	}
	reportOTA(version, "install-check", 0, 0)
	defer func() {
		if _, err := os.Lstat(otaTask); resultErr != nil && errors.Is(err, os.ErrNotExist) {
			reportOTA(version, "install-failed", 0, 0)
		}
	}()
	var descriptor deviceLayout
	if err := readTrustedJSON(filepath.Join(provisionedOTA, "device.json"), false, &descriptor); err != nil {
		return err
	}
	var status controlStatus
	if err := readTrustedJSON(otaControl, true, &status); err != nil {
		return err
	}
	if !confirmedBootMatches(status, installed, descriptor.Device.ControlProtocol) {
		return errors.New("a confirmed OTA system is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	layout, nodes, err := normalOTALayout(ctx)
	if err != nil {
		return err
	}
	if layout.Boot != descriptor.Boot || layout.Rootfs != descriptor.Rootfs ||
		layout.Userdata != descriptor.Userdata || layout.BootControl != descriptor.BootControl {
		return errors.New("registered OTA geometry changed")
	}
	if err := checkOTAIdentity(ctx); err != nil {
		return err
	}
	manifest, digest, err := stagedManifest()
	if err != nil {
		return err
	}
	if manifest.Version != version {
		return errors.New("requested OTA version is not staged")
	}
	descriptor.Device.ConfirmedSequence = status.ConfirmedSequence
	if err := manifest.CheckCompatibility(descriptor.Device); err != nil {
		return err
	}
	newSequence, err := fwcheck.ReleaseSequence(manifest.Version, installed.Flavor)
	if err != nil || newSequence != manifest.ReleaseSequence {
		return errors.New("OTA manifest sequence does not match the release")
	}
	control, err := openOTABlock(nodes[3])
	if err != nil {
		return err
	}
	defer control.Close()
	current, err := otarecovery.ReadBootControl(control)
	if err != nil {
		return err
	}
	if current.Phase != otarecovery.BootConfirmed || current.ConfirmedSequence != status.ConfirmedSequence {
		return errors.New("a firmware transaction is already active")
	}
	if current.Generation > math.MaxUint32-8 {
		return errors.New("OTA boot control has insufficient generations for a full transaction")
	}
	ready := otarecovery.BootRecord{Generation: current.Generation + 1, Phase: otarecovery.BootReady,
		ConfirmedSequence: current.ConfirmedSequence, TrialSequence: manifest.ReleaseSequence, ManifestSHA256: digest}
	management, err := managementAddresses(ctx)
	if err != nil {
		return err
	}
	network, err := currentManagementNetwork(ctx, true)
	if err != nil {
		return err
	}
	panelBytes, err := panelRecoveryBytes(ctx)
	if err != nil {
		return err
	}
	task := deviceTask{Control: ready, Installed: installed, Management: management, Network: &network, PanelBytes: panelBytes,
		Candidate: fwcheck.Metadata{Board: manifest.Board, Flavor: manifest.Flavor, Layout: manifest.Layout,
			Version: manifest.Version, SourceCommit: manifest.SourceCommit},
		State: otarecovery.State{Phase: otarecovery.Ready}, Partitions: layout}
	if err := privateRootDirectory(sharedControlDir); err != nil {
		return err
	}
	if err := writeDeviceJSON(otaTask, task); err != nil {
		return err
	}
	if err := otarecovery.CommitBootControl(control, current, ready); err != nil {
		if observed, readErr := otarecovery.ReadBootControl(control); readErr == nil && observed == current {
			return errors.Join(err, removePendingTask())
		}
		return err
	}
	reportOTA(version, "shutting-down", 0, 0)
	if err := exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-block", "reboot").Run(); err != nil {
		reverted := otarecovery.BootRecord{Generation: ready.Generation + 1, Phase: otarecovery.BootConfirmed,
			ConfirmedSequence: ready.ConfirmedSequence}
		if revertErr := otarecovery.CommitBootControl(control, ready, reverted); revertErr != nil {
			return errors.Join(err, revertErr)
		}
		return errors.Join(err, removePendingTask())
	}
	return nil
}

func removePendingTask() error {
	if err := os.Remove(otaTask); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(sharedControlDir)
}

func openOTABlock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&(os.ModeDevice|os.ModeCharDevice) != os.ModeDevice {
		f.Close()
		return nil, errors.New("OTA target is not a block device")
	}
	return f, nil
}

func offlineIdentity(root, action string, readOnly bool, panelBytes uint64) error {
	flags, options := uintptr(0), ""
	if readOnly {
		flags, options = syscall.MS_RDONLY, "noload"
	}
	if err := syscall.Mount(root, recoveryRoot, "ext4", flags, options); err != nil {
		return err
	}
	cmd := exec.Command("/usr/local/bin/htoold", action)
	cmd.Env = append(os.Environ(), "HTOOL_OTA_PANEL_BUDGET="+strconv.FormatUint(panelBytes, 10))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err := cmd.Run()
	return errors.Join(err, syscall.Unmount(recoveryRoot, 0))
}

func findOTALayout(ctx context.Context) (deviceLayout, [4]string, error) {
	var layout deviceLayout
	var nodes [4]string
	blocks, err := otaBlocks(ctx)
	if err != nil {
		return layout, nodes, err
	}
	for _, block := range blocks {
		if block.Label != otarecovery.ControlPartition || block.Type != "part" {
			continue
		}
		if nodes[3] != "" {
			return layout, nodes, errors.New("multiple OTA eMMC disks found")
		}
		layout, nodes, err = readF1Layout(ctx, block.Parent)
		if err != nil {
			return layout, nodes, err
		}
	}
	if nodes[3] == "" {
		return layout, nodes, errors.New("OTA eMMC was not found")
	}
	return layout, nodes, nil
}

func runRecoveryOTA(ctx context.Context) error {
	layout, nodes, err := findOTALayout(ctx)
	if err != nil {
		return err
	}
	if err := syscall.Mount(nodes[2], "/userdata", "ext4", syscall.MS_NODEV|syscall.MS_NOSUID, ""); err != nil {
		return err
	}
	defer syscall.Unmount("/userdata", 0)
	if _, err := os.Lstat(otaTask); errors.Is(err, os.ErrNotExist) {
		return errNoRecoveryTask
	} else if err != nil {
		return err
	}
	var task deviceTask
	if err := readTrustedJSON(otaTask, true, &task); err != nil {
		return err
	}
	if task.Partitions.Boot != layout.Boot || task.Partitions.Rootfs != layout.Rootfs ||
		task.Partitions.Userdata != layout.Userdata || task.Partitions.BootControl != layout.BootControl {
		return errors.New("OTA task belongs to a different partition layout")
	}
	control, err := openOTABlock(nodes[3])
	if err != nil {
		return err
	}
	defer control.Close()
	current, recordErr := otarecovery.ReadBootControl(control)
	if recordErr == nil && (current.TrialSequence != task.Control.TrialSequence ||
		current.ConfirmedSequence != task.Control.ConfirmedSequence || current.ManifestSHA256 != task.Control.ManifestSHA256) {
		return errors.New("boot control does not identify the durable OTA task")
	}
	if recordErr != nil && task.State.Phase == otarecovery.Ready {
		task.Completed = true
		task.Result = "control-interrupted"
		if err := writeDeviceJSON(otaTask, task); err != nil {
			return err
		}
		return otarecovery.CancelDamagedReady(control, task.Control, task.State)
	}
	var targets [2]otarecovery.Partition
	for i, partition := range []registeredPartition{layout.Boot, layout.Rootfs} {
		f, err := openOTABlock(nodes[i])
		if err != nil {
			return err
		}
		defer f.Close()
		targets[i] = otarecovery.Partition{Device: f, Bytes: partition.Sectors * 512}
	}
	if err := os.Mkdir(rollbackDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := privateRootDirectory(rollbackDir); err != nil {
		return err
	}
	if recordErr != nil {
		reportOTA(task.Candidate.Version, "rolling-back", 0, 0)
		task.Result = "control-interrupted"
		if err := writeDeviceJSON(otaTask, task); err != nil {
			return err
		}
		return otarecovery.RecoverDamagedBootControl(control, task.Control, task.State, rollbackDir, targets)
	}
	commit := func(state otarecovery.State) error {
		next := current
		next.Generation++
		switch state.Phase {
		case otarecovery.Writing:
			next.Phase = otarecovery.BootWriting
		case otarecovery.Trial:
			next.Phase = otarecovery.BootTrial
		case otarecovery.Restoring:
			next.Phase = otarecovery.BootRestoring
		case otarecovery.Restored:
			next.Phase = otarecovery.BootRestored
		default:
			return errors.New("invalid Recovery transaction phase")
		}
		task.State = state
		if err := writeDeviceJSON(otaTask, task); err != nil {
			return err
		}
		if err := otarecovery.CommitBootControl(control, current, next); err != nil {
			return err
		}
		current = next
		switch next.Phase {
		case otarecovery.BootWriting:
			reportOTA(task.Candidate.Version, "writing", 0, 0)
		case otarecovery.BootTrial:
			reportOTA(task.Candidate.Version, "rebooting", 0, 0)
		case otarecovery.BootRestoring:
			reportOTA(task.Candidate.Version, "rolling-back", 0, 0)
		case otarecovery.BootRestored:
			reportOTA(task.Candidate.Version, "rebooting-rollback", 0, 0)
		}
		return nil
	}
	switch current.Phase {
	case otarecovery.BootReady:
		reportOTA(task.Candidate.Version, "recovery-check", 0, 0)
		if task.Completed && task.State.Phase == otarecovery.Ready {
			return confirmCanceledWrite(control, current)
		}
		manifest, digest, err := stagedManifest()
		if err != nil || digest != current.ManifestSHA256 || manifest.ReleaseSequence != current.TrialSequence ||
			manifest.Version != task.Candidate.Version || manifest.SourceCommit != task.Candidate.SourceCommit ||
			manifest.Board != task.Installed.Board || manifest.Flavor != task.Installed.Flavor ||
			manifest.Layout != recoveryLayout || manifest.MinimumRecovery > 1 ||
			manifest.RecoveryProtocol != 1 || manifest.ControlProtocol != 1 || manifest.DataSchema != 1 {
			return cancelBeforeWrite(control, current, task, errors.New("Recovery rejected the staged OTA package"))
		}
		var space syscall.Statfs_t
		if err := syscall.Statfs("/userdata", &space); err != nil {
			return cancelBeforeWrite(control, current, task, err)
		}
		unit := space.Frsize
		if unit <= 0 {
			unit = space.Bsize
		}
		if unit <= 0 || space.Bavail > math.MaxUint64/uint64(unit) {
			return cancelBeforeWrite(control, current, task, errors.New("invalid Recovery userdata capacity"))
		}
		if task.PanelBytes > 384<<20 {
			return cancelBeforeWrite(control, current, task, errors.New("invalid 1Panel recovery size"))
		}
		if _, err := manifest.PreflightRemaining(otabundle.Capacity{
			BootBytes: targets[0].Bytes, RootfsBytes: targets[1].Bytes,
			FreeBytes: space.Bavail * uint64(unit), FreeInodes: space.Ffree, ReserveBytes: otaReserveBytes + task.PanelBytes,
		}, manifest.DownloadBytes); err != nil {
			return cancelBeforeWrite(control, current, task, err)
		}
		task.State.Phase = otarecovery.Ready
		err = otarecovery.Run(task.State, rollbackDir, targets, manifest, func(outputs [2]io.Writer) error {
			return verifyAssetsTo(stagingPath, manifest, outputs)
		}, otarecovery.Identity{
			Capture: func() error {
				reportOTA(task.Candidate.Version, "backing-up", 0, 0)
				return offlineIdentity(nodes[1], "capture-ota-identity", true, task.PanelBytes)
			},
			Restore: func() error { return offlineIdentity(nodes[1], "restore-ota-identity", false, task.PanelBytes) },
		}, commit)
		if err == nil {
			return nil
		}
		if current.Phase != otarecovery.BootReady {
			// Leave all recovery artifacts on disk and re-enter Recovery.
			fmt.Fprintln(os.Stderr, "OTA write interrupted:", err)
			return nil
		}
		return cancelBeforeWrite(control, current, task, err)
	case otarecovery.BootTrial, otarecovery.BootTrialUsed:
		if task.Result == "" {
			task.Result = "trial-failed"
		}
		task.State.Phase = otarecovery.Writing
	case otarecovery.BootWriting:
		if task.Result == "" {
			task.Result = "write-interrupted"
		}
		task.State.Phase = otarecovery.Writing
	case otarecovery.BootRestoring:
		task.State.Phase = otarecovery.Restoring
	default:
		return fmt.Errorf("no active Recovery write in boot phase %d", current.Phase)
	}
	reportOTA(task.Candidate.Version, "rolling-back", 0, 0)
	return otarecovery.Run(task.State, rollbackDir, targets, otabundle.Manifest{}, nil, otarecovery.Identity{}, commit)
}

func cancelBeforeWrite(control *os.File, ready otarecovery.BootRecord, task deviceTask, reason error) error {
	observed, err := otarecovery.ReadBootControl(control)
	if err != nil || observed != ready {
		return errors.Join(reason, errors.New("cannot confirm that the old partitions were untouched"))
	}
	fmt.Fprintln(os.Stderr, "OTA canceled before writing:", reason)
	task.Completed = true
	task.Result = "pre-write-check"
	reportOTA(task.Candidate.Version, "rebooting-rollback", 0, 0)
	if err := writeDeviceJSON(otaTask, task); err != nil {
		return err
	}
	return confirmCanceledWrite(control, ready)
}

func confirmCanceledWrite(control *os.File, ready otarecovery.BootRecord) error {
	old := otarecovery.BootRecord{Generation: ready.Generation + 1, Phase: otarecovery.BootConfirmed,
		ConfirmedSequence: ready.ConfirmedSequence}
	return otarecovery.CommitBootControl(control, ready, old)
}

func runRecoveryPID1() {
	err := recoveryInit()
	if !errors.Is(err, errNoRecoveryTask) {
		fmt.Fprintf(os.Stderr, "F1 Recovery: init returned (%v)\n", err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if err := recoveryUSBLoader(); err != nil {
			fmt.Fprintf(os.Stderr, "F1 Recovery: USB Loader request %d/2 failed: %v\n", attempt, err)
		} else {
			fmt.Fprintf(os.Stderr, "F1 Recovery: USB Loader request %d/2 returned without reboot\n", attempt)
		}
	}
	fmt.Fprintln(os.Stderr, "F1 Recovery: USB Loader unavailable, halting. Power-cycle into Maskrom for USB recovery.")
	if err := syscall.Reboot(syscall.LINUX_REBOOT_CMD_HALT); err != nil {
		fmt.Fprintf(os.Stderr, "F1 Recovery: halt failed: %v. Power-cycle into Maskrom.\n", err)
	}
	// Keep PID 1 alive if the platform returns from halt. Exiting it panics.
	for {
		time.Sleep(time.Hour)
	}
}

func recoveryInit() error {
	fmt.Fprintln(os.Stderr, "F1 initramfs: starting, mounting proc/sys/dev")
	for _, m := range []struct{ source, target, kind string }{
		{"proc", "/proc", "proc"}, {"sysfs", "/sys", "sysfs"}, {"devtmpfs", "/dev", "devtmpfs"},
	} {
		if err := syscall.Mount(m.source, m.target, m.kind, 0, ""); err != nil && !errors.Is(err, syscall.EBUSY) {
			return fmt.Errorf("mount %s: %w", m.target, err)
		}
	}
	_ = os.Setenv("PATH", "/usr/bin:/usr/sbin")
	seq, err := deploymentSequence()
	if err != nil {
		return err
	}
	if seq != 0 {
		if err := directoryRootInit(seq); err != nil {
			fmt.Fprintln(os.Stderr, "Houzzkit failed to boot deployment:", err)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if disk, findErr := findDirectoryDisk(ctx); findErr == nil {
				if f, openErr := os.Open(diskNode(disk.control)); openErr == nil {
					record, readErr := otarecovery.ReadBootControl(f)
					f.Close()
					if readErr == nil && record.Phase == otarecovery.BootTrialUsed {
						syscall.Sync()
						return syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART)
					}
				}
			}
			return err
		}
		return nil
	}
	fmt.Fprintln(os.Stderr, "F1 Recovery: locating OTA control partition")
	discovery, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for discovery.Err() == nil {
		blocks, err := otaBlocks(discovery)
		if err == nil {
			found := false
			for _, block := range blocks {
				found = found || block.Label == otarecovery.ControlPartition
			}
			if found {
				break
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	ctx := context.Background()
	disk, diskErr := findDirectoryDisk(ctx)
	manual := false
	if diskErr == nil {
		cmdline, err := os.ReadFile("/proc/cmdline")
		if err != nil {
			return err
		}
		manual = slices.Contains(strings.Fields(string(cmdline)), "houzzkit.web-recovery=1")
	}
	if diskErr == nil {
		fmt.Fprintf(os.Stderr, "F1 Recovery: directory layout on %s, manual=%t\n", disk.root.Parent, manual)
		err = runDirectoryRecovery(disk, manual)
	} else if errors.Is(diskErr, os.ErrNotExist) {
		err = runRecoveryOTA(ctx)
	} else {
		err = diskErr
	}
	switch {
	case manual && (err == nil || errors.Is(err, errNoRecoveryTask)):
		return serveWebRecovery(disk)
	case err == nil:
		syscall.Sync()
		return syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART)
	case errors.Is(err, errNoRecoveryTask):
		fmt.Fprintln(os.Stderr, "Houzzkit Recovery: no OTA task")
		return err
	default:
		return err
	}
}

func recoveryUSBLoader() error {
	fmt.Fprintln(os.Stderr, "Houzzkit Recovery: entering Rockchip USB Loader")
	syscall.Sync()
	// The RK3568 syscon-reboot-mode node maps "loader" to BOOT_BL_DOWNLOAD.
	mode := [...]byte{'l', 'o', 'a', 'd', 'e', 'r', 0}
	_, _, errno := syscall.Syscall6(syscall.SYS_REBOOT, syscall.LINUX_REBOOT_MAGIC1,
		syscall.LINUX_REBOOT_MAGIC2, syscall.LINUX_REBOOT_CMD_RESTART2,
		uintptr(unsafe.Pointer(&mode[0])), 0, 0)
	if errno != 0 {
		return fmt.Errorf("reboot into Rockchip USB Loader: %w", errno)
	}
	return nil
}
