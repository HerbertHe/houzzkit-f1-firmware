package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
)

var errCorruptAsset = errors.New("saved OTA file does not match manifest size or digest")

func fetchReleaseManifest(ctx context.Context, client *http.Client, installed fwcheck.Metadata, version string) ([]byte, otabundle.Manifest, error) {
	if err := fwcheck.CheckOTARelease(ctx, client, installed, version); err != nil {
		return nil, otabundle.Manifest{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fwcheck.ReleasesURL+"/download/"+version+"/"+manifestName, nil)
	if err != nil {
		return nil, otabundle.Manifest{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, otabundle.Manifest{}, errors.New("无法下载 OTA 清单，请检查设备网络")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, otabundle.Manifest{}, errors.New("OTA 清单不可用")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, otabundle.MaxManifest+1))
	if err != nil {
		return nil, otabundle.Manifest{}, err
	}
	manifest, err := otabundle.Parse(raw)
	if err != nil {
		return nil, otabundle.Manifest{}, err
	}
	if manifest.Version != version {
		return nil, otabundle.Manifest{}, errors.New("OTA 清单与所选正式版本不一致")
	}
	return raw, manifest, nil
}

func verifySavedAsset(path string, a otabundle.File) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("unsafe staged OTA file %s", a.Name)
	}
	if uint64(info.Size()) != a.Bytes {
		return fmt.Errorf("%s: %w", a.Name, errCorruptAsset)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, int64(a.Bytes)+1))
	if err != nil {
		return err
	}
	if uint64(n) != a.Bytes || sum(h) != a.SHA256 {
		return fmt.Errorf("%s: %w", a.Name, errCorruptAsset)
	}
	return nil
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

type stagedWriter struct {
	dst    io.Writer
	check  func(uint64) error
	report func(uint64)
	wrote  uint64
	next   uint64
}

func (w *stagedWriter) Write(data []byte) (int, error) {
	if w.check != nil && w.wrote >= w.next {
		if err := w.check(w.wrote); err != nil {
			return 0, err
		}
		w.next = w.wrote + (64 << 20)
	}
	n, err := w.dst.Write(data)
	w.wrote += uint64(n)
	if w.report != nil {
		w.report(w.wrote)
	}
	return n, err
}

func fetchAsset(ctx context.Context, client *http.Client, base, dir string, a otabundle.File, check func(uint64) error, report func(uint64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+a.Name, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("unable to download %s", a.Name)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength >= 0 && uint64(resp.ContentLength) != a.Bytes {
		return fmt.Errorf("unexpected HTTP status or length for %s (status %s)", a.Name, strconv.Itoa(resp.StatusCode))
	}
	return saveAsset(resp.Body, dir, a, check, report)
}

func saveAsset(src io.Reader, dir string, a otabundle.File, check func(uint64) error, report func(uint64)) error {
	f, err := os.CreateTemp(dir, ".partial-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	h := sha256.New()
	writer := &stagedWriter{dst: io.MultiWriter(f, h), check: check, report: report}
	n, err := io.Copy(writer, io.LimitReader(src, int64(a.Bytes)+1))
	if err != nil {
		return fmt.Errorf("failed to stage %s: %w", a.Name, err)
	}
	if uint64(n) != a.Bytes || sum(h) != a.SHA256 {
		return fmt.Errorf("downloaded OTA checksum or length mismatch: %s", a.Name)
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, a.Name)); err != nil {
		return err
	}
	return syncDir(dir)
}

type assetStager func(dir string, a otabundle.File, check func(uint64) error, report func(uint64)) error

func downloadAssets(ctx context.Context, client *http.Client, dir string, m otabundle.Manifest, checkSpace func(uint64) error, progress func(uint64), verifying func()) error {
	base := fwcheck.ReleasesURL + "/download/" + m.Version + "/"
	return stageAssets(dir, m, checkSpace, progress, verifying, func(dir string, a otabundle.File, check func(uint64) error, report func(uint64)) error {
		return fetchAsset(ctx, client, base, dir, a, check, report)
	})
}

func stageAssets(dir string, m otabundle.Manifest, checkSpace func(uint64) error, progress func(uint64), verifying func(), stage assetStager) error {
	var verified uint64
	var remaining []otabundle.File
	for _, a := range m.Assets {
		path := filepath.Join(dir, a.Name)
		err := verifySavedAsset(path, a)
		switch {
		case err == nil:
			verified += a.Bytes
		case errors.Is(err, os.ErrNotExist):
			remaining = append(remaining, a)
		case errors.Is(err, errCorruptAsset):
			if err := os.Remove(path); err != nil {
				return err
			}
			if err := syncDir(dir); err != nil {
				return err
			}
			remaining = append(remaining, a)
		default:
			return err
		}
	}
	if progress != nil {
		progress(verified)
	}
	for _, a := range remaining {
		if err := checkSpace(verified); err != nil {
			return err
		}
		if err := stage(dir, a, func(written uint64) error {
			return checkSpace(verified + written)
		}, func(written uint64) {
			if progress != nil {
				progress(min(verified+written, m.DownloadBytes))
			}
		}); err != nil {
			return err
		}
		verified += a.Bytes
	}
	if err := checkSpace(verified); err != nil {
		return err
	}
	if verifying != nil {
		verifying()
	}
	return verifyAssets(dir, m)
}
