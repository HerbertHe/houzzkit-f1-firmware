package otabundle

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

// CheckTree verifies the names and types before passing a digest-checked
// firmware tree to the system tar extractor for ACL and xattr restoration.
func CheckTree(source io.Reader, maxEntries uint64, boot bool) error {
	tr := tar.NewReader(source)
	entries := make(map[string]byte)
	nameOf := func(name string) (string, bool) {
		name = strings.TrimPrefix(name, "./")
		name = strings.TrimSuffix(name, "/")
		return name, name == "." || name == "" || (!strings.HasPrefix(name, "/") &&
			path.Clean(name) == name && name != ".." && !strings.HasPrefix(name, "../"))
	}
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name, ok := nameOf(header.Name)
		if !ok || uint64(len(entries)) >= maxEntries {
			return errors.New("unsafe or oversized OTA filesystem tree")
		}
		if name == "" {
			name = "."
		}
		if _, exists := entries[name]; exists {
			return fmt.Errorf("duplicate entry in OTA tree: %s", name)
		}
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if entries[parent] != tar.TypeDir {
				return fmt.Errorf("OTA tree parent was not declared as a directory: %s", parent)
			}
		}
		if name == "." && header.Typeflag != tar.TypeDir {
			return errors.New("invalid root archive entry")
		}
		if boot && name != "." && (header.Typeflag != tar.TypeReg ||
			(name != "Image" && name != "board.dtb" && name != "initrd" && name != "extlinux.conf")) {
			return errors.New("unexpected deployment boot file")
		}
		switch header.Typeflag {
		case tar.TypeDir, tar.TypeReg, tar.TypeSymlink:
		case tar.TypeLink:
			link, safe := nameOf(header.Linkname)
			if !safe || entries[link] != tar.TypeReg {
				return errors.New("invalid hard link in OTA filesystem tree")
			}
		default:
			return fmt.Errorf("unsupported OTA filesystem entry type for %s", name)
		}
		entries[name] = header.Typeflag
	}
	if entries["."] != tar.TypeDir {
		return errors.New("OTA filesystem archive has no root directory")
	}
	if boot {
		for _, name := range []string{"Image", "board.dtb", "initrd", "extlinux.conf"} {
			if entries[name] != tar.TypeReg {
				return fmt.Errorf("missing deployment boot file %s", name)
			}
		}
	}
	// GNU tar pads the archive to its record size. Allow only zero padding.
	buffer := make([]byte, 4096)
	for {
		n, err := source.Read(buffer)
		for _, value := range buffer[:n] {
			if value != 0 {
				return errors.New("extra records after OTA filesystem tree")
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}
