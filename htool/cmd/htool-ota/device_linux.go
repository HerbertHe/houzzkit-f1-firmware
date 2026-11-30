package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
)

const provisionedOTA = "/etc/houzzkit-ota"
const otaControl = "/var/lib/houzzkit-ota-control/confirmed.json"
const firmwareMetadata = "/etc/houzzkit-firmware.json"

func trustedFile(path string, private bool) error {
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil || canonical != path {
		return fmt.Errorf("missing or redirected OTA configuration: %s", path)
	}
	for p := path; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != 0 || info.Mode().Perm()&0022 != 0 ||
			(p == path && (!info.Mode().IsRegular() || private && info.Mode().Perm()&0077 != 0)) ||
			(p != path && !info.IsDir()) {
			return fmt.Errorf("unsafe OTA configuration ownership or permissions: %s", p)
		}
		if p == "/" {
			return nil
		}
	}
}

func readTrustedJSON(path string, private bool, dst any) error {
	if err := trustedFile(path, private); err != nil {
		return err
	}
	data, err := readSmall(path, otabundle.MaxManifest)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}

func sectors(name, field string) (uint64, error) {
	data, err := readSmall(filepath.Join("/sys/class/block", name, field), 64)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
}

func liveCapacity(layout deviceLayout, controlDevice uint64) (otabundle.Capacity, error) {
	var c otabundle.Capacity
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var lsblk struct{ Blockdevices []blockDevice }
	data, err := exec.CommandContext(ctx, "/usr/bin/lsblk", "--json", "--list",
		"-o", "KNAME,PKNAME,MAJ:MIN,PARTUUID,PTTYPE,TYPE").Output()
	if err != nil || json.Unmarshal(data, &lsblk) != nil {
		return c, errors.New("cannot read block-device GPT identities")
	}
	mounts, err := actualMounts(ctx)
	if err != nil {
		return c, err
	}
	parts, err := validateTopology(layout, lsblk.Blockdevices, mounts)
	if err != nil {
		return c, err
	}
	kind, err := readSmall(filepath.Join("/sys/class/block", parts[0].Parent, "device/type"), 64)
	if err != nil || strings.TrimSpace(string(kind)) != "MMC" {
		return c, errors.New("registered disk is not eMMC")
	}
	diskSectors, err := sectors(parts[0].Parent, "size")
	if err != nil {
		return c, err
	}
	for i, expected := range []registeredPartition{layout.Boot, layout.Rootfs, layout.Userdata} {
		start, startErr := sectors(parts[i].Name, "start")
		size, sizeErr := sectors(parts[i].Name, "size")
		if startErr != nil || sizeErr != nil || start != expected.Start || size != expected.Sectors ||
			start+size > diskSectors {
			return c, fmt.Errorf("geometry mismatch for %s", expected.UUID)
		}
	}

	fs, err := os.Open(userdataPath)
	if err != nil {
		return c, err
	}
	defer fs.Close()
	info, err := fs.Stat()
	block, blockErr := os.Stat(filepath.Join("/dev", parts[2].Name))
	if err != nil || blockErr != nil || !info.IsDir() || block.Mode()&os.ModeDevice == 0 ||
		block.Mode()&os.ModeCharDevice != 0 {
		return c, errors.New("cannot verify the userdata filesystem and block device")
	}
	stat, infoOK := info.Sys().(*syscall.Stat_t)
	device, blockOK := block.Sys().(*syscall.Stat_t)
	if !infoOK || !blockOK || stat.Dev != device.Rdev {
		return c, errors.New("userdata mount changed during preflight")
	}
	if stat.Dev != controlDevice {
		return c, errors.New("OTA confirmation state is not on registered eMMC userdata")
	}
	var space syscall.Statfs_t
	if err := syscall.Fstatfs(int(fs.Fd()), &space); err != nil {
		return c, err
	}
	unit := space.Frsize
	if unit <= 0 {
		unit = space.Bsize
	}
	if space.Flags&1 != 0 || unit <= 0 || space.Bavail > math.MaxUint64/uint64(unit) {
		return c, errors.New("invalid userdata capacity")
	}
	return otabundle.Capacity{
		BootBytes: layout.Boot.Sectors * 512, RootfsBytes: layout.Rootfs.Sectors * 512,
		FreeBytes: space.Bavail * uint64(unit), FreeInodes: space.Ffree, ReserveBytes: layout.ReserveBytes,
	}, nil
}

