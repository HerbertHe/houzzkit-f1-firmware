package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
)

const stagingPath = "/userdata/.houzzkit-ota-stage"
const stagingInitializer = stagingPath + ".initializing"
const stagingMarker = ".houzzkit-stage"
const stagingMarkerText = "houzzkit-recovery-ota-v1\n"
const readyName = "stage-ready.json"
const stageRetention = 24 * time.Hour
const maintenanceStatePath = "/var/lib/htool-maintenance"

func privateRootDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || !info.IsDir() || info.Mode().Perm() != 0700 {
		return fmt.Errorf("unsafe OTA directory: %s", path)
	}
	return nil
}

func lockOTAMaintenance() (func(), error) {
	if err := privateRootDirectory(maintenanceStatePath); err != nil {
		return nil, err
	}
	path := filepath.Join(maintenanceStatePath, "maintenance.lock")
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("invalid maintenance lock")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, errors.New("another firmware or data maintenance task is active")
	}
	for _, name := range []string{"factory-reset.json", "restore-transaction.json"} {
		if _, err := os.Lstat(filepath.Join(maintenanceStatePath, name)); !errors.Is(err, os.ErrNotExist) {
			_ = f.Close()
			return nil, errors.New("complete the pending factory reset or restore before staging OTA")
		}
	}
	return func() { _ = f.Close() }, nil
}

func ownedStage() error {
	if err := privateRootDirectory(stagingPath); err != nil {
		return err
	}
	marker := filepath.Join(stagingPath, stagingMarker)
	if _, err := os.Lstat(marker); err != nil {
		return err
	}
	if err := trustedFile(marker, true); err != nil {
		return err
	}
	b, err := readSmall(marker, 128)
	if err != nil || string(b) != stagingMarkerText {
		return errors.New("invalid OTA staging marker")
	}
	parent, err := os.Stat(userdataPath)
	if err != nil {
		return err
	}
	child, err := os.Stat(stagingPath)
	if err != nil {
		return err
	}
	p, pok := parent.Sys().(*syscall.Stat_t)
	ch, cok := child.Sys().(*syscall.Stat_t)
	if !pok || !cok || p.Dev != ch.Dev {
		return errors.New("OTA staging is not on registered userdata")
	}
	return checkStageMounts(stagingPath)
}

func checkStageMounts(path string) error {
	// Reject bind mounts as well as nested filesystems before cleanup or writing.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mounts, err := actualMounts(ctx)
	if err != nil {
		return err
	}
	for _, m := range mounts {
		if m.Target == path || strings.HasPrefix(m.Target, path+"/") {
			return errors.New("OTA staging contains a separate mount")
		}
	}
	return nil
}

func removeStageInitializer() error {
	if err := privateRootDirectory(stagingInitializer); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := checkStageMounts(stagingInitializer); err != nil {
		return err
	}
	entries, err := os.ReadDir(stagingInitializer)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || (entry.Name() != stagingMarker && entry.Name() != manifestName) {
			return fmt.Errorf("unexpected OTA initializer file: %s", entry.Name())
		}
	}
	for _, entry := range entries {
		if err := os.Remove(filepath.Join(stagingInitializer, entry.Name())); err != nil {
			return err
		}
	}
	if err := os.Remove(stagingInitializer); err != nil {
		return err
	}
	return syncDir(userdataPath)
}

func initializeStage(raw []byte) error {
	if err := os.Mkdir(stagingInitializer, 0700); err != nil {
		return err
	}
	if err := writeExclusive(filepath.Join(stagingInitializer, stagingMarker), []byte(stagingMarkerText)); err != nil {
		return errors.Join(err, removeStageInitializer())
	}
	if err := writeExclusive(filepath.Join(stagingInitializer, manifestName), raw); err != nil {
		return errors.Join(err, removeStageInitializer())
	}
	if err := syncDir(stagingInitializer); err != nil {
		return errors.Join(err, removeStageInitializer())
	}
	if err := os.Rename(stagingInitializer, stagingPath); err != nil {
		return errors.Join(err, removeStageInitializer())
	}
	return syncDir(userdataPath)
}

func prepareStage(raw []byte, checkSpace func(uint64) error) error {
	if err := removeStageInitializer(); err != nil {
		return err
	}
	path := filepath.Join(stagingPath, manifestName)
	err := ownedStage()
	if err == nil {
		_, err = os.Lstat(path)
	}
	if errors.Is(err, os.ErrNotExist) {
		if err := removeStage(); err != nil {
			return err
		}
		if err := checkSpace(0); err != nil {
			return err
		}
		return initializeStage(raw)
	} else if err != nil {
		return err
	}
	if err := trustedFile(path, true); err != nil {
		return err
	}
	previous, err := readSmall(path, otabundle.MaxManifest)
	if err != nil || !bytes.Equal(previous, raw) {
		return errors.New("another OTA package is staged; discard it before downloading a different release")
	}
	entries, err := os.ReadDir(stagingPath)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".partial-") {
			if !entry.Type().IsRegular() {
				return errors.New("unexpected partial OTA file")
			}
			if err := os.Remove(filepath.Join(stagingPath, entry.Name())); err != nil {
				return err
			}
		}
	}
	return syncDir(stagingPath)
}

