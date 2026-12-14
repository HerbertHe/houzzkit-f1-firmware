package daemon

import (
	"encoding/json"
	"testing"
)

func TestSSDInventoryKeepsExistingAndEmptyDrives(t *testing.T) {
	blocks := []removableBlock{
		{Name: "mmcblk0", Type: "disk"},
		{Name: "sda", Type: "disk"},
		{Name: "nvme0n1", Type: "disk", Model: " Test SSD ", Children: []removableBlock{
			{Name: "nvme0n1p1", Type: "part", FSType: "ext4", UUID: "ext4-id", DevNumber: "259:1"},
			{Name: "nvme0n1p2", Type: "part", FSType: "ntfs", DevNumber: "259:2"},
		}},
		{Name: "nvme1n1", Type: "disk", Size: 1034},
		{Name: "nvme2n1", Type: "disk", PTType: "gpt"},
	}
	mounts := []ssdMount{
		{Target: "/data", DevNumber: "259:1"},
		{Target: "/legacy", Source: "/dev/nvme0n1p2", DevNumber: "0:50"},
		{Target: "/usb", DevNumber: "8:1"},
		{Target: "/unknown"},
	}
	disks := ssdDisks(blocks, mounts, t.TempDir())
	if len(disks) != 3 || disks[0].Model != "Test SSD" || disks[1].Volume.Size != 1034 ||
		len(disks[1].Volume.Mounts) != 0 || disks[2].Table != "gpt" {
		t.Fatalf("unexpected SSD list: %+v", disks)
	}
	parts := disks[0].Volume.Children
	if len(parts) != 2 || parts[0].UUID != "ext4-id" || len(parts[0].Mounts) != 1 ||
		parts[0].Mounts[0].Target != "/data" || parts[1].Filesystem != "ntfs" || len(parts[1].Mounts) != 1 ||
		parts[1].Mounts[0].Target != "/legacy" {
		t.Fatalf("unexpected partition states: %+v", parts)
	}
}

func TestContainerdRootUsesRunningProcessArguments(t *testing.T) {
	for _, tc := range []struct {
		args []string
		root string
	}{
		{[]string{"containerd", "--root", "/userdata/containerd"}, "/userdata/containerd"},
		{[]string{"containerd", "--root=/mnt/ssd/containerd", "--config", "/etc/containerd/config.toml"}, "/mnt/ssd/containerd"},
		{[]string{"containerd", "--config", "--root=/incorrect"}, ""},
		{[]string{"containerd", "--root", "relative"}, ""},
	} {
		if root := containerdRootArgument(tc.args); root != tc.root {
			t.Errorf("containerdRootArgument(%q) = %q, want %q", tc.args, root, tc.root)
		}
	}
}

func TestSSDMountIdentification(t *testing.T) {
	for _, data := range []string{`{"id":42}`, `{"id":"42"}`} {
		var mount ssdMount
		if err := json.Unmarshal([]byte(data), &mount); err != nil {
			t.Fatal(err)
		}
		if !ssdMountIDMatches("pos:\t0\nmnt_id:\t42\nino:\t43\n", mount.ID.String()) ||
			ssdMountIDMatches("pos:\t0\nmnt_id:\t43\nino:\t42\n", mount.ID.String()) ||
			ssdMountIDMatches("pos:\t0\nino:\t42\n", mount.ID.String()) {
			t.Fatalf("incorrect mount ID matching for %s", data)
		}
	}
}
