//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const recoveryLayout = "rockchip-gpt-recovery-ota-v1"
const sharedControlDir = "/userdata/.houzzkit-ota-control"
const otaReserveBytes = 512 << 20

type deviceTask struct {
	Control          otarecovery.BootRecord        `json:"control"`
	Installed        fwcheck.Metadata              `json:"installed"`
	Candidate        fwcheck.Metadata              `json:"candidate"`
	State            otarecovery.State             `json:"state"`
	Partitions       deviceLayout                  `json:"partitions"`
	Completed        bool                          `json:"completed,omitempty"`
	Result           string                        `json:"result,omitempty"`
	Management       []managementAddress           `json:"management,omitempty"`
	Network          *managementNetwork            `json:"network,omitempty"`
	SSDContainers    []string                      `json:"ssd_containers,omitempty"`
	DockerReferences *otarecovery.DockerReferences `json:"docker_references,omitempty"`
	CleanupDone      bool                          `json:"cleanup_done,omitempty"`
	PanelBytes       uint64                        `json:"panel_bytes,omitempty"`
	WebRepair        bool                          `json:"web_repair,omitempty"`
}

const otaTask = sharedControlDir + "/task.json"

func reportOTA(version, phase string, bytes, total uint64) {
	if err := privateRootDirectory(sharedControlDir); err != nil {
		return
	}
	bootID, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	update := otarecovery.Progress{Version: version, Phase: phase, Bytes: bytes, Total: total,
		Updated: time.Now().UTC(), BootID: strings.TrimSpace(string(bootID)), Process: os.Getpid()}
	if err := writeDeviceJSON(otarecovery.ProgressFile, update); err != nil {
		fmt.Fprintln(os.Stderr, "OTA progress:", err)
	}
}

func writeDeviceJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".ota-state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

func otaBlocks(ctx context.Context) ([]blockDevice, error) {
	var disks struct{ Blockdevices []blockDevice }
	data, err := exec.CommandContext(ctx, "/usr/bin/lsblk", "--json", "--list",
		"-o", "KNAME,PKNAME,MAJ:MIN,PARTUUID,PARTLABEL,PTTYPE,TYPE").Output()
	if err != nil || json.Unmarshal(data, &disks) != nil {
		return nil, errors.New("cannot read OTA eMMC partition table")
	}
	// The independent initramfs has no udev database. Probe incomplete
	// eMMC entries directly for GPT metadata, including raw control partitions.
	for i := range disks.Blockdevices {
		b := &disks.Blockdevices[i]
		disk := b.Type == "disk" && diskName.MatchString(b.Name)
		part := b.Type == "part" && partitionName.MatchString(b.Name) && diskName.MatchString(b.Parent)
		if !(disk && b.Table == "" || part && (b.UUID == "" || b.Label == "")) {
			continue
		}
		properties, _ := exec.CommandContext(ctx, "/usr/sbin/blkid", "-p", "-o", "export",
			filepath.Join("/dev", b.Name)).Output()
		for _, entry := range strings.Split(string(properties), "\n") {
			key, value, ok := strings.Cut(entry, "=")
			if !ok {
				continue
			}
			switch key {
			case "PTTYPE":
				if disk {
					b.Table = value
				}
			case "PART_ENTRY_UUID":
				if part {
					b.UUID = value
				}
			case "PART_ENTRY_NAME":
				if part {
					b.Label = value
				}
			}
		}
	}
	return disks.Blockdevices, nil
}

