package otarecovery

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math"
)

const ControlPartition = "ota-control"
const ControlSectorSize = 512
const SecondControlOffset = 8 * ControlSectorSize

const controlChecksumOffset = ControlSectorSize - 4
const controlMagic = "F1OTACTL"
const controlVersion = 1

type BootPhase uint32

const (
	BootConfirmed BootPhase = iota + 1
	BootReady
	BootWriting
	BootTrial
	BootTrialUsed
	BootRestoring
	BootRestored
)

type BootRecord struct {
	Generation        uint32
	Phase             BootPhase
	ConfirmedSequence uint64
	TrialSequence     uint64
	ManifestSHA256    [32]byte
}

func (r BootRecord) encode() ([ControlSectorSize]byte, error) {
	var sector [ControlSectorSize]byte
	if r.Generation == 0 || r.Phase < BootConfirmed || r.Phase > BootRestored || r.ConfirmedSequence == 0 {
		return sector, errors.New("invalid OTA boot record")
	}
	copy(sector[:8], controlMagic)
	binary.LittleEndian.PutUint32(sector[8:12], controlVersion)
	binary.LittleEndian.PutUint32(sector[12:16], r.Generation)
	binary.LittleEndian.PutUint32(sector[16:20], uint32(r.Phase))
	binary.LittleEndian.PutUint64(sector[24:32], r.ConfirmedSequence)
	binary.LittleEndian.PutUint64(sector[32:40], r.TrialSequence)
	copy(sector[40:72], r.ManifestSHA256[:])
	binary.LittleEndian.PutUint32(sector[controlChecksumOffset:], crc32.ChecksumIEEE(sector[:controlChecksumOffset]))
	return sector, nil
}

func decodeBootRecord(sector [ControlSectorSize]byte) (BootRecord, error) {
	var r BootRecord
	if string(sector[:8]) != controlMagic || binary.LittleEndian.Uint32(sector[8:12]) != controlVersion ||
		binary.LittleEndian.Uint32(sector[controlChecksumOffset:]) != crc32.ChecksumIEEE(sector[:controlChecksumOffset]) {
		return r, errors.New("invalid OTA boot record checksum or format")
	}
	r.Generation = binary.LittleEndian.Uint32(sector[12:16])
	r.Phase = BootPhase(binary.LittleEndian.Uint32(sector[16:20]))
	r.ConfirmedSequence = binary.LittleEndian.Uint64(sector[24:32])
	r.TrialSequence = binary.LittleEndian.Uint64(sector[32:40])
	copy(r.ManifestSHA256[:], sector[40:72])
	_, err := r.encode()
	return r, err
}

// InitialBootControl creates two identical confirmed records for a fresh USB
// installation, without writing any device.
func InitialBootControl(sequence uint64) ([]byte, error) {
	record, err := (BootRecord{Generation: 1, Phase: BootConfirmed, ConfirmedSequence: sequence}).encode()
	if err != nil {
		return nil, err
	}
	data := make([]byte, SecondControlOffset+ControlSectorSize)
	copy(data[:ControlSectorSize], record[:])
	copy(data[SecondControlOffset:], record[:])
	return data, nil
}

func ReadBootControl(device io.ReaderAt) (BootRecord, error) {
	record, _, err := readBootControl(device)
	return record, err
}

func readBootControl(device io.ReaderAt) (BootRecord, int64, error) {
	var left, right [ControlSectorSize]byte
	if _, err := device.ReadAt(left[:], 0); err != nil {
		return BootRecord{}, 0, err
	}
	if _, err := device.ReadAt(right[:], SecondControlOffset); err != nil {
		return BootRecord{}, 0, err
	}
	a, err := decodeBootRecord(left)
	if err != nil {
		return BootRecord{}, 0, err
	}
	b, err := decodeBootRecord(right)
	if err != nil {
		return BootRecord{}, 0, err
	}
	switch {
	case a.Generation == b.Generation && left == right:
		return a, SecondControlOffset, nil
	case a.Generation > b.Generation && a.Generation-b.Generation == 1:
		return a, SecondControlOffset, nil
	case b.Generation > a.Generation && b.Generation-a.Generation == 1:
		return b, 0, nil
	default:
		return BootRecord{}, 0, errors.New("OTA boot records disagree")
	}
}

type BootControlDevice interface {
	io.ReaderAt
	io.WriterAt
	Sync() error
}

// CommitBootControl updates the older copy and confirms durability before its
// caller may proceed. Callers must hold exclusive access to the control device.
func CommitBootControl(device BootControlDevice, current, next BootRecord) error {
	actual, offset, err := readBootControl(device)
	if err != nil {
		return err
	}
	if actual != current || current.Generation == math.MaxUint32 ||
		next.Generation != current.Generation+1 || !validBootTransition(current, next) {
		return errors.New("invalid or stale OTA boot transition")
	}
	return writeBootControlSector(device, offset, next)
}

