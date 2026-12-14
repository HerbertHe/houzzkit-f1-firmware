package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemovableDisksExcludeInternalAndUnsafeMounts(t *testing.T) {
	sys := t.TempDir()
	create := func(name, path, value string) {
		t.Helper()
		full := filepath.Join(sys, name, path)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(value), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"sda", "mmcblk1", "sda1", "sda2", "sda3", "mmcblk1p1"} {
		if err := os.MkdirAll(filepath.Join(sys, path, "holders"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	create("mmcblk0", "device/type", "MMC\n")
	create("mmcblk1", "device/type", "SD\n")
	create("sda", "diskseq", "7\n")
	create("mmcblk1", "diskseq", "8\n")
	managed, outside := "/media/root/Files", "/srv/usb"
	blocks := []removableBlock{
		{Name: "mmcblk0", Type: "disk"},
		{Name: "nvme0n1", Type: "disk"},
		{Name: "sdb", Type: "disk", Transport: "sata"},
		{Name: "sda", Type: "disk", Transport: "usb", Children: []removableBlock{
			{Name: "sda1", Type: "part", FSType: "ext4", DevNumber: "8:1", Size: 100},
			{Name: "sda2", Type: "part", FSType: "ext4", DevNumber: "8:2", Size: 100, Mounts: []*string{&managed}},
			{Name: "sda3", Type: "part", FSType: "ext4", DevNumber: "8:3", Size: 100, Mounts: []*string{&outside}},
		}},
		{Name: "mmcblk1", Type: "disk", Children: []removableBlock{
			{Name: "mmcblk1p1", Type: "part", FSType: "exfat", DevNumber: "179:9", Size: 100, ReadOnly: true},
		}},
	}
	disks := removableDisks(blocks, sys)
	if len(disks) != 2 || disks[0].Kind != "usb" || disks[1].Kind != "sd" {
		t.Fatalf("wrong removable disks: %+v", disks)
	}
	usb := disks[0].Volumes
	if disks[0].CanUnmount || !usb[0].CanMount || usb[0].CanUnmount || !usb[1].CanUnmount || usb[1].CanMount || usb[2].CanUnmount {
		t.Fatalf("wrong action eligibility: %+v", usb)
	}
	if got := disks[1].Volumes[0]; !got.CanMount || !got.ReadOnly {
		t.Fatalf("incorrect TF write protection: %+v", got)
	}
	create("sda", "diskseq", "9\n")
	if id := removableDisks(blocks, sys)[0].Volumes[0].ID; id == usb[0].ID {
		t.Fatal("device identity survived disk reuse")
	}
}

func TestUnmountRemovableDiskReportsPartialCompletionAndAllowsRetry(t *testing.T) {
	device := removableDisk{ID: "original", CanUnmount: true, Volumes: []removableVolume{
		{ID: "first", Name: "sda1", CanUnmount: true, Mounts: []string{"/media/root/first"}},
		{ID: "second", Name: "sda2", CanUnmount: true, Mounts: []string{"/media/root/second"}},
	}}
	inventory := func(context.Context) ([]removableDisk, error) {
		return []removableDisk{device}, nil
	}
	busy := true
	unmount := func(_ context.Context, volume removableVolume) error {
		if volume.ID == "second" && busy {
			return errors.New("busy")
		}
		for i := range device.Volumes {
			if device.Volumes[i].ID == volume.ID {
				device.Volumes[i].Mounts = nil
			}
		}
		return nil
	}
	ctx := context.Background()
	err := unmountRemovableDisk(ctx, device, inventory, unmount)
	if err == nil || !strings.Contains(err.Error(), "sda2") || len(device.Volumes[0].Mounts) != 0 || len(device.Volumes[1].Mounts) != 1 {
		t.Fatalf("partial unmount not reported: %v %+v", err, device.Volumes)
	}
	busy = false
	if err := unmountRemovableDisk(ctx, device, inventory, unmount); err != nil {
		t.Fatal(err)
	}
	stale := device
	stale.ID = "removed"
	if err := unmountRemovableDisk(ctx, stale, inventory, unmount); err == nil {
		t.Fatal("removed device was accepted")
	}
}
