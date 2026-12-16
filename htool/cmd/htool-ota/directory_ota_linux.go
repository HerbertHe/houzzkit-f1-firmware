//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

func runningDirectoryDisk(ctx context.Context, sequence uint64) (directoryDisk, error) {
	disk, err := findDirectoryDisk(ctx)
	if err != nil {
		return disk, err
	}
	mounts, err := actualMounts(ctx)
	if err != nil {
		return disk, err
	}
	expected := map[string]struct{ device, root string }{
		"/":          {disk.root.Device, deploymentPath("/", sequence)},
		userdataPath: {disk.root.Device, "/userdata"},
		physicalRoot: {disk.root.Device, "/"},
		"/boot":      {disk.boot.Device, "/"},
	}
	for _, m := range mounts {
		if match, ok := expected[m.Target]; ok {
			if m.Device != match.device || m.Root != match.root || m.Type != "ext4" {
				return disk, fmt.Errorf("incorrect directory OTA mount at %s", m.Target)
			}
			if m.Target == userdataPath {
				options := "," + m.Opts + ","
				if !strings.Contains(options, ",rw,") || !strings.Contains(options, ",nosuid,") ||
					!strings.Contains(options, ",nodev,") {
					return disk, errors.New("incorrect directory OTA userdata mount options")
				}
			}
			delete(expected, m.Target)
		}
	}
	if len(expected) != 0 {
		return disk, errors.New("directory OTA mounts are incomplete")
	}
	return disk, nil
}

func directoryCapacity() (otabundle.Capacity, error) {
	var root, boot syscall.Statfs_t
	if err := syscall.Statfs(userdataPath, &root); err != nil {
		return otabundle.Capacity{}, err
	}
	if err := syscall.Statfs("/boot", &boot); err != nil {
		return otabundle.Capacity{}, err
	}
	if root.Bsize <= 0 || boot.Bsize <= 0 || root.Bavail > math.MaxUint64/uint64(root.Bsize) ||
		boot.Bavail > math.MaxUint64/uint64(boot.Bsize) {
		return otabundle.Capacity{}, errors.New("invalid directory OTA filesystem capacity")
	}
	return otabundle.Capacity{FreeBytes: root.Bavail * uint64(root.Bsize),
		FreeInodes: root.Ffree, BootBytes: boot.Bavail * uint64(boot.Bsize),
		ReserveBytes: otaReserveBytes}, nil
}

func directoryIdentity(installed fwcheck.Metadata, sequence uint64) otabundle.Device {
	return otabundle.Device{Board: installed.Board, Architecture: "arm64", Flavor: installed.Flavor,
		Layout: installed.Layout, RecoveryVersion: 2, RecoveryProtocol: 2, ControlProtocol: 2,
		DataSchema: 2, ConfirmedSequence: sequence}
}

func directorySequence(installed fwcheck.Metadata) (uint64, error) {
	id, err := deploymentSequence()
	if err != nil {
		return 0, err
	}
	return id, checkDirectoryDeployment("/", installed, id)
}

func directoryTargetID(current, release uint64) uint64 {
	return max(current+1, release)
}

func otaSequences(installed fwcheck.Metadata) (uint64, error) {
	if installed.Layout == otabundle.DirectoryLayout {
		return directorySequence(installed)
	}
	return fwcheck.ReleaseSequence(installed.Version, installed.Flavor)
}

func stageValidation(dir string) error {
	if os.Geteuid() != 0 {
		return errors.New("OTA validation staging requires root")
	}
	source, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer source.Close()
	var installed fwcheck.Metadata
	if err := readTrustedJSON(firmwareMetadata, false, &installed); err != nil {
		return err
	}
	if installed.Layout != otabundle.DirectoryLayout {
		return errors.New("OTA validation requires a directory deployment installed by USB")
	}
	return directoryPreflight(installed, "", "download", source)
}

func openValidationFile(source *os.Root, name string) (*os.File, error) {
	info, err := source.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("OTA validation file must be regular: %s", name)
	}
	f, err := source.Open(name)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(opened, info) {
		f.Close()
		return nil, fmt.Errorf("OTA validation file changed: %s", name)
	}
	return f, nil
}

