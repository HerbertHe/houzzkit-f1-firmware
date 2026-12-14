package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeOTATestAccounts(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOTAAccountCaptureAndRestoreUsesLatestPasswords(t *testing.T) {
	old, target := t.TempDir(), t.TempDir()
	writeOTATestAccounts(t, old, map[string]string{
		"passwd":  "root:x:0:0:root:/root:/bin/bash\nowner:x:1000:1000::/userdata/home/owner:/bin/bash\nrestored:x:1001:1001::/userdata/home/restored:/bin/bash\n",
		"shadow":  "root:$new-root:1:0:99999:7:::\nowner:$new-user:1:0:99999:7:::\nrestored:!:1:0:99999:7:::\n",
		"group":   "root:x:0:\ndialout:x:20:owner,restored\nowner:x:1000:\nrestored:x:1001:\n",
		"gshadow": "root:*::\ndialout:*::owner,restored\nowner:!::\nrestored:!::\n",
	})
	writeOTATestAccounts(t, target, map[string]string{
		"passwd":  "root:x:0:0:root:/root:/bin/bash\n_htool:x:998:998::/nonexistent:/usr/sbin/nologin\n",
		"shadow":  "root:!:1:0:99999:7:::\n_htool:!:1:0:99999:7:::\n",
		"group":   "root:x:0:\ndialout:x:20:another\n",
		"gshadow": "root:*::\ndialout:*::another\n",
	})
	checkpoint := filepath.Join(t.TempDir(), "accounts.json")
	if err := captureSetupAccounts(old, checkpoint, "owner"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(checkpoint)
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Fatalf("checkpoint is not private: %v", err)
	}
	raw, err := os.ReadFile(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	var record otaAccountCheckpoint
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	merged, err := mergeOTAAccounts(target, record)
	if err != nil {
		t.Fatal(err)
	}
	for name, expected := range map[string][]string{
		"shadow": {"root:$new-root:", "owner:$new-user:", "restored:!:", "_htool:!:"},
		"passwd": {"owner:x:1000:1000::/userdata/home/owner:", "_htool:x:998:998:"},
		"group":  {"dialout:x:20:another,owner,restored"},
	} {
		for _, line := range expected {
			if !strings.Contains(string(merged[name]), line) {
				t.Fatalf("%s is missing required fixture data", name)
			}
		}
	}
	files := make(map[string]string)
	for name, contents := range merged {
		files[name] = string(contents)
	}
	writeOTATestAccounts(t, target, files)
	again, err := mergeOTAAccounts(target, record)
	if err != nil || string(again["group"]) != files["group"] {
		t.Fatalf("offline identity merge is not idempotent: %v", err)
	}
	files["passwd"] += "another:x:1000:1001::/home/another:/bin/bash\n"
	writeOTATestAccounts(t, target, files)
	if _, err := mergeOTAAccounts(target, record); err == nil || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("numeric collision was not rejected: %v", err)
	}
}

func TestOTAMachineIDValidation(t *testing.T) {
	if !validMachineID([]byte(strings.Repeat("a", 32)+"\n")) ||
		validMachineID([]byte(strings.Repeat("0", 32)+"\n")) ||
		validMachineID([]byte(strings.Repeat("a", 32))) {
		t.Fatal("invalid machine ID validation")
	}
}
