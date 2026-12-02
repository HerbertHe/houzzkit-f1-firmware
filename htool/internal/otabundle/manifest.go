// Package otabundle describes and verifies a single-slot Recovery OTA payload.
package otabundle

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

const (
	MaxManifest     = 64 << 10
	MaxParts        = 64
	WorkspaceBytes  = 64 << 20
	WorkspaceInodes = 2*MaxParts + 16
)

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
var digest = regexp.MustCompile(`^[0-9a-f]{64}$`)
var commit = regexp.MustCompile(`^[0-9a-f]{40}$`)

type File struct {
	Name   string `json:"name"`
	Bytes  uint64 `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type Manifest struct {
	Format             int    `json:"format"`
	Purpose            string `json:"purpose"`
	Board              string `json:"board"`
	Architecture       string `json:"architecture"`
	Flavor             string `json:"flavor"`
	Version            string `json:"version"`
	SourceCommit       string `json:"source_commit"`
	Layout             string `json:"layout"`
	ReleaseSequence    uint64 `json:"release_sequence"`
	MinimumRecovery    uint64 `json:"minimum_recovery"`
	RecoveryProtocol   uint64 `json:"recovery_protocol"`
	ControlProtocol    uint64 `json:"control_protocol"`
	DataSchema         uint64 `json:"data_schema"`
	WorkspaceVersion   int    `json:"workspace_version"`
	WorkspaceOverhead  uint64 `json:"workspace_overhead_bytes"`
	WorkspaceMinInodes uint64 `json:"workspace_min_inodes"`
	DownloadBytes      uint64 `json:"download_bytes"`
	DownloadSHA256     string `json:"download_sha256"`
	Assets             []File `json:"assets"`
	Boot               File   `json:"boot"`
	Rootfs             File   `json:"rootfs"`
	DeploymentBytes    uint64 `json:"deployment_bytes,omitempty"`
	DeploymentInodes   uint64 `json:"deployment_inodes,omitempty"`
}

const DirectoryLayout = "rockchip-gpt-directory-ota-v2"

func (m Manifest) PayloadNames() (string, string) {
	if m.Layout == DirectoryLayout {
		return "boot.tar", "rootfs.tar"
	}
	return "boot.img", "rootfs.img"
}

const SingleAsset = "firmware-ota.tar.zst"

func PartName(index int) string { return fmt.Sprintf("%s.part-%03d", SingleAsset, index) }

func validFile(f File, name string) bool {
	return f.Name == name && f.Bytes > 0 && f.Bytes <= 64<<30 && digest.MatchString(f.SHA256)
}

func (m Manifest) Validate() error {
	boot, root := m.PayloadNames()
	directory := m.Layout == DirectoryLayout
	if directory {
		if m.Format != 2 || m.Purpose != "directory-ota" || m.RecoveryProtocol != 2 || m.MinimumRecovery != 2 ||
			m.ControlProtocol != 2 || m.DataSchema != 2 || m.DeploymentBytes < m.Rootfs.Bytes ||
			m.DeploymentBytes > 64<<30 || m.DeploymentInodes == 0 || m.DeploymentInodes > 1<<26 {
			return errors.New("invalid directory OTA deployment declaration")
		}
	} else if m.Format != 1 || m.Purpose != "recovery-ota" || m.DeploymentBytes != 0 || m.DeploymentInodes != 0 {
		return errors.New("invalid partition OTA declaration")
	}
	if m.Board != "houzzkit-force1" || m.Architecture != "arm64" ||
		(m.Flavor != "ubuntu" && m.Flavor != "armbian") ||
		!identifier.MatchString(m.Version) || !identifier.MatchString(m.Layout) ||
		!commit.MatchString(m.SourceCommit) || !validFile(m.Boot, boot) || !validFile(m.Rootfs, root) {
		return errors.New("invalid OTA identity or partition images")
	}
	if m.Layout == "rockchip-gpt-single-rootfs-v1" ||
		m.ReleaseSequence == 0 || m.MinimumRecovery == 0 ||
		m.RecoveryProtocol == 0 || m.ControlProtocol == 0 || m.DataSchema == 0 {
		return errors.New("OTA requires a provisioned Recovery layout and protocol versions")
	}
	if m.WorkspaceVersion != 1 || m.WorkspaceOverhead != WorkspaceBytes || m.WorkspaceMinInodes != WorkspaceInodes ||
		len(m.Assets) == 0 || len(m.Assets) > MaxParts || !digest.MatchString(m.DownloadSHA256) {
		return errors.New("invalid workspace or asset declaration")
	}
	var sum uint64
	for i, asset := range m.Assets {
		name := SingleAsset
		if len(m.Assets) > 1 {
			name = PartName(i)
		}
		if !validFile(asset, name) || sum+asset.Bytes > 64<<30 {
			return errors.New("invalid OTA asset size, digest or order")
		}
		sum += asset.Bytes
	}
	if sum != m.DownloadBytes || len(m.Assets) == 1 && m.Assets[0].SHA256 != m.DownloadSHA256 {
		return errors.New("inconsistent OTA compressed size or digest")
	}
	return nil
}

func (m Manifest) Encode() ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	return append(b, '\n'), err
}

func Parse(data []byte) (Manifest, error) {
	var m Manifest
	if len(data) > MaxManifest || json.Unmarshal(data, &m) != nil {
		return m, errors.New("invalid OTA manifest")
	}
	encoded, err := m.Encode()
	if err != nil {
		return m, err
	}
	if !bytes.Equal(encoded, data) {
		return m, errors.New("OTA manifest must use canonical encoding")
	}
	return m, nil
}

func VerifyExpanded(src io.Reader, m Manifest) error {
	return WriteExpanded(src, m, [2]io.Writer{})
}

// WriteExpanded verifies the archive while streaming each image to its
// corresponding destination. A nil destination only checks that image.
func WriteExpanded(src io.Reader, m Manifest, targets [2]io.Writer) error {
	// Two fixed headers, padded image contents and the two required end blocks.
	padded := func(n uint64) int64 { return int64((n + 511) / 512 * 512) }
	bounded := &io.LimitedReader{R: src, N: 2048 + padded(m.Boot.Bytes) + padded(m.Rootfs.Bytes)}
	tarball := tar.NewReader(bounded)
	for i, expected := range []File{m.Boot, m.Rootfs} {
		h, err := tarball.Next()
		if err != nil || h.Typeflag != tar.TypeReg || h.Name != expected.Name || uint64(h.Size) != expected.Bytes ||
			h.Linkname != "" || len(h.PAXRecords) != 0 || len(h.Xattrs) != 0 {
			return fmt.Errorf("unexpected OTA tar entry for %s", expected.Name)
		}
		hash := sha256.New()
		var dst io.Writer = hash
		if targets[i] != nil {
			dst = io.MultiWriter(hash, targets[i])
		}
		n, err := io.Copy(dst, tarball)
		if err != nil || uint64(n) != expected.Bytes || hex.EncodeToString(hash.Sum(nil)) != expected.SHA256 {
			return fmt.Errorf("OTA image verification failed for %s", expected.Name)
		}
	}
	if _, err := tarball.Next(); err != io.EOF || bounded.N != 0 {
		return errors.New("unexpected extra or invalid OTA tar entry")
	}
	var end [1]byte
	if n, err := src.Read(end[:]); n != 0 || err != io.EOF {
		return errors.New("unexpected data after OTA tar archive")
	}
	return nil
}

type Device struct {
	Board             string `json:"board"`
	Architecture      string `json:"architecture"`
	Flavor            string `json:"flavor"`
	Layout            string `json:"layout"`
	RecoveryVersion   uint64 `json:"recovery_version"`
	RecoveryProtocol  uint64 `json:"recovery_protocol"`
	ControlProtocol   uint64 `json:"control_protocol"`
	DataSchema        uint64 `json:"data_schema"`
	ConfirmedSequence uint64 `json:"confirmed_sequence"`
}

func (m Manifest) CheckCompatibility(d Device) error {
	return m.checkCompatibility(d, false)
}

func (m Manifest) CheckRecoveryCompatibility(d Device) error {
	return m.checkCompatibility(d, true)
}

func (m Manifest) checkCompatibility(d Device, reinstall bool) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if m.Board != d.Board || m.Architecture != d.Architecture ||
		m.Flavor != d.Flavor || m.Layout != d.Layout {
		return errors.New("OTA does not match the device identity or layout")
	}
	if d.RecoveryVersion < m.MinimumRecovery || d.RecoveryProtocol != m.RecoveryProtocol ||
		d.ControlProtocol != m.ControlProtocol || d.DataSchema != m.DataSchema {
		return errors.New("incompatible Recovery, boot-control or shared-data protocol")
	}
	if d.ConfirmedSequence == 0 || m.ReleaseSequence < d.ConfirmedSequence ||
		(!reinstall && m.ReleaseSequence == d.ConfirmedSequence) {
		return errors.New("OTA requires a known confirmed sequence and a newer release")
	}
	return nil
}

type Capacity struct {
	BootBytes, RootfsBytes, FreeBytes, FreeInodes, ReserveBytes uint64
}

// Preflight budgets complete raw copies of the two current partitions.
func (m Manifest) Preflight(c Capacity) (uint64, error) {
	return m.PreflightRemaining(c, 0)
}

// stagedBytes accounts for bundle data already occupying workspace; it conveys no verification status.
func (m Manifest) PreflightRemaining(c Capacity, stagedBytes uint64) (uint64, error) {
	if err := m.Validate(); err != nil {
		return 0, err
	}
	if c.ReserveBytes == 0 {
		return 0, errors.New("a positive system space reservation is required")
	}
	if c.BootBytes < m.Boot.Bytes || m.Layout != DirectoryLayout && c.RootfsBytes < m.Rootfs.Bytes {
		return 0, errors.New("OTA image exceeds its target partition")
	}
	if stagedBytes > m.DownloadBytes {
		return 0, errors.New("invalid resumed OTA byte count")
	}
	required := m.DownloadBytes - stagedBytes + m.WorkspaceOverhead
	requiredInodes := m.WorkspaceMinInodes
	additional := []uint64{c.BootBytes, c.RootfsBytes}
	if m.Layout == DirectoryLayout {
		additional = []uint64{m.DeploymentBytes}
		requiredInodes += m.DeploymentInodes
	}
	for _, n := range additional {
		if n > ^uint64(0)-required {
			return 0, errors.New("invalid OTA space requirement")
		}
		required += n
	}
	if c.FreeBytes < c.ReserveBytes || c.FreeBytes-c.ReserveBytes < required || c.FreeInodes < requiredInodes {
		return required, errors.New("insufficient OTA workspace after reserving system space")
	}
	return required, nil
}