func directoryPreflight(installed fwcheck.Metadata, version, action string, source *os.Root) (result error) {
	if os.Geteuid() != 0 {
		return errors.New("directory OTA requires root")
	}
	unlock, err := lockOTAMaintenance()
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Lstat(otaTask); !errors.Is(err, os.ErrNotExist) {
		return errors.New("a directory OTA task is active")
	}
	seq, err := directorySequence(installed)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	disk, err := runningDirectoryDisk(ctx, seq)
	if err != nil {
		return err
	}
	f, err := openOTABlock(diskNode(disk.control))
	if err != nil {
		return err
	}
	record, err := otarecovery.ReadBootControl(f)
	f.Close()
	if err != nil || record.Phase != otarecovery.BootConfirmed || record.ConfirmedSequence != seq {
		return errors.New("directory OTA requires a confirmed active deployment")
	}
	if action == "discard" || action == "prune" {
		if err := protectedUserdata(); err != nil {
			return err
		}
		if err := removeStageInitializer(); err != nil {
			return err
		}
		if action == "prune" {
			if _, err := os.Lstat(stagingPath); errors.Is(err, os.ErrNotExist) {
				return nil
			} else if err != nil {
				return err
			}
			if err := ownedStage(); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			_, manifestErr := os.Lstat(filepath.Join(stagingPath, manifestName))
			marker, err := os.Lstat(filepath.Join(stagingPath, stagingMarker))
			if manifestErr == nil && err == nil && time.Since(marker.ModTime()) < stageRetention {
				return nil
			}
		}
		if err := clearDirectoryStage(disk); err != nil {
			return err
		}
		reportOTA("", "idle", 0, 0)
		return nil
	}
	var raw []byte
	var manifest otabundle.Manifest
	var stage assetStager
	if source != nil {
		f, err := openValidationFile(source, manifestName)
		if err != nil {
			return err
		}
		raw, err = io.ReadAll(io.LimitReader(f, otabundle.MaxManifest+1))
		f.Close()
		if err != nil {
			return err
		}
		manifest, err = otabundle.Parse(raw)
		if err != nil {
			return err
		}
		version = manifest.Version
		stage = func(dir string, a otabundle.File, check func(uint64) error, report func(uint64)) error {
			f, err := openValidationFile(source, a.Name)
			if err != nil {
				return err
			}
			defer f.Close()
			return saveAsset(f, dir, a, check, report)
		}
	}
	reportOTA(version, "checking", 0, 0)
	defer func() {
		if result != nil {
			phase := "check-failed"
			if action == "download" {
				phase = "download-failed"
			}
			reportOTA(version, phase, 0, 0)
		} else if action == "inspect" {
			reportOTA(version, "checked", 0, 0)
		}
	}()
	if err := checkOTAIdentityCommand(context.Background(), "check-directory-ota-identity"); err != nil {
		return err
	}
	fetchCtx, stop := context.WithTimeout(context.Background(), 12*time.Second)
	defer stop()
	if source == nil {
		client, clientErr := fwcheck.NewDeviceClient()
		if clientErr != nil {
			return clientErr
		}
		raw, manifest, err = fetchReleaseManifest(fetchCtx, client, installed, version)
		if err != nil {
			return err
		}
	}
	release, err := fwcheck.ReleaseSequence(installed.Version, installed.Flavor)
	if err != nil {
		return err
	}
	if err := manifest.CheckCompatibility(directoryIdentity(installed, release)); err != nil {
		return err
	}
	panelBytes, err := panelRecoveryBytes(fetchCtx)
	if err != nil {
		return err
	}
	space := func(staged uint64) (uint64, error) {
		c, err := directoryCapacity()
		if err != nil {
			return 0, err
		}
		// Capturing the panel creates one private copy, then one copy in the candidate.
		c.ReserveBytes += 2 * panelBytes
		return manifest.PreflightRemaining(c, staged)
	}
	if action == "download" {
		// A failed/cancelled extraction can be restarted from the verified archive.
		id := directoryTargetID(seq, manifest.ReleaseSequence)
		if err := removeCandidateDirectories(disk, id, true); err != nil {
			return err
		}
		return stageDevice(manifest, raw, func(staged uint64) error {
			_, err := space(staged)
			return err
		}, func() error {
			if _, err := space(manifest.DownloadBytes); err != nil {
				return err
			}
			reportOTA(manifest.Version, "unpacking", 0, 0)
			return extractDirectoryCandidate(disk, manifest, id)
		}, stage)
	}
	required, err := space(0)
	fmt.Printf("workspace_required_bytes=%d\nonepanel_snapshot_bytes=%d\n", required, panelBytes)
	return err
}

