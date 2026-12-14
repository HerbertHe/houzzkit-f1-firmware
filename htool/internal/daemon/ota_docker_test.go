package daemon

import (
	"maps"
	"reflect"
	"testing"
)

func TestDockerOTAMigratesOnlySupportedChanges(t *testing.T) {
	defaults := map[string]any{"data-root": "/userdata/docker", "log-driver": "json-file", "dns": []any{"192.0.2.1"}}
	current := maps.Clone(defaults)
	delete(current, "dns")
	current["registry-mirrors"] = []any{"https://mirror.example.test"}
	delta, err := dockerSettingsDelta(defaults, current)
	want := map[string]any{"dns": nil, "registry-mirrors": current["registry-mirrors"]}
	if err != nil || !reflect.DeepEqual(delta, want) {
		t.Fatalf("Docker OTA delta = %#v, %v", delta, err)
	}
	current["storage-driver"] = "vfs"
	if _, err := dockerSettingsDelta(defaults, current); err == nil {
		t.Fatal("OTA accepted a custom storage driver")
	}
	delete(current, "storage-driver")
	current["data-root"] = "/srv/docker"
	if _, err := dockerSettingsDelta(defaults, current); err == nil {
		t.Fatal("OTA accepted a different data directory")
	}
}
