package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

func TestFactoryResetMountBoundaries(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "apps")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	root := resetMount{Target: "/", Source: "/dev/mmcblk0p5", Fstype: "ext4"}
	if err := resetPathSafe(path, []resetMount{root}, root, resetMount{}, false); err != nil {
		t.Fatal(err)
	}
	foreign := resetMount{Target: filepath.Join(path, "nested"), Source: "/dev/other", Fstype: "ext4"}
	if err := resetPathSafe(path, []resetMount{root, foreign}, root, resetMount{}, false); err == nil {
		t.Fatal("accepted a nested mount in the reset scope")
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := resetPathSafe(filepath.Join(link, "content"), []resetMount{root}, root, resetMount{}, false); err == nil {
		t.Fatal("accepted symlink parent")
	}
}

func TestResetJournalBlocksFirstBoot(t *testing.T) {
	reset := filepath.Join(t.TempDir(), resetFile)
	if err := os.WriteFile(reset, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	s := setup{resetPath: reset}
	if _, err := s.readState(); err == nil || !strings.Contains(err.Error(), "factory reset") {
		t.Fatalf("pending reset did not close setup: %v", err)
	}
}

func TestPartialRestorePlanNeverReplacesEntireDirectory(t *testing.T) {
	r := portable.Report{Manifest: portable.Manifest{Items: []portable.Item{
		{ID: "srv-data", Kind: "srv", Name: "sample", Status: "ready"},
		{ID: "ssd-data", Kind: "ssd-apps", Name: "legacy", Status: "ready"},
	}}, Issues: map[string]string{"srv-data": "incomplete"}}
	p := findRestorePlan(context.Background(), r)
	if p.Options[0].Action != "recover-files" || p.Options[0].Target != "" || p.Options[1].Action != "skip" {
		t.Fatalf("unsafe restore plan: %#v", p.Options)
	}
	revision := p.revision()
	p.Options[0].TargetIdentity = "changed"
	if revision == p.revision() {
		t.Fatal("restore revision missed the target change")
	}
}

func TestMaintenanceGrantIsBoundAndSingleUse(t *testing.T) {
	m, err := newMaintenance(filepath.Join(t.TempDir(), "maintenance"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := m.newGrant(maintenanceGrant{owner: "one", kind: "restore", job: "archive", revision: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.useGrant(key, "restore", "two"); ok {
		t.Fatal("wrong session accepted")
	}
	if _, ok := m.useGrant(key, "reset", "one"); ok {
		t.Fatal("wrong operation accepted")
	}
	if grant, ok := m.useGrant(key, "restore", "one"); !ok || grant.revision != "plan" {
		t.Fatal("valid grant was rejected")
	}
	if _, ok := m.useGrant(key, "restore", "one"); ok {
		t.Fatal("grant was replayed")
	}
}

func TestMaintenanceMountBoundary(t *testing.T) {
	root := resetMount{Target: "/", Source: "/dev/mmcblk0p5", Fstype: "ext4"}
	mounts := []resetMount{
		root,
		{Target: "/srv/external", Source: "/dev/nvme0n1p1", Fstype: "ext4"},
		{Target: "/home/user/nested", Source: "/dev/mmcblk0p5[/srv]", Fstype: "ext4"},
	}
	for _, path := range []string{"/srv", "/srv/external/data", "/home/user"} {
		if err := maintenancePathMount(path, mounts); err == nil {
			t.Fatalf("unexpectedly accepted %s", path)
		}
	}
	for _, path := range []string{"/srv/local", "/home/user2", "/var/lib/docker/volumes/project/_data"} {
		if err := maintenancePathMount(path, mounts); err != nil {
			t.Fatalf("unexpectedly rejected %s: %v", path, err)
		}
	}
}

func TestManagedUserdataAppPaths(t *testing.T) {
	for _, path := range []string{userdataHardware, userdataSrv, userdataPanel + "/apps", userdataPanel + "/docker/compose"} {
		if !managedUserdataApp(path) {
			t.Errorf("managed path ignored: %s", path)
		}
	}
	for _, path := range []string{"/userdata/external", userdataPanel, userdataPanel + "/apps/unknown", "/userdata/.houzzkit-identity/accounts"} {
		if managedUserdataApp(path) {
			t.Errorf("unknown or private path accepted: %s", path)
		}
	}
}

func TestFactoryResetPanelCleanupIsLimitedToManagedInstallation(t *testing.T) {
	regular := managedFactoryPaths(false)
	managed := managedFactoryPaths(true)
	for _, path := range []string{
		userdataPanel, "/etc/1panel", "/usr/bin/1panel", "/usr/local/bin/1pctl",
		"/etc/systemd/system/1panel-core.service",
	} {
		if slices.Contains(regular, path) || !slices.Contains(managed, path) {
			t.Fatalf("unexpected managed 1Panel scope for %s", path)
		}
	}
	for _, path := range []string{"/opt/1panel", "/usr/local/bin/lang", "/usr/bin/docker", "/etc/systemd/system/1panel-core.service.d/50-userdata-identity.conf"} {
		if slices.Contains(managed, path) {
			t.Fatalf("reset would delete a shared or firmware-managed path: %s", path)
		}
	}
	link := filepath.Join(t.TempDir(), "1panel")
	if err := os.Symlink("/other/application", link); err != nil {
		t.Fatal(err)
	}
	if err := validateFactoryPanelLink(link, "/usr/local/bin/1panel-core"); err == nil {
		t.Fatal("accepted a custom program alias")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := validateFactoryPanelLink(link, "/usr/local/bin/1panel-core"); err != nil {
		t.Fatalf("partial reset could not resume after unlinking the alias: %v", err)
	}
}

func TestSharedDirectoryDataRequiresMatchingBackingFilesystem(t *testing.T) {
	root := resetMount{Target: "/", Source: "/dev/mmcblk0p8[/deployments/7]", Fstype: "ext4", FSRoot: "/deployments/7"}
	data := resetMount{Target: "/userdata", Source: "/dev/mmcblk0p8[/userdata]", Fstype: "ext4", FSRoot: "/userdata"}
	if !sharedDirectoryData(root, data) {
		t.Fatal("expected the shared userdata bind mount")
	}
	data.Source = "/dev/mmcblk0p9[/userdata]"
	if sharedDirectoryData(root, data) {
		t.Fatal("accepted a different block device")
	}
	data.Source, data.FSRoot = "/dev/mmcblk0p8[/other]", "/other"
	if sharedDirectoryData(root, data) {
		t.Fatal("accepted a different shared directory")
	}
}

func TestFactoryPreviewOmitsOnlyKnownStaleSSDBinds(t *testing.T) {
	state := ssdMigration{ID: "migration", State: "active"}
	session := ssdMountSession{MountID: "42", Device: "259:1", DiskSeq: 7}
	base := resetMount{Target: "/userdata", Source: "/dev/mmcblk0p6[/userdata]", FSRoot: "/userdata", Fstype: "ext4"}
	mount := resetMount{Target: ssdStorePath("docker"), Source: "/dev/nvme0n1p1[/data]",
		FSRoot: state.expectedRoot("docker"), Fstype: "ext4", Options: "ro"}
	host := ssdMount{Target: mount.Target, Source: mount.Source, FSRoot: mount.FSRoot, FSType: mount.Fstype,
		DevNumber: session.Device, VFSOptions: "ro,nodev,nosuid"}
	input := []resetMount{base, mount}
	actual, err := excludeFactorySSDBinds(state, input, []ssdMount{host}, session)
	if err != nil || len(actual) != 1 || actual[0] != base || input[1] != mount {
		t.Fatalf("failed to isolate the stale SSD bind: %v, %v", actual, err)
	}
	host.DevNumber = "259:2"
	if _, err := excludeFactorySSDBinds(state, input, []ssdMount{host}, session); err == nil {
		t.Fatal("ignored an unrecognized mount")
	}
}