func stagedDirectory(parent string, seq uint64) string {
	return filepath.Join(parent, "deployments", ".candidate-"+strconv.FormatUint(seq, 10))
}

func writableDirectoryBoot(disk directoryDisk, operation func(string) error) error {
	temp, err := os.MkdirTemp("/run/houzzkit", "boot-")
	if err != nil {
		return err
	}
	if err := syscall.Mount(diskNode(disk.boot), temp, "ext4", syscall.MS_NODEV|syscall.MS_NOSUID, ""); err != nil {
		os.Remove(temp)
		return err
	}
	err = errors.Join(operation(temp), syscall.Unmount(temp, 0))
	// Do not recursively remove a directory if unmount failed.
	return errors.Join(err, os.Remove(temp))
}

var errDeploymentMounted = errors.New("refusing to remove a mounted deployment")

func deploymentDirectory(parent string) (string, error) {
	dir := filepath.Join(parent, "deployments")
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return "", fmt.Errorf("unsafe deployment directory: %s", dir)
	}
	return dir, nil
}

func removeCandidateDirectories(disk directoryDisk, seq uint64, stagingOnly bool) error {
	if seq == 0 {
		return errors.New("invalid deployment cleanup sequence")
	}
	return writableDirectoryBoot(disk, func(boot string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		mounts, err := actualMounts(ctx)
		if err != nil {
			return err
		}
		parents := []struct{ path, device string }{
			{physicalRoot, disk.root.Device}, {boot, disk.boot.Device},
		}
		var trees []obsoleteDeploymentTree
		for _, parent := range parents {
			dir, err := deploymentDirectory(parent.path)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(mounts, func(m mountedFilesystem) bool {
				return m.Target == parent.path && m.Device == parent.device && m.Root == "/" && m.Type == "ext4"
			}) {
				return fmt.Errorf("cannot verify deployment filesystem at %s", parent.path)
			}
			paths := []string{stagedDirectory(parent.path, seq)}
			if !stagingOnly {
				paths = append(paths, deploymentPath(parent.path, seq))
			}
			for _, target := range paths {
				subtree := strings.TrimPrefix(target, parent.path)
				for _, m := range mounts {
					if m.Target == dir || m.Target == target || strings.HasPrefix(m.Target, target+"/") ||
						m.Device == parent.device && (m.Root == subtree || strings.HasPrefix(m.Root, subtree+"/")) {
						return fmt.Errorf("%w: %s", errDeploymentMounted, m.Target)
					}
				}
			}
			trees = append(trees, obsoleteDeploymentTree{dir: dir, paths: paths})
		}
		return removeObsoleteDeploymentTrees(trees)
	})
}

type obsoleteDeploymentTree struct {
	dir   string
	paths []string
}

func removeObsoleteDeploymentTrees(trees []obsoleteDeploymentTree) error {
	for _, tree := range trees {
		for _, path := range tree.paths {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
		}
		// Commit each filesystem before moving to the next. Missing paths
		// are normal on retry, including after the last unlink but before sync.
		if err := syncDir(tree.dir); err != nil {
			return err
		}
	}
	return nil
}

