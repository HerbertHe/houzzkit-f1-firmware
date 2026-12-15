package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const otaTool = "/usr/local/bin/htool-ota"

func otaProvisioned() bool {
	installed := readFirmwareMetadata()
	if installed.Board != "houzzkit-force1" || (installed.Layout != "rockchip-gpt-recovery-ota-v1" && installed.Layout != "rockchip-gpt-directory-ota-v2") {
		return false
	}
	for _, path := range []string{otaTool, "/etc/houzzkit-ota/device.json", "/userdata/.houzzkit-ota-control/confirmed.json"} {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

func readOTAStatus(path string, dst any) {
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() <= 4096 {
		if data, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(data, dst)
		}
	}
}

func (m *maintenance) saveFirmwareProxy(w http.ResponseWriter, r *http.Request) {
	var settings struct {
		Prefix string `json:"prefix"`
	}
	if !readJSON(w, r, &settings) {
		return
	}
	prefix, err := fwcheck.NormalizeProxyPrefix(settings.Prefix)
	if err != nil {
		writeResult(w, result{Code: http.StatusBadRequest, Error: err.Error()})
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.otaDownload != "" {
		maintenanceError(w, errors.New("固件正在下载，请稍后再修改 ghproxy"))
		return
	}
	if err := atomicWriteMode(fwcheck.ProxySettingsPath, []byte(prefix+"\n"), 0644); err != nil {
		maintenanceError(w, err)
		return
	}
	maintenanceJSON(w, map[string]string{"prefix": prefix})
}

func (m *maintenance) firmwareOTA(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/v1/firmware/ota/proxy" {
		m.saveFirmwareProxy(w, r)
		return
	}
	if r.URL.Path == "/api/v1/firmware/ota" {
		var staged struct{ Version string }
		var last struct {
			Version       string `json:"version"`
			Result        string `json:"result"`
			ReinstallApps bool   `json:"reinstallApps,omitempty"`
		}
		provisioned := otaProvisioned()
		directory := readFirmwareMetadata().Layout == "rockchip-gpt-directory-ota-v2"
		if directory && r.URL.Query().Get("usage") == "1" {
			serveDirectoryStorageUsage(w, r)
			return
		}
		pending := false
		if provisioned {
			readOTAStatus("/userdata/.houzzkit-ota-stage/stage-ready.json", &staged)
			readOTAStatus("/userdata/.houzzkit-ota-control/last-result.json", &last)
			_, err := os.Lstat("/userdata/.houzzkit-ota-control/task.json")
			pending = !errors.Is(err, os.ErrNotExist)
		}
		panel := otaPanelStatus{}
		var panelLast otaPanelStatus
		retryPanel := false
		if provisioned {
			panel, _ = inspectOTAPanel("/")
			if _, err := os.Lstat(panelRootMarker); err == nil {
				retryPanel = !pending
			}
			if panel.State != "absent" {
				readOTAStatus(panelStatusFile, &panelLast)
				if retryPanel && panelLast.State == "starting" && panelLast.Updated != nil &&
					time.Since(*panelLast.Updated) > time.Minute {
					panelLast.State, panelLast.Detail = "failed", "1Panel 服务恢复超时，可重试。"
				}
			}
		}
		reply := map[string]any{"provisioned": provisioned, "stagedVersion": staged.Version, "pending": pending,
			"last": last, "panel": panel, "panelLast": panelLast, "retryPanel": retryPanel, "directory": directory}
		reply["runtimeHeld"] = resetPending(otarecovery.RuntimeHoldPath)
		reply["runtimeCleanup"] = resetPending(otarecovery.RuntimeCleanupPath)
		prefix, err := fwcheck.ReadProxyPrefix()
		reply["proxyPrefix"] = prefix
		if err != nil {
			reply["proxyError"] = "无法读取 ghproxy 设置"
		}
		if directory && staged.Version != "" {
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			packages, err := directoryUserPackages(ctx)
			cancel()
			reply["manualPackages"] = packages
			reply["manualPackagesUnavailable"] = err != nil
		}
		maintenanceJSON(w, reply)
		return
	}
	if !otaProvisioned() {
		writeResult(w, result{Code: http.StatusConflict, Error: "当前设备尚未配置 Recovery OTA。"})
		return
	}
	operation := strings.TrimPrefix(r.URL.Path, "/api/v1/firmware/ota/")
	if operation == "stage" {
		m.startOTADownload(w, r.URL.Query().Get("version"))
		return
	}
	if operation == "retry-panel" {
		if _, err := os.Lstat("/userdata/.houzzkit-ota-control/task.json"); !errors.Is(err, os.ErrNotExist) {
			maintenanceError(w, errors.New("请等待固件确认"))
			return
		}
		if _, err := os.Lstat(panelRootMarker); err != nil {
			maintenanceError(w, errors.New("没有待恢复的 1Panel 服务"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-block", "start", "htool-ota-panel.service").Run(); err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, map[string]string{"detail": "已请求恢复 1Panel 服务。"})
		return
	}
	args := []string{"discard-device"}
	if operation != "discard" {
		args = []string{"preflight-device", "-version", r.URL.Query().Get("version")}
		switch operation {
		case "install":
			args[0] = "request-install"
		}
	}
	m.mu.Lock()
	if m.otaDownload != "" {
		m.mu.Unlock()
		maintenanceError(w, errors.New("固件正在下载，请等待校验完成"))
		return
	}
	m.otaDownloadFailure = otarecovery.Progress{}
	m.mu.Unlock()
	if operation == "install" && readFirmwareMetadata().Layout == "rockchip-gpt-directory-ota-v2" {
		m.startDirectoryOTAInstall(w, r.URL.Query().Get("version"))
		return
	}
	runCtx, stop := context.WithTimeout(r.Context(), 35*time.Second)
	defer stop()
	output, err := exec.CommandContext(runCtx, otaTool, args...).CombinedOutput()
	detail := strings.TrimSpace(string(output))
	if err != nil {
		if detail == "" {
			detail = err.Error()
		}
		m.logs.add("managed", "error", "ota-"+operation, detail)
		maintenanceError(w, errors.New(detail))
		return
	}
	if operation != "preflight" {
		m.logs.add("managed", "info", "ota-"+operation, detail)
	}
	maintenanceJSON(w, map[string]string{"detail": detail})
}
