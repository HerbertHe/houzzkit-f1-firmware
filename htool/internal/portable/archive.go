// Package portable implements htool's device-independent backup format.
package portable

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"regexp"
	"strings"
	"time"
)

const Version = 2
const MaxManifest = 1 << 20
const MaxItems = 1024
const MaxBytes = int64(64) << 30

var itemID = regexp.MustCompile("^[a-z][a-z0-9-]{0,79}$")

// ValidItemID reports whether id is safe as an archive item directory name.
func ValidItemID(id string) bool {
	return itemID.MatchString(id)
}

type DirectoryMetadata struct {
	UID, GID int
	Mode     int64
	ModTime  time.Time
	ACL      map[string]string
}

type Item struct {
	ID     string             `json:"id"`
	Kind   string             `json:"kind"`
	Name   string             `json:"name"`
	Source string             `json:"source,omitempty"`
	Status string             `json:"status"`
	Note   string             `json:"note,omitempty"`
	UID    int                `json:"uid,omitempty"`
	GID    int                `json:"gid,omitempty"`
	Root   *DirectoryMetadata `json:"root,omitempty"`
}

type Manifest struct {
	Version      int       `json:"version"`
	Created      time.Time `json:"created"`
	Kind         string    `json:"kind"`
	Profile      string    `json:"profile,omitempty"`
	Distribution string    `json:"distribution,omitempty"`
	Architecture string    `json:"architecture,omitempty"`
	Firmware     string    `json:"firmware,omitempty"`
	Device       string    `json:"device,omitempty"`
	Sensitive    bool      `json:"sensitive"`
	Items        []Item    `json:"items"`
}

type Digest struct {
	Entries int    `json:"entries"`
	Bytes   int64  `json:"bytes"`
	SHA256  string `json:"sha256"`
}

type Report struct {
	Manifest Manifest          `json:"manifest"`
	Items    map[string]Digest `json:"digests"`
	Complete bool              `json:"complete"`
	Issues   map[string]string `json:"issues,omitempty"`
}

type accumulator struct {
	value   hash.Hash
	entries int
	bytes   int64
}

type Writer struct {
	tar          *tar.Writer
	gzip         *gzip.Writer
	manifest     Manifest
	manifestHash string
	items        map[string]*accumulator
	paths        map[string]byte
	issues       map[string]string
	total        int64
}

func validManifest(m Manifest) error {
	if (m.Version != 1 && m.Version != Version) || (m.Kind != "backup" && m.Kind != "logs") ||
		m.Created.IsZero() || len(m.Items) == 0 || len(m.Items) > MaxItems {
		return errors.New("unsupported or invalid backup manifest")
	}
	seen := make(map[string]bool)
	for _, i := range m.Items {
		if !ValidItemID(i.ID) || seen[i.ID] || i.Kind == "" ||
			(i.Status != "ready" && i.Status != "skipped" && i.Status != "unavailable") {
			return errors.New("invalid backup item")
		}
		if d := i.Root; d != nil {
			if m.Version < 2 || m.Kind != "backup" || i.Status != "ready" ||
				d.UID < 0 || d.GID < 0 || d.Mode < 0 || d.Mode&^03777 != 0 ||
				!validACL(d.ACL) {
				return errors.New("invalid backup directory metadata")
			}
		}
		seen[i.ID] = true
	}
	return nil
}

func jsonEntry(w *tar.Writer, name string, data []byte) error {
	if len(data) > MaxManifest {
		return errors.New("archive index exceeds limit")
	}
	if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(data))}); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}

func newIndex(m Manifest) map[string]*accumulator {
	index := make(map[string]*accumulator)
	for _, item := range m.Items {
		if item.Status == "ready" {
			index[item.ID] = &accumulator{value: sha256.New()}
		}
	}
	return index
}

func NewWriter(dst io.Writer, m Manifest) (*Writer, error) {
	if err := validManifest(m); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	gz := gzip.NewWriter(dst)
	tw := tar.NewWriter(gz)
	if err := jsonEntry(tw, "manifest.json", encoded); err != nil {
		return nil, err
	}
	return &Writer{tar: tw, gzip: gz, manifest: m, manifestHash: fmt.Sprintf("%x", sha256.Sum256(encoded)),
		items: newIndex(m), paths: make(map[string]byte), issues: make(map[string]string)}, nil
}

