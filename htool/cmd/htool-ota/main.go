package main

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const manifestName = "manifest.json"

func sum(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

type splitOutput struct {
	dir    string
	limit  uint64
	part   *os.File
	digest hash.Hash
	size   uint64
	assets []otabundle.File
}

func (s *splitOutput) finishPart() error {
	if s.part == nil {
		return nil
	}
	f := s.part
	s.part = nil
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	s.assets = append(s.assets, otabundle.File{Name: filepath.Base(f.Name()), Bytes: s.size, SHA256: sum(s.digest)})
	return nil
}

func (s *splitOutput) Write(data []byte) (int, error) {
	total := 0
	for len(data) > 0 {
		if s.part == nil {
			if len(s.assets) == otabundle.MaxParts {
				return total, errors.New("too many OTA parts")
			}
			f, err := os.OpenFile(filepath.Join(s.dir, otabundle.PartName(len(s.assets))), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return total, err
			}
			s.part, s.digest, s.size = f, sha256.New(), 0
		}
		n := int(min(uint64(len(data)), s.limit-s.size))
		written, err := s.part.Write(data[:n])
		_, _ = s.digest.Write(data[:written])
		s.size += uint64(written)
		total += written
		if err != nil {
			return total, err
		}
		if written != n {
			return total, io.ErrShortWrite
		}
		data = data[n:]
		if s.size == s.limit {
			if err := s.finishPart(); err != nil {
				return total, err
			}
		}
	}
	return total, nil
}

func addImage(dst *tar.Writer, path, name string) (otabundle.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return otabundle.File{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 64<<30 {
		return otabundle.File{}, fmt.Errorf("invalid input image %s", name)
	}
	if err := dst.WriteHeader(&tar.Header{Name: name, Size: info.Size(), Mode: 0600, Typeflag: tar.TypeReg, Format: tar.FormatGNU}); err != nil {
		return otabundle.File{}, err
	}
	h := sha256.New()
	n, err := io.CopyN(io.MultiWriter(dst, h), f, info.Size())
	if err != nil {
		return otabundle.File{}, err
	}
	var extra [1]byte
	if n, err := f.Read(extra[:]); n != 0 || err != io.EOF {
		return otabundle.File{}, fmt.Errorf("%s changed while packaging", name)
	}
	return otabundle.File{Name: name, Bytes: uint64(n), SHA256: sum(h)}, nil
}

func pack(m otabundle.Manifest, boot, rootfs, dir string, partSize uint64) error {
	if partSize == 0 || partSize > 64<<30 {
		return errors.New("invalid OTA part size")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return fmt.Errorf("create an unused OTA output directory: %w", err)
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}()
	output := &splitOutput{dir: dir, limit: partSize}
	h := sha256.New()
	cmd := exec.Command("zstd", "-q", "-6", "-c")
	cmd.Stdout, cmd.Stderr = io.MultiWriter(output, h), os.Stderr
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = pipe.Close()
		return err
	}
	writer := tar.NewWriter(pipe)
	bootName, rootName := m.PayloadNames()
	m.Boot, err = addImage(writer, boot, bootName)
	if err == nil {
		m.Rootfs, err = addImage(writer, rootfs, rootName)
	}
	if err := errors.Join(err, writer.Close(), pipe.Close(), cmd.Wait(), output.finishPart()); err != nil {
		return err
	}
	m.Assets, m.DownloadSHA256 = output.assets, sum(h)
	if len(m.Assets) == 1 {
		first := &m.Assets[0]
		if err := os.Rename(filepath.Join(dir, first.Name), filepath.Join(dir, otabundle.SingleAsset)); err != nil {
			return err
		}
		first.Name = otabundle.SingleAsset
	}
	for _, part := range m.Assets {
		m.DownloadBytes += part.Bytes
	}
	data, err := m.Encode()
	if err != nil {
		return err
	}
	if err := writeExclusive(filepath.Join(dir, manifestName), data); err != nil {
		return err
	}
	keep = true
	return nil
}

func readSmall(path string, maximum int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maximum+1))
	if err != nil || int64(len(b)) > maximum {
		return nil, fmt.Errorf("invalid length for %s", filepath.Base(path))
	}
	return b, nil
}

