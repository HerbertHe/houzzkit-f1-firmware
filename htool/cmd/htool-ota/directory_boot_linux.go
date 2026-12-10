//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const directoryRootUUID = "614e0000-0000-4b53-8000-1d28000054aa"
const physicalRoot = "/run/houzzkit/sysroot"
const directoryTrialMarker = "/run/houzzkit/ota-trial"

type directoryDisk struct{ root, boot, control blockDevice }

func findDirectoryDisk(ctx context.Context) (directoryDisk, error) {
	blocks, err := otaBlocks(ctx)
	if err != nil {
		return directoryDisk{}, err
	}
	var disk directoryDisk
	for _, block := range blocks {
		if !strings.EqualFold(block.UUID, directoryRootUUID) {
			continue
		}
		if disk.root.Name != "" || !partitionName.MatchString(block.Name) || !diskName.MatchString(block.Parent) ||
			block.Type != "part" || (block.Label != "rootfs" && block.Label != "rootfs:grow") {
			return directoryDisk{}, errors.New("invalid or ambiguous directory OTA sysroot")
		}
		disk.root = block
	}
	if disk.root.Name == "" {
		return directoryDisk{}, os.ErrNotExist
	}
	kind, err := readSmall(filepath.Join("/sys/class/block", disk.root.Parent, "device/type"), 64)
	if err != nil || strings.TrimSpace(string(kind)) != "MMC" {
		return directoryDisk{}, errors.New("directory OTA requires eMMC")
	}
	for _, block := range blocks {
		if block.Parent != disk.root.Parent || block.Type != "part" || !partitionName.MatchString(block.Name) {
			continue
		}
		var target *blockDevice
		switch block.Label {
		case "boot", "boot:bootable":
			target = &disk.boot
		case otarecovery.ControlPartition:
			target = &disk.control
		case "userdata", "userdata:grow":
			return directoryDisk{}, errors.New("directory OTA disk contains an unexpected userdata partition")
		default:
			continue
		}
		if target.Name != "" || !partUUID.MatchString(block.UUID) {
			return directoryDisk{}, errors.New("invalid or ambiguous directory OTA partition")
		}
		*target = block
	}
	if disk.boot.Name == "" || disk.control.Name == "" {
		return directoryDisk{}, os.ErrNotExist
	}
	gpt := false
	for _, block := range blocks {
		gpt = gpt || (block.Name == disk.root.Parent && block.Type == "disk" && block.Table == "gpt")
	}
	if !gpt {
		return directoryDisk{}, errors.New("directory OTA requires GPT")
	}
	for _, item := range []struct {
		block       blockDevice
		start, size uint64
	}{
		// Keep in sync with parameter-directory-ota.txt. Legacy fixed-partition
		// Recovery uses a separate geometry check.
		{disk.boot, 0xa000, 0x80000},
		{disk.control, 0xb9800, 0x800},
		{disk.root, 0xba000, 0},
	} {
		part, err := directoryPartition(item.block)
		if err != nil || part.Start != item.start || item.size != 0 && part.Sectors != item.size {
			return directoryDisk{}, errors.New("unexpected directory OTA partition geometry")
		}
	}
	return disk, nil
}

func directoryPartition(block blockDevice) (registeredPartition, error) {
	start, a := sectors(block.Name, "start")
	size, b := sectors(block.Name, "size")
	if a != nil || b != nil || size == 0 {
		return registeredPartition{}, fmt.Errorf("cannot read geometry of %s", block.Label)
	}
	return registeredPartition{UUID: block.UUID, Start: start, Sectors: size}, nil
}

func deploymentSequence() (uint64, error) {
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return 0, err
	}
	var seq uint64
	for _, field := range strings.Fields(string(cmdline)) {
		if value, ok := strings.CutPrefix(field, "houzzkit.deployment="); ok {
			if seq != 0 {
				return 0, errors.New("duplicate deployment boot argument")
			}
			seq, err = strconv.ParseUint(value, 10, 64)
			if err != nil || seq == 0 || value != strconv.FormatUint(seq, 10) {
				return 0, errors.New("invalid deployment boot argument")
			}
		}
	}
	return seq, nil
}

func diskNode(part blockDevice) string { return filepath.Join("/dev", part.Name) }
func deploymentPath(parent string, seq uint64) string {
	return filepath.Join(parent, "deployments", strconv.FormatUint(seq, 10))
}

const deploymentIDFile = "/etc/houzzkit-deployment-id"

func checkDirectoryDeployment(root string, meta fwcheck.Metadata, id uint64) error {
	release, err := fwcheck.ReleaseSequence(meta.Version, meta.Flavor)
	if err != nil || id == 0 || meta.Layout != otabundle.DirectoryLayout || meta.Board != "houzzkit-force1" {
		return errors.New("invalid directory deployment identity")
	}
	path := filepath.Join(root, deploymentIDFile)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) && id == release {
		return nil
	}
	if err := trustedFile(path, true); err != nil {
		return err
	}
	value, err := readSmall(path, 32)
	if err != nil || string(value) != strconv.FormatUint(id, 10)+"\n" {
		return errors.New("deployment ID does not match boot control")
	}
	return nil
}

