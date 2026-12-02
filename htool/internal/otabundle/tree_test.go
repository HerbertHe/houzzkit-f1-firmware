package otabundle

import (
	"archive/tar"
	"bytes"
	"strings"
	"testing"
)

func testTree(t *testing.T, entries ...tar.Header) []byte {
	t.Helper()
	var out bytes.Buffer
	writer := tar.NewWriter(&out)
	for _, entry := range entries {
		if err := writer.WriteHeader(&entry); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(bytes.Repeat([]byte{'x'}, int(entry.Size))); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestDirectoryTreeValidation(t *testing.T) {
	base := []tar.Header{{Name: "./", Typeflag: tar.TypeDir}, {Name: "./usr/", Typeflag: tar.TypeDir},
		{Name: "./usr/bin", Typeflag: tar.TypeReg, Size: 10}, {Name: "./bin", Typeflag: tar.TypeSymlink, Linkname: "/usr"},
		{Name: "./hard", Typeflag: tar.TypeLink, Linkname: "./usr/bin"}}
	sample := testTree(t, base...)
	if err := CheckTree(bytes.NewReader(append(sample, make([]byte, 512)...)), uint64(len(base)), false); err != nil {
		t.Fatal(err)
	}
	for _, unsafe := range []tar.Header{
		{Name: "./bin/escape", Typeflag: tar.TypeReg},
		{Name: "../escape", Typeflag: tar.TypeReg},
		{Name: "unsafe-link", Typeflag: tar.TypeLink, Linkname: "../escape"},
		{Name: "device", Typeflag: tar.TypeChar},
	} {
		if err := CheckTree(bytes.NewReader(testTree(t, append(base, unsafe)...)), uint64(len(base)+1), false); err == nil {
			t.Fatalf("accepted malformed entry %s", unsafe.Name)
		}
	}
	if err := CheckTree(bytes.NewReader(append(sample, 'x')), uint64(len(base)), false); err == nil {
		t.Fatal("accepted trailing nonzero data")
	}
}

func TestDirectoryCapacityAccountsOnlyForCandidate(t *testing.T) {
	sum := strings.Repeat("1", 64)
	m := Manifest{Format: 2, Purpose: "directory-ota", Board: "houzzkit-force1", Architecture: "arm64",
		Flavor: "ubuntu", Version: "houzzkit-firmware-ubuntu-2026_12_01", SourceCommit: sum[:40],
		Layout: DirectoryLayout, ReleaseSequence: 2, MinimumRecovery: 2, RecoveryProtocol: 2, ControlProtocol: 2,
		DataSchema: 2, WorkspaceVersion: 1, WorkspaceOverhead: WorkspaceBytes, WorkspaceMinInodes: WorkspaceInodes,
		DownloadBytes: 100, DownloadSHA256: sum, Assets: []File{{Name: SingleAsset, Bytes: 100, SHA256: sum}},
		Boot: File{Name: "boot.tar", Bytes: 50, SHA256: sum}, Rootfs: File{Name: "rootfs.tar", Bytes: 500, SHA256: sum},
		DeploymentBytes: 512, DeploymentInodes: 7}
	device := Device{Board: m.Board, Architecture: m.Architecture, Flavor: m.Flavor, Layout: m.Layout,
		RecoveryVersion: 2, RecoveryProtocol: 2, ControlProtocol: 2, DataSchema: 2, ConfirmedSequence: m.ReleaseSequence}
	if err := m.CheckCompatibility(device); err == nil {
		t.Fatal("normal OTA accepted a reinstall")
	}
	if err := m.CheckRecoveryCompatibility(device); err != nil {
		t.Fatalf("Recovery rejected a same-version package: %v", err)
	}
	device.ConfirmedSequence++
	if err := m.CheckRecoveryCompatibility(device); err == nil {
		t.Fatal("Recovery accepted a downgrade")
	}
	c := Capacity{BootBytes: 50, FreeBytes: WorkspaceBytes + 700, FreeInodes: WorkspaceInodes + 7, ReserveBytes: 80}
	required, err := m.Preflight(c)
	if err != nil || required != WorkspaceBytes+612 {
		t.Fatalf("required=%d err=%v", required, err)
	}
	c.FreeInodes--
	if _, err := m.Preflight(c); err == nil {
		t.Fatal("accepted insufficient deployment inodes")
	}
	c.FreeInodes++
	c.BootBytes--
	if _, err := m.Preflight(c); err == nil {
		t.Fatal("accepted insufficient space for boot assets")
	}
}
