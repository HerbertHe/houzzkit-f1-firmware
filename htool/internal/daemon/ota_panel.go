package daemon

import (
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const panelSnapshot = "/userdata/.houzzkit-ota-control/onepanel"
const panelStatusFile = "/userdata/.houzzkit-ota-control/onepanel-result.json"
const panelRootMarker = "/etc/htool/ota-panel.json"
const panelHold = "/etc/htool/ota-panel-hold"
const panelMaxBytes = 384 << 20

var panelUnits = []string{"1panel-core", "1panel-agent"}
var panelVersion = regexp.MustCompile("^[vV]?2[.][0-9]+[.][0-9]+([-+][0-9A-Za-z.+-]+)?$")
var panelLang = regexp.MustCompile("^[a-zA-Z_][a-zA-Z0-9_-]{0,19}[.]sh$")

type otaPanelStatus struct {
	State    string     `json:"state"`
	Version  string     `json:"version,omitempty"`
	Detail   string     `json:"detail,omitempty"`
	Bytes    uint64     `json:"bytes,omitempty"`
	Updated  *time.Time `json:"updated,omitempty"`
	DataOnly bool       `json:"dataOnly,omitempty"`
}

type otaPanelFile struct {
	Name   string
	Size   int64
	SHA256 string
}

type otaPanelSnapshot struct {
	Version string
	Enabled []string
	Files   []otaPanelFile
}

type otaPanelBoot struct {
	Firmware     string
	SourceCommit string
	Version      string
	Enabled      []string
}

func panelUnit(name string) string {
	return fmt.Sprintf(`[Unit]
Description=1Panel, a modern open source linux panel
After=syslog.target network-online.target
Wants=network-online.target

[Service]
ExecStart=/usr/bin/%s
ExecReload=/bin/kill -s HUP $MAINPID
Restart=always
RestartSec=5
StartLimitIntervalSec=3600
StartLimitBurst=5
StartLimitAction=none
LimitNOFILE=1048576
LimitNPROC=1048576
LimitCORE=1048576
Delegate=yes
KillMode=mixed
TimeoutStopSec=90

[Install]
WantedBy=multi-user.target
`, name)
}

func supportedPanelVersion(version string) bool {
	return version == "v2（本机版本）" || len(version) <= 64 && panelVersion.MatchString(version)
}

func panelUnitLines(s string) []string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	return slices.DeleteFunc(lines, func(line string) bool { return line == "" || strings.HasPrefix(line, "#") })
}

func panelUnitSupported(file, name string) bool {
	if trustedIdentityRecord(file, false) != nil {
		return false
	}
	info, err := os.Lstat(file)
	if err != nil || info.Size() > 8192 {
		return false
	}
	data, err := os.ReadFile(file)
	return err == nil && slices.Equal(panelUnitLines(string(data)), panelUnitLines(panelUnit(name)))
}

func panelOwnedFile(path string, max int64) (int64, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return 0, errors.New("文件缺失或被重定向")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Size() == 0 || info.Size() > max {
		return 0, errors.New("文件属主、权限或大小不受支持")
	}
	return info.Size(), nil
}

func inspectOTAPanel(root string) (otaPanelStatus, otaPanelSnapshot) {
	return inspectPanelInstallation(root, true)
}

