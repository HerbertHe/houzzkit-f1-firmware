// Package otarecovery implements the offline partition transaction. The caller
// must acquire exclusive, unmounted targets and supply the boot-control commit.
package otarecovery

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
)

type Phase string

const (
	Ready     Phase = "ready"
	Writing   Phase = "writing"
	Trial     Phase = "trial"
	Restoring Phase = "restoring"
	Restored  Phase = "restored"
)

type State struct {
	Phase  Phase     `json:"phase"`
	Backup [2]string `json:"backup_sha256"`
}

// Commit must durably publish state to the boot controller and verify the
// written record before returning. Writing and Restoring must force Recovery.
type Commit func(State) error

type Partition struct {
	Device interface {
		io.ReaderAt
		io.WriterAt
		Sync() error
	}
	Bytes uint64
}

// Payload decodes and verifies the same staged archive for each invocation.
// A nil writer array verifies the archive without writing.
type Payload func([2]io.Writer) error

// Identity operations temporarily mount the rootfs in independent Recovery.
// Each operation must synchronize and unmount it before returning.
type Identity struct {
	Capture func() error
	Restore func() error
}

// Run applies a staged update or restores the complete previous partitions.
// The caller invokes Restoring only when the controller has exhausted or
// cancelled the trial. An interrupted Writing phase always restores.
func Run(state State, dir string, targets [2]Partition, manifest otabundle.Manifest, payload Payload, identity Identity, commit Commit) error {
	if commit == nil {
		return errors.New("Recovery boot control is required")
	}
	for _, target := range targets {
		if target.Device == nil || target.Bytes == 0 || target.Bytes > math.MaxInt64 {
			return errors.New("invalid offline target partition")
		}
	}
	switch state.Phase {
	case Ready:
		if identity.Capture == nil || identity.Restore == nil {
			return errors.New("Recovery must preserve the initialized device identity")
		}
		if err := manifest.Validate(); err != nil {
			return err
		}
		if payload == nil || manifest.Boot.Bytes > targets[0].Bytes || manifest.Rootfs.Bytes > targets[1].Bytes {
			return errors.New("OTA payload does not fit the offline partitions")
		}
		if err := payload([2]io.Writer{}); err != nil {
			return fmt.Errorf("verify staged OTA before saving or writing partitions: %w", err)
		}
		if err := identity.Capture(); err != nil {
			return fmt.Errorf("capture installed account and machine identity: %w", err)
		}
		for i, target := range targets {
			hash, err := saveBackup(dir, i, target)
			if err != nil {
				return err
			}
			state.Backup[i] = hash
		}
		state.Phase = Writing
		if err := commit(state); err != nil {
			return err
		}
		destinations := [2]io.Writer{
			&partitionWriter{dst: io.NewOffsetWriter(targets[0].Device, 0), left: manifest.Boot.Bytes},
			&partitionWriter{dst: io.NewOffsetWriter(targets[1].Device, 0), left: manifest.Rootfs.Bytes},
		}
		if err := payload(destinations); err != nil {
			return fmt.Errorf("write staged OTA: %w", err)
		}
		for i, image := range []otabundle.File{manifest.Boot, manifest.Rootfs} {
			if err := syncAndVerify(targets[i], image.Bytes, image.SHA256); err != nil {
				return err
			}
		}
		if err := identity.Restore(); err != nil {
			return fmt.Errorf("restore device identity before trial boot: %w", err)
		}
		state.Phase = Trial
		return commit(state)
	case Writing, Restoring:
		if err := restore(dir, targets, state, commit); err != nil {
			return err
		}
		state.Phase = Restored
		return commit(state)
	default:
		return fmt.Errorf("phase %q cannot write partitions", state.Phase)
	}
}

