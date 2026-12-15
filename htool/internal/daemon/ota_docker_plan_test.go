package daemon

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPlanDockerSettingsRepairsMissingLoggingOnlyInCandidate(t *testing.T) {
	defaults := map[string]any{"data-root": managedDockerRoot, "log-driver": "json-file", "log-opts": map[string]any{"max-size": "10m"}}
	current := map[string]any{"data-root": managedDockerRoot, "registry-mirrors": []any{"https://mirror.example.test"}}
	delta, repaired, err := planDockerSettings(defaults, current)
	if err != nil || !reflect.DeepEqual(repaired, []string{"log-driver", "log-opts"}) ||
		!reflect.DeepEqual(delta, map[string]any{"registry-mirrors": current["registry-mirrors"]}) {
		t.Fatalf("plan: %+v %+v %v", delta, repaired, err)
	}
	candidate := map[string]any{"data-root": managedDockerRoot, "log-driver": "json-file", "log-opts": map[string]any{"max-size": "20m"}}
	merged, err := mergeDockerOTASettings(candidate, delta)
	if err != nil || !reflect.DeepEqual(merged["log-opts"], candidate["log-opts"]) || !reflect.DeepEqual(merged["registry-mirrors"], current["registry-mirrors"]) {
		t.Fatalf("candidate merge: %+v %v", merged, err)
	}
	if len(candidate) != 3 || len(current) != 2 {
		t.Fatal("planning or merging mutated an input")
	}
	current["log-driver"] = "local"
	if _, _, err := planDockerSettings(defaults, current); err == nil {
		t.Fatal("replaced an explicitly set log driver")
	}
	if _, err := mergeDockerOTASettings(candidate, map[string]any{"data-root": "/var/lib/docker"}); err == nil {
		t.Fatal("accepted a storage change from a replay checkpoint")
	}
}

func TestOTAComposeInventoryFindsDependenciesWithoutExpandingSecrets(t *testing.T) {
	base := t.TempDir()
	main := filepath.Join(base, "compose.yaml")
	manifest := `
include:
  - path: child/compose.yaml
services:
  app:
    env_file:
      - .env
      - path: optional.env
        required: false
    build:
      context: ./src
      dockerfile: Containerfile
    volumes:
      - /run/dbus:/run/dbus:ro
      - ${PRIVATE_VALUE}:/custom
configs:
  settings: {file: ./settings.ini}
secrets:
  password: {file: ./secret.txt}
`
	if err := os.Mkdir(filepath.Join(base, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		main: manifest, filepath.Join(base, ".env"): "PRIVATE_VALUE=this-must-not-be-reported\n",
		filepath.Join(base, "child", "compose.yaml"): "include: ../compose.yaml\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	paths := map[string]bool{}
	var reported []otaDockerData
	scanner := newOTAComposeScan(context.Background(), func(_ string, path string, writable, runtime bool) bool {
		paths[path] = true
		if path == "/run/dbus" && (writable || !runtime) {
			t.Fatal("read-only D-Bus bind lost its runtime classification")
		}
		return true
	}, func(item otaDockerData) { reported = append(reported, item) })
	scanner.scan("project", main, base)
	for _, path := range []string{main, filepath.Join(base, ".env"), filepath.Join(base, "src", "Containerfile"),
		filepath.Join(base, "settings.ini"), filepath.Join(base, "secret.txt"), filepath.Join(base, "child", "compose.yaml"), "/run/dbus"} {
		if !paths[path] {
			t.Errorf("missing dependency %s", path)
		}
	}
	if paths[filepath.Join(base, "optional.env")] || len(scanner.seen) != 2 {
		t.Fatalf("optional file or cycle handled incorrectly: %+v", paths)
	}
	if len(reported) != 1 || reported[0].State != "review" || strings.Contains(reported[0].Detail, "PRIVATE_VALUE") {
		t.Fatalf("unresolved input was not safely reported: %+v", reported)
	}
}

func TestOTADockerPlanRetainsFindingsWhenTruncated(t *testing.T) {
	var plan otaDockerRepairPlan
	for i := 0; i < maxOTADataRows; i++ {
		plan.add(otaDockerData{State: "protected"})
	}
	plan.add(otaDockerData{Name: "needs review", State: "review"})
	if !plan.Truncated || plan.ReviewCount != 1 || len(plan.Items) != maxOTADataRows || plan.Items[maxOTADataRows-1].Name != "needs review" {
		t.Fatalf("findings not retained: %+v", plan)
	}
}
