package main

import (
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
)

func TestVerifyAssetsRequiresZstd(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	err := verifyAssets(t.TempDir(), otabundle.Manifest{})
	if err == nil || !strings.HasPrefix(err.Error(), "zstd is required to verify OTA packages") {
		t.Fatalf("expected missing decoder error, got %v", err)
	}
}

func TestPackVerifyAndPreflight(t *testing.T) {
	if _, err := exec.LookPath("zstd"); err != nil {
		t.Skip("zstd is needed for the packaging test")
	}
	dir := t.TempDir()
	boot, rootfs := filepath.Join(dir, "boot.img"), filepath.Join(dir, "rootfs.img")
	for _, path := range []string{boot, rootfs} {
		data := make([]byte, 256)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	m := otabundle.Manifest{
		Format: 1, Purpose: "recovery-ota", Board: "houzzkit-force1", Architecture: "arm64", Flavor: "ubuntu",
		Version: "houzzkit-firmware-ubuntu-2026_11_30", SourceCommit: strings.Repeat("a", 40),
		Layout: "test-recovery-layout", WorkspaceVersion: 1,
		WorkspaceOverhead: otabundle.WorkspaceBytes, WorkspaceMinInodes: otabundle.WorkspaceInodes,
	}
	m.MinimumRecovery, m.RecoveryProtocol, m.ControlProtocol, m.DataSchema, m.ReleaseSequence = 1, 1, 1, 1, 2
	release := filepath.Join(dir, "release")
	if err := pack(m, boot, rootfs, release, 128); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(release, manifestName))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := otabundle.Parse(raw)
	if err != nil || len(manifest.Assets) < 2 {
		t.Fatalf("expected split artifacts, got %v: %v", manifest.Assets, err)
	}
	if err := run([]string{"verify", "-dir", release}); err != nil {
		t.Fatal(err)
	}
	legacy := manifest
	legacy.Layout = "rockchip-gpt-single-rootfs-v1"
	if err := legacy.Validate(); err == nil {
		t.Fatal("single-rootfs factory layout was accepted for OTA")
	}
	device := otabundle.Device{
		Board: manifest.Board, Architecture: manifest.Architecture, Flavor: manifest.Flavor, Layout: manifest.Layout,
		RecoveryVersion: 1, RecoveryProtocol: 1, ControlProtocol: 1, DataSchema: 1, ConfirmedSequence: 1,
	}
	if err := manifest.CheckCompatibility(device); err != nil {
		t.Fatal(err)
	}
	device.ConfirmedSequence = manifest.ReleaseSequence
	if manifest.CheckCompatibility(device) == nil {
		t.Fatal("already confirmed release was accepted")
	}
	capacity := otabundle.Capacity{
		BootBytes: 512, RootfsBytes: 512, FreeInodes: manifest.WorkspaceMinInodes, ReserveBytes: 1024,
		FreeBytes: manifest.DownloadBytes + manifest.WorkspaceOverhead + 2048,
	}
	if _, err := manifest.Preflight(capacity); err != nil {
		t.Fatal(err)
	}
	noReserve := capacity
	noReserve.ReserveBytes = 0
	if _, err := manifest.Preflight(noReserve); err == nil {
		t.Fatal("accepted a preflight without a system reserve")
	}
	resumed := capacity
	resumed.FreeBytes -= manifest.Assets[0].Bytes
	if _, err := manifest.PreflightRemaining(resumed, manifest.Assets[0].Bytes); err != nil {
		t.Fatalf("validated part was counted twice: %v", err)
	}
	if _, err := manifest.PreflightRemaining(resumed, manifest.DownloadBytes+1); err == nil {
		t.Fatal("invalid resumed byte count was accepted")
	}
	capacity.FreeBytes--
	if _, err := manifest.Preflight(capacity); err == nil {
		t.Fatal("accepted a budget that would consume reserved space")
	}
	part := filepath.Join(release, manifest.Assets[0].Name)
	original, err := os.ReadFile(part)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part, make([]byte, int(manifest.Assets[0].Bytes)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyAssets(release, manifest); err == nil {
		t.Fatal("tampered part was accepted")
	}
	requests := 0
	client := &http.Client{Transport: otaTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		if !strings.HasSuffix(r.URL.Path, "/"+manifest.Assets[0].Name) {
			t.Fatalf("a good part was downloaded again: %s", r.URL)
		}
		return &http.Response{StatusCode: 200, ContentLength: int64(len(original)),
			Body: io.NopCloser(strings.NewReader(string(original)))}, nil
	})}
	if err := downloadAssets(context.Background(), client, release, manifest, func(uint64) error { return nil }, nil, nil); err != nil {
		t.Fatal(err)
	}
	if requests != 1 {
		t.Fatalf("expected only one replacement download, got %d", requests)
	}
}
