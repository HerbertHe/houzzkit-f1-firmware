package daemon

import "testing"

func TestManagedOTACopyRequiresApplicationRelativePath(t *testing.T) {
	for _, tc := range []struct {
		path string
		ok   bool
	}{
		{"var/lib/docker", true}, {"srv/compose/app", true}, {"opt/app", true},
		{"../opt/app", false}, {"opt/../home", false}, {"/opt/app", false},
		{"opt", false}, {"etc/ssh", false}, {"root/.ssh", false},
	} {
		if got := copyOTARetainedPath(tc.path); got != tc.ok {
			t.Errorf("%q: got %v; wanted %v", tc.path, got, tc.ok)
		}
	}
}

func TestOnlyRegisteredAppsSubtreeUsesVerifiedTopLevelSSDMount(t *testing.T) {
	userdata := resetMount{Target: "/userdata", Fstype: "ext4"}
	ssd := resetMount{Target: "/mnt/ssd", Fstype: "ext4"}
	if !otaProtectedMount("/mnt/ssd/apps/app", ssd, userdata, []resetMount{ssd}) {
		t.Fatal("registered app subtree was rejected")
	}
	for _, path := range []string{"/mnt/ssd", "/mnt/ssd/app", "/mnt/ssd/apps-other"} {
		if otaProtectedMount(path, ssd, userdata, []resetMount{ssd}) {
			t.Errorf("accepted %s", path)
		}
	}
	if otaProtectedMount("/mnt/ssd/apps/app", ssd, userdata, nil) {
		t.Fatal("unregistered mount accepted")
	}
}
