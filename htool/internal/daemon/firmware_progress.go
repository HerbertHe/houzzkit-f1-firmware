package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const otaProgressURL = "/api/v1/firmware/ota/progress"
const otaTaskPath = "/userdata/.houzzkit-ota-control/task.json"

func (m *maintenance) otaProgress() otarecovery.Progress {
	var progress otarecovery.Progress
	readOTAStatus(otarecovery.ProgressFile, &progress)
	_, err := os.Lstat(otaTaskPath)
	if err == nil {
		switch progress.Phase {
		case "shutting-down", "recovery-check", "backing-up", "writing", "rebooting",
			"validating", "rolling-back", "rebooting-rollback", "cleaning":
			return progress
		default:
			var task struct{ Candidate fwcheck.Metadata }
			readOTAStatus(otaTaskPath, &task)
			return otarecovery.Progress{Version: task.Candidate.Version, Phase: "pending"}
		}
	}
	// The last-result record is committed before deleting the task. Use it
	// if power went out before the final presentation status was persisted.
	if progress.Phase == "cleaning" {
		var last struct{ Version, Result string }
		readOTAStatus("/userdata/.houzzkit-ota-control/last-result.json", &last)
		if last.Version == progress.Version && last.Result != "" {
			progress.Phase = last.Result
		}
	}
	m.mu.Lock()
	version, started, failure, phase := m.otaDownload, m.otaDownloadStarted, m.otaDownloadFailure, m.otaOperationPhase
	m.mu.Unlock()
	if version != "" && (progress.Version != version || progress.Updated.Before(started)) {
		return otarecovery.Progress{Version: version, Phase: phase}
	}
	if version == "" && failure.Phase != "" && !failure.Updated.Before(progress.Updated) {
		return failure
	}
	switch progress.Phase {
	case "checking", "downloading", "verifying", "unpacking", "install-check":
		bootID, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
		if progress.BootID != strings.TrimSpace(string(bootID)) ||
			progress.Process <= 0 || errors.Is(syscall.Kill(progress.Process, 0), syscall.ESRCH) {
			switch progress.Phase {
			case "install-check":
				progress.Phase = "install-failed"
			case "checking":
				progress.Phase = "check-failed"
			default:
				progress.Phase = "download-failed"
			}
		}
	}
	if progress.Phase == "" {
		progress.Phase = "idle"
	}
	if progress.Phase == "staged" {
		var staged struct{ Version string }
		readOTAStatus("/userdata/.houzzkit-ota-stage/stage-ready.json", &staged)
		if staged.Version != progress.Version {
			return otarecovery.Progress{Phase: "idle"}
		}
	}
	return progress
}

func (m *maintenance) firmwareProgress(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		maintenanceJSON(w, m.otaProgress())
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	controller := http.NewResponseController(w)
	deadline := time.NewTimer(25 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	previous := otarecovery.Progress{}
	for {
		status := m.otaProgress()
		if status != previous {
			body, err := json.Marshal(status)
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", body); err != nil || controller.Flush() != nil {
				return
			}
			previous = status
		}
		select {
		case <-r.Context().Done():
			return
		case <-deadline.C:
			return
		case <-ticker.C:
		}
	}
}

func (m *maintenance) startOTADownload(w http.ResponseWriter, version string) {
	installed := readFirmwareMetadata()
	if _, err := fwcheck.ReleaseSequence(version, installed.Flavor); err != nil {
		maintenanceError(w, err)
		return
	}
	if _, err := os.Lstat(otaTaskPath); !errors.Is(err, os.ErrNotExist) {
		maintenanceError(w, errors.New("固件安装正在进行"))
		return
	}
	m.mu.Lock()
	if m.otaDownload != "" {
		m.mu.Unlock()
		maintenanceError(w, errors.New("已有固件下载正在进行"))
		return
	}
	m.otaDownload = version
	m.otaOperationPhase = "checking"
	m.otaDownloadStarted = time.Now().UTC()
	m.otaDownloadFailure = otarecovery.Progress{}
	m.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
		defer cancel()
		output, err := exec.CommandContext(ctx, otaTool, "download-device", "-version", version).CombinedOutput()
		detail := strings.TrimSpace(string(output))
		m.mu.Lock()
		m.otaDownload = ""
		if err != nil {
			if detail == "" {
				detail = err.Error()
			}
			m.otaDownloadFailure = otarecovery.Progress{Version: version, Phase: "download-failed", Detail: scrubLog(detail), Updated: time.Now().UTC()}
		}
		m.mu.Unlock()
		if err != nil {
			m.logs.add("managed", "error", "ota-stage", detail)
		} else {
			m.logs.add("managed", "info", "ota-stage", detail)
		}
	}()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]string{"detail": "下载已交给设备后台。"})
}

func (m *maintenance) startDirectoryOTAInstall(w http.ResponseWriter, version string) {
	if _, err := fwcheck.ReleaseSequence(version, readFirmwareMetadata().Flavor); err != nil {
		maintenanceError(w, err)
		return
	}
	m.mu.Lock()
	if m.otaDownload != "" {
		m.mu.Unlock()
		maintenanceError(w, errors.New("固件更新任务正在处理"))
		return
	}
	m.otaDownload = version
	m.otaOperationPhase = "install-check"
	m.otaDownloadStarted = time.Now().UTC()
	m.otaDownloadFailure = otarecovery.Progress{}
	m.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		output, err := exec.CommandContext(ctx, otaTool, "request-install", "-version", version).CombinedOutput()
		detail := strings.TrimSpace(string(output))
		m.mu.Lock()
		m.otaDownload = ""
		if err != nil {
			if detail == "" {
				detail = err.Error()
			}
			m.otaDownloadFailure = otarecovery.Progress{Version: version, Phase: "install-failed", Detail: scrubLog(detail), Updated: time.Now().UTC()}
		}
		m.mu.Unlock()
		if err != nil {
			m.logs.add("managed", "error", "ota-install", detail)
		}
	}()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{"queued": true, "detail": "固件正准备安装，设备将在准备完成后自动重启。"})
}
