package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

func TestBackupCompactsDiagnosticsWithoutLosingDataItems(t *testing.T) {
	spec := portable.Manifest{Version: portable.Version, Kind: "backup", Created: time.Now()}
	tests := []struct {
		name              string
		data, diagnostics int
		message           string
	}{
		{"item limit", 2, portable.MaxItems + 10, "需核对"},
		{"byte limit", 2, 4, strings.Repeat("x", portable.MaxManifest/2)},
		{"all slots used by data", portable.MaxItems, 1, "缺项"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var sources []backupSource
			for i := range tt.data {
				sources = append(sources, payloadSource("data", fmt.Sprint(i), nil))
			}
			for i := range tt.diagnostics {
				item := payloadSource("docker-binds", fmt.Sprint(i), nil)
				item.Status, item.Note = "unavailable", tt.message
				sources = append(sources, item)
			}
			m, err := backupManifestForSources(spec, sources)
			if err != nil {
				t.Fatal(err)
			}
			dataCount, details, summary := 0, 0, ""
			for _, item := range m.Items {
				switch item.Status {
				case "ready":
					dataCount++
				case "unavailable":
					if item.Kind == "docker-binds" {
						details++
					}
				}
				if strings.Contains(item.Note, "未逐项列出") {
					summary = item.Note
				}
			}
			if dataCount != tt.data || !strings.Contains(summary, fmt.Sprintf("另有 %d 条", tt.diagnostics-details)) {
				t.Fatalf("ready=%d, details=%d, summary=%q", dataCount, details, summary)
			}
			encoded, err := json.Marshal(m)
			if err != nil || len(encoded) > portable.MaxManifest || len(m.Items) > portable.MaxItems {
				t.Fatalf("manifest too large: %d bytes and %d items (%v)", len(encoded), len(m.Items), err)
			}
			var dest bytes.Buffer
			w, err := portable.NewWriter(&dest, m)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := portable.Read(&dest, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}
