package otarecovery

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestBootControlCommitsAndReadsNewestCopy(t *testing.T) {
	data, err := InitialBootControl(10)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "control.img")
	if err := os.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	initial, err := ReadBootControl(f)
	if err != nil || initial.Phase != BootConfirmed {
		t.Fatalf("initial record: %+v, %v", initial, err)
	}
	ready := BootRecord{Generation: 2, Phase: BootReady, ConfirmedSequence: 10, TrialSequence: 11, ManifestSHA256: [32]byte{1}}
	if err := CommitBootControl(f, initial, ready); err != nil {
		t.Fatal(err)
	}
	actual, err := ReadBootControl(f)
	if err != nil || actual != ready {
		t.Fatalf("latest record: %+v, %v", actual, err)
	}
	if err := CommitBootControl(f, initial, ready); err == nil {
		t.Fatal("stale state allowed to overwrite control")
	}
	writing := ready
	writing.Generation++
	writing.Phase = BootWriting
	if err := CommitBootControl(f, ready, writing); err != nil {
		t.Fatal(err)
	}
	trial := writing
	trial.Generation++
	trial.Phase = BootTrial
	if err := CommitBootControl(f, writing, trial); err != nil {
		t.Fatal(err)
	}
	confirmed := BootRecord{Generation: trial.Generation + 1, Phase: BootConfirmed, ConfirmedSequence: trial.TrialSequence}
	if err := CommitBootControl(f, trial, confirmed); err == nil {
		t.Fatal("trial confirmed before U-Boot consumed it")
	}
	// U-Boot alternates slots and writes trial-used before trying the image.
	raw, err := (BootRecord{Generation: confirmed.Generation, Phase: BootTrialUsed, ConfirmedSequence: 10, TrialSequence: 11, ManifestSHA256: ready.ManifestSHA256}).encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(raw[:], 0); err != nil {
		t.Fatal(err)
	}
	used, err := ReadBootControl(f)
	if err != nil || used.Phase != BootTrialUsed {
		t.Fatalf("trial used: %+v, %v", used, err)
	}
	confirmed.Generation = used.Generation + 1
	if err := CommitBootControl(f, used, confirmed); err != nil {
		t.Fatal(err)
	}
}

func TestBootControlRejectsTornOrAmbiguousRecords(t *testing.T) {
	data, err := InitialBootControl(10)
	if err != nil {
		t.Fatal(err)
	}
	torn := append([]byte(nil), data...)
	torn[SecondControlOffset+20] ^= 1
	if _, err := ReadBootControl(bytes.NewReader(torn)); err == nil {
		t.Fatal("used a stale confirmed record when the other copy was invalid")
	}
	record, err := (BootRecord{Generation: 1, Phase: BootWriting, ConfirmedSequence: 10, TrialSequence: 11}).encode()
	if err != nil {
		t.Fatal(err)
	}
	copy(data[SecondControlOffset:], record[:])
	if _, err := ReadBootControl(bytes.NewReader(data)); err == nil {
		t.Fatal("accepted two different records with the same generation")
	}
}

