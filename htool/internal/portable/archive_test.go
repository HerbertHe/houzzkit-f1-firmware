package portable

import (
	"archive/tar"
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestStreamRoundTripAndTruncation(t *testing.T) {
	var data bytes.Buffer
	writer, err := NewWriter(&data, Manifest{
		Version: Version, Kind: "backup", Created: time.Now(), Items: []Item{{ID: "home", Kind: "home", Name: "sample", Status: "ready"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	add := func(header *tar.Header, payload string) {
		t.Helper()
		header.ModTime = time.Unix(100000, 0)
		if err := writer.Add(header, strings.NewReader(payload)); err != nil {
			t.Fatal(err)
		}
	}
	add(&tar.Header{Name: "data/home/doc", Typeflag: tar.TypeDir, Mode: 0750}, "")
	add(&tar.Header{Name: "data/home/doc/example", Typeflag: tar.TypeReg, Mode: 0600, Size: 3,
		Xattrs: map[string]string{"system.posix_acl_access": "AQID"}}, "abc")
	add(&tar.Header{Name: "data/home/hard", Typeflag: tar.TypeLink, Mode: 0600, Linkname: "data/home/doc/example"}, "")
	writer.Warn("home", "A source entry was skipped")
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	report, err := Read(bytes.NewReader(data.Bytes()), nil)
	if err != nil || report.Complete || report.Items["home"].Bytes != 3 || len(report.Issues) != 1 {
		t.Fatalf("unexpected report %#v (%v)", report, err)
	}
	for _, bad := range [][]byte{data.Bytes()[:data.Len()-1], append(bytes.Clone(data.Bytes()), 1)} {
		if _, err := Read(bytes.NewReader(bad), nil); err == nil {
			t.Fatal("invalid stream accepted")
		}
	}
}

func TestRejectsUnsafeEntries(t *testing.T) {
	for _, header := range []tar.Header{
		{Name: "data/home/../escape", Typeflag: tar.TypeReg, Mode: 0600},
		{Name: "data/home/sub/file", Typeflag: tar.TypeReg, Mode: 0600},
		{Name: "data/home/link", Typeflag: tar.TypeSymlink, Linkname: "../outside", Mode: 0777},
		{Name: "data/home/hard", Typeflag: tar.TypeLink, Linkname: "data/unrelated/content", Mode: 0600},
		{Name: "data/home/device", Typeflag: tar.TypeChar, Mode: 0600},
		{Name: "data/home/setuid", Typeflag: tar.TypeReg, Mode: 04755},
	} {
		writer, err := NewWriter(&bytes.Buffer{}, Manifest{Version: Version, Kind: "backup", Created: time.Now(),
			Items: []Item{{ID: "home", Kind: "home", Name: "test", Status: "ready"}}})
		if err != nil {
			t.Fatal(err)
		}
		if writer.Add(&header, nil) == nil {
			t.Fatalf("accepted %s", header.Name)
		}
	}
}

func TestArchiveDirectoryMetadataAndLegacyVersion(t *testing.T) {
	for _, version := range []int{1, Version} {
		manifest := Manifest{Version: version, Created: time.Now(), Kind: "backup",
			Items: []Item{{ID: "srv", Kind: "srv", Status: "ready"}}}
		if version == Version {
			manifest.Items[0].Root = &DirectoryMetadata{UID: 1001, GID: 1002, Mode: 02770, ModTime: time.Unix(100, 0),
				ACL: map[string]string{"system.posix_acl_default": "AgAAAA=="}}
		}
		var archive bytes.Buffer
		w, err := NewWriter(&archive, manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		report, err := Read(&archive, nil)
		if err != nil {
			t.Fatal(err)
		}
		d := report.Manifest.Items[0].Root
		if version == 1 && d != nil {
			t.Fatal("legacy archive contains unexpected root metadata")
		}
		if version == Version && (d == nil || d.UID != 1001 || d.GID != 1002 || d.Mode != 02770 ||
			!d.ModTime.Equal(time.Unix(100, 0)) || d.ACL["system.posix_acl_default"] != "AgAAAA==") {
			t.Fatalf("directory metadata lost: %+v", d)
		}
	}
}