func writeBootControlSector(device BootControlDevice, offset int64, next BootRecord) error {
	sector, err := next.encode()
	if err != nil {
		return err
	}
	if written, err := device.WriteAt(sector[:], offset); err != nil {
		return err
	} else if written != len(sector) {
		return io.ErrShortWrite
	}
	if err := device.Sync(); err != nil {
		return err
	}
	var got [ControlSectorSize]byte
	if _, err := device.ReadAt(got[:], offset); err != nil {
		return err
	}
	if !bytes.Equal(got[:], sector[:]) {
		return errors.New("OTA boot record read-back failed")
	}
	return nil
}

// survivingBootControl returns the valid copy and the offset of the torn copy.
// Two valid but conflicting copies cannot be repaired by this path.
func survivingBootControl(device BootControlDevice) (BootRecord, int64, error) {
	var left, right [ControlSectorSize]byte
	if _, err := device.ReadAt(left[:], 0); err != nil {
		return BootRecord{}, 0, err
	}
	if _, err := device.ReadAt(right[:], SecondControlOffset); err != nil {
		return BootRecord{}, 0, err
	}
	a, aErr := decodeBootRecord(left)
	b, bErr := decodeBootRecord(right)
	var survivor BootRecord
	var damaged int64
	switch {
	case aErr == nil && bErr != nil:
		survivor, damaged = a, SecondControlOffset
	case aErr != nil && bErr == nil:
		survivor, damaged = b, 0
	default:
		return BootRecord{}, 0, errors.New("OTA boot control repair requires exactly one valid record")
	}
	return survivor, damaged, nil
}

// CancelDamagedReady repairs a torn handoff while the task proves no partition
// writes had begun. Only the exact predecessor or matching Ready may survive.
func CancelDamagedReady(device BootControlDevice, task BootRecord, state State) error {
	if state.Phase != Ready || task.Phase != BootReady || task.Generation < 2 ||
		task.TrialSequence <= task.ConfirmedSequence || task.ManifestSHA256 == [32]byte{} {
		return errors.New("a durable pre-write OTA task is required")
	}
	survivor, damaged, err := survivingBootControl(device)
	if err != nil {
		return err
	}
	predecessor := BootRecord{Generation: task.Generation - 1, Phase: BootConfirmed, ConfirmedSequence: task.ConfirmedSequence}
	if (survivor != predecessor && survivor != task) || survivor.Generation == math.MaxUint32 {
		return errors.New("surviving record does not identify the untouched system")
	}
	confirmed := predecessor
	confirmed.Generation = survivor.Generation + 1
	return writeBootControlSector(device, damaged, confirmed)
}

// repairBootControl replaces the damaged copy after its caller verifies the
// rollback data. Fixed-partition recovery still needs to restore its backups.
func repairBootControl(device BootControlDevice, task BootRecord, phase BootPhase) (BootRecord, error) {
	survivor, damaged, err := survivingBootControl(device)
	if err != nil {
		return BootRecord{}, err
	}
	if survivor.Phase == BootConfirmed || survivor.Generation < task.Generation ||
		survivor.Generation == math.MaxUint32 || !sameBootTask(survivor, task) {
		return BootRecord{}, errors.New("surviving OTA boot record does not identify the verified rollback task")
	}
	next := survivor
	next.Generation++
	next.Phase = phase
	return next, writeBootControlSector(device, damaged, next)
}

func validBootTransition(current, next BootRecord) bool {
	switch current.Phase {
	case BootRestored:
		return next.Phase == BootConfirmed && next.ConfirmedSequence == current.ConfirmedSequence &&
			next.TrialSequence == 0 && next.ManifestSHA256 == [32]byte{}
	case BootConfirmed:
		return next.Phase == BootReady && next.ConfirmedSequence == current.ConfirmedSequence &&
			next.TrialSequence > next.ConfirmedSequence && next.ManifestSHA256 != [32]byte{}
	case BootReady:
		if next.Phase == BootConfirmed {
			return next.ConfirmedSequence == current.ConfirmedSequence && next.TrialSequence == 0 &&
				next.ManifestSHA256 == [32]byte{}
		}
		return next.Phase == BootWriting && sameBootTask(current, next)
	case BootWriting:
		return (next.Phase == BootTrial || next.Phase == BootRestoring) && sameBootTask(current, next)
	case BootTrial, BootTrialUsed:
		if current.Phase == BootTrialUsed && next.Phase == BootConfirmed {
			return next.ConfirmedSequence == current.TrialSequence && next.TrialSequence == 0 &&
				next.ManifestSHA256 == [32]byte{}
		}
		return next.Phase == BootRestoring && sameBootTask(current, next)
	case BootRestoring:
		return next.Phase == BootRestored && sameBootTask(current, next)
	}
	return false
}

func sameBootTask(a, b BootRecord) bool {
	return a.ConfirmedSequence == b.ConfirmedSequence &&
		a.TrialSequence == b.TrialSequence && a.ManifestSHA256 == b.ManifestSHA256
}

// RepairDirectorySelection returns to the intact predecessor after the caller
// has independently checked the previous deployment and its boot files.
func RepairDirectorySelection(device BootControlDevice, task BootRecord) error {
	if err := CancelDamagedReady(device, task, State{Phase: Ready}); err == nil {
		return nil
	}
	// Directory rollback reselects an intact deployment. Writing Restored
	// directly leaves the surviving sector untouched throughout repair.
	_, err := repairBootControl(device, task, BootRestored)
	return err
}
