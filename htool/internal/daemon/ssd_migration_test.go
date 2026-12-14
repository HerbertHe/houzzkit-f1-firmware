package daemon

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
	freeBytes, freeInodes := bytes+ssdCopyReserve, inodes+ssdCopyInodeReserve
	if !ssdCopyFits(bytes, inodes, freeBytes, freeInodes) {
		t.Fatal("exact reserve boundary should fit")
	}
	for _, test := range []struct {
		bytes, inodes uint64
	}{
		{freeBytes - 1, freeInodes},
		{freeBytes, freeInodes - 1},
		{0, 0},
	} {
		if ssdCopyFits(bytes, inodes, test.bytes, test.inodes) {
			t.Errorf("accepted %d free bytes and %d free inodes", test.bytes, test.inodes)
		}
	}
}

func TestSSDRuntimeMountStatus(t *testing.T) {
	state := ssdMigration{ID: "transaction", State: "active"}
	source := ssdMount{DevNumber: "259:1"}
	valid := func(name string) ssdMount {
		return ssdMount{Target: ssdStorePath(name), DevNumber: source.DevNumber, FSType: "ext4",
			FSRoot: state.expectedRoot(name), VFSOptions: "rw,nodev,nosuid", FSOptions: "rw"}
	}
	docker, containerd := valid("docker"), valid("containerd")
	foreign := containerd
	foreign.DevNumber = "179:1"
	for _, test := range []struct {
		name           string
		source         ssdMount
		mounts         []ssdMount
		present, ready int
		wantErr        bool
	}{
		{"no mounts", source, nil, 0, 0, false},
		{"partial bind", source, []ssdMount{docker}, 1, 1, false},
		{"foreign bind", source, []ssdMount{docker, foreign}, 2, 1, false},
		{"source missing", ssdMount{}, []ssdMount{docker, containerd}, 2, 0, false},
		{"healthy", source, []ssdMount{docker, containerd}, 2, 2, false},
		{"stacked", source, []ssdMount{docker, docker}, 0, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			present, ready, err := ssdRuntimeMountStatus(state, test.source, test.mounts)
			if present != test.present || ready != test.ready || (err != nil) != test.wantErr {
				t.Fatalf("got present=%d ready=%d err=%v", present, ready, err)
			}
		})
	}
}

func TestSSDCanForgetOnlyInactiveBindings(t *testing.T) {
	for _, test := range []struct {
		state          string
		recovery, want bool
	}{
		{"", false, true},
		{"error", false, false},
		{"active", false, false},
		{"copying", true, false},
		{"returning", true, false},
		{"returned", true, false},
		{"returned", false, true},
		{"interrupted", false, true},
	} {
		if got := ssdBindingCanBeForgotten(test.state, test.recovery); got != test.want {
			t.Errorf("state %q recovery %v: got %v, want %v", test.state, test.recovery, got, test.want)
		}
	}
}

func TestSSDReturnKeepsPendingApplications(t *testing.T) {
	pending := strings.Repeat("a", 64)
	running := strings.Repeat("b", 64)
	state := ssdMigration{State: "active", Recovery: true, OldCopyCleared: true,
		Running: []string{pending}, Panels: []string{"1panel.service"}}
	err := state.beginReturn([]string{running, pending}, []string{"1panel.service", "1panel-agent.service"})
	if err != nil {
		t.Fatal(err)
	}
	if state.State != "returning" || !state.Recovery || state.OldCopyCleared ||
		!slices.Equal(state.Running, []string{pending, running}) ||
		!slices.Equal(state.Panels, []string{"1panel.service", "1panel-agent.service"}) {
		t.Fatalf("unexpected return state: %+v", state)
	}
}