// finishDirectoryCleanup retires an obsolete boot target after the selected
// deployment is confirmed. Busy predecessors remain available to maintenance.
func finishDirectoryCleanup(disk directoryDisk, root string, active, obsolete uint64, deferPredecessor bool) error {
	if obsolete == 0 || obsolete == active {
		return errors.New("refusing to remove active directory OTA deployment")
	}
	if obsolete > active {
		// A failed trial cannot appear in the predecessor's retention records.
		return removeCandidateDirectories(disk, obsolete, false)
	}
	retained, err := otarecovery.RetainsDeployment(root, active, obsolete)
	if err != nil || retained {
		return err
	}
	if !deferPredecessor {
		if err := removeCandidateDirectories(disk, obsolete, false); !errors.Is(err, errDeploymentMounted) {
			return err
		}
	}
	path := otarecovery.RuntimeHoldPath
	state, err := otarecovery.ReadRuntimeHold(root, path)
	if errors.Is(err, os.ErrNotExist) {
		path = otarecovery.RuntimeCleanupPath
		state, err = otarecovery.ReadRuntimeHold(root, path)
	}
	if errors.Is(err, os.ErrNotExist) {
		state = otarecovery.RuntimeHold{Deployment: active, Reason: otarecovery.RuntimeReasonMount, Recovered: true}
		if deferPredecessor {
			state.Reason, state.Recovered = "inventory", false
		}
	} else if err != nil {
		return err
	}
	state.Retained = append(state.Retained, obsolete)
	slices.Sort(state.Retained)
	if err := state.Validate(); err != nil {
		return err
	}
	return writeDeviceJSON(filepath.Join(root, path), state)
}

func clearDirectoryStage(disk directoryDisk) error {
	id, err := deploymentSequence()
	if err != nil {
		return err
	}
	return clearDirectoryStageForID(disk, id)
}

func clearDirectoryStageForID(disk directoryDisk, id uint64) error {
	if err := ownedStage(); errors.Is(err, os.ErrNotExist) {
		return removeStage()
	} else if err != nil {
		return err
	}
	path := filepath.Join(stagingPath, manifestName)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return removeStage()
	} else if err != nil {
		return err
	}
	if err := trustedFile(path, true); err != nil {
		return err
	}
	raw, err := readSmall(path, otabundle.MaxManifest)
	if err != nil {
		return err
	}
	m, err := otabundle.Parse(raw)
	if err != nil || m.Layout != otabundle.DirectoryLayout {
		return errors.New("unknown staged directory OTA")
	}
	if err := removeCandidateDirectories(disk, directoryTargetID(id, m.ReleaseSequence), true); err != nil {
		return err
	}
	return removeStage()
}

func streamDirectoryArchives(m otabundle.Manifest, consume func(int, io.Reader) error) error {
	var readers [2]*io.PipeReader
	var writers [2]io.Writer
	var completed [2]chan error
	for i := range readers {
		reader, writer := io.Pipe()
		readers[i], writers[i], completed[i] = reader, writer, make(chan error, 1)
		go func(i int, input *io.PipeReader) {
			err := consume(i, input)
			input.CloseWithError(err)
			completed[i] <- err
		}(i, reader)
	}
	verify := verifyAssetsTo(stagingPath, m, writers)
	for _, writer := range writers {
		writer.(*io.PipeWriter).CloseWithError(verify)
	}
	return errors.Join(verify, <-completed[0], <-completed[1])
}

func directoryBootConfig(seq uint64) string {
	path := deploymentPath("/", seq)
	return fmt.Sprintf("default houzzkit\nlabel houzzkit\n  kernel %s/Image\n  fdt %s/board.dtb\n  initrd %s/initrd\n  append rw console=tty0 console=ttyFIQ0,1500000n8 houzzkit.deployment=%d\n",
		path, path, path, seq)
}

