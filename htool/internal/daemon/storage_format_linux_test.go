package daemon

import (
	"slices"
	"strings"
	"testing"
)

func TestFormatMountProtection(t *testing.T) {
	one := removableBlock{Name: "sda1", DevNumber: "8:1"}
	two := removableBlock{Name: "sda2", DevNumber: "8:2"}
	disk := removableBlock{Name: "sda", DevNumber: "8:0", Children: []removableBlock{one, two}}
	plan := storageFormatPlan{Kind: "usb", disk: disk, target: one}
	mount := ssdMount{ID: "11", FSType: "exfat", FSRoot: "/", Target: "/media/root/A", DevNumber: "8:1"}
	sibling := ssdMount{ID: "12", FSType: "ext4", FSRoot: "/", Target: "/media/root/B", DevNumber: "8:2"}
	got, paths, ids, err := formatEligibleMounts(plan, []ssdMount{mount, sibling})
	if err != nil || !slices.Equal(got, []string{"sda1"}) ||
		!slices.Equal(paths, []string{mount.Target}) || !slices.Equal(ids, []string{mount.ID.String()}) {
		t.Fatalf("selected partition must preserve a mounted sibling: %v %v", got, err)
	}
	if !formatReferencesDisk(plan, "/media/root/A/config", []ssdMount{mount, sibling}) ||
		formatReferencesDisk(plan, "/media/root/B/config", []ssdMount{mount, sibling}) {
		t.Fatal("incorrect container bind protection range")
	}
	sibling.Target = "/boot"
	if _, _, _, err := formatEligibleMounts(plan, []ssdMount{mount, sibling}); err == nil {
		t.Fatal("accepted a disk whose other partition is used by the system")
	}
	if _, _, _, err := formatEligibleMounts(plan, []ssdMount{mount, {ID: "22", Target: "/media/root/A/sub", DevNumber: "1:1"}}); err == nil {
		t.Fatal("accepted a nested mount")
	}
}

func TestFormatPartitionScript(t *testing.T) {
	uuid := "aabbccdd-eaff-423d-afaa-aabbccddeeff"
	script, partID := formatPartitionScript("dos", "exfat", uuid)
	if !strings.Contains(script, "label-id: 0xaabbccdd") || !strings.Contains(script, "type=07") || partID != "aabbccdd-01" {
		t.Fatalf("unexpected MBR layout: %q, %q", script, partID)
	}
}

func TestStorageFormatRevisionInvalidatesRemount(t *testing.T) {
	req := storageFormatRequest{ID: "preview", Action: "partition", Filesystem: "ext4"}
	plan := storageFormatPlan{Unmount: []string{"sda1"}, unmountPaths: []string{"/media/root/A"}, unmountIDs: []string{"20"}}
	before := storageFormatRevision(req, plan)
	plan.unmountIDs = []string{"31"}
	if before == storageFormatRevision(req, plan) {
		t.Fatal("a replacement mount must require a new confirmation")
	}
}