func inspectPanelInstallation(root string, requireData bool) (otaPanelStatus, otaPanelSnapshot) {
	status := otaPanelStatus{State: "absent"}
	var snapshot otaPanelSnapshot
	relevant := []string{"usr/local/bin/1pctl", "usr/local/bin/1panel-core", "etc/systemd/system/1panel.service",
		"etc/systemd/system/1panel-core.service", "etc/systemd/system/1panel-agent.service"}
	found := false
	for _, path := range relevant {
		if _, err := os.Lstat(filepath.Join(root, path)); !errors.Is(err, os.ErrNotExist) {
			found = true
			break
		}
	}
	if !found {
		if db, err := os.Lstat(userdataPanel + "/db/core.db"); !errors.Is(err, os.ErrNotExist) {
			return otaPanelStatus{State: "manual", DataOnly: err == nil && db.Mode().IsRegular(),
				Detail: "检测到面板数据，缺少官方原生安装文件。"}, snapshot
		}
		return status, snapshot
	}
	status.State = "manual"
	fail := func(detail string) (otaPanelStatus, otaPanelSnapshot) {
		status.Detail = detail
		status.Bytes = 0
		return status, otaPanelSnapshot{}
	}
	dataDir, err := os.Readlink(filepath.Join(root, "opt/1panel"))
	if err != nil || dataDir != userdataPanel {
		return fail("1Panel 数据路径不是固件受管的 /opt/1panel。")
	}
	if requireData {
		if _, err := panelOwnedFile(userdataPanel+"/db/core.db", 1<<62); err != nil {
			return fail("缺少可信的 1Panel v2 数据库。")
		}
	}
	localBin := filepath.Join(root, "usr/local/bin")
	control := filepath.Join(localBin, "1pctl")
	size, err := panelOwnedFile(control, 256<<10)
	if err != nil {
		return fail("无法识别官方 1pctl 安装。")
	}
	script, err := os.ReadFile(control)
	if err != nil {
		return fail("无法读取 1pctl。")
	}
	var base, version string
	for _, line := range strings.Split(string(script), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			value = strings.Trim(strings.TrimSpace(value), "\"'")
			switch key {
			case "BASE_DIR":
				base = value
			case "ORIGINAL_VERSION":
				version = value
			}
		}
	}
	if version == "version" {
		version = "v2（本机版本）"
	}
	if base != "/opt" || !supportedPanelVersion(version) {
		return fail("仅支持可识别版本的 1Panel v2 默认目录安装。")
	}
	status.Version, snapshot.Version = version, version
	snapshot.Files = append(snapshot.Files, otaPanelFile{Name: "1pctl", Size: size})
	status.Bytes = uint64(size)
	for _, name := range panelUnits {
		unit := filepath.Join(root, "etc/systemd/system", name+".service")
		if !panelUnitSupported(unit, name) {
			return fail("发现缺失或自定义的 1Panel systemd 单元。")
		}
		extras, err := os.ReadDir(unit + ".d")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fail("无法检查 1Panel 服务配置。")
		}
		for _, file := range extras {
			if file.Name() != "50-userdata-identity.conf" && file.Name() != "60-houzzkit-ota.conf" {
				return fail("发现自定义的 1Panel 服务配置。")
			}
		}
		enabled := filepath.Join(root, "etc/systemd/system/multi-user.target.wants", name+".service")
		if target, err := os.Readlink(enabled); err == nil {
			if target != "../"+name+".service" && target != "/etc/systemd/system/"+name+".service" {
				return fail("1Panel 开机启用链接不受支持。")
			}
			snapshot.Enabled = append(snapshot.Enabled, name)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fail("无法检查 1Panel 开机启用状态。")
		}
		alias, err := os.Readlink(filepath.Join(root, "usr/bin", name))
		if err != nil || alias != "/usr/local/bin/"+name {
			return fail("1Panel 程序链接不符合官方安装布局。")
		}
		program := filepath.Join(localBin, name)
		size, err := panelOwnedFile(program, panelMaxBytes)
		if err != nil {
			return fail("缺少可信的 1Panel 程序文件。")
		}
		elfFile, err := elf.Open(program)
		if err != nil {
			return fail("无法识别 1Panel 程序格式。")
		}
		arm64 := elfFile.Machine == elf.EM_AARCH64
		elfFile.Close()
		if !arm64 {
			return fail("1Panel 程序不是 ARM64。")
		}
		status.Bytes += uint64(size)
		snapshot.Files = append(snapshot.Files, otaPanelFile{Name: name, Size: size})
	}
	langs, err := os.ReadDir(filepath.Join(localBin, "lang"))
	if err != nil || len(langs) > 64 {
		return fail("缺少受支持的 1pctl 语言资源。")
	}
	for _, entry := range langs {
		if !panelLang.MatchString(entry.Name()) {
			continue
		}
		name := "lang/" + entry.Name()
		size, err := panelOwnedFile(filepath.Join(localBin, name), 256<<10)
		if err != nil {
			return fail("无法读取可信的 1pctl 语言资源。")
		}
		status.Bytes += uint64(size)
		snapshot.Files = append(snapshot.Files, otaPanelFile{Name: name, Size: size})
	}
	if len(snapshot.Files) < 4 || status.Bytes > panelMaxBytes {
		return fail("1Panel 文件不完整或超过恢复空间上限。")
	}
	status.State, status.Detail = "supported", ""
	return status, snapshot
}

func copyPanelFile(src, dest string, size int64, mode os.FileMode, expected string) (string, error) {
	actual, err := panelOwnedFile(src, panelMaxBytes)
	if err != nil || actual != size {
		return "", errors.New("1Panel 文件在恢复期间发生变化")
	}
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dest), ".onepanel-")
	if err != nil {
		return "", err
	}
	defer os.Remove(out.Name())
	hash := sha256.New()
	count, copyErr := io.Copy(io.MultiWriter(out, hash), io.LimitReader(in, size+1))
	digest := hex.EncodeToString(hash.Sum(nil))
	if err := errors.Join(copyErr, out.Chmod(mode), out.Sync(), out.Close()); err != nil {
		return "", err
	}
	if count != size || expected != "" && digest != expected {
		return "", errors.New("1Panel 恢复文件摘要不匹配")
	}
	if err := os.Rename(out.Name(), dest); err != nil {
		return "", err
	}
	return digest, syncDirectory(filepath.Dir(dest))
}