func readF1Layout(ctx context.Context, disk string) (deviceLayout, [4]string, error) {
	var layout deviceLayout
	var names [4]string
	if !diskName.MatchString(disk) {
		return layout, names, errors.New("invalid OTA disk")
	}
	kind, err := readSmall(filepath.Join("/sys/class/block", disk, "device/type"), 64)
	if err != nil || strings.TrimSpace(string(kind)) != "MMC" {
		return layout, names, errors.New("OTA requires eMMC")
	}
	blocks, err := otaBlocks(ctx)
	if err != nil {
		return layout, names, err
	}
	gpt := false
	for _, b := range blocks {
		gpt = gpt || (b.Name == disk && b.Type == "disk" && b.Table == "gpt")
	}
	if !gpt {
		return layout, names, errors.New("OTA requires GPT")
	}
	total, err := sectors(disk, "size")
	if err != nil {
		return layout, names, err
	}
	for i, p := range []struct {
		label       string
		start, size uint64
		registered  *registeredPartition
	}{
		{"boot", 0xa000, 0x40000, &layout.Boot},
		{"rootfs", 0x7a000, 0xc00000, &layout.Rootfs},
		{"userdata", 0xc7a000, 0, &layout.Userdata},
		{otarecovery.ControlPartition, 0x79800, 0x800, &layout.BootControl},
	} {
		for _, b := range blocks {
			if b.Parent != disk || (b.Label != p.label && !(p.label == "boot" && b.Label == "boot:bootable")) {
				continue
			}
			if names[i] != "" || b.Type != "part" || !partUUID.MatchString(b.UUID) || !partitionName.MatchString(b.Name) {
				return layout, names, errors.New("ambiguous OTA partition")
			}
			start, e1 := sectors(b.Name, "start")
			size, e2 := sectors(b.Name, "size")
			if e1 != nil || e2 != nil || start != p.start || size == 0 ||
				(p.size != 0 && size != p.size) || start >= total || size > total-start {
				return layout, names, fmt.Errorf("unexpected geometry for OTA partition %s", p.label)
			}
			*p.registered = registeredPartition{Start: start, Sectors: size, UUID: b.UUID}
			names[i] = filepath.Join("/dev", b.Name)
		}
		if names[i] == "" {
			return layout, names, fmt.Errorf("OTA partition is missing: %s", p.label)
		}
	}
	return layout, names, nil
}

func normalOTALayout(ctx context.Context) (deviceLayout, [4]string, error) {
	var none [4]string
	seq, err := deploymentSequence()
	if err != nil {
		return deviceLayout{}, none, err
	}
	if seq != 0 {
		disk, err := runningDirectoryDisk(ctx, seq)
		if err != nil {
			return deviceLayout{}, none, err
		}
		layout := deviceLayout{}
		var geometry []error
		for _, target := range []struct {
			block blockDevice
			part  *registeredPartition
		}{
			{disk.boot, &layout.Boot}, {disk.root, &layout.Rootfs}, {disk.control, &layout.BootControl},
		} {
			part, err := directoryPartition(target.block)
			*target.part = part
			geometry = append(geometry, err)
		}
		return layout, [4]string{diskNode(disk.boot), diskNode(disk.root), "", diskNode(disk.control)}, errors.Join(geometry...)
	}
	mounts, err := actualMounts(ctx)
	if err != nil {
		return deviceLayout{}, none, err
	}
	blocks, err := otaBlocks(ctx)
	if err != nil {
		return deviceLayout{}, none, err
	}
	for _, m := range mounts {
		if m.Target != "/" || m.Type != "ext4" || m.Root != "/" {
			continue
		}
		for _, b := range blocks {
			if b.Device != m.Device {
				continue
			}
			layout, nodes, err := readF1Layout(ctx, b.Parent)
			if err != nil {
				return deviceLayout{}, none, err
			}
			_, err = validateTopology(layout, blocks, mounts)
			return layout, nodes, err
		}
	}
	return deviceLayout{}, none, errors.New("running root is not the F1 OTA rootfs")
}

