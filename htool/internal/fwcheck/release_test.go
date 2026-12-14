package fwcheck

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(code int, input any) *http.Response {
	b, _ := json.Marshal(input)
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(b)))}
}

func fixture(tag string) release {
	return release{Tag: tag, Published: "2026-11-26T08:00:00Z", Assets: []asset{
		{Name: tag + ".img.zst.part-001", Size: 49, State: "uploaded"},
		{Name: tag + ".sha256", Size: 5, State: "uploaded"},
		{Name: tag + ".json", Size: 60, State: "uploaded"},
		{Name: tag + ".img.zst.part-000", Size: 51, State: "uploaded"},
	}}
}

func TestCheckUsesCompleteReleaseListAndNumericOrder(t *testing.T) {
	installed := Metadata{Flavor: "ubuntu", Version: "houzzkit-firmware-ubuntu-2026_11_26", Board: board, Layout: "single"}
	chosen := fixture(installed.Version + "_10")
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.github.com" {
			if r.URL.Query().Get("page") == "1" {
				preview := fixture("houzzkit-firmware-ubuntu-2026_11_30")
				preview.Prerelease = true
				draft := fixture("houzzkit-firmware-ubuntu-2026_11_29")
				draft.Draft = true
				resp := response(http.StatusOK, []release{fixture(installed.Version + "_2"), fixture("houzzkit-firmware-armbian-2026_11_30"), preview, draft})
				resp.Header.Add("Link", `<https://invalid.invalid/>; rel="next"`)
				return resp, nil
			}
			return response(http.StatusOK, []release{chosen}), nil
		}
		if r.URL.String() != ReleasesURL+"/download/"+chosen.Tag+"/"+chosen.Tag+".json" {
			t.Fatalf("unexpected metadata request %s", r.URL)
		}
		return response(http.StatusOK, Metadata{Flavor: "ubuntu", Version: chosen.Tag, Board: board, Layout: "single"}), nil
	})}
	result, err := checkReleaseAPI(context.Background(), client, installed)
	if err != nil || result.State != "available" || result.Candidate.Version != chosen.Tag ||
		result.Candidate.Bytes != 100 || result.Candidate.Parts != 2 || !strings.HasSuffix(result.Candidate.Downloads[0].Name, "part-000") {
		t.Fatalf("result %+v, error %v", result, err)
	}
}

func TestCheckKeepsReleaseLinkWhenPartsOrLayoutDoNotMatch(t *testing.T) {
	current := Metadata{Flavor: "armbian", Board: board, Layout: "single", Version: "houzzkit-firmware-armbian-2026_11_25"}
	candidate := fixture("houzzkit-firmware-armbian-2026_11_26_1")
	for _, missing := range []bool{true, false} {
		r := candidate
		if missing {
			r.Assets = r.Assets[:3]
		}
		client := &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "api.github.com" {
				return response(http.StatusOK, []release{r}), nil
			}
			return response(http.StatusOK, Metadata{Flavor: "armbian", Version: r.Tag, Board: board, Layout: "other"}), nil
		})}
		report, err := checkReleaseAPI(context.Background(), client, current)
		if err != nil || report.State != "unverified" || report.Candidate.URL == "" || len(report.Candidate.Downloads) != 0 {
			t.Fatalf("report %+v, error %v", report, err)
		}
	}
}

func TestCheckSkipsIncompatibleAndIncompleteReleases(t *testing.T) {
	const currentTag = "houzzkit-firmware-ubuntu-2026_11_26"
	target := fixture(currentTag + "_1")
	target.Assets = append(target.Assets, asset{Name: "manifest.json", Size: 128, State: "uploaded"})
	wrongLayout := fixture(currentTag + "_2")
	missingMetadata := fixture(currentTag + "_3")
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.github.com" {
			return response(http.StatusOK, []release{wrongLayout, missingMetadata, target}), nil
		}
		switch {
		case strings.Contains(r.URL.Path, "/"+missingMetadata.Tag+"/"):
			return response(http.StatusNotFound, nil), nil
		case strings.Contains(r.URL.Path, "/"+wrongLayout.Tag+"/"):
			return response(http.StatusOK, Metadata{Flavor: "ubuntu", Board: board, Layout: otaLayout, Version: wrongLayout.Tag}), nil
		default:
			return response(http.StatusOK, Metadata{Flavor: "ubuntu", Board: board, Layout: directoryLayout, Version: target.Tag}), nil
		}
	})}
	local := Metadata{Flavor: "ubuntu", Board: board, Layout: directoryLayout, Version: currentTag}
	report, err := checkReleaseAPI(context.Background(), client, local)
	candidate := report.Candidate
	if err != nil || report.State != "available" || candidate == nil || candidate.Version != target.Tag ||
		!candidate.OTA || candidate.Parts != 2 || len(candidate.Downloads) != 3 {
		t.Fatalf("report %+v, candidate %+v, error %v", report, candidate, err)
	}
}

func TestCheckRejectsIncompletePagination(t *testing.T) {
	client := &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
		resp := response(http.StatusOK, []release{})
		resp.Header.Add("Link", `<https://api.github.com/page>; rel="next"`)
		return resp, nil
	})}
	if _, err := checkReleaseAPI(context.Background(), client, Metadata{Flavor: "ubuntu"}); err == nil {
		t.Fatal("incomplete pagination was accepted")
	}
}

