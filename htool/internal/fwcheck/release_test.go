package fwcheck

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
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
	result, err := Check(context.Background(), client, installed)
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
		report, err := Check(context.Background(), client, current)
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
	report, err := Check(context.Background(), client, local)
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
	if _, err := Check(context.Background(), client, Metadata{Flavor: "ubuntu"}); err == nil {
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