func TestDamagedBootControlOnlyRecoversVerifiedRollback(t *testing.T) {
	for _, mode := range []string{"matching", "torn trial", "torn trial confirmation", "torn restored", "corrupt backup", "different task"} {
		t.Run(mode, func(t *testing.T) {
			old := [2][]byte{[]byte("old boot"), []byte("old rootfs")}
			targets := fixtureTargets(t, [2][]byte{[]byte("bad boot"), []byte("bad rootfs")})
			workspace := t.TempDir()
			state := State{Phase: Writing}
			for i, contents := range old {
				digest := sha256.Sum256(contents)
				state.Backup[i] = hex.EncodeToString(digest[:])
				if mode == "corrupt backup" && i == 1 {
					contents = []byte("bad rootfs")
				}
				if err := os.WriteFile(backupPath(workspace, i), contents, 0600); err != nil {
					t.Fatal(err)
				}
			}
			task := BootRecord{Generation: 3, Phase: BootWriting, ConfirmedSequence: 12, TrialSequence: 13, ManifestSHA256: [32]byte{3}}
			survivor := task
			switch mode {
			case "torn trial":
				state.Phase = Trial
			case "torn trial confirmation":
				state.Phase = Trial
				survivor.Phase = BootTrialUsed
			case "torn restored":
				state.Phase = Restored
				survivor.Phase = BootRestoring
			}
			sector, err := survivor.encode()
			if err != nil {
				t.Fatal(err)
			}
			image := make([]byte, SecondControlOffset+ControlSectorSize)
			copy(image, sector[:])
			path := filepath.Join(workspace, "control.img")
			if err := os.WriteFile(path, image, 0600); err != nil {
				t.Fatal(err)
			}
			file, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if mode == "different task" {
				task.ManifestSHA256[0]++
			}
			err = RecoverDamagedBootControl(file, task, state, workspace, targets)
			if mode == "corrupt backup" || mode == "different task" {
				if err == nil {
					t.Fatal("attempted rollback without task or backup proof")
				}
				after, readErr := os.ReadFile(path)
				if readErr != nil || !bytes.Equal(image, after) {
					t.Fatalf("changed control before verifying the backup: %v", readErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			record, err := ReadBootControl(file)
			if err != nil || record.Phase != BootRestored || record.ConfirmedSequence != task.ConfirmedSequence {
				t.Fatalf("restored control: %+v, %v", record, err)
			}
			for i, target := range targets {
				got := make([]byte, len(old[i]))
				if _, err := target.Device.ReadAt(got, 0); err != nil || !bytes.Equal(got, old[i]) {
					t.Fatalf("partition %d was not restored: %v", i, err)
				}
			}
		})
	}
}

func TestCancelDamagedReady(t *testing.T) {
	old := BootRecord{Generation: 5, Phase: BootConfirmed, ConfirmedSequence: 12}
	ready := BootRecord{Generation: 6, Phase: BootReady, ConfirmedSequence: 12, TrialSequence: 13, ManifestSHA256: [32]byte{3}}
	writing := ready
	writing.Phase, writing.Generation = BootWriting, 7
	unrelated := old
	unrelated.Generation = 3
	for _, tc := range []struct {
		name   string
		record BootRecord
		phase  Phase
		want   bool
	}{
		{"torn handoff", old, Ready, true},
		{"torn cancellation", ready, Ready, true},
		{"write already started", writing, Ready, false},
		{"unrelated generation", unrelated, Ready, false},
		{"ledger has backup phase", old, Writing, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record, err := tc.record.encode()
			if err != nil {
				t.Fatal(err)
			}
			image := make([]byte, SecondControlOffset+ControlSectorSize)
			copy(image[SecondControlOffset:], record[:])
			path := filepath.Join(t.TempDir(), "control.img")
			if err := os.WriteFile(path, image, 0600); err != nil {
				t.Fatal(err)
			}
			device, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer device.Close()
			err = CancelDamagedReady(device, ready, State{Phase: tc.phase})
			if !tc.want {
				after, readErr := os.ReadFile(path)
				if err == nil || readErr != nil || !bytes.Equal(image, after) {
					t.Fatalf("unexpected repair: %v; read error: %v", err, readErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := ReadBootControl(device)
			want := old
			want.Generation = tc.record.Generation + 1
			if err != nil || got != want {
				t.Fatalf("confirmed record: %+v, want %+v: %v", got, want, err)
			}
		})
	}
}

// tornControlWrite writes only the beginning of the repaired sector.
type tornControlWrite struct{ *os.File }

func (d tornControlWrite) WriteAt(p []byte, offset int64) (int, error) {
	return d.File.WriteAt(p[:40], offset)
}

func TestDirectoryRollbackRetriesAfterTornRepair(t *testing.T) {
	task := BootRecord{Generation: 4, Phase: BootReady, ConfirmedSequence: 10,
		TrialSequence: 11, ManifestSHA256: [32]byte{1}}
	for name, phase := range map[string]BootPhase{
		"writing": BootWriting, "trial used": BootTrialUsed,
		"restoring": BootRestoring, "restored": BootRestored,
	} {
		t.Run(name, func(t *testing.T) {
			survivor := task
			survivor.Phase, survivor.Generation = phase, 9
			sector, err := survivor.encode()
			if err != nil {
				t.Fatal(err)
			}
			image := make([]byte, SecondControlOffset+ControlSectorSize)
			copy(image[SecondControlOffset:], sector[:])
			path := filepath.Join(t.TempDir(), "control.img")
			if err := os.WriteFile(path, image, 0600); err != nil {
				t.Fatal(err)
			}
			device, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer device.Close()

			if err := RepairDirectorySelection(tornControlWrite{device}, task); err == nil {
				t.Fatal("acknowledged a torn repair")
			}
			got, offset, err := survivingBootControl(device)
			if err != nil || got != survivor || offset != 0 {
				t.Fatalf("surviving record after interruption = %+v, damaged offset = %d: %v", got, offset, err)
			}
			if err := RepairDirectorySelection(device, task); err != nil {
				t.Fatal(err)
			}
			want := survivor
			want.Phase = BootRestored
			want.Generation++
			got, err = ReadBootControl(device)
			if err != nil || got != want {
				t.Fatalf("retry selected %+v, want %+v: %v", got, want, err)
			}
			var after [ControlSectorSize]byte
			if _, err := device.ReadAt(after[:], SecondControlOffset); err != nil || after != sector {
				t.Fatalf("retry changed the surviving sector: %v", err)
			}
		})
	}
}