func extractDirectoryCandidate(disk directoryDisk, m otabundle.Manifest, id uint64) error {
	if err := streamDirectoryArchives(m, func(i int, input io.Reader) error {
		if i == 0 {
			return otabundle.CheckTree(input, 5, true)
		}
		return otabundle.CheckTree(input, m.DeploymentInodes, false)
	}); err != nil {
		return err
	}
	return writableDirectoryBoot(disk, func(boot string) error {
		dirs := [2]string{stagedDirectory(boot, id), stagedDirectory(physicalRoot, id)}
		for _, parent := range []string{boot, physicalRoot} {
			if _, err := deploymentDirectory(parent); err != nil {
				return err
			}
		}
		success := false
		var created []string
		defer func() {
			if !success {
				for _, dir := range created {
					_ = os.RemoveAll(dir)
				}
			}
		}()
		for _, dir := range dirs {
			if err := os.Mkdir(dir, 0700); err != nil {
				return err
			}
			created = append(created, dir)
		}
		err := streamDirectoryArchives(m, func(i int, input io.Reader) error {
			cmd := exec.Command("/usr/bin/tar", "--extract", "--file=-", "--directory", dirs[i],
				"--numeric-owner", "--same-owner", "--same-permissions", "--xattrs", "--xattrs-include=*",
				"--acls", "--delay-directory-restore")
			cmd.Stdin, cmd.Stderr = input, os.Stderr
			if err := cmd.Run(); err != nil {
				return err
			}
			// GNU tar may stop before zero padding at the end of a stream.
			_, err := io.Copy(io.Discard, input)
			return err
		})
		if err != nil {
			return err
		}
		bootConf, err := readSmall(filepath.Join(dirs[0], "extlinux.conf"), 4096)
		if err != nil || string(bootConf) != directoryBootConfig(m.ReleaseSequence) {
			return errors.New("staged boot configuration does not select the matching deployment")
		}
		if id != m.ReleaseSequence {
			if err := os.WriteFile(filepath.Join(dirs[0], "extlinux.conf"), []byte(directoryBootConfig(id)), 0644); err != nil {
				return err
			}
			if err := writeExclusive(filepath.Join(dirs[1], deploymentIDFile), []byte(strconv.FormatUint(id, 10)+"\n")); err != nil {
				return err
			}
		}
		var candidate fwcheck.Metadata
		if err := readTrustedJSON(filepath.Join(dirs[1], firmwareMetadata), false, &candidate); err != nil {
			return err
		}
		if candidate.Version != m.Version || candidate.SourceCommit != m.SourceCommit ||
			candidate.Board != m.Board || candidate.Flavor != m.Flavor || candidate.Layout != m.Layout {
			return errors.New("deployment metadata differs from the verified OTA manifest")
		}
		syscall.Sync()
		success = true
		return nil
	})
}