// RecoverDamagedBootControl restores old partitions when a torn control
// write left one valid copy. The caller supplies the protected, durable
// task and already verified partition identities from independent Recovery.
func RecoverDamagedBootControl(device BootControlDevice, task BootRecord, state State, dir string, targets [2]Partition) error {
	if device == nil || task.ConfirmedSequence == 0 || task.TrialSequence <= task.ConfirmedSequence ||
		task.ManifestSHA256 == [32]byte{} || (state.Phase != Writing && state.Phase != Trial && state.Phase != Restoring && state.Phase != Restored) {
		return errors.New("a durable OTA rollback task is required to repair boot control")
	}
	state.Phase = Writing // Run verifies both backups before requesting Restoring.
	var repaired BootRecord
	return Run(state, dir, targets, otabundle.Manifest{}, nil, Identity{}, func(state State) error {
		switch state.Phase {
		case Restoring:
			var err error
			repaired, err = repairBootControl(device, task, BootRestoring)
			return err
		case Restored:
			next := repaired
			next.Generation++
			next.Phase = BootRestored
			return CommitBootControl(device, repaired, next)
		default:
			return errors.New("unexpected phase during OTA boot control repair")
		}
	})
}

type partitionWriter struct {
	dst  io.Writer
	left uint64
}

func (w *partitionWriter) Write(data []byte) (int, error) {
	if uint64(len(data)) > w.left {
		return 0, errors.New("OTA output exceeds its declared image size")
	}
	n, err := w.dst.Write(data)
	w.left -= uint64(n)
	return n, err
}

func backupPath(dir string, index int) string {
	return filepath.Join(dir, [2]string{"rollback-boot.img", "rollback-rootfs.img"}[index])
}

func digest(src io.Reader, size uint64) (string, error) {
	hash := sha256.New()
	if _, err := io.CopyN(hash, src, int64(size)); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func checkDigest(src io.Reader, bytes uint64, expected string) error {
	hash, err := digest(src, bytes)
	if err != nil {
		return err
	}
	if hash != expected {
		return errors.New("partition image SHA-256 mismatch")
	}
	return nil
}

func saveBackup(dir string, index int, target Partition) (string, error) {
	path := backupPath(dir, index)
	// In Ready, no partition has been touched. Replace any interrupted copy
	// without temporarily allocating a second full copy of the partition.
	for _, old := range []string{path, path + ".partial"} {
		if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	temp, err := os.OpenFile(path+".partial", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer os.Remove(temp.Name())
	hash := sha256.New()
	_, copyErr := io.CopyN(io.MultiWriter(temp, hash), io.NewSectionReader(target.Device, 0, int64(target.Bytes)), int64(target.Bytes))
	if err := errors.Join(copyErr, temp.Sync(), temp.Close()); err != nil {
		return "", err
	}
	expected := hex.EncodeToString(hash.Sum(nil))
	saved, err := os.Open(temp.Name())
	if err != nil {
		return "", err
	}
	if err := errors.Join(checkDigest(saved, target.Bytes, expected), saved.Close()); err != nil {
		return "", err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return "", err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	return expected, errors.Join(directory.Sync(), directory.Close())
}

func syncAndVerify(target Partition, size uint64, expected string) error {
	if err := target.Device.Sync(); err != nil {
		return err
	}
	return checkDigest(io.NewSectionReader(target.Device, 0, int64(size)), size, expected)
}

func restore(dir string, targets [2]Partition, state State, commit Commit) error {
	var backups [2]*os.File
	for i, target := range targets {
		path := backupPath(dir, i)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || uint64(info.Size()) != target.Bytes {
			return fmt.Errorf("rollback image %d is missing or invalid", i)
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		current, err := file.Stat()
		if err != nil || !os.SameFile(info, current) || uint64(current.Size()) != target.Bytes {
			return fmt.Errorf("rollback image %d changed before verification", i)
		}
		if err := checkDigest(io.NewSectionReader(file, 0, int64(target.Bytes)), target.Bytes, state.Backup[i]); err != nil {
			return fmt.Errorf("verify rollback image %d: %w", i, err)
		}
		backups[i] = file
	}
	if state.Phase == Writing {
		state.Phase = Restoring
		if err := commit(state); err != nil {
			return err
		}
	}
	for i, target := range targets {
		src := io.NewSectionReader(backups[i], 0, int64(target.Bytes))
		if _, err := io.CopyN(io.NewOffsetWriter(target.Device, 0), src, int64(target.Bytes)); err != nil {
			return err
		}
		if err := syncAndVerify(target, target.Bytes, state.Backup[i]); err != nil {
			return err
		}
	}
	return nil
}
