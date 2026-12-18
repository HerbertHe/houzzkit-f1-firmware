package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCleanupInventoryTotalsExcludeProtectedAndUnknown(t *testing.T) {
	bytes := uint64(1024)
	plan := cleanupInventory{Totals: map[string]uint64{}}
	for _, item := range []cleanupItem{
		{State: "ready", Device: "emmc", Bytes: &bytes},
		{State: "review", Device: "emmc", Bytes: &bytes},
		{State: "protected", Device: "ssd", Bytes: &bytes},
		{State: "ready", Device: "ssd"},
		{State: "ready", Bytes: &bytes},
	} {
		plan.add(item)
	}
	if len(plan.Items) != 5 || plan.Totals["emmc"] != bytes || plan.Totals["ssd"] != 0 || len(plan.Totals) != 1 {
		t.Fatalf("incorrect cleanup totals: %+v", plan)
	}
}

func TestCleanupDockerUsageIsReadOnlyInventory(t *testing.T) {
	raw := []byte("{\"Type\":\"Images\",\"TotalCount\":\"2\",\"Active\":\"1\",\"Size\":\"1.25GB\",\"Reclaimable\":\"1GB (80%)\"}\n" +
		"{\"Type\":\"Containers\",\"TotalCount\":\"3\",\"Active\":\"1\",\"Size\":\"0B\"}\n" +
		"{\"Type\":\"Build Cache\",\"TotalCount\":\"1\",\"Size\":\"N/A\"}\n")
	rows, err := parseCleanupDockerUsage(raw)
	if err != nil || len(rows) != 3 {
		t.Fatalf("invalid Docker inventory: %+v, %v", rows, err)
	}
	if rows[0].Bytes == nil || *rows[0].Bytes != 1_250_000_000 ||
		rows[1].Detail != "3 项，其中 2 个未运行" || rows[2].Bytes != nil {
		t.Fatalf("incorrect Docker usage: %+v", rows)
	}
}

func TestRestoreCopyMountRejectsDirectAndAliasMounts(t *testing.T) {
	const copyPath = "/srv/.htool-old-example"
	base := resetMount{Target: "/", Source: "/dev/mmcblk0p7", Fstype: "ext4", FSRoot: "/deployments/9"}
	alias := resetMount{Target: "/mnt/live", Source: "/dev/mmcblk0p7[/deployments/9/srv/.htool-old-example/subdir]",
		Fstype: "ext4", FSRoot: "/deployments/9/srv/.htool-old-example/subdir"}
	nested := resetMount{Target: copyPath + "/subdir", Source: "/dev/sda1", Fstype: "ext4", FSRoot: "/"}
	if err := restoreCopyMount(copyPath, []resetMount{base}); err != nil {
		t.Fatalf("unmounted old copy rejected: %v", err)
	}
	for _, mount := range []resetMount{alias, nested} {
		if err := restoreCopyMount(copyPath, []resetMount{base, mount}); err == nil {
			t.Fatalf("accepted a copy referenced by %s", mount.Target)
		}
	}
	alias.Source = "/dev/mmcblk0p8[/deployments/9/srv/.htool-old-example/subdir]"
	if err := restoreCopyMount(copyPath, []resetMount{base, alias}); err != nil {
		t.Fatalf("confused a different partition with the old copy: %v", err)
	}
}

func TestRestoreDockerReferencesProtectsStoppedContainerSources(t *testing.T) {
	const old = "/userdata/houzzkit/srv/.htool-old-app"
	copies := []restoreCopy{{Path: old}}
	for configured, actual := range map[string]string{
		old:                   old,
		"/srv/restore-source": old + "/db",
		"/srv":                "/userdata/houzzkit/srv",
	} {
		if err := checkRestoreDockerReferences(copies, map[string]string{configured: actual}); err == nil {
			t.Fatalf("accepted Docker reference %q to %q", configured, actual)
		}
	}
	other := old + "-other"
	if err := checkRestoreDockerReferences(copies, map[string]string{other: other}); err != nil {
		t.Fatalf("unrelated path with matching prefix rejected: %v", err)
	}
}

func TestRestoreCleanupProtectsDormantComposeReferences(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	projects := filepath.Join(root, "compose")
	old := filepath.Join(root, ".htool-old-0123456789abcdef0123456789abcdef-srv")
	linked := filepath.Join(root, "linked-project")
	for _, path := range []string{projects, old, linked} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(projects, "compose.yaml")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func() error {
		return checkRestoreComposeReferences(context.Background(), []restoreCopy{{Path: old}}, func(scan *otaComposeScan) {
			scan.scanProjectTree(projects, 1)
		})
	}
	write(file, "services:\n  app:\n    volumes:\n      - "+old+":/data\n")
	if err := check(); err == nil {
		t.Fatal("a project at the root with no containers did not protect its bind source")
	}
	write(file, "services:\n  app:\n    volumes:\n      - ./unrelated:/data\n")
	if err := os.Symlink(linked, filepath.Join(projects, "linked-project")); err != nil {
		t.Fatal(err)
	}
	linkedFile := filepath.Join(linked, "compose.yaml")
	write(linkedFile, "services:\n  app:\n    volumes:\n      - "+old+"/db:/data\n")
	if err := check(); err == nil {
		t.Fatal("a discovered symlinked project did not protect its old data")
	}
	write(linkedFile, "services:\n  app:\n    volumes:\n      - ${DATA_PATH}:/data\n")
	if err := check(); err == nil {
		t.Fatal("an unresolved bind source allowed cleanup")
	}
	write(linkedFile, "services:\n  app:\n    volumes:\n      - ./new-data:/data\n")
	if err := check(); err != nil {
		t.Fatalf("unrelated projects blocked cleanup: %v", err)
	}
}

func TestDormantComposeRetainsOnlyCopyInOldDeployment(t *testing.T) {
	root := t.TempDir()
	path := "/opt/legacy/data"
	old := filepath.Join(root, "opt/legacy/data")
	if err := os.MkdirAll(old, 0700); err != nil {
		t.Fatal(err)
	}
	if got := retainedComposeSource(path, "", true, true, []string{root}); got != old {
		t.Fatalf("lost old deployment source: got %q, want %q", got, old)
	}
	if got := retainedComposeSource(path, "/userdata/data", true, false, []string{root}); got != "" {
		t.Fatalf("relocated source still blocked cleanup: %q", got)
	}
	if got := retainedComposeSource("/opt/missing", "", true, true, []string{root}); got != "" {
		t.Fatalf("missing source that also does not exist in old deployment blocked cleanup: %q", got)
	}
}