func cleanRelative(name string) bool {
	return name != "" && name != "." && path.IsAbs(name) == false &&
		path.Clean(name) == name && name != ".." && !strings.HasPrefix(name, "../") &&
		!strings.ContainsAny(name, "\\\x00\r\n")
}

func entry(h *tar.Header, index map[string]*accumulator, paths map[string]byte) (string, string, error) {
	kind, rest, ok := strings.Cut(h.Name, "/")
	id, relative, hasPath := strings.Cut(rest, "/")
	if !ok || !hasPath || kind != "data" || index[id] == nil ||
		!cleanRelative(relative) || len(relative) > 4096 || len(paths) >= 250000 ||
		h.Uid < 0 || h.Gid < 0 || h.Size < 0 || h.Size > MaxBytes || h.Mode < 0 || h.Mode&^0777 != 0 {
		return "", "", fmt.Errorf("invalid archive entry %q", h.Name)
	}
	if _, exists := paths[h.Name]; exists {
		return "", "", fmt.Errorf("duplicate archive entry %q", h.Name)
	}
	for parent := path.Dir(relative); parent != "."; parent = path.Dir(parent) {
		if paths["data/"+id+"/"+parent] != tar.TypeDir {
			return "", "", fmt.Errorf("archive entry lacks a preceding parent directory: %q", h.Name)
		}
	}
	switch h.Typeflag {
	case tar.TypeReg:
		if h.Linkname != "" {
			return "", "", errors.New("regular entry has link data")
		}
	case tar.TypeDir:
		if h.Size != 0 || h.Linkname != "" {
			return "", "", errors.New("invalid directory entry")
		}
	case tar.TypeSymlink:
		resolved := path.Clean(path.Join(path.Dir(relative), h.Linkname))
		if h.Size != 0 || h.Linkname == "" || path.IsAbs(h.Linkname) ||
			strings.ContainsAny(h.Linkname, "\\\x00\r\n") || resolved == ".." || strings.HasPrefix(resolved, "../") {
			return "", "", fmt.Errorf("unsafe symbolic link %q", h.Name)
		}
	case tar.TypeLink:
		if h.Size != 0 || !strings.HasPrefix(h.Linkname, "data/"+id+"/") || paths[h.Linkname] != tar.TypeReg {
			return "", "", fmt.Errorf("invalid hard link %q", h.Name)
		}
	default:
		return "", "", fmt.Errorf("unsupported entry type %q", h.Typeflag)
	}
	if !validACL(h.Xattrs) || len(h.Xattrs) > 0 && h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg {
		return "", "", errors.New("unsupported archive extended attribute")
	}
	paths[h.Name] = h.Typeflag
	return id, relative, nil
}

func validACL(attrs map[string]string) bool {
	for key, value := range attrs {
		if (key != "system.posix_acl_access" && key != "system.posix_acl_default") || len(value) > 8192 {
			return false
		}
	}
	return true
}

func addDigest(a *accumulator, header *tar.Header, data []byte) error {
	if a.bytes > MaxBytes-header.Size {
		return errors.New("backup item exceeds size limit")
	}
	a.entries++
	a.bytes += header.Size
	attributes := struct {
		Name, Link, SHA256 string
		Type               byte
		Mode, Size         int64
		UID, GID           int
		ModTime            int64
		Xattrs             map[string]string
	}{header.Name, header.Linkname, hex.EncodeToString(data), header.Typeflag, header.Mode, header.Size,
		header.Uid, header.Gid, header.ModTime.Unix(), header.Xattrs}
	return json.NewEncoder(a.value).Encode(attributes)
}

func (w *Writer) HasIssues() bool { return len(w.issues) > 0 }

func (w *Writer) Warn(id, detail string) {
	if w.issues[id] == "" {
		w.issues[id] = detail
	}
}

func (w *Writer) Add(header *tar.Header, src io.Reader) error {
	id, _, err := entry(header, w.items, w.paths)
	if err != nil {
		return err
	}
	if w.total > MaxBytes-header.Size {
		return errors.New("archive exceeds expanded size limit")
	}
	w.total += header.Size
	digest := sha256.New()
	if err := w.tar.WriteHeader(header); err != nil {
		return err
	}
	if header.Size != 0 {
		if _, err := io.CopyN(io.MultiWriter(w.tar, digest), src, header.Size); err != nil {
			return err
		}
	}
	return addDigest(w.items[id], header, digest.Sum(nil))
}

