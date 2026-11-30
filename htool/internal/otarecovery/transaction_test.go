package otarecovery

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
)

func TestInterruptedRecoveryRestoresBothPartitions(t *testing.T) {
	old := [2][]byte{[]byte("original boot"), []byte("original rootfs")}
	next := [2][]byte{[]byte("new boot"), []byte("new root")}
	targets, dir := fixtureTargets(t, old), t.TempDir()
	manifest, archive := fixturePayload(t, next)
	state := State{Phase: Ready}
	commit := func(next State) error {
		state = next
		return nil
	}
	fault := errors.New("simulated interruption after updating boot")
	err := Run(state, dir, targets, manifest, func(dst [2]io.Writer) error {
		if dst[0] == nil {
			return otabundle.VerifyExpanded(bytes.NewReader(archive), manifest)
		}
		if state.Phase != Writing {
			t.Fatal("boot control did not force Recovery before writing")
		}
		if _, err := dst[0].Write(next[0]); err != nil {
			return err
		}
		return fault
	}, fixtureIdentity(), commit)
	if !errors.Is(err, fault) || state.Phase != Writing {
		t.Fatalf("interrupted write returned %v, phase %s", err, state.Phase)
	}
	if err := Run(state, dir, targets, manifest, nil, Identity{}, commit); err != nil || state.Phase != Restored {
		t.Fatalf("rollback returned %v, phase %s", err, state.Phase)
	}
	for i, p := range targets {
		b := make([]byte, len(old[i]))
		if _, err := p.Device.ReadAt(b, 0); err != nil || !bytes.Equal(b, old[i]) {
			t.Fatalf("partition %d was not restored: %q, %v", i, b, err)
		}
	}
}

func TestRecoveryRefusesWriteWithoutBootCommit(t *testing.T) {
	old := [2][]byte{[]byte("boot data"), []byte("root data")}
	targets, dir := fixtureTargets(t, old), t.TempDir()
	manifest, archive := fixturePayload(t, [2][]byte{[]byte("boot"), []byte("root")})
	fault := errors.New("boot record could not be confirmed")
	err := Run(State{Phase: Ready}, dir, targets, manifest,
		func(dst [2]io.Writer) error {
			if dst[0] != nil {
				t.Fatal("started writing without a durable boot record")
			}
			return otabundle.WriteExpanded(bytes.NewReader(archive), manifest, dst)
		},
		fixtureIdentity(), func(State) error { return fault },
	)
	if !errors.Is(err, fault) {
		t.Fatalf("expected boot-control error, got %v", err)
	}
}

func TestRecoveryOnlyMarksTrialAfterInstallingBothImages(t *testing.T) {
	old := [2][]byte{[]byte("original boot"), []byte("original root")}
	next := [2][]byte{[]byte("boot"), []byte("root")}
	targets, dir := fixtureTargets(t, old), t.TempDir()
	manifest, archive := fixturePayload(t, next)
	var phases []Phase
	replayed := false
	identity := fixtureIdentity()
	identity.Restore = func() error {
		replayed = true
		return nil
	}
	err := Run(State{Phase: Ready}, dir, targets, manifest,
		func(dst [2]io.Writer) error { return otabundle.WriteExpanded(bytes.NewReader(archive), manifest, dst) },
		identity, func(s State) error {
			phases = append(phases, s.Phase)
			if s.Phase == Trial {
				if !replayed {
					t.Fatal("trial registered before restoring device identity")
				}
				for i, p := range targets {
					actual := make([]byte, len(next[i]))
					if _, err := p.Device.ReadAt(actual, 0); err != nil || !bytes.Equal(actual, next[i]) {
						t.Fatalf("trial recorded before partition %d read-back", i)
					}
				}
			}
			return nil
		})
	if err != nil || len(phases) != 2 || phases[0] != Writing || phases[1] != Trial {
		t.Fatalf("install returned %v, phases %v", err, phases)
	}
}

func TestFailedIdentityRestoreDoesNotPermitTrial(t *testing.T) {
	old := [2][]byte{[]byte("old boot"), []byte("old root")}
	targets, dir := fixtureTargets(t, old), t.TempDir()
	manifest, archive := fixturePayload(t, [2][]byte{[]byte("boot"), []byte("root")})
	state := State{Phase: Ready}
	commit := func(s State) error {
		state = s
		return nil
	}
	identity := fixtureIdentity()
	failure := errors.New("account UID conflict")
	identity.Restore = func() error { return failure }
	err := Run(state, dir, targets, manifest, func(dst [2]io.Writer) error {
		return otabundle.WriteExpanded(bytes.NewReader(archive), manifest, dst)
	}, identity, commit)
	if !errors.Is(err, failure) || state.Phase != Writing {
		t.Fatalf("identity failure returned %v, phase %s", err, state.Phase)
	}
	if err := Run(state, dir, targets, manifest, nil, Identity{}, commit); err != nil || state.Phase != Restored {
		t.Fatalf("rollback returned %v, phase %s", err, state.Phase)
	}
}

func fixtureIdentity() Identity {
	return Identity{Capture: func() error { return nil }, Restore: func() error { return nil }}
}

func fixtureTargets(t *testing.T, data [2][]byte) [2]Partition {
	t.Helper()
	dir := t.TempDir()
	var partitions [2]Partition
	for i, name := range []string{"boot", "rootfs"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data[i], 0600); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		partitions[i] = Partition{Device: f, Bytes: uint64(len(data[i]))}
	}
	return partitions
}

func fixturePayload(t *testing.T, data [2][]byte) (otabundle.Manifest, []byte) {
	t.Helper()
	var stream bytes.Buffer
	archive := tar.NewWriter(&stream)
	var images [2]otabundle.File
	for i, name := range []string{"boot.img", "rootfs.img"} {
		file := data[i]
		hash := sha256.Sum256(file)
		images[i] = otabundle.File{Name: name, Bytes: uint64(len(file)), SHA256: hex.EncodeToString(hash[:])}
		if err := archive.WriteHeader(&tar.Header{Name: name, Size: int64(len(file)), Mode: 0600, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write(file); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(stream.Bytes())
	s := hex.EncodeToString(hash[:])
	return otabundle.Manifest{
		Format: 1, Purpose: "recovery-ota", Board: "houzzkit-force1", Architecture: "arm64", Flavor: "ubuntu",
		Version: "houzzkit-firmware-ubuntu-2026_11_30", SourceCommit: strings.Repeat("a", 40), Layout: "fixed-test-layout",
		MinimumRecovery: 1, RecoveryProtocol: 1, ControlProtocol: 1, DataSchema: 1, ReleaseSequence: 2,
		WorkspaceVersion: 1, WorkspaceOverhead: otabundle.WorkspaceBytes, WorkspaceMinInodes: otabundle.WorkspaceInodes,
		Assets: []otabundle.File{{Name: otabundle.SingleAsset, Bytes: uint64(stream.Len()), SHA256: s}},
		Boot:   images[0], Rootfs: images[1], DownloadBytes: uint64(stream.Len()), DownloadSHA256: s,
	}, stream.Bytes()
}
