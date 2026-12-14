package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOTADockerMountResolvesAliasesAndNestedMounts(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, "userdata")
	shared := filepath.Join(data, "srv")
	hidden := filepath.Join(root, "opt")
	nested := filepath.Join(data, "external")
	for _, dir := range []string{shared, hidden, nested} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(root, "srv")
	if err := os.Symlink(shared, alias); err != nil {
		t.Fatal(err)
	}
	userdata := resetMount{Target: data, Fstype: "ext4", Source: "/dev/mmcblk0p9"}
	mounts := []resetMount{
		{Target: root, Fstype: "ext4", Source: "/dev/mmcblk0p8"},
		userdata,
		{Target: nested, Fstype: "ext4", Source: "/dev/sda1"},
	}
	for _, tc := range []struct {
		path  string
		valid bool
	}{
		{alias, true}, {shared, true},
		{hidden, false}, {nested, false}, {filepath.Join(shared, "missing"), false},
	} {
		if err := verifyOTADockerPath(tc.path, true, true, userdata, mounts); (err == nil) != tc.valid {
			t.Errorf("%s: got %v, want allowed=%t", tc.path, err, tc.valid)
		}
	}
	if err := verifyOTADockerPath("/etc/localtime", false, true, userdata, mounts); err != nil {
		t.Fatal(err)
	}
	if err := verifyOTADockerPath("/etc/localtime", true, true, userdata, mounts); err == nil {
		t.Fatal("writable bind to a stock rootfs file was accepted")
	}
}

func TestOTAHostRuntimeDirsRequireReadOnlyCanonicalBinds(t *testing.T) {
	run := resetMount{Target: "/run", Fstype: "tmpfs"}
	for _, tc := range []struct {
		source   string
		resolved string
		writable bool
		mount    resetMount
		allowed  bool
	}{
		{"/run/dbus", "/run/dbus", false, run, true},
		{"/var/run/dbus", "/run/dbus", false, run, true},
		{"/run/udev", "/run/udev", false, run, true},
		{"/var/run/udev", "/run/udev", false, run, true},
		{"/run/dbus", "/run/dbus", true, run, false},
		{"/run/udev", "/run/udev", true, run, false},
		{"/run", "/run", false, run, false},
		{"/run/app", "/run/app", false, run, false},
		{"/run/dbus/private", "/run/dbus/private", false, run, false},
		{"/run/dbus", "/run/udev", false, run, false},
		{"/run/udev", "/run/udev", false, resetMount{Target: "/run/udev", Fstype: "ext4"}, false},
	} {
		if got := isOTAReadOnlyHostRuntimeDir(tc.source, tc.resolved, tc.writable, tc.mount); got != tc.allowed {
			t.Errorf("source %q resolves to %q (writable=%t) on %+v: got %t, want %t",
				tc.source, tc.resolved, tc.writable, tc.mount, got, tc.allowed)
		}
	}
}