func writeExclusive(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

func findOTADecoder() (string, error) {
	path, err := exec.LookPath("zstd")
	if err != nil {
		return "", fmt.Errorf("zstd is required to verify OTA packages: %w", err)
	}
	return path, nil
}

func verifyAssets(dir string, m otabundle.Manifest) error {
	return verifyAssetsTo(dir, m, [2]io.Writer{})
}

func verifyAssetsTo(dir string, m otabundle.Manifest, outputs [2]io.Writer) error {
	decoder, err := findOTADecoder()
	if err != nil {
		return err
	}
	var sources []io.Reader
	combined := sha256.New()
	for _, part := range m.Assets {
		path := filepath.Join(dir, part.Name)
		onDisk, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !onDisk.Mode().IsRegular() {
			return fmt.Errorf("OTA asset is not a regular file: %s", part.Name)
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !os.SameFile(onDisk, info) || uint64(info.Size()) != part.Bytes {
			return fmt.Errorf("OTA asset size mismatch: %s", part.Name)
		}
		h := sha256.New()
		n, err := io.CopyN(io.MultiWriter(h, combined), f, int64(part.Bytes))
		if err != nil || uint64(n) != part.Bytes || sum(h) != part.SHA256 {
			return fmt.Errorf("OTA asset digest mismatch: %s", part.Name)
		}
		sources = append(sources, io.NewSectionReader(f, 0, int64(part.Bytes)))
	}
	if sum(combined) != m.DownloadSHA256 {
		return errors.New("combined OTA digest mismatch")
	}
	cmd := exec.Command(decoder, "-q", "-d", "--memory=64MB", "-c")
	cmd.Stdin, cmd.Stderr = io.MultiReader(sources...), os.Stderr
	stream, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := otabundle.WriteExpanded(stream, m, outputs); err != nil {
		_ = cmd.Process.Kill()
		_ = stream.Close()
		_ = cmd.Wait()
		return err
	}
	return cmd.Wait()
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: htool-ota pack|make-boot-control|verify|preflight|preflight-device|download-device|stage-validation|request-install|confirm-device|trial-deadline|discard-device|prune-device [options]")
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	dir := fs.String("dir", "", "OTA directory")
	switch args[0] {
	case "make-boot-control":
		output := fs.String("output", "", "new boot-control image file")
		sequence := fs.Uint64("sequence", 0, "initial confirmed release sequence")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *dir != "" || *output == "" {
			return errors.New("make-boot-control requires -output and -sequence")
		}
		data, err := otarecovery.InitialBootControl(*sequence)
		if err != nil {
			return err
		}
		return writeExclusive(*output, data)
	case "pack":
		meta := fs.String("metadata", "", "firmware build metadata JSON")
		boot := fs.String("boot", "", "boot image")
		rootfs := fs.String("rootfs", "", "rootfs image")
		partSize := fs.Uint64("part-bytes", 1900000000, "maximum bytes per asset")
		var m otabundle.Manifest
		m.Format, m.Purpose, m.Architecture, m.WorkspaceVersion = 1, "recovery-ota", "arm64", 1
		m.WorkspaceOverhead, m.WorkspaceMinInodes = otabundle.WorkspaceBytes, otabundle.WorkspaceInodes
		fs.Uint64Var(&m.ReleaseSequence, "sequence", 0, "release sequence")
		fs.Uint64Var(&m.MinimumRecovery, "minimum-recovery", 0, "minimum Recovery version")
		fs.Uint64Var(&m.RecoveryProtocol, "recovery-protocol", 0, "Recovery protocol")
		fs.Uint64Var(&m.ControlProtocol, "control-protocol", 0, "boot control protocol")
		fs.Uint64Var(&m.DataSchema, "data-schema", 0, "shared data schema")
		fs.Uint64Var(&m.DeploymentBytes, "deployment-bytes", 0, "deployment allocation budget")
		fs.Uint64Var(&m.DeploymentInodes, "deployment-inodes", 0, "deployment inode budget")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *dir == "" || *meta == "" || *boot == "" || *rootfs == "" {
			return errors.New("pack requires -dir, -metadata, -boot and -rootfs")
		}
		data, err := readSmall(*meta, otabundle.MaxManifest)
		if err != nil {
			return err
		}
		var build fwcheck.Metadata
		if err := json.Unmarshal(data, &build); err != nil {
			return err
		}
		m.Board, m.Flavor, m.Version, m.Layout, m.SourceCommit = build.Board, build.Flavor, build.Version, build.Layout, build.SourceCommit
		if m.Layout == otabundle.DirectoryLayout {
			m.Format, m.Purpose = 2, "directory-ota"
		}
		return pack(m, *boot, *rootfs, *dir, *partSize)
	case "preflight-device", "download-device":
		version := fs.String("version", "", "official GitHub release tag")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *version == "" || *dir != "" || fs.NArg() != 0 {
			return fmt.Errorf("%s requires -version", args[0])
		}
		if args[0] == "download-device" {
			return downloadDevice(*version)
		}
		return livePreflight(*version)
	case "stage-validation":
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *dir == "" {
			return errors.New("stage-validation requires -dir")
		}
		return stageValidation(*dir)
	case "request-install":
		version := fs.String("version", "", "staged release tag")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *version == "" || *dir != "" {
			return errors.New("request-install requires -version")
		}
		return requestInstall(*version)
	case "trial-deadline":
		if len(args) != 1 {
			return errors.New("trial-deadline takes no options")
		}
		return trialDeadline()
	case "runtime-allowed":
		if len(args) != 1 {
			return errors.New("runtime-allowed takes no options")
		}
		return runtimeAllowed()
	case "confirm-device":
		if len(args) != 1 {
			return errors.New("confirm-device takes no options")
		}
		return confirmDevice()
	case "prune-runtime-repair":
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		id := flags.Uint64("deployment", 0, "confirmed deployment")
		revision := flags.String("revision", "", "approved retained deployment list")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || *id == 0 || len(*revision) != 64 {
			return errors.New("prune-runtime-repair requires a deployment and cleanup revision")
		}
		return pruneRuntimeRepair(*id, *revision)
	case "discard-device", "prune-device":
		if len(args) != 1 {
			return fmt.Errorf("%s takes no options", args[0])
		}
		if args[0] == "prune-device" {
			return pruneDevice()
		}
		return discardDevice()
	case "verify", "preflight":
		var c otabundle.Capacity
		var devicePath string
		if args[0] == "preflight" {
			fs.StringVar(&devicePath, "device", "", "local device identity and capabilities JSON")
			fs.Uint64Var(&c.BootBytes, "boot-bytes", 0, "actual capacity of boot partition")
			fs.Uint64Var(&c.RootfsBytes, "rootfs-bytes", 0, "actual capacity of rootfs partition")
			fs.Uint64Var(&c.FreeBytes, "free-bytes", 0, "available bytes in userdata")
			fs.Uint64Var(&c.FreeInodes, "free-inodes", 0, "available inodes in userdata")
			fs.Uint64Var(&c.ReserveBytes, "reserve-bytes", 0, "bytes reserved for system and users")
		}
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *dir == "" {
			return errors.New("an OTA directory is required")
		}
		raw, err := readSmall(filepath.Join(*dir, manifestName), otabundle.MaxManifest)
		if err != nil {
			return err
		}
		m, err := otabundle.Parse(raw)
		if err != nil {
			return err
		}
		if args[0] == "preflight" {
			if devicePath == "" {
				return errors.New("preflight requires -device")
			}
			data, err := readSmall(devicePath, otabundle.MaxManifest)
			if err != nil {
				return err
			}
			var device otabundle.Device
			if err := json.Unmarshal(data, &device); err != nil {
				return err
			}
			if err := m.CheckCompatibility(device); err != nil {
				return err
			}
			required, err := m.Preflight(c)
			fmt.Printf("workspace_required_bytes=%d\n", required)
			return err
		}
		return verifyAssets(*dir, m)
	default:
		return errors.New("unknown OTA command")
	}
}

func main() {
	if os.Args[0] == "/init" {
		runRecoveryPID1()
		return
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