func directoryRootInit(seq uint64) (err error) {
	stage := "discover eMMC and validate GPT"
	defer func() {
		if err != nil {
			err = fmt.Errorf("%s: %w", stage, err)
		}
	}()
	fmt.Fprintf(os.Stderr, "F1 initramfs: deployment=%d, locating eMMC\n", seq)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var disk directoryDisk
	for {
		var err error
		disk, err = findDirectoryDisk(ctx)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) || ctx.Err() != nil {
			return err
		}
		time.Sleep(250 * time.Millisecond)
	}
	fmt.Fprintf(os.Stderr, "F1 initramfs: root=%s boot=%s control=%s\n", diskNode(disk.root), diskNode(disk.boot), diskNode(disk.control))
	stage = "read and validate boot control"
	control, err := os.Open(diskNode(disk.control))
	if err != nil {
		return err
	}
	record, err := otarecovery.ReadBootControl(control)
	control.Close()
	if err != nil {
		return err
	}
	if !((record.Phase == otarecovery.BootConfirmed || record.Phase == otarecovery.BootRestored) && record.ConfirmedSequence == seq ||
		record.Phase == otarecovery.BootTrialUsed && record.TrialSequence == seq) {
		return errors.New("selected deployment does not match durable boot control")
	}
	fmt.Fprintf(os.Stderr, "F1 initramfs: boot control accepted, phase=%d\n", record.Phase)
	stage = "mount shared ext4 sysroot"
	const sysroot = "/sysroot"
	if err := os.MkdirAll(sysroot, 0755); err != nil {
		return err
	}
	if err := syscall.Mount(diskNode(disk.root), sysroot, "ext4", 0, ""); err != nil {
		return err
	}
	stage = "validate deployment metadata and directories"
	root := deploymentPath(sysroot, seq)
	var meta fwcheck.Metadata
	if err := readTrustedJSON(filepath.Join(root, firmwareMetadata), false, &meta); err != nil {
		return err
	}
	if err := checkDirectoryDeployment(root, meta, seq); err != nil {
		return err
	}
	for _, directory := range []string{root, filepath.Join(sysroot, "userdata")} {
		info, err := os.Lstat(directory)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("invalid boot directory %s", directory)
		}
	}
	stage = "prepare deployment mounts"
	if err := syscall.Mount(root, root, "", syscall.MS_BIND, ""); err != nil {
		return err
	}
	if err := syscall.Mount("", "/", "", syscall.MS_PRIVATE|syscall.MS_REC, ""); err != nil {
		return err
	}
	for _, name := range []string{"run", "userdata", "boot", "proc", "sys", "dev"} {
		path := filepath.Join(root, name)
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("missing deployment mountpoint %s", path)
		}
	}
	if err := syscall.Mount("tmpfs", filepath.Join(root, "run"), "tmpfs", syscall.MS_NODEV|syscall.MS_NOSUID, "mode=0755"); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(root, "run/houzzkit"), 0700); err != nil {
		return err
	}
	// /run is a fresh tmpfs. Only the validated trial reaches systemd
	// with this marker, including when boot control later becomes unreadable.
	if record.Phase == otarecovery.BootTrialUsed {
		stage = "record verified OTA trial"
		if err := os.WriteFile(filepath.Join(root, directoryTrialMarker), []byte(strconv.FormatUint(seq, 10)+"\n"), 0600); err != nil {
			return err
		}
	}
	stage = "bind physical sysroot"
	physical := filepath.Join(root, physicalRoot)
	if err := os.Mkdir(physical, 0700); err != nil {
		return err
	}
	if err := syscall.Mount(sysroot, physical, "", syscall.MS_BIND, ""); err != nil {
		return err
	}
	stage = "bind shared userdata"
	data := filepath.Join(root, "userdata")
	if err := syscall.Mount(filepath.Join(sysroot, "userdata"), data, "", syscall.MS_BIND, ""); err != nil {
		return err
	}
	if err := syscall.Mount("", data, "", syscall.MS_REMOUNT|syscall.MS_BIND|syscall.MS_NODEV|syscall.MS_NOSUID, ""); err != nil {
		return err
	}
	stage = "mount boot read-only"
	boot := filepath.Join(root, "boot")
	if err := syscall.Mount(diskNode(disk.boot), boot, "ext4", syscall.MS_NODEV|syscall.MS_NOSUID, ""); err != nil {
		return err
	}
	if err := syscall.Mount("", boot, "", syscall.MS_REMOUNT|syscall.MS_BIND|syscall.MS_RDONLY|syscall.MS_NODEV|syscall.MS_NOSUID, ""); err != nil {
		return err
	}
	stage = "switch to deployment root"
	for _, name := range []string{"proc", "sys", "dev"} {
		if err := syscall.Mount("/"+name, filepath.Join(root, name), "", syscall.MS_MOVE, ""); err != nil {
			return err
		}
	}
	if err := syscall.Chdir(root); err != nil {
		return err
	}
	if err := syscall.Mount(root, "/", "", syscall.MS_MOVE, ""); err != nil {
		return err
	}
	if err := syscall.Chroot("."); err != nil {
		return err
	}
	stage = "execute /sbin/init"
	fmt.Fprintln(os.Stderr, "F1 initramfs: handing off to /sbin/init")
	return syscall.Exec("/sbin/init", []string{"/sbin/init"}, os.Environ())
}
