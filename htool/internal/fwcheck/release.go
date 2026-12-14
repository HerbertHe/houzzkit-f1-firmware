package fwcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const Repository = "HerbertHe/houzzkit-f1-firmware"
const ReleasesURL = "https://github.com/" + Repository + "/releases"
const releaseIndexURL = "https://houzzkit.ibert.me/firmware/index.json"
const releaseIndexMaxAge = 36 * time.Hour
const board = "houzzkit-force1"
const otaLayout = "rockchip-gpt-recovery-ota-v1"
const directoryLayout = "rockchip-gpt-directory-ota-v2"

var versionTag = regexp.MustCompile(`^houzzkit-firmware-(ubuntu|armbian)-([0-9]{4}_[0-9]{2}_[0-9]{2})(?:_([1-9][0-9]*))?$`)

type Metadata struct {
	Version      string `json:"version"`
	SourceCommit string `json:"source_commit"`
	Flavor       string `json:"flavor"`
	Distribution string `json:"distribution_version"`
	Kernel       string `json:"kernel_release"`
	Layout       string `json:"partition_layout_id"`
	Board        string `json:"board"`
}

type asset struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	State string `json:"state"`
}

type release struct {
	Tag        string    `json:"tag_name"`
	Notes      string    `json:"body"`
	Published  string    `json:"published_at"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
	Assets     []asset   `json:"assets"`
	Metadata   *Metadata `json:"metadata,omitempty"`
}

type releaseIndex struct {
	Schema      int       `json:"schema"`
	GeneratedAt time.Time `json:"generated_at"`
	Releases    []release `json:"releases"`
}

type Download struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Bytes int64  `json:"bytes"`
}

type Candidate struct {
	Version   string     `json:"version"`
	URL       string     `json:"url"`
	Published string     `json:"published"`
	Notes     string     `json:"notes,omitempty"`
	Bytes     int64      `json:"bytes,omitempty"`
	Parts     int        `json:"parts,omitempty"`
	Downloads []Download `json:"downloads,omitempty"`
	OTA       bool       `json:"ota,omitempty"`
}

type Report struct {
	State     string     `json:"state"`
	Candidate *Candidate `json:"candidate,omitempty"`
}

type version struct {
	flavor string
	day    string
	serial uint64
}

func parseVersion(tag string) (version, bool) {
	match := versionTag.FindStringSubmatch(tag)
	if match == nil {
		return version{}, false
	}
	if _, err := time.Parse("2006_01_02", match[2]); err != nil {
		return version{}, false
	}
	v := version{flavor: match[1], day: match[2]}
	if match[3] != "" {
		var err error
		v.serial, err = strconv.ParseUint(match[3], 10, 64)
		if err != nil {
			return version{}, false
		}
	}
	return v, true
}

// ReleaseSequence is the monotonic per-flavor sequence used by Recovery.
func ReleaseSequence(tag, flavor string) (uint64, error) {
	v, ok := parseVersion(tag)
	if !ok || v.flavor != flavor || v.serial >= 1000000 {
		return 0, errors.New("invalid OTA release sequence")
	}
	day, err := strconv.ParseUint(strings.ReplaceAll(v.day, "_", ""), 10, 64)
	if err != nil {
		return 0, err
	}
	return day*1000000 + v.serial + 1, nil
}

func (v version) newerThan(other version) bool {
	return v.day > other.day || v.day == other.day && v.serial > other.serial
}

func checkReleaseRedirect(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Port() != "" || len(via) >= 4 {
		return errors.New("固件发布重定向无效")
	}
	if !isReleaseHost(req.URL.Hostname()) {
		return errors.New("固件发布重定向目标不受支持")
	}
	return nil
}

func NewClient() *http.Client {
	return &http.Client{Timeout: 7 * time.Second, CheckRedirect: checkReleaseRedirect}
}

func getJSON(ctx context.Context, client *http.Client, location string, limit int64, dst any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return false, err
	}
	if req.URL.Host == "api.github.com" {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, errors.New("无法连接固件发布服务，请检查设备网络")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden &&
		(resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "") {
		return false, errors.New("固件发布查询受到限流，请稍后再试")
	}
	if resp.StatusCode == http.StatusNotFound {
		return false, errAssetNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return false, errors.New("固件发布服务暂时不可用")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit || json.Unmarshal(data, dst) != nil {
		return false, errors.New("固件发布数据不完整或无法解析")
	}
	return strings.Contains(strings.Join(resp.Header.Values("Link"), ","), `rel="next"`), nil
}

var errAssetNotFound = errors.New("固件发布资产不存在")

// CheckOTARelease accepts only a newer, published release from the configured repository.
func CheckOTARelease(ctx context.Context, client *http.Client, installed Metadata, tag string) error {
	current, currentOK := parseVersion(installed.Version)
	target, targetOK := parseVersion(tag)
	if !currentOK || !targetOK || installed.Board != board ||
		current.flavor != installed.Flavor || target.flavor != installed.Flavor || !target.newerThan(current) {
		return errors.New("OTA 需要同发行版且高于本机的正式版本")
	}
	location := "https://api.github.com/repos/" + Repository + "/releases/tags/" + tag
	var row release
	if _, err := getJSON(ctx, client, location, 8<<20, &row); err != nil {
		return err
	}
	if row.Tag != tag || row.Draft || row.Prerelease || row.Published == "" {
		return errors.New("所选版本不是正式发布")
	}
	if !hasOTAManifest(row) {
		return errors.New("该正式版本尚未发布 OTA 清单")
	}
	return nil
}

func hasOTAManifest(r release) bool {
	for _, asset := range r.Assets {
		if asset.Name == "manifest.json" && asset.State == "uploaded" && asset.Size > 0 && asset.Size <= 64<<10 {
			return true
		}
	}
	return false
}

func releaseFiles(r release) (int64, int, []Download, bool) {
	image := r.Tag + ".img.zst"
	var sum int64
	var parts []int
	var downloads []Download
	var manifest, hashes, complete bool
	for _, a := range r.Assets {
		if a.State != "uploaded" || a.Size <= 0 {
			continue
		}
		url := ReleasesURL + "/download/" + r.Tag + "/"
		switch {
		case a.Name == r.Tag+".json":
			if manifest {
				return 0, 0, nil, false
			}
			manifest = true
		case a.Name == r.Tag+".sha256":
			if hashes {
				return 0, 0, nil, false
			}
			hashes = true
			downloads = append(downloads, Download{a.Name, url + a.Name, a.Size})
		case a.Name == image:
			if complete {
				return 0, 0, nil, false
			}
			complete = true
			downloads = append(downloads, Download{a.Name, url + a.Name, a.Size})
			if a.Size > (1<<63-1)-sum {
				return 0, 0, nil, false
			}
			sum += a.Size
		case strings.HasPrefix(a.Name, image+".part-"):
			suffix := strings.TrimPrefix(a.Name, image+".part-")
			part, err := strconv.Atoi(suffix)
			if err != nil || part < 0 || fmt.Sprintf("%03d", part) != suffix {
				return 0, 0, nil, false
			}
			parts = append(parts, part)
			downloads = append(downloads, Download{a.Name, url + a.Name, a.Size})
			if a.Size > (1<<63-1)-sum {
				return 0, 0, nil, false
			}
			sum += a.Size
		}
	}
	if !manifest || !hashes || len(parts) > 64 || complete && len(parts) != 0 || !complete && len(parts) == 0 {
		return 0, 0, nil, false
	}
	sort.Ints(parts)
	for i, part := range parts {
		if part != i {
			return 0, 0, nil, false
		}
	}
	sort.Slice(downloads, func(i, j int) bool { return downloads[i].Name < downloads[j].Name })
	return sum, len(parts), downloads, true
}

func Check(ctx context.Context, client *http.Client, installed Metadata) (Report, error) {
	if installed.Board != "" && installed.Board != board || (installed.Flavor != "ubuntu" && installed.Flavor != "armbian") {
		return Report{State: "unknown"}, nil
	}
	var index releaseIndex
	indexCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	_, err := getJSON(indexCtx, client, releaseIndexURL, 512<<10, &index)
	cancel()
	age := time.Since(index.GeneratedAt)
	if err == nil && index.Schema == 1 && age >= -5*time.Minute && age <= releaseIndexMaxAge {
		report, err := checkReleases(ctx, client, installed, index.Releases, true)
		if err == nil && (report.State == "available" || report.State == "current" ||
			report.State == "not-comparable") {
			return report, nil
		}
	}
	return checkReleaseAPI(ctx, client, installed)
}

func checkReleaseAPI(ctx context.Context, client *http.Client, installed Metadata) (Report, error) {
	const maxPages = 4
	var releases []release
	for page := 1; page <= maxPages; page++ {
		var rows []release
		location := fmt.Sprintf("https://api.github.com/repos/%s/releases?per_page=100&page=%d", Repository, page)
		next, err := getJSON(ctx, client, location, 8<<20, &rows)
		if err != nil {
			return Report{}, err
		}
		releases = append(releases, rows...)
		if !next {
			break
		}
		if page == maxPages {
			return Report{}, errors.New("发布列表超过查询范围，无法确认最新版本")
		}
	}
	return checkReleases(ctx, client, installed, releases, false)
}

func checkReleases(ctx context.Context, client *http.Client, installed Metadata, rows []release, indexed bool) (Report, error) {
	type releaseVersion struct {
		row   release
		order version
	}
	var releases []releaseVersion
	for _, row := range rows {
		v, ok := parseVersion(row.Tag)
		if ok && v.flavor == installed.Flavor && !row.Draft && !row.Prerelease && row.Published != "" {
			releases = append(releases, releaseVersion{row, v})
		}
	}
	if len(releases) == 0 {
		return Report{State: "no-match"}, nil
	}
	sort.Slice(releases, func(i, j int) bool { return releases[i].order.newerThan(releases[j].order) })
	current, comparable := parseVersion(installed.Version)
	report := Report{State: "unverified"}
	for _, entry := range releases {
		row, order := entry.row, entry.order
		notes := []rune(row.Notes)
		candidate := &Candidate{
			Version: row.Tag, URL: ReleasesURL + "/tag/" + row.Tag,
			Published: row.Published, Notes: string(notes[:min(len(notes), 4000)]),
		}
		if report.Candidate == nil {
			report.Candidate = candidate
		}
		bytes, parts, downloads, ok := releaseFiles(row)
		if !ok {
			continue
		}
		var meta Metadata
		if indexed {
			if row.Metadata == nil {
				continue
			}
			meta = *row.Metadata
		} else {
			location := ReleasesURL + "/download/" + row.Tag + "/" + row.Tag + ".json"
			if _, err := getJSON(ctx, client, location, 64<<10, &meta); err != nil {
				if errors.Is(err, errAssetNotFound) {
					continue
				}
				return Report{}, err
			}
		}
		if meta.Version != row.Tag || meta.Flavor != installed.Flavor || meta.Board != board ||
			meta.Layout == "" || (installed.Layout != "" && meta.Layout != installed.Layout) {
			continue
		}
		candidate.Bytes, candidate.Parts, candidate.Downloads = bytes, parts, downloads
		candidate.OTA = (installed.Layout == otaLayout || installed.Layout == directoryLayout) &&
			meta.Layout == installed.Layout && hasOTAManifest(row)
		report.Candidate = candidate
		switch {
		case !comparable || current.flavor != order.flavor || installed.Board == "" || installed.Layout == "":
			report.State = "not-comparable"
		case order.newerThan(current):
			report.State = "available"
		case current.newerThan(order):
			report.State = "ahead"
		default:
			report.State = "current"
		}
		return report, nil
	}
	return report, nil
}
