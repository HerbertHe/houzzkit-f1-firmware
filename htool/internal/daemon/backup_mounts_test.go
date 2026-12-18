package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

func TestBackupAndPauseRecognizeHostBindAliases(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, alias, other := filepath.Join(root, "srv"), filepath.Join(root, "mnt", "alias"), filepath.Join(root, "mnt", "other")
	shadow := filepath.Join(data, "shadow")
	for _, path := range []string{data, alias, other, shadow} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	mounts := []resetMount{
		{Target: root, Device: "179:5", FSRoot: "/deployments/4", Fstype: "ext4"},
		{Target: alias, Device: "179:5", FSRoot: "/deployments/4/srv/project", Fstype: "ext4"},
		{Target: other, Device: "259:1", FSRoot: "/deployments/4/srv/project", Fstype: "ext4"},
		{Target: shadow, Device: "259:1", FSRoot: "/", Fstype: "ext4"},
	}
	sources := []backupSource{pathSource("srv", "business files", data)}
	for _, tc := range []struct {
		path    string
		covered bool
	}{
		{alias, true},
		{other, false},
		{shadow, false},
	} {
		covered, aliasPreserved := backupDockerPathCoverage(tc.path, tc.path, sources, mounts)
		if covered != tc.covered || aliasPreserved {
			t.Errorf("%s coverage = %t, alias present = %t", tc.path, covered, aliasPreserved)
		}
	}

	var containers []runningContainer
	payload, err := json.Marshal([]map[string]any{
		{"Id": "related", "Mounts": []map[string]string{{"Source": alias}}},
		{"Id": "unrelated", "Mounts": []map[string]string{{"Source": other}}},
		{"Id": "recursive", "Mounts": []map[string]string{{"Source": filepath.Dir(alias)}}},
	})
	if err != nil || json.Unmarshal(payload, &containers) != nil {
		t.Fatalf("invalid test container metadata: %v", err)
	}
	stopped, err := containersToStop(containers, sources, mounts)
	if err != nil || len(stopped) != 2 || stopped[0] != "related" || stopped[1] != "recursive" {
		t.Fatalf("stop list = %v, %v", stopped, err)
	}
}

func TestBackupMountRelationDoesNotConfuseSameNamedTemporaryFilesystems(t *testing.T) {
	mounts := []resetMount{
		{Target: "/data", Device: "0:27", FSRoot: "/", Fstype: "tmpfs"},
		{Target: "/other", Device: "0:28", FSRoot: "/", Fstype: "tmpfs"},
	}
	sources := []backupSource{{Item: portable.Item{Status: "ready"}, path: "/data"}}
	containers := []runningContainer{{ID: "unrelated", Mounts: []struct{ Source string }{{Source: "/other/data"}}}}
	if stop, err := containersToStop(containers, sources, mounts); err != nil || len(stop) != 0 {
		t.Fatalf("unrelated filesystem selected for pause: %v, %v", stop, err)
	}
}
