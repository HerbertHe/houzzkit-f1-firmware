package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSSDSetupSelectsOnlyUnusedNVMeTargets(t *testing.T) {
	sys := t.TempDir()
	for _, name := range []string{"nvme0n1", "nvme1n1", "nvme1n1p1", "nvme1n1p2", "nvme2n1"} {
		if err := os.MkdirAll(filepath.Join(sys, name, "holders"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"nvme0n1", "nvme1n1", "nvme2n1"} {
		for item, value := range map[string]string{"wwid": "eui." + name, "diskseq": "8"} {
			if err := os.WriteFile(filepath.Join(sys, name, item), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	const uuid = "e23fa2ba-5923-4cf3-8f3c-ec1aeb125169"
	empty := removableBlock{Name: "nvme0n1", Type: "disk", DevNumber: "259:0", Size: 500}
	existing := removableBlock{Name: "nvme1n1", Type: "disk", DevNumber: "259:1", Size: 500, PTType: "dos",
		Children: []removableBlock{
			{Name: "nvme1n1p1", Type: "part", DevNumber: "259:2", FSType: "ext4", PartUUID: "0123abcd-01", UUID: uuid, Size: 250},
			{Name: "nvme1n1p2", Type: "part", DevNumber: "259:3", FSType: "ext4", PartUUID: "0123abcd-02", UUID: uuid, Size: 249},
		}}
	unknown := removableBlock{Name: "nvme2n1", Type: "disk", DevNumber: "259:4", Size: 500, PTType: "gpt"}
	emmc := removableBlock{Name: "mmcblk0", Type: "disk", DevNumber: "179:0", Size: 500}
	blocks := []removableBlock{empty, existing, unknown, emmc}
	mounts := []ssdMount{{Target: "/somewhere", DevNumber: "259:3"}}
	got := ssdSelections(blocks, mounts, ssdBinding{}, sys)
	if len(got) != 2 || got[0].Action != "initialize" || got[0].Device != empty.Name ||
		got[1].Action != "reuse" || got[1].Device != existing.Children[0].Name {
		t.Fatalf("unsafe or missing SSD targets: %+v", got)
	}
	pending := ssdBinding{Disk: got[0].key, Partition: "1b74c1ef-f730-45e5-8169-e47178b32f77", UUID: uuid, Pending: true}
	oldID := got[0].ID
	if err := os.WriteFile(filepath.Join(sys, empty.Name, "diskseq"), []byte("9"), 0600); err != nil {
		t.Fatal(err)
	}
	got = ssdSelections(blocks, mounts, pending, sys)
	if len(got) != 1 || got[0].Action != "resume" || got[0].ID == oldID {
		t.Fatalf("resume could not reconcile the original disk: %+v", got)
	}
	pending.Disk = got[0].ID
	if got := ssdSelections(blocks, mounts, pending, sys); len(got) != 0 {
		t.Fatalf("resume accepted different disk: %+v", got)
	}
}

func TestSSDMountRejectsForeignOrPartialMounts(t *testing.T) {
	part := removableBlock{DevNumber: "259:1"}
	valid := ssdMount{Target: ssdTarget, DevNumber: part.DevNumber, FSType: "ext4",
		FSRoot: "/", VFSOptions: "rw,nodev,nosuid", FSOptions: "rw"}
	if !ssdMountMatches(valid, part) {
		t.Fatal("managed mount rejected")
	}
	for _, bad := range []ssdMount{
		{Target: ssdTarget, DevNumber: part.DevNumber, FSType: "ext4", FSRoot: "/subdir", VFSOptions: "rw,nodev,nosuid", FSOptions: "rw"},
		{Target: ssdTarget, DevNumber: part.DevNumber, FSType: "ext4", FSRoot: "/", VFSOptions: "rw,nodev,nosuid", FSOptions: "ro"},
		{Target: ssdTarget, DevNumber: part.DevNumber, FSType: "ext4", FSRoot: "/", VFSOptions: "rw", FSOptions: "rw"},
	} {
		if ssdMountMatches(bad, part) {
			t.Fatalf("invalid mount matched: %+v", bad)
		}
	}
	for _, mounts := range [][]ssdMount{
		{valid, valid},
		{{Target: ssdTarget + "/child"}},
	} {
		if mount, occupied := ssdTargetMount(mounts); !occupied || ssdMountMatches(mount, part) {
			t.Fatalf("ambiguous target should remain occupied: %+v", mounts)
		}
	}
}

func TestSSDPartitionProbeFailsClosed(t *testing.T) {
	binding := ssdBinding{Partition: "61d28dc5-504f-451b-8a55-f4253b0e2727", UUID: "dc316ccc-1667-4455-a267-a32184b6e57d"}
	entry := "PART_ENTRY_UUID=" + binding.Partition + "\n"
	ext4 := "TYPE=ext4\nUUID=" + binding.UUID + "\n"
	for _, tc := range []struct {
		probe     string
		formatted bool
		wantError bool
	}{
		{entry, false, false},
		{entry + ext4, true, false},
		{ext4, false, true},
		{"PART_ENTRY_UUID=old\n" + ext4, false, true},
		{entry + "TYPE=ext4\nUUID=other\n", false, true},
		{entry + "TYPE=ntfs\n", false, true},
	} {
		got, err := ssdPartitionState(tc.probe, binding)
		if got != tc.formatted || (err != nil) != tc.wantError {
			t.Errorf("probe %q: formatted=%v, error=%v", tc.probe, got, err)
		}
	}
}