func directoryInstall(installed fwcheck.Metadata, version string) (result error) {
	unlock, err := lockOTAMaintenance()
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Lstat(otaTask); !errors.Is(err, os.ErrNotExist) {
		return errors.New("a directory OTA task is already active")
	}
	reportOTA(version, "install-check", 0, 0)
	defer func() {
		if result != nil {
			if _, err := os.Lstat(otaTask); errors.Is(err, os.ErrNotExist) {
				reportOTA(version, "install-failed", 0, 0)
			}
		}
	}()
	seq, err := directorySequence(installed)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	disk, err := runningDirectoryDisk(ctx, seq)
	if err != nil {
		return err
	}
	m, digest, err := stagedManifest()
	if err != nil {
		return err
	}
	if m.Version != version {
		return errors.New("requested directory deployment is not staged")
	}
	release, err := fwcheck.ReleaseSequence(installed.Version, installed.Flavor)
	if err != nil {
		return err
	}
	if err := m.CheckCompatibility(directoryIdentity(installed, release)); err != nil {
		return err
	}
	id := directoryTargetID(seq, m.ReleaseSequence)
	f, err := openOTABlock(diskNode(disk.control))
	if err != nil {
		return err
	}
	defer f.Close()
	current, err := otarecovery.ReadBootControl(f)
	if err != nil || current.Phase != otarecovery.BootConfirmed || current.ConfirmedSequence != seq ||
		current.Generation > math.MaxUint32-8 {
		return errors.New("directory OTA cannot start from this boot control state")
	}
	if err := checkOTAIdentityCommand(ctx, "check-directory-ota-identity"); err != nil {
		return err
	}
	runtime, err := directoryRuntimePlan(ctx)
	if err != nil {
		return err
	}
	management, err := managementAddresses(ctx)
	if err != nil {
		return err
	}
	network, err := currentManagementNetwork(ctx, true)
	if err != nil {
		return err
	}
	panelBytes, err := panelRecoveryBytes(ctx)
	if err != nil {
		return err
	}
	c, err := directoryCapacity()
	if err != nil {
		return err
	}
	if c.FreeBytes < otaReserveBytes+2*panelBytes {
		return errors.New("not enough space to prepare persistent application settings")
	}

	newRoot := stagedDirectory(physicalRoot, id)
	var candidate fwcheck.Metadata
	if err := readTrustedJSON(filepath.Join(newRoot, firmwareMetadata), false, &candidate); err != nil {
		return err
	}
	if candidate.Version != m.Version || candidate.SourceCommit != m.SourceCommit || candidate.Layout != m.Layout ||
		candidate.Flavor != m.Flavor || candidate.Board != m.Board {
		return errors.New("staged directory deployment identity changed")
	}
	var running []string
	if runtime.Reason == "" {
		raw, err := exec.CommandContext(ctx, "/usr/local/bin/htoold", "ssd-ota-runtime", "snapshot").Output()
		if err != nil {
			return fmt.Errorf("无法记录 OTA 前运行的 SSD 容器: %w", err)
		}
		if err := json.Unmarshal(raw, &running); err != nil {
			return fmt.Errorf("SSD 容器恢复清单无效: %w", err)
		}
	}
	cmd := exec.CommandContext(ctx, "/usr/local/bin/htoold", "prepare-directory-ota", strconv.FormatUint(id, 10))
	cmd.Env = append(os.Environ(), "HTOOL_OTA_PANEL_BUDGET="+strconv.FormatUint(panelBytes, 10),
		"HTOOL_OTA_RUNTIME_REASON="+runtime.Reason, "HTOOL_OTA_RUNTIME_MANUAL="+strconv.FormatBool(runtime.Manual),
		"HTOOL_OTA_RUNTIME_PREVIOUS="+strconv.FormatUint(seq, 10))

	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		// A partial replay is not an installable candidate; download can reuse the archives.
		return errors.Join(err, invalidateReady(), removeCandidateDirectories(disk, id, true))
	}
	var references *otarecovery.DockerReferences
	if runtime.Reason == "" {
		// A large or unavailable proof postpones cleanup, never the upgrade.
		var snapshot otarecovery.DockerReferences
		out, err := exec.CommandContext(ctx, "/usr/local/bin/htoold", "ota-docker-store-snapshot").Output()
		if err == nil && len(out) <= 16<<10 && json.Unmarshal(out, &snapshot) == nil && len(snapshot.Digest) == 64 {
			references = &snapshot
		}
	}
	latest, err := directoryRuntimePlan(ctx)
	if err != nil || latest != runtime {
		return errors.Join(errors.New("容器或存储状态在 OTA 交接中发生变化，请重新检查"), err,
			invalidateReady(), removeCandidateDirectories(disk, id, true))
	}
	return promoteDirectory(disk, f, current, installed, candidate, m.Version, digest, id, management, &network, running, references,
		func() error { return exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-block", "reboot").Run() })
}

type directoryRuntimeStatus struct {
	Reason   string `json:"reason"`
	Manual   bool   `json:"manual"`
	Revision string `json:"revision"`
}

func directoryRuntimePlan(ctx context.Context) (directoryRuntimeStatus, error) {
	var state directoryRuntimeStatus
	raw, err := exec.CommandContext(ctx, "/usr/local/bin/htoold", "ota-runtime-plan").Output()
	if err != nil || json.Unmarshal(raw, &state) != nil {
		return state, errors.New("无法核对 OTA 容器运行时状态")
	}
	switch state.Reason {
	case "", "ssd", "config", "inventory", "docker-root":
		return state, nil
	}
	return state, errors.New("未知的 OTA 容器运行时状态")
}

func promoteDirectory(disk directoryDisk, f *os.File, current otarecovery.BootRecord, installed, candidate fwcheck.Metadata,
	version string, digest [32]byte, id uint64, management []managementAddress, network *managementNetwork, running []string, references *otarecovery.DockerReferences, restart func() error) (result error) {
	newRoot := stagedDirectory(physicalRoot, id)
	ready := otarecovery.BootRecord{Generation: current.Generation + 1, Phase: otarecovery.BootReady,
		ConfirmedSequence: current.ConfirmedSequence, TrialSequence: id, ManifestSHA256: digest}
	task := deviceTask{Control: ready, Installed: installed, Candidate: candidate, Management: management,
		Network: network, SSDContainers: running, DockerReferences: references, State: otarecovery.State{Phase: otarecovery.Ready}, WebRepair: restart == nil}
	raw, err := json.Marshal(task)
	if err != nil || len(raw) > otabundle.MaxManifest-1024 {
		return errors.New("OTA recovery record exceeds the supported size")
	}
	if err := writeDeviceJSON(otaTask, task); err != nil {
		return err
	}
	defer func() {
		if result == nil {
			return
		}
		// Until the reboot request succeeds, any interrupted promotion can
		// be rolled back while the old deployment is still running.
		if err := cancelDirectoryInstall(f, task); err != nil {
			result = errors.Join(result, err)
		}
		if _, err := os.Stat("/run/systemd/system"); err == nil {
			retry, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			if err := exec.CommandContext(retry, "/usr/bin/systemctl", "--no-block", "start", "htool-ota-confirm.service").Run(); err != nil {
				result = errors.Join(result, err)
			}
		}
	}()
	if err := otarecovery.CommitBootControl(f, current, ready); err != nil {
		return err
	}
	if err := writableDirectoryBoot(disk, func(boot string) error {
		if err := os.Rename(stagedDirectory(boot, id), deploymentPath(boot, id)); err != nil {
			return err
		}
		return syncDir(filepath.Join(boot, "deployments"))
	}); err != nil {
		return err
	}
	if err := os.Rename(newRoot, deploymentPath(physicalRoot, id)); err != nil {
		return err
	}
	if err := syncDir(filepath.Join(physicalRoot, "deployments")); err != nil {
		return err
	}
	syscall.Sync()
	writing := ready
	writing.Generation++
	writing.Phase = otarecovery.BootWriting
	if err := otarecovery.CommitBootControl(f, ready, writing); err != nil {
		return err
	}
	trial := writing
	trial.Generation++
	trial.Phase = otarecovery.BootTrial
	if err := otarecovery.CommitBootControl(f, writing, trial); err != nil {
		return err
	}
	reportOTA(version, "shutting-down", 0, 0)
	if restart != nil {
		return restart()
	}
	return nil
}

func cancelDirectoryInstall(f *os.File, task deviceTask) error {
	state, err := otarecovery.ReadBootControl(f)
	if err != nil {
		return err
	}
	if state.Phase == otarecovery.BootConfirmed && state.ConfirmedSequence == task.Control.ConfirmedSequence {
		return nil
	}
	if state.ConfirmedSequence != task.Control.ConfirmedSequence || state.TrialSequence != task.Control.TrialSequence ||
		state.ManifestSHA256 != task.Control.ManifestSHA256 {
		return errors.New("cannot identify interrupted directory install")
	}
	task.Completed, task.Result = true, "handoff-interrupted"
	if err := writeDeviceJSON(otaTask, task); err != nil {
		return err
	}
	if state.Phase == otarecovery.BootReady {
		return confirmCanceledWrite(f, state)
	}
	return restoreDirectorySelection(f, state)
}

func restoreDirectorySelection(f *os.File, current otarecovery.BootRecord) error {
	switch current.Phase {
	case otarecovery.BootRestored:
		return nil
	case otarecovery.BootTrialUsed, otarecovery.BootTrial, otarecovery.BootWriting:
		next := current
		next.Phase = otarecovery.BootRestoring
		next.Generation++
		if err := otarecovery.CommitBootControl(f, current, next); err != nil {
			return err
		}
		current = next
	case otarecovery.BootRestoring:
	default:
		return errors.New("unexpected directory rollback state")
	}
	next := current
	next.Phase = otarecovery.BootRestored
	next.Generation++
	return otarecovery.CommitBootControl(f, current, next)
}

func runDirectoryRecovery(disk directoryDisk, manual bool) error {
	if err := os.MkdirAll(physicalRoot, 0700); err != nil {
		return err
	}
	if err := syscall.Mount(diskNode(disk.root), physicalRoot, "ext4", 0, ""); err != nil {
		return err
	}
	defer syscall.Unmount(physicalRoot, 0)
	if err := syscall.Mount(filepath.Join(physicalRoot, "userdata"), userdataPath, "", syscall.MS_BIND, ""); err != nil {
		return err
	}
	defer syscall.Unmount(userdataPath, 0)
	if _, err := os.Lstat(otaTask); errors.Is(err, os.ErrNotExist) {
		return errNoRecoveryTask
	}
	var task deviceTask
	if err := readTrustedJSON(otaTask, true, &task); err != nil {
		return err
	}
	if task.Installed.Layout != otabundle.DirectoryLayout || task.Candidate.Layout != otabundle.DirectoryLayout {
		return errors.New("Recovery found an incompatible directory OTA task")
	}
	f, err := openOTABlock(diskNode(disk.control))
	if err != nil {
		return err
	}
	defer f.Close()
	current, recordErr := otarecovery.ReadBootControl(f)
	if recordErr == nil && (current.Phase == otarecovery.BootConfirmed || current.Phase == otarecovery.BootRestored) {
		return errNoRecoveryTask
	}
	if recordErr == nil && (current.ConfirmedSequence != task.Control.ConfirmedSequence ||
		current.TrialSequence != task.Control.TrialSequence || current.ManifestSHA256 != task.Control.ManifestSHA256) {
		return errors.New("directory OTA task does not match boot control")
	}
	if task.Control.ConfirmedSequence == 0 || task.Control.TrialSequence <= task.Control.ConfirmedSequence {
		return errors.New("directory OTA task has invalid deployment IDs")
	}
	var old fwcheck.Metadata
	if err := readTrustedJSON(filepath.Join(deploymentPath(physicalRoot, task.Control.ConfirmedSequence), firmwareMetadata), false, &old); err != nil {
		return err
	}
	if old.Version != task.Installed.Version || old.SourceCommit != task.Installed.SourceCommit ||
		old.Flavor != task.Installed.Flavor || old.Layout != otabundle.DirectoryLayout {
		return errors.New("rollback deployment identity does not match the directory OTA task")
	}
	if !manual {
		if err := writableDirectoryBoot(disk, func(boot string) error {
			path := deploymentPath(boot, task.Control.ConfirmedSequence)
			for _, name := range []string{"Image", "board.dtb", "initrd", "extlinux.conf"} {
				entry := filepath.Join(path, name)
				info, err := os.Lstat(entry)
				if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
					return fmt.Errorf("rollback boot file %s is missing", name)
				}
			}
			config, err := readSmall(filepath.Join(path, "extlinux.conf"), 4096)
			if err != nil || string(config) != directoryBootConfig(task.Control.ConfirmedSequence) {
				return errors.New("rollback boot configuration does not match the previous deployment")
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if recordErr != nil {
		task.Result, task.Completed = "control-interrupted", true
		if err := writeDeviceJSON(otaTask, task); err != nil {
			return err
		}
		return otarecovery.RepairDirectorySelection(f, task.Control)
	}
	reportOTA(task.Candidate.Version, "rolling-back", 0, 0)
	if current.Phase == otarecovery.BootReady {
		task.Result, task.Completed = "handoff-interrupted", true
		if err := writeDeviceJSON(otaTask, task); err != nil {
			return err
		}
		return confirmCanceledWrite(f, current)
	}
	task.Result, task.Completed = "trial-failed", true
	if err := writeDeviceJSON(otaTask, task); err != nil {
		return err
	}
	return restoreDirectorySelection(f, current)
}