func protectedUserdata() error {
	info, err := os.Lstat(userdataPath)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 0 || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return errors.New("userdata must have a root-owned staging parent without group or other write access")
	}
	return nil
}

func refreshStageTimestamp(now time.Time) error {
	marker := filepath.Join(stagingPath, stagingMarker)
	if err := os.Chtimes(marker, now, now); err != nil {
		return err
	}
	f, err := os.OpenFile(marker, os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func invalidateReady() error {
	path := filepath.Join(stagingPath, readyName)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := trustedFile(path, true); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return syncDir(stagingPath)
}

func persistReady(m otabundle.Manifest, raw []byte, now time.Time) error {
	digest := sha256.Sum256(raw)
	payload, err := json.Marshal(struct {
		Format         int       `json:"format"`
		Version        string    `json:"version"`
		Sequence       uint64    `json:"release_sequence"`
		ManifestSHA256 string    `json:"manifest_sha256"`
		VerifiedAt     time.Time `json:"verified_at"`
	}{1, m.Version, m.ReleaseSequence, hex.EncodeToString(digest[:]), now.UTC()})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(stagingPath, ".partial-ready-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(payload)
	if err := errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(stagingPath, readyName)); err != nil {
		return err
	}
	return syncDir(stagingPath)
}

func stageDevice(m otabundle.Manifest, raw []byte, checkSpace func(uint64) error, prepare func() error, source assetStager) error {
	if err := protectedUserdata(); err != nil {
		return err
	}
	if err := prepareStage(raw, checkSpace); err != nil {
		return err
	}
	if err := ownedStage(); err != nil {
		return err
	}
	if err := invalidateReady(); err != nil {
		return err
	}
	if err := refreshStageTimestamp(time.Now()); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	var nextReport time.Time
	progress := func(written uint64) {
		now := time.Now()
		if now.Compare(nextReport) >= 0 {
			reportOTA(m.Version, "downloading", written, m.DownloadBytes)
			nextReport = now.Add(time.Second)
		}
	}
	verifying := func() { reportOTA(m.Version, "verifying", m.DownloadBytes, m.DownloadBytes) }
	var err error
	if source == nil {
		client, clientErr := fwcheck.NewDeviceClient()
		if clientErr != nil {
			return clientErr
		}
		client.Timeout = 0 // The complete download is bounded by ctx.
		err = downloadAssets(ctx, client, stagingPath, m, checkSpace, progress, verifying)
	} else {
		err = stageAssets(stagingPath, m, checkSpace, progress, verifying, source)
	}
	if err != nil {
		return err
	}
	if prepare != nil {
		if err := prepare(); err != nil {
			return err
		}
	}
	now := time.Now()
	if err := refreshStageTimestamp(now); err != nil {
		return err
	}
	if err := persistReady(m, raw, now); err != nil {
		return err
	}
	reportOTA(m.Version, "staged", m.DownloadBytes, m.DownloadBytes)
	fmt.Printf("staged_dir=%s\nverified_version=%s\n", stagingPath, m.Version)
	return nil
}

func downloadDevice(version string) error { return devicePreflight(version, "download") }
func discardDevice() error                { return devicePreflight("", "discard") }
func pruneDevice() error                  { return devicePreflight("", "prune") }

func pruneStage(now time.Time) error {
	if err := ownedStage(); errors.Is(err, os.ErrNotExist) {
		return removeStage()
	} else if err != nil {
		return err
	}
	info, err := os.Lstat(filepath.Join(stagingPath, stagingMarker))
	if err != nil {
		return err
	}
	if now.Sub(info.ModTime()) < stageRetention {
		return nil
	}
	return removeStage()
}

func removeStage() error {
	if err := protectedUserdata(); err != nil {
		return err
	}
	if err := removeStageInitializer(); err != nil {
		return err
	}
	if err := privateRootDirectory(stagingPath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := ownedStage(); errors.Is(err, os.ErrNotExist) {
		// A power cut can leave an empty directory before the marker is created
		// or after it is removed. Remove only if it is genuinely empty.
		if err := os.Remove(stagingPath); err != nil {
			return err
		}
		return syncDir(userdataPath)
	} else if err != nil {
		return err
	}
	entries, err := os.ReadDir(stagingPath)
	if err != nil {
		return err
	}
	known := map[string]bool{stagingMarker: true, manifestName: true, readyName: true, otabundle.SingleAsset: true}
	for i := 0; i < otabundle.MaxParts; i++ {
		known[otabundle.PartName(i)] = true
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || (!known[entry.Name()] && !strings.HasPrefix(entry.Name(), ".partial-")) {
			return fmt.Errorf("unexpected staged file: %s", entry.Name())
		}
	}
	for _, entry := range entries {
		if entry.Name() != stagingMarker {
			if err := os.Remove(filepath.Join(stagingPath, entry.Name())); err != nil {
				return err
			}
		}
	}
	if err := syncDir(stagingPath); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(stagingPath, stagingMarker)); err != nil {
		return err
	}
	if err := os.Remove(stagingPath); err != nil {
		return err
	}
	return syncDir(userdataPath)
}