func runtimeAllowed() error {
	guard, err := otarecovery.LockDockerCleanup(syscall.LOCK_SH)
	if err != nil {
		return errors.New("旧部署清理期间暂停 Docker 和 containerd 启动")
	}
	defer guard.Close()
	var installed fwcheck.Metadata
	if err := readTrustedJSON(firmwareMetadata, false, &installed); err != nil {
		return err
	}
	seq, err := otaSequences(installed)
	if err != nil || installed.Layout != recoveryLayout && installed.Layout != otabundle.DirectoryLayout || installed.Board != "houzzkit-force1" {
		return errors.New("cannot identify the running OTA firmware")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, nodes, err := normalOTALayout(ctx)
	if err != nil {
		return err
	}
	control, err := os.Open(nodes[3])
	if err != nil {
		return err
	}
	defer control.Close()
	state, err := otarecovery.ReadBootControl(control)
	if err != nil {
		return err
	}
	if state.Phase != otarecovery.BootConfirmed || state.ConfirmedSequence != seq {
		return errors.New("shared Docker and containerd storage is held until OTA confirmation")
	}
	return nil
}

func otaHealth(ctx context.Context) error {
	for _, argv := range [][]string{
		{"/usr/bin/systemctl", "is-active", "--quiet", "ssh.service", "htoold.service", "systemd-growfs-root.service"},
		{"/usr/sbin/sshd", "-t"},
	} {
		// systemctl is-active succeeds if any of its arguments are active.
		if argv[0] == "/usr/bin/systemctl" {
			for _, service := range argv[3:] {
				if err := exec.CommandContext(ctx, argv[0], argv[1], argv[2], service).Run(); err != nil {
					return fmt.Errorf("OTA health check failed for %s", service)
				}
			}
			continue
		}
		if err := exec.CommandContext(ctx, argv[0], argv[1:]...).Run(); err != nil {
			return err
		}
	}
	conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", "127.0.0.1:22")
	if err != nil {
		return fmt.Errorf("OTA SSH listener health check failed: %w", err)
	}
	conn.Close()

	// The device HTTPS certificate is locally generated. This check uses
	// only the fixed loopback endpoint and does not follow redirects.
	transport := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport, Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://127.0.0.1/api/v1/setup/status", nil)
	if err != nil {
		return err
	}
	response, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("OTA workbench HTTPS health check failed: %w", err)
	}
	defer response.Body.Close()
	var setup struct{ State string }
	if response.StatusCode != http.StatusOK ||
		json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&setup) != nil || setup.State != "complete" {
		return errors.New("OTA workbench did not report an initialized device")
	}

	// Checking configuration and mounts leaves the two production stores
	// closed. Starting either engine here could change shared metadata.
	for _, component := range []string{"docker", "containerd"} {
		out, err := exec.CommandContext(ctx, "/usr/local/bin/htoold", "ssd-check-runtime", component).CombinedOutput()
		if err != nil {
			return fmt.Errorf("OTA %s storage check failed: %w: %s", component, err, strings.TrimSpace(string(out)))
		}
	}
	if err := exec.CommandContext(ctx, "/usr/bin/dockerd", "--validate", "--config-file=/etc/docker/daemon.json").Run(); err != nil {
		return fmt.Errorf("OTA Docker configuration validation failed: %w", err)
	}
	if err := exec.CommandContext(ctx, "/usr/bin/containerd", "--root", "/userdata/containerd", "config", "dump").Run(); err != nil {
		return fmt.Errorf("OTA containerd configuration validation failed: %w", err)
	}
	return nil
}