type finalIndex struct {
	ManifestSHA256 string            `json:"manifestSha256"`
	Items          map[string]Digest `json:"items"`
	Issues         map[string]string `json:"issues,omitempty"`
}

func digests(index map[string]*accumulator) map[string]Digest {
	result := make(map[string]Digest, len(index))
	for id, a := range index {
		result[id] = Digest{Entries: a.entries, Bytes: a.bytes, SHA256: hex.EncodeToString(a.value.Sum(nil))}
	}
	return result
}

func (w *Writer) Close() error {
	footer, err := json.Marshal(finalIndex{w.manifestHash, digests(w.items), w.issues})
	if err != nil {
		return err
	}
	if err := jsonEntry(w.tar, "complete.json", footer); err != nil {
		return err
	}
	return errors.Join(w.tar.Close(), w.gzip.Close())
}

type Visitor func(item Item, name string, header *tar.Header, content io.Reader) error

// Read verifies the entire stream. A visitor must stage its output until Read succeeds.
func Read(src io.Reader, visit Visitor) (Report, error) {
	var report Report
	buffered := bufio.NewReader(src)
	gz, err := gzip.NewReader(buffered)
	if err != nil {
		return report, err
	}
	defer gz.Close()
	gz.Multistream(false)
	tw := tar.NewReader(gz)
	readIndex := func(h *tar.Header, name string) ([]byte, error) {
		if h.Name != name || h.Typeflag != tar.TypeReg || h.Size <= 0 || h.Size > MaxManifest {
			return nil, fmt.Errorf("invalid archive %s", name)
		}
		return io.ReadAll(tw)
	}
	header, err := tw.Next()
	if err != nil {
		return report, err
	}
	manifest, err := readIndex(header, "manifest.json")
	if err != nil {
		return report, err
	}
	if err := json.Unmarshal(manifest, &report.Manifest); err != nil {
		return report, err
	}
	if err := validManifest(report.Manifest); err != nil {
		return report, err
	}
	items := newIndex(report.Manifest)
	byID := make(map[string]Item, len(report.Manifest.Items))
	report.Complete = true
	for _, item := range report.Manifest.Items {
		byID[item.ID] = item
		report.Complete = report.Complete && item.Status != "unavailable"
	}
	paths := make(map[string]byte)
	var total int64
	for {
		header, err := tw.Next()
		if err != nil {
			return report, fmt.Errorf("archive completion record missing: %w", err)
		}
		if header.Name == "complete.json" {
			data, err := readIndex(header, "complete.json")
			if err != nil {
				return report, err
			}
			var footer finalIndex
			if err := json.Unmarshal(data, &footer); err != nil {
				return report, err
			}
			report.Items = digests(items)
			report.Issues = footer.Issues
			for id, issue := range report.Issues {
				if items[id] == nil || len(issue) == 0 || len(issue) > 1000 {
					return report, errors.New("invalid archive issue")
				}
				report.Complete = false
			}
			if footer.ManifestSHA256 != fmt.Sprintf("%x", sha256.Sum256(manifest)) || len(footer.Items) != len(report.Items) {
				return report, errors.New("archive manifest checksum mismatch")
			}
			for id, value := range report.Items {
				if footer.Items[id] != value {
					return report, fmt.Errorf("archive checksum mismatch: %s", id)
				}
			}
			if _, err := tw.Next(); err != io.EOF {
				return report, errors.New("unexpected entry after archive completion")
			}
			var end [1]byte
			if n, err := gz.Read(end[:]); n != 0 || err != io.EOF {
				return report, errors.New("archive compression stream did not end cleanly")
			}
			if _, err := buffered.Peek(1); err != io.EOF {
				return report, errors.New("unexpected data after archive")
			}
			return report, nil
		}
		id, name, err := entry(header, items, paths)
		if err != nil {
			return report, err
		}
		if total > MaxBytes-header.Size {
			return report, errors.New("archive exceeds expanded size limit")
		}
		total += header.Size
		digest := sha256.New()
		reader := io.TeeReader(tw, digest)
		if visit != nil {
			if err := visit(byID[id], name, header, reader); err != nil {
				return report, err
			}
		}
		if _, err := io.Copy(io.Discard, reader); err != nil {
			return report, err
		}
		if err := addDigest(items[id], header, digest.Sum(nil)); err != nil {
			return report, err
		}
	}
}
