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

func TestDockerOTALoggingMergesUserChangesWithCandidateDefaults(t *testing.T) {
	base := map[string]any{"data-root": managedDockerRoot, "log-driver": "json-file",
		"log-opts": map[string]any{"max-size": "10m", "max-file": "3"}}
	current := maps.Clone(base)
	options := map[string]any{"max-size": "25m"}
	current["log-opts"] = options
	candidate := maps.Clone(base)
	candidateOptions := map[string]any{"max-size": "20m", "max-file": "5"}
	candidate["log-opts"] = candidateOptions

	delta, repairs, err := planDockerSettings(base, current)
	if err != nil || !reflect.DeepEqual(repairs, []string{"log-opts"}) {
		t.Fatalf("Docker logging repair = %v, %v", repairs, err)
	}
	merged, err := mergeDockerOTASettings(candidate, delta)
	want := map[string]any{"max-size": "25m", "max-file": "5"}
	if err != nil || !reflect.DeepEqual(merged["log-opts"], want) {
		t.Fatalf("candidate logging = %#v, %v", merged["log-opts"], err)
	}
	if len(options) != 1 || candidateOptions["max-size"] != "20m" {
		t.Fatal("merging mutated either configuration")
	}

	options["max-size"] = "10m"
	delta, _, err = planDockerSettings(base, current)
	if err != nil || len(delta) != 0 {
		t.Fatalf("old default carried into candidate: %#v, %v", delta, err)
	}
	options["max-size"] = 25
	if _, _, err := planDockerSettings(base, current); err == nil {
		t.Fatal("accepted a non-string log option")
	}
}
