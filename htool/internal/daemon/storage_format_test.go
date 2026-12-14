package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestStorageFormatIDTracksDiskAndPartitionIdentity(t *testing.T) {
	part := removableBlock{Name: "sda1", DevNumber: "8:1", Size: 1 << 30, UUID: "old", PartUUID: "11112222-01"}
	disk := removableBlock{Name: "sda", DevNumber: "8:0", Size: 1 << 30, Children: []removableBlock{part}}
	original := storageFormatID(disk, part, 3)
	if original == "" || original == storageFormatID(disk, part, 4) {
		t.Fatal("old format confirmation could survive unplugging and reconnecting")
	}
	path := "/media/root/example"
	disk.Children[0].Mounts = []*string{&path}
	if original != storageFormatID(disk, part, 3) {
		t.Fatal("mount state is checked separately from identity")
	}
	disk.Children[0].UUID = "new"
	if original == storageFormatID(disk, part, 3) {
		t.Fatal("old format confirmation survived a new filesystem")
	}
	part.ReadOnly = true
	if storageFormatID(disk, part, 3) != "" {
		t.Fatal("read-only partition got a format action")
	}
}

func TestFormatIdentityMatches(t *testing.T) {
	part := removableBlock{FSType: "exfat", UUID: "45CD-6789", PartUUID: "aabbccdd-01", PartType: "0x07"}
	values := map[string]string{"TYPE": "exfat", "UUID": "45cd-6789", "PART_ENTRY_UUID": "AABBCCDD-01", "PART_ENTRY_TYPE": "0x7"}
	if !formatIdentityMatches(part, values) {
		t.Fatal("rejected the previewed partition")
	}
	values["UUID"] = "0123-4567"
	if formatIdentityMatches(part, values) {
		t.Fatal("accepted a changed filesystem under the same partition ID")
	}
	values["UUID"], values["PART_ENTRY_TYPE"] = part.UUID, "0x83"
	if formatIdentityMatches(part, values) {
		t.Fatal("accepted a changed partition type under the same partition ID")
	}
	disk := removableBlock{PTType: "gpt", PTUUID: "aabbccdd"}
	if formatIdentityMatches(disk, map[string]string{"PTTYPE": "gpt", "PTUUID": "aabbccde"}) {
		t.Fatal("accepted a changed partition table")
	}
	if !formatIdentityMatches(removableBlock{}, nil) {
		t.Fatal("rejected an unformatted disk")
	}
}

func TestFormatFstabSourceMatches(t *testing.T) {
	block := removableBlock{Name: "sda1", UUID: "ABCD", PartUUID: "AABBCCDD-01", Label: "MY DISK", PartLabel: "Boot Data"}
	for _, source := range []string{"UUID=abcd", "PARTUUID=aabbccdd-01", "LABEL=MY DISK", `LABEL="MY DISK"`, "PARTLABEL=Boot Data", "/dev/sda1"} {
		if !formatFstabSourceMatches(block, source) {
			t.Errorf("did not protect fstab source %q", source)
		}
	}
	for _, source := range []string{"UUID=", "UUID=ffff", "PARTLABEL=DATA", "/dev/sda2"} {
		if formatFstabSourceMatches(block, source) {
			t.Errorf("unexpected match for fstab source %q", source)
		}
	}
}

func TestFormatOptions(t *testing.T) {
	const diskSize = 8 << 30
	for _, test := range []struct {
		kind, action, fs, table, label string
		ok                             bool
	}{
		{"ssd", "rebuild", "ext4", "gpt", "DATA", true},
		{"ssd", "rebuild", "ext4", "dos", "", false},
		{"ssd", "partition", "vfat", "", "", false},
		{"sd", "partition", "vfat", "", "MEDIA", true},
		{"usb", "rebuild", "exfat", "dos", "", true},
		{"usb", "partition", "ntfs", "", "", false},
		{"usb", "partition", "ext4", "gpt", "", false},
		{"usb", "partition", "ext4", "", "--option", false},
	} {
		req := storageFormatRequest{Action: test.action, Filesystem: test.fs, Table: test.table, Label: test.label}
		if err := formatOptions(req, test.kind, diskSize, 512); (err == nil) != test.ok {
			t.Errorf("%+v on %s: %v", req, test.kind, err)
		}
	}
}