func TestCheckOTAReleaseRejectsUnpublishedAndOlderVersions(t *testing.T) {
	installed := Metadata{Flavor: "ubuntu", Version: "houzzkit-firmware-ubuntu-2026_11_26_2", Board: board}
	tag := "houzzkit-firmware-ubuntu-2026_11_26_10"
	row := fixture(tag)
	calls := 0
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if want := "https://api.github.com/repos/" + Repository + "/releases/tags/" + tag; r.URL.String() != want {
			t.Fatalf("requested %s, want %s", r.URL, want)
		}
		return response(http.StatusOK, row), nil
	})}
	ctx := context.Background()
	for _, invalid := range []string{installed.Version, "houzzkit-firmware-armbian-2026_12_01", "../other"} {
		if CheckOTARelease(ctx, client, installed, invalid) == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}
	if calls != 0 {
		t.Fatal("queried GitHub for an invalid OTA tag")
	}
	if CheckOTARelease(ctx, client, installed, tag) == nil {
		t.Fatal("accepted a release without OTA metadata")
	}
	row.Assets = append(row.Assets, asset{Name: "manifest.json", Size: 128, State: "uploaded"})
	row.Prerelease = true
	if CheckOTARelease(ctx, client, installed, tag) == nil {
		t.Fatal("accepted a pre-release")
	}
	row.Prerelease = false
	if err := CheckOTARelease(ctx, client, installed, tag); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseProxySkipsAPIAndPreservesDownloadHeadersAndRedirects(t *testing.T) {
	client, err := NewProxyClient("https://proxy.example/mirror")
	if err != nil {
		t.Fatal(err)
	}
	transport := client.Transport.(releaseProxyTransport)
	var requests []string
	transport.base = transportFunc(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.URL.String())
		switch len(requests) {
		case 1:
			if !strings.HasSuffix(r.URL.String(), "/repos/test/releases?page=2") || r.Header.Get("Accept") == "" {
				t.Fatal("direct API request lost its query or headers")
			}
			return response(200, map[string]string{}), nil
		case 2:
			if r.Header.Get("Range") != "bytes=128-" {
				t.Fatal("proxy request lost its download range")
			}
			res := response(302, nil)
			res.Header.Set("Location", "/cached/asset")
			return res, nil
		default:
			return response(206, nil), nil
		}
	})
	client.Transport = transport
	var metadata map[string]string
	if _, err := getJSON(context.Background(), client, "https://api.github.com/repos/test/releases?page=2", 4096, &metadata); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodGet, "https://github.com/test/asset", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=128-")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(requests) != 3 || requests[0] != "https://api.github.com/repos/test/releases?page=2" ||
		requests[1] != "https://proxy.example/mirror/https://github.com/test/asset" ||
		requests[2] != "https://proxy.example/cached/asset" {
		t.Fatalf("unexpected proxy URLs: %v", requests)
	}
	direct, err := NewProxyClient("")
	if err != nil || direct.Transport != nil {
		t.Fatal("empty settings must use direct requests")
	}
	for _, invalid := range []string{"http://proxy.example", "https://user:secret@proxy.example", "https://proxy.example/?url=", "https://proxy.example/#fragment"} {
		if _, err := NormalizeProxyPrefix(invalid); err == nil {
			t.Errorf("accepted invalid proxy: %q", invalid)
		}
	}
}

func TestCheckUsesPagesIndexForBothFlavors(t *testing.T) {
	for _, flavor := range []string{"ubuntu", "armbian"} {
		t.Run(flavor, func(t *testing.T) {
			tag := "houzzkit-firmware-" + flavor + "-2026_12_14_2"
			target := fixture(tag)
			target.Assets = append(target.Assets, asset{Name: "manifest.json", Size: 128, State: "uploaded"})
			target.Metadata = &Metadata{Version: tag, Flavor: flavor, Board: board, Layout: directoryLayout}
			wrongLayout := fixture(tag[:len(tag)-1] + "3")
			wrongLayout.Metadata = &Metadata{Version: wrongLayout.Tag, Flavor: flavor, Board: board, Layout: otaLayout}
			client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != releaseIndexURL {
					t.Fatalf("unexpected request: %s", r.URL)
				}
				return response(http.StatusOK, releaseIndex{1, time.Now(), []release{wrongLayout, target}}), nil
			})}
			installed := Metadata{Version: strings.TrimSuffix(tag, "_2"), Flavor: flavor, Board: board, Layout: directoryLayout}
			report, err := Check(context.Background(), client, installed)
			if err != nil || report.State != "available" || report.Candidate == nil ||
				report.Candidate.Version != tag || !report.Candidate.OTA {
				t.Fatalf("report %+v, error %v", report, err)
			}
		})
	}
}

func TestCheckFallsBackToAPIForInvalidPagesIndex(t *testing.T) {
	installed := Metadata{Version: "houzzkit-firmware-armbian-2026_12_14", Flavor: "armbian", Board: board, Layout: directoryLayout}
	tag := installed.Version + "_2"
	for _, entry := range []struct {
		name  string
		code  int
		index releaseIndex
	}{
		{"unavailable", http.StatusNotFound, releaseIndex{}},
		{"unknown schema", http.StatusOK, releaseIndex{2, time.Now(), nil}},
		{"stale", http.StatusOK, releaseIndex{1, time.Now().Add(-48 * time.Hour), nil}},
		{"no compatible release", http.StatusOK, releaseIndex{1, time.Now(), []release{fixture(tag)}}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Host {
				case "houzzkit.ibert.me":
					return response(entry.code, entry.index), nil
				case "api.github.com":
					return response(http.StatusOK, []release{fixture(tag)}), nil
				case "github.com":
					return response(http.StatusOK, Metadata{Version: tag, Flavor: "armbian", Board: board, Layout: directoryLayout}), nil
				default:
					t.Fatalf("unexpected request: %s", r.URL)
					return nil, nil
				}
			})}
			report, err := Check(context.Background(), client, installed)
			if err != nil || report.State != "available" || report.Candidate == nil || report.Candidate.Version != tag {
				t.Fatalf("report %+v, error %v", report, err)
			}
		})
	}
}
