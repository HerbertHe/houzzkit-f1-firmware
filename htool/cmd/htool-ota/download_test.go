package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
)

type otaTransport func(*http.Request) (*http.Response, error)

func (t otaTransport) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }

func TestDownloadPublishesOnlyVerifiedParts(t *testing.T) {
	dir := t.TempDir()
	name := otabundle.PartName(0)
	content := "OTA test content"
	h := sha256.New()
	_, _ = io.WriteString(h, content)
	asset := otabundle.File{Name: name, Bytes: uint64(len(content)), SHA256: sum(h)}
	body := content
	client := &http.Client{Transport: otaTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "github.com" || !strings.HasSuffix(r.URL.Path, "/"+name) || r.Header.Get("Accept-Encoding") != "identity" {
			t.Fatalf("unexpected download request %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
	})}
	body = strings.Repeat("x", len(content))
	err := fetchAsset(context.Background(), client, "https://github.com/test/", dir, asset, nil, nil)
	if err == nil {
		t.Fatal("accepted corrupted asset")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("corrupt download left a staged file: %v, %v", files, err)
	}
	body = content
	blocked := errors.New("test system reserve used by another process")
	if err := fetchAsset(context.Background(), client, "https://github.com/test/", dir, asset, func(uint64) error {
		return blocked
	}, nil); !errors.Is(err, blocked) {
		t.Fatalf("reserve failure was suppressed: %v", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("reserve failure left a staged file: %v, %v", files, err)
	}
	var downloaded uint64
	if err := fetchAsset(context.Background(), client, "https://github.com/test/", dir, asset, nil, func(bytes uint64) {
		downloaded = bytes
	}); err != nil {
		t.Fatal(err)
	}
	if downloaded != asset.Bytes {
		t.Fatalf("download progress = %d, want %d", downloaded, asset.Bytes)
	}
	if err := verifySavedAsset(filepath.Join(dir, name), asset); err != nil {
		t.Fatal(err)
	}
}
