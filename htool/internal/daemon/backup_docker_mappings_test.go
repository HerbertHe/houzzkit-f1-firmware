package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

func TestBackupDockerMappingsArchiveIncludesComposeRestoreOverlay(t *testing.T) {
	const volume = "89b00a11"
	mappings := []backupContainerMapping{
		{Container: "app-1", Project: "house", Service: "app", Mounts: []backupDockerMount{
			{Type: "volume", Name: volume, Destination: "/config", VolumeSubpath: "ha", VolumeNoCopy: true},
			{Type: "bind", Source: otaAppsSSDPath + "/ha", Destination: "/data", Archived: true, ReadOnly: true},
			{Type: "bind", Source: "/elsewhere", Destination: "/extra"},
			{Type: "volume", Name: "missing", Destination: "/unbacked"},
		}},
		{Container: "workers-1", Project: "scaled", Service: "workers", Mounts: []backupDockerMount{
			{Type: "volume", Name: volume, Destination: "/data"},
		}},
		{Container: "workers-2", Project: "scaled", Service: "workers", Mounts: []backupDockerMount{
			{Type: "volume", Name: "another", Destination: "/data"},
		}},
	}
	source := dockerMappingSource(mappings, []dockerVolume{{Name: volume, Driver: "local"}}, []backupSource{
		payloadSource("volume", volume, nil),
	})
	manifest := portable.Manifest{Version: portable.Version, Created: time.Now(), Kind: "backup", Items: []portable.Item{source.Item}}
	var archive bytes.Buffer
	writer, err := portable.NewWriter(&archive, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := copySource(context.Background(), writer, source); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := portable.Read(&archive, nil); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Overrides []backupComposeOverride `json:"composeOverrides"`
	}
	if err := json.Unmarshal(source.files["docker-mappings.json"], &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Overrides) != 2 || report.Overrides[1].Project != "scaled" || report.Overrides[1].File != "" ||
		len(report.Overrides[1].ReviewServices) != 1 || report.Overrides[1].ReviewServices[0] != "workers" {
		t.Fatalf("different replica mappings must be reviewed: %+v", report)
	}
	var overlay struct {
		Services map[string]backupComposeService
		Volumes  map[string]backupComposeExternalVolume
	}
	if err := json.Unmarshal(source.files[report.Overrides[0].File], &overlay); err != nil {
		t.Fatal(err)
	}
	mounts := overlay.Services["app"].Volumes
	if len(overlay.Services) != 1 || len(mounts) != 4 ||
		overlay.Volumes[mounts[0].Source].Name != volume || !overlay.Volumes[mounts[0].Source].External ||
		mounts[0].Volume.Subpath != "ha" || !mounts[0].Volume.NoCopy ||
		mounts[1].Bind == nil || mounts[1].Bind.CreateHostPath || !mounts[1].ReadOnly ||
		mounts[2].Source != "/elsewhere" || mounts[2].Bind == nil || mounts[2].Bind.CreateHostPath ||
		overlay.Volumes[mounts[3].Source].Name != "missing" || !overlay.Volumes[mounts[3].Source].External {
		t.Fatalf("unexpected recovery overlay: %+v", overlay)
	}
}

func TestInterruptedSSDRestoreKeepsJournalWhenDiskIsMissing(t *testing.T) {
	state := t.TempDir()
	stage := filepath.Join(state, "staged")
	if err := os.WriteFile(stage, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(state, "restore-transaction.json")
	tx := restoreTransaction{Changes: []restoreChange{
		{Target: otaAppsSSDPath, Stage: stage, StorageIdentity: "missing-disk"},
	}}
	if err := saveTransaction(journal, tx); err != nil {
		t.Fatal(err)
	}
	if err := recoverRestoreTransaction(journal, nil); err == nil {
		t.Fatal("restore recovery accepted an unverifiable SSD")
	}
	for _, path := range []string{journal, stage} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
}