func TestFAT32GeometryAndLabel(t *testing.T) {
	test := []struct {
		action, label string
		size, sector  int64
		ok            bool
	}{
		{"partition", "", 64 << 20, 512, true},
		{"partition", "", 64 << 20, 4096, false},
		{"partition", "", 512 << 20, 4096, true},
		{"rebuild", "", 512 << 20, 4096, false},
		{"rebuild", "", 516 << 20, 4096, true},
		{"partition", "", 2 << 40, 512, false},
		{"partition", "NO NAME", 8 << 30, 512, false},
		{"partition", "", 8 << 30, 0, false},
	}
	for _, tc := range test {
		req := storageFormatRequest{Action: tc.action, Label: tc.label, Filesystem: "vfat"}
		if tc.action == "rebuild" {
			req.Table = "gpt"
		}
		if err := formatOptions(req, "usb", tc.size, tc.sector); (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestFormatRebuildReservesPartitionAlignment(t *testing.T) {
	req := storageFormatRequest{Action: "rebuild", Table: "gpt", Filesystem: "exfat"}
	if err := formatOptions(req, "usb", 64<<20, 512); err == nil {
		t.Fatal("accepted a whole disk too small for a partition of the required size")
	}
	req.Action, req.Table = "partition", ""
	if err := formatOptions(req, "usb", 64<<20, 512); err != nil {
		t.Fatalf("rejected an existing partition of the minimum size: %v", err)
	}
}

func TestFormatPartitionFilesystems(t *testing.T) {
	for _, tc := range []struct {
		kind, table, partType string
		allowed               []string
	}{
		{"usb", "dos", "0x0c", []string{"vfat"}},
		{"sd", "dos", "0x0b", []string{"vfat"}},
		{"usb", "dos", "0x7", []string{"exfat"}},
		{"usb", "dos", "0x83", []string{"ext4"}},
		{"ssd", "gpt", formatGPTLinuxData, []string{"ext4"}},
		{"ssd", "gpt", formatGPTBasicData, []string{"ext4"}},
		{"usb", "gpt", formatGPTBasicData, []string{"exfat", "vfat", "ext4"}},
		{"usb", "gpt", "c12a7328-f81f-11d2-ba4b-00a0c93ec93b", nil}, // EFI System Partition
		{"usb", "dos", "0x27", nil},                                 // Windows recovery partition
	} {
		disk := removableBlock{PTType: tc.table, SectorSize: 512}
		part := removableBlock{Type: "part", PartType: tc.partType, PartUUID: "aabbccdd-01", Size: 8 << 30}
		if got := formatPartitionFilesystems(tc.kind, disk, part); !slices.Equal(got, tc.allowed) {
			t.Errorf("%s/%s: got %v, want %v", tc.table, tc.partType, got, tc.allowed)
		}
	}
}

func TestFormatRefreshIncludesCurrentPartitions(t *testing.T) {
	sys := t.TempDir()
	for _, entry := range []string{"sda/sda1", "sda/holders", "sdb/sdb1"} {
		if err := os.MkdirAll(filepath.Join(sys, entry), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range []string{"sda/sda1", "sdb/sdb1"} {
		if err := os.WriteFile(filepath.Join(sys, entry, "partition"), []byte("1\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	prefix := []string{"trigger", "--action=change", "--subsystem-match=block", "--settle"}
	got, err := formatRefreshArgs(sys, "sda", "sda2", true)
	if !slices.Equal(got, append(slices.Clone(prefix), "--sysname-match=sda", "--sysname-match=sda1")) || err != nil {
		t.Fatalf("unexpected disk refresh: %v (%v)", got, err)
	}
	got, err = formatRefreshArgs(sys, "sda", "sda2", false)
	if !slices.Equal(got, append(slices.Clone(prefix), "--sysname-match=sda2")) || err != nil {
		t.Fatalf("unexpected partition refresh: %v (%v)", got, err)
	}
}
