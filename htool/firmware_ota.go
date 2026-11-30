package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

const otaTool = "/usr/local/bin/htool-ota"

func otaProvisioned() bool {
	installed := readFirmwareMetadata()
	if installed.Board != "houzzkit-force1" || installed.Layout == "" || installed.Layout == "rockchip-gpt-single-rootfs-v1" {
		return false
	}
	for _, path := range []string{otaTool, "/etc/houzzkit-ota/device.json", "/var/lib/houzzkit-ota-control/confirmed.json"} {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

func (m *maintenance) firmwareOTA(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/v1/firmware/ota" {
		maintenanceJSON(w, map[string]bool{"provisioned": otaProvisioned()})
		return
	}
	if !otaProvisioned() {
		writeResult(w, result{Code: http.StatusConflict, Error: "当前设备尚未配置 Recovery OTA。"})
		return
	}
	operation := strings.TrimPrefix(r.URL.Path, "/api/v1/firmware/ota/")
	args := []string{"discard-device"}
	if operation != "discard" {
		args = []string{"preflight-device", "-version", r.URL.Query().Get("version")}
		if operation == "stage" {
			args[0] = "download-device"
		}
	}
	timeout := 35 * time.Second
	if operation == "stage" {
		timeout = 2 * time.Hour
	}
	runCtx, stop := context.WithTimeout(r.Context(), timeout)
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
