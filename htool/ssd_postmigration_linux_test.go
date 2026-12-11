package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestClearSSDLowerDirectory(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "keep")
	if err := os.WriteFile(outside, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(dir, "data")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(child, "old"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	raw, err := os.ReadFile("/proc/self/fdinfo/" + strconv.FormatUint(uint64(file.Fd()), 10))
	if err != nil {
		t.Fatal(err)
	}
	var mountID string
	for _, line := range strings.Split(string(raw), "\n") {
		if value, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			mountID = strings.TrimSpace(value)
		}
	}
	if mountID == "" {
		t.Fatal("missing directory mount ID")
	}
	if err := clearSSDLowerDirectory(context.Background(), file, "0"); err == nil {
		t.Fatal("accepted an unrelated mount ID")
	}
	if err := clearSSDLowerDirectory(context.Background(), file, mountID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(child); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old data was not removed: %v", err)
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "keep" {
		t.Fatalf("cleanup touched symlink target: %q, %v", data, err)
	}
}
