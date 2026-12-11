package main

import (
	"slices"
	"strings"
	"testing"
)

func TestSSDStoreMountMatches(t *testing.T) {
	state := ssdMigration{ID: "migration"}
	source := ssdMount{DevNumber: "259:1"}
	active := ssdMount{
		Target: ssdStorePath("docker"), DevNumber: source.DevNumber,
		FSType: "ext4", FSRoot: state.expectedRoot("docker"),
		VFSOptions: "rw,nosuid,nodev", FSOptions: "rw",
	}
	for _, test := range []struct {
		name  string
		alter func(*ssdMount)
		want  bool
	}{
		{"active SSD", func(*ssdMount) {}, true},
		{"underlying eMMC", func(m *ssdMount) { m.DevNumber = "179:1" }, false},
		{"another transaction", func(m *ssdMount) { m.FSRoot = "/.houzzkit-runtime/another/docker" }, false},
		{"other store", func(m *ssdMount) { m.FSRoot = state.expectedRoot("containerd") }, false},
		{"read-only", func(m *ssdMount) { m.VFSOptions = "ro,nosuid,nodev" }, false},
		{"unrestricted mount", func(m *ssdMount) { m.VFSOptions = "rw" }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			mount := active
			test.alter(&mount)
			if got := ssdStoreMountMatches(state, source, mount, "docker"); got != test.want {
				t.Fatalf("ssdStoreMountMatches() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestSSDMigrationMergesOTARunningContainers(t *testing.T) {
	a := strings.Repeat("a", 64)
	b := strings.Repeat("b", 64)
	state := ssdMigration{State: "active", Running: []string{a}}
	for i := 0; i < 2; i++ {
		if err := state.addRunning([]string{a, b, b}); err != nil {
			t.Fatal(err)
		}
	}
	if !state.Recovery || !slices.Equal(state.Running, []string{a, b}) {
		t.Fatalf("unexpected recovery state: %+v", state)
	}
	if err := state.addRunning([]string{strings.Repeat("c", 64), "invalid"}); err == nil {
		t.Fatal("accepted an invalid ID")
	}
	if !slices.Equal(state.Running, []string{a, b}) {
		t.Fatalf("invalid input modified the recovery list: %v", state.Running)
	}
}

func TestSSDMountReplaced(t *testing.T) {
	session := ssdMountSession{MountID: "42", Device: "259:1", DiskSeq: 3}
	for _, test := range []struct {
		name     string
		mount    ssdMount
		sequence uint64
		want     bool
	}{
		{"same live drive", ssdMount{ID: "42", DevNumber: "259:1"}, 3, false},
		{"missing drive", ssdMount{ID: "42", DevNumber: "259:1"}, 0, true},
		{"same block number reused", ssdMount{ID: "42", DevNumber: "259:1"}, 4, true},
		{"different mount", ssdMount{ID: "43", DevNumber: "259:1"}, 0, false},
		{"different device", ssdMount{ID: "42", DevNumber: "259:2"}, 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ssdMountReplaced(session, test.mount, test.sequence); got != test.want {
				t.Fatalf("ssdMountReplaced = %t, want %t", got, test.want)
			}
		})
	}
}

func TestSSDInterruptionRetainsAuthoritativeStore(t *testing.T) {
	for _, test := range []struct{ phase, want string }{
		{"copying", "interrupted"},
		{"returning", "active"},
		{"active", "active"},
		{"returned", "returned"},
	} {
		t.Run(test.phase, func(t *testing.T) {
			state := ssdMigration{State: test.phase, ID: "operation", Recovery: true}
			got := state.afterInterruption()
			if got.State != test.want || got.ID != state.ID || !got.Recovery {
				t.Fatalf("afterInterruption: %+v, want state %s with recovery", got, test.want)
			}
		})
	}
}

func TestReferencesSSDLower(t *testing.T) {
	for _, test := range []struct {
		path string
		want bool
	}{
		{ssdLowerData + "/docker/volumes/example", true},
		{ssdLowerData + "/containerd", true},
		{ssdLowerData, true},
		{"/run/houzzkit/sysroot", true},
		{"/userdata/docker", false},
		{ssdLowerData + "/docker-archive", false},
		{ssdLowerData + "/srv", false},
		{"", false},
	} {
		if got := referencesSSDLower(test.path); got != test.want {
			t.Errorf("referencesSSDLower(%q) = %t, want %t", test.path, got, test.want)
		}
	}
}

func TestSSDReturnSpaceReserve(t *testing.T) {
	bytes, inodes := uint64(128<<20), uint64(2048)
	freeBytes, freeInodes := bytes+ssdReturnReserve, inodes+ssdReturnInodeReserve
	if !ssdReturnFits(bytes, inodes, freeBytes, freeInodes) {
		t.Fatal("exact reserve boundary should fit")
	}
	for _, test := range []struct {
		bytes, inodes uint64
	}{
		{freeBytes - 1, freeInodes},
		{freeBytes, freeInodes - 1},
		{0, 0},
	} {
		if ssdReturnFits(bytes, inodes, test.bytes, test.inodes) {
			t.Errorf("accepted %d free bytes and %d free inodes", test.bytes, test.inodes)
		}
	}
}
