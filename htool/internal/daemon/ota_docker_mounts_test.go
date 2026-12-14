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