func actualMounts(ctx context.Context) ([]mountedFilesystem, error) {
	var findmnt struct{ Filesystems []mountedFilesystem }
	data, err := exec.CommandContext(ctx, "/usr/bin/findmnt", "--json", "--list",
		"-o", "TARGET,MAJ:MIN,FSTYPE,FSROOT,OPTIONS").Output()
	if err != nil || json.Unmarshal(data, &findmnt) != nil {
		return nil, errors.New("cannot read current mounts")
	}
	return findmnt.Filesystems, nil
}

func livePreflight(version string) error { return devicePreflight(version, "inspect") }

func devicePreflight(version, action string) error {
	var installed fwcheck.Metadata
	if err := readTrustedJSON(firmwareMetadata, false, &installed); err != nil {
		return err
	}
	if installed.Board != "houzzkit-force1" || installed.Layout == "rockchip-gpt-single-rootfs-v1" {
		return errors.New("this USB firmware layout is not provisioned for Recovery OTA")
	}
	if action != "inspect" {
		if os.Geteuid() != 0 {
			return errors.New("device staging requires root privileges")
		}
		unlock, err := lockOTAMaintenance()
		if err != nil {
			return err
		}
		defer unlock()
	}
	var layout deviceLayout
	if err := readTrustedJSON(filepath.Join(provisionedOTA, "device.json"), false, &layout); err != nil {
		return err
	}
	if layout.Device.Board != installed.Board || layout.Device.Flavor != installed.Flavor ||
		layout.Device.Layout != installed.Layout || layout.Device.Architecture != runtime.GOARCH ||
		layout.Device.ConfirmedSequence != 0 || layout.ReserveBytes == 0 {
		return errors.New("installed firmware does not match the provisioned OTA identity or reservation")
	}
	// The confirmed version must outlive replacement of the active rootfs.
	controlFile, err := os.Stat(otaControl)
	if err != nil {
		return err
	}
	root, err := os.Stat("/")
	if err != nil {
		return err
	}
	controlStat, controlOK := controlFile.Sys().(*syscall.Stat_t)
	rootStat, rootOK := root.Sys().(*syscall.Stat_t)
	if !controlOK || !rootOK || controlStat.Dev == rootStat.Dev {
		return errors.New("OTA confirmation state must be on persistent storage outside the active rootfs")
	}
	var control controlStatus
	if err := readTrustedJSON(otaControl, true, &control); err != nil {
		return err
	}
	if !confirmedBootMatches(control, installed, layout.Device.ControlProtocol) {
		return errors.New("running firmware does not match the confirmed OTA boot record")
	}
	layout.Device.ConfirmedSequence = control.ConfirmedSequence
	capacity, err := liveCapacity(layout, controlStat.Dev)
	if err != nil {
		return err
	}
	if action == "discard" {
		return removeStage()
	}
	if action == "prune" {
		return pruneStage(time.Now())
	}
	if _, err := findOTADecoder(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	raw, m, err := fetchReleaseManifest(ctx, fwcheck.NewClient(), installed, version)
	if err != nil {
		return err
	}
	if err := m.CheckCompatibility(layout.Device); err != nil {
		return err
	}
	if action == "download" {
		return stageDevice(m, raw, func(staged uint64) error {
			space, err := liveCapacity(layout, controlStat.Dev)
			if err != nil {
				return err
			}
			_, err = m.PreflightRemaining(space, staged)
			return err
		})
	}
	required, err := m.Preflight(capacity)
	fmt.Printf("workspace_required_bytes=%d\navailable_bytes=%d\navailable_inodes=%d\nreserve_bytes=%d\n", required, capacity.FreeBytes, capacity.FreeInodes, capacity.ReserveBytes)
	return err
}