func captureOTAPanel(root string) error {
	status, snapshot := inspectOTAPanel(root)
	budget, err := strconv.ParseUint(os.Getenv("HTOOL_OTA_PANEL_BUDGET"), 10, 64)
	if err != nil || (status.State == "supported" && status.Bytes > budget) ||
		(status.State != "supported" && budget != 0) {
		return errors.New("1Panel 安装在 OTA 交接后发生变化，请重试预检")
	}
	// The parent is the protected OTA workspace on fstab-verified userdata.
	if err := os.RemoveAll(panelSnapshot); err != nil {
		return err
	}
	if status.State != "supported" {
		return syncDirectory(filepath.Dir(panelSnapshot))
	}
	if err := os.Mkdir(panelSnapshot, 0700); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(panelSnapshot, "lang"), 0700); err != nil {
		return err
	}
	for i := range snapshot.Files {
		file := &snapshot.Files[i]
		hash, err := copyPanelFile(filepath.Join(root, "usr/local/bin", file.Name), filepath.Join(panelSnapshot, file.Name), file.Size, 0600, "")
		if err != nil {
			return err
		}
		file.SHA256 = hash
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	if err := atomicWrite(filepath.Join(panelSnapshot, "manifest.json"), data); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(panelSnapshot))
}

func restoreOTAPanel(root string) error {
	manifest := filepath.Join(panelSnapshot, "manifest.json")
	if _, err := os.Lstat(manifest); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if _, err := panelOwnedFile(manifest, 64<<10); err != nil {
		return err
	}
	raw, err := os.ReadFile(manifest)
	if err != nil {
		return err
	}
	var snapshot otaPanelSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil || !supportedPanelVersion(snapshot.Version) || len(snapshot.Files) > 67 {
		return errors.New("invalid 1Panel OTA snapshot")
	}
	files := make(map[string]bool)
	for _, file := range snapshot.Files {
		name := file.Name
		lang := strings.HasPrefix(name, "lang/") && panelLang.MatchString(strings.TrimPrefix(name, "lang/"))
		if files[name] || (!lang && name != "1pctl" && !slices.Contains(panelUnits, name)) || len(file.SHA256) != 64 {
			return errors.New("unknown 1Panel OTA file")
		}
		files[name] = true
		dest := filepath.Join(root, "usr/local/bin", name)
		if lang {
			if err := os.Mkdir(filepath.Dir(dest), 0755); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
		}
		if parent, err := filepath.EvalSymlinks(filepath.Dir(dest)); err != nil || parent != filepath.Dir(dest) {
			return errors.New("unsafe 1Panel destination")
		}
		if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
			return errors.New("1Panel OTA destination already exists")
		}
		mode := os.FileMode(0755)
		if lang {
			mode = 0644
		} else if name == "1pctl" {
			mode = 0700
		}
		if _, err := copyPanelFile(filepath.Join(panelSnapshot, name), dest, file.Size, mode, file.SHA256); err != nil {
			return err
		}
	}
	if !files["1pctl"] || !files["1panel-core"] || !files["1panel-agent"] {
		return errors.New("incomplete 1Panel OTA snapshot")
	}
	for name, path := range map[string]string{"1pctl": "1pctl", "1panel": "1panel-core", "1panel-core": "1panel-core", "1panel-agent": "1panel-agent"} {
		link := filepath.Join(root, "usr/bin", name)
		if err := os.Symlink("/usr/local/bin/"+path, link); err != nil {
			return err
		}
	}
	if err := syncDirectory(filepath.Join(root, "usr/bin")); err != nil {
		return err
	}
	var target struct {
		Version      string `json:"version"`
		SourceCommit string `json:"source_commit"`
	}
	raw, err = os.ReadFile(filepath.Join(root, "etc/houzzkit-firmware.json"))
	if err != nil || json.Unmarshal(raw, &target) != nil || target.Version == "" || target.SourceCommit == "" {
		return errors.New("OTA candidate firmware identity unavailable")
	}
	marker, err := json.Marshal(otaPanelBoot{target.Version, target.SourceCommit, snapshot.Version, snapshot.Enabled})
	if err != nil {
		return err
	}
	if err := atomicWrite(filepath.Join(root, panelRootMarker), marker); err != nil {
		return err
	}
	if err := atomicWrite(filepath.Join(root, panelHold), nil); err != nil {
		return err
	}
	for _, name := range panelUnits {
		unit := filepath.Join(root, "etc/systemd/system", name+".service")
		if err := atomicWrite(unit, []byte(panelUnit(name))); err != nil {
			return err
		}
		if err := os.Chmod(unit, 0644); err != nil {
			return err
		}
		dropIn := filepath.Join(root, "etc/systemd/system", name+".service.d", "60-houzzkit-ota.conf")
		if err := atomicWrite(dropIn, []byte("[Unit]\nAfter=docker.service\nConditionPathExists=!"+panelHold+"\n")); err != nil {
			return err
		}
		if err := os.Chmod(dropIn, 0644); err != nil {
			return err
		}
		if slices.Contains(snapshot.Enabled, name) {
			link := filepath.Join(root, "etc/systemd/system/multi-user.target.wants", name+".service")
			if err := os.Symlink("../"+name+".service", link); err != nil {
				return err
			}
			if err := syncDirectory(filepath.Dir(link)); err != nil {
				return err
			}
		}
	}
	return nil
}