func confirmDevice() error {
	unlock, err := lockOTAMaintenance()
	if err != nil {
		return err
	}
	defer unlock()
	var installed fwcheck.Metadata
	if err := readTrustedJSON(firmwareMetadata, false, &installed); err != nil {
		return err
	}
	if installed.Layout != recoveryLayout && installed.Layout != otabundle.DirectoryLayout || installed.Board != "houzzkit-force1" {
		return errors.New("this device has no OTA baseline")
	}
	sequence, err := otaSequences(installed)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	layout, nodes, err := normalOTALayout(ctx)
	if err != nil {
		return err
	}
	if err := os.Mkdir(sharedControlDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := privateRootDirectory(sharedControlDir); err != nil {
		return err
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
	// Protect the interval between committing the trial and removing its
	// predecessor. If confirmation already happened on a prior boot, Docker
	// could have acquired new references, so defer deletion to the workbench.
	var guard *os.File
	deferPredecessor := current.Phase == otarecovery.BootConfirmed
	if installed.Layout == otabundle.DirectoryLayout && !deferPredecessor {
		guard, err = otarecovery.LockDockerCleanup(syscall.LOCK_EX)
		if err != nil {
			return err
		}
		defer guard.Close()
	}
	if current.Phase == otarecovery.BootTrialUsed || current.Phase == otarecovery.BootRestored {
		var task deviceTask
		if err := readTrustedJSON(otaTask, true, &task); err != nil {
			return err
		}
		target := task.Candidate
		wantSequence := current.TrialSequence
		if current.Phase == otarecovery.BootRestored {
			target, wantSequence = task.Installed, current.ConfirmedSequence
		}
		if target.Version != installed.Version || target.SourceCommit != installed.SourceCommit ||
			target.Flavor != installed.Flavor || target.Layout != installed.Layout || sequence != wantSequence ||
			task.Control.TrialSequence != current.TrialSequence || task.Control.ConfirmedSequence != current.ConfirmedSequence ||
			task.Control.ManifestSHA256 != current.ManifestSHA256 {
			return errors.New("installed firmware does not match OTA boot task")
		}
		if current.Phase == otarecovery.BootTrialUsed {
			reportOTA(task.Candidate.Version, "validating", 0, 0)
			if err := otaHealth(ctx); err != nil {
				return err
			}
			if task.WebRepair {
				now, err := managementAddresses(ctx)
				if err != nil || len(now) == 0 {
					return errors.New("恢复后的管理网口尚无可用地址")
				}
			}
			if len(task.Management) > 0 {
				now, err := managementAddresses(ctx)
				if err != nil {
					return err
				}
				if !restoredManagementPath(task.Management, now) {
					return errors.New("OTA 管理网口未恢复，暂不确认试启动")
				}
			}
			if task.Network != nil && len(task.Network.Routes) > 0 {
				now, err := currentManagementNetwork(ctx, task.Network.DNS)
				if err != nil {
					return err
				}
				if !task.Network.restored(now) {
					return errors.New("OTA 默认路由或 DNS 尚未恢复，暂不确认试启动")
				}
			}
			task.Result = "installed"
		} else if task.Result == "" {
			task.Result = "trial-failed"
		}
		task.Completed = true
		next := otarecovery.BootRecord{Generation: current.Generation + 1, Phase: otarecovery.BootConfirmed, ConfirmedSequence: sequence}
		if err := commitOTAConfirmation(control, current, next, task); err != nil {
			return err
		}
		current = next
	}
	if current.Phase != otarecovery.BootConfirmed || current.ConfirmedSequence != sequence {
		return errors.New("running firmware has not reached confirmed OTA state")
	}
	protocol := uint64(1)
	if installed.Layout == otabundle.DirectoryLayout {
		protocol = 2
	}
	if err := writeDeviceJSON(otaControl, controlStatus{Layout: installed.Layout, Protocol: protocol, State: "confirmed",
		ConfirmedSequence: sequence, ConfirmedVersion: installed.Version, SourceCommit: installed.SourceCommit}); err != nil {
		return err
	}
	// Geometry is measured from this device, including variable-sized userdata.
	layout.Device.Board, layout.Device.Flavor, layout.Device.Layout, layout.Device.Architecture = installed.Board, installed.Flavor, installed.Layout, "arm64"
	layout.Device.RecoveryVersion, layout.Device.RecoveryProtocol, layout.Device.ControlProtocol, layout.Device.DataSchema = protocol, protocol, protocol, protocol
	layout.ReserveBytes = otaReserveBytes
	if err := writeDeviceJSON(filepath.Join(provisionedOTA, "device.json"), layout); err != nil {
		return err
	}
	restartRuntime := false
	if _, err := os.Lstat(otaTask); err == nil {
		var task deviceTask
		if err := readTrustedJSON(otaTask, true, &task); err != nil {
			return err
		}
		if task.Completed && task.Result != "handoff-interrupted" && len(task.SSDContainers) != 0 {
			raw, err := json.Marshal(task.SSDContainers)
			if err != nil {
				return err
			}
			cmd := exec.CommandContext(ctx, "/usr/local/bin/htoold", "ssd-ota-runtime", "restore")
			cmd.Stdin = bytes.NewReader(raw)
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("cannot persist SSD container recovery: %w: %s", err, out)
			}
		}
		if _, err := os.Lstat(otarecovery.RuntimeHoldPath); errors.Is(err, os.ErrNotExist) {
			restartRuntime = true
		} else if err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	startRuntime := func() error {
		if guard != nil {
			guard.Close()
		}
		if !restartRuntime {
			return nil
		}
		// Cleanup can take most of the health-check budget. Queue runtime
		// recovery with a fresh timeout before discarding the OTA journal.
		resume, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		return exec.CommandContext(resume, "/usr/bin/systemctl", "--no-block", "start",
			"containerd.service", "docker.socket", "docker.service", "htool-ssd-resume.service").Run()
	}
	if err := cleanCompletedTask(installed, current, deferPredecessor, startRuntime); err != nil {
		// A failed cleanup should not keep a confirmed system's applications
		// offline. The task is retained, so a failed start can be retried.
		return errors.Join(err, startRuntime())
	}
	if _, err := os.Lstat("/etc/htool/ota-panel.json"); err == nil {
		return exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-block", "start", "htool-ota-panel.service").Run()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func cleanCompletedTask(installed fwcheck.Metadata, current otarecovery.BootRecord, deferPredecessor bool, startRuntime func() error) error {
	if _, err := os.Lstat(otaTask); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var task deviceTask
	if err := readTrustedJSON(otaTask, true, &task); err != nil {
		return err
	}
	old := installed.Version == task.Installed.Version && installed.SourceCommit == task.Installed.SourceCommit
	candidate := installed.Version == task.Candidate.Version && installed.SourceCommit == task.Candidate.SourceCommit
	if installed.Layout == otabundle.DirectoryLayout {
		old = old && current.ConfirmedSequence == task.Control.ConfirmedSequence
		candidate = candidate && current.ConfirmedSequence == task.Control.TrialSequence
	}
	if !task.Completed {
		// The task is stored before Ready is committed. A reboot in that
		// window boots the old system with the original confirmed record.
		generation := task.Control.Generation
		if task.State.Phase != otarecovery.Ready || !old || current.ConfirmedSequence != task.Control.ConfirmedSequence ||
			generation < 2 || (current.Generation != generation-1 && current.Generation != generation+1) {
			return errors.New("unfinished OTA workspace does not match confirmed boot control")
		}
		task.Result = "handoff-interrupted"
	}
	if !old && !candidate {
		return errors.New("completed OTA workspace does not match the running firmware")
	}
	if candidate {
		task.Result = "installed"
	} else if task.Result == "" || task.Result == "installed" {
		task.Result = "trial-failed"
	}
	var obsolete uint64
	if installed.Layout == otabundle.DirectoryLayout {
		var err error
		obsolete, err = recoveryCleanupID(current, task, installed)
		if err != nil {
			return err
		}
	}
	if task.CleanupDone {
		return finishCompletedTask(task, startRuntime)
	}
	record := struct {
		Version       string `json:"version"`
		Result        string `json:"result"`
		ReinstallApps bool   `json:"reinstallApps,omitempty"`
	}{task.Candidate.Version, task.Result, task.WebRepair && candidate}
	reportOTA(task.Candidate.Version, "cleaning", 0, 0)
	if err := writeDeviceJSON(sharedControlDir+"/last-result.json", record); err != nil {
		return err
	}
	if entries, err := os.ReadDir(rollbackDir); err == nil {
		if err := privateRootDirectory(rollbackDir); err != nil {
			return err
		}
		for _, entry := range entries {
			switch entry.Name() {
			case "rollback-boot.img", "rollback-rootfs.img", "rollback-boot.img.partial", "rollback-rootfs.img.partial":
			default:
				return errors.New("unexpected file in OTA rollback workspace")
			}
			if !entry.Type().IsRegular() {
				return errors.New("unexpected file type in OTA rollback workspace")
			}
		}
		for _, entry := range entries {
			if err := os.Remove(filepath.Join(rollbackDir, entry.Name())); err != nil {
				return err
			}
		}
		if err := os.Remove(rollbackDir); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if installed.Layout == otabundle.DirectoryLayout {
		if candidate && !deferPredecessor {
			verify, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			deferPredecessor = task.DockerReferences == nil ||
				otarecovery.VerifyDockerReferences(verify, "ota-docker-store-digest", *task.DockerReferences) != nil ||
				checkDormantDeploymentReferences(verify, []uint64{obsolete}) != nil
			cancel()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		disk, err := runningDirectoryDisk(ctx, current.ConfirmedSequence)
		if err != nil {
			return err
		}
		if err := finishDirectoryCleanup(disk, "/", current.ConfirmedSequence, obsolete, deferPredecessor); err != nil {
			return err
		}
	}
	if task.Result != "handoff-interrupted" || installed.Layout == otabundle.DirectoryLayout {
		if err := removeStage(); err != nil {
			return err
		}
	}
	for _, name := range []string{"network.json", "docker-settings.json"} {
		if err := os.Remove(filepath.Join(sharedControlDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if old {
		if err := os.RemoveAll(filepath.Join(sharedControlDir, "onepanel")); err != nil {
			return err
		}
	}
	task.CleanupDone = true
	if err := writeDeviceJSON(otaTask, task); err != nil {
		return err
	}
	return finishCompletedTask(task, startRuntime)
}

func finishCompletedTask(task deviceTask, startRuntime func() error) error {
	if err := startRuntime(); err != nil {
		return fmt.Errorf("failed to queue confirmed container runtime startup: %w", err)
	}
	if err := removePendingTask(); err != nil {
		return err
	}
	reportOTA(task.Candidate.Version, task.Result, 0, 0)
	return nil
}

// This boot-local lock arbitrates confirmation and the deadline independently
// of the maintenance lock. Its single byte records a queued reboot decision.
func lockOTABootDecision() (*os.File, error) {
	f, err := os.OpenFile("/run/houzzkit-ota-boot-decision", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("OTA boot decision lock: %w", err)
	}
	return f, nil
}

func commitOTAConfirmation(control *os.File, current, next otarecovery.BootRecord, task deviceTask) error {
	decision, err := lockOTABootDecision()
	if err != nil {
		return err
	}
	defer decision.Close()
	info, err := decision.Stat()
	if err != nil {
		return err
	}
	if info.Size() != 0 {
		return errors.New("OTA deadline already requested reboot for this boot")
	}
	actual, err := otarecovery.ReadBootControl(control)
	if err != nil {
		return err
	}
	if actual != current {
		return errors.New("OTA boot control changed during health checks")
	}
	if err := writeDeviceJSON(otaTask, task); err != nil {
		return err
	}
	return otarecovery.CommitBootControl(control, current, next)
}

func trialDeadline() error {
	// Rollback must still work if normal maintenance is unavailable. This
	// path only reads the control partition. U-Boot decides the next boot.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	disk, err := findDirectoryDisk(ctx)
	var node string
	if err == nil {
		node = diskNode(disk.control)
	} else if errors.Is(err, os.ErrNotExist) {
		_, nodes, legacyErr := findOTALayout(ctx)
		if legacyErr != nil {
			return legacyErr
		}
		node = nodes[3]
	} else {
		return err
	}
	control, err := os.Open(node)
	if err != nil {
		return err
	}
	defer control.Close()
	decision, err := lockOTABootDecision()
	if err != nil {
		return err
	}
	defer decision.Close()
	seq, err := deploymentSequence()
	if err != nil {
		return err
	}
	record, err := otarecovery.ReadBootControl(control)
	if err != nil {
		// A read error alone must never reboot an otherwise working system.
		// Use the boot-local marker only when initramfs verified this trial.
		marker, markerErr := readSmall(directoryTrialMarker, 32)
		if seq == 0 || markerErr != nil || string(marker) != strconv.FormatUint(seq, 10)+"\n" {
			fmt.Fprintf(os.Stderr, "F1 OTA deadline: cannot read boot control; no verified trial for this boot: %v\n", err)
			return nil
		}
		fmt.Fprintf(os.Stderr, "F1 OTA deadline: verified trial deployment=%d, requesting Recovery reboot after boot control error: %v\n", seq, err)
	} else if record.Phase == otarecovery.BootTrialUsed && (seq == 0 || record.TrialSequence == seq) {
		fmt.Fprintf(os.Stderr, "F1 OTA deadline: deployment=%d is still unconfirmed, requesting rollback reboot\n", record.TrialSequence)
	} else {
		return nil
	}
	if _, err := decision.WriteAt([]byte{1}, 0); err != nil {
		return fmt.Errorf("record OTA reboot decision: %w", err)
	}
	// Use a fresh budget even if storage discovery consumed the read budget.
	rebootCtx, cancelReboot := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelReboot()
	if err := exec.CommandContext(rebootCtx, "/usr/bin/systemctl", "--no-block", "reboot").Run(); err != nil {
		// A timeout may mean the request was accepted before the command died.
		// Keep the decision in that case, and let the deadline service retry.
		if rebootCtx.Err() == nil {
			err = errors.Join(err, decision.Truncate(0))
		}
		return err
	}
	return nil
}
