package daemon

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func panelResult(status otaPanelStatus) error {
	now := time.Now().UTC()
	status.Updated = &now
	data, err := json.Marshal(status)
	if err != nil {
		return err
	}
	return atomicWrite(panelStatusFile, data)
}

func panelProbe(ctx context.Context, name string) error {
	unit := name + ".service"
	data, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "-p", "MainPID", "--value", unit).Output()
	pid := strings.TrimSpace(string(data))
	if num, parseErr := strconv.Atoi(pid); err != nil || parseErr != nil || num <= 0 {
		return fmt.Errorf("%s 未运行", unit)
	}
	if name == "1panel-agent" {
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", "/etc/1panel/agent.sock")
		if err == nil {
			conn.Close()
		}
		return err
	}
	out, err := exec.CommandContext(ctx, "/usr/bin/ss", "-H", "-ltnp").Output()
	if err != nil {
		return err
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || !strings.Contains(line, "pid="+pid+",") {
			continue
		}
		host, port, err := net.SplitHostPort(fields[3])
		if err != nil {
			continue
		}
		switch host {
		case "", "*", "0.0.0.0":
			host = "127.0.0.1"
		case "::":
			host = "::1"
		}
		for _, scheme := range []string{"https", "http"} {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+net.JoinHostPort(host, port)+"/", nil)
			if err != nil {
				continue
			}
			res, err := client.Do(req)
			if err == nil {
				res.Body.Close()
				if res.StatusCode < 500 {
					return nil
				}
			}
		}
	}
	return errors.New("1Panel Core 尚未提供可用的 HTTP 或 HTTPS 端点")
}

func activateOTAPanel() (resultErr error) {
	if _, err := os.Lstat(panelRootMarker); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	migration, err := readSSDMigration()
	if err != nil {
		return err
	}
	if migration.State == "active" {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if exec.CommandContext(ctx, "/usr/bin/systemctl", "is-active", "--quiet", "docker.service").Run() != nil {
			// Keep the hold and marker. SSD runtime resume queues this
			// unit again once Docker is available.
			return nil
		}
	}
	if _, err := panelOwnedFile(panelRootMarker, 4096); err != nil {
		return err
	}
	maintenance, err := newMaintenance(maintenanceDir)
	if err != nil {
		return err
	}
	unlock, err := maintenance.lock()
	if err != nil {
		return err
	}
	defer unlock()
	raw, err := os.ReadFile(panelRootMarker)
	if err != nil {
		return err
	}
	var marker otaPanelBoot
	installed := readFirmwareMetadata()
	if err := json.Unmarshal(raw, &marker); err != nil || !supportedPanelVersion(marker.Version) || marker.Firmware != installed.Version ||
		marker.SourceCommit != installed.SourceCommit {
		return errors.New("1Panel 恢复记录与当前固件不一致")
	}
	var confirmed struct {
		Version string `json:"confirmed_version"`
		Source  string `json:"source_commit"`
		State   string `json:"state"`
	}
	readOTAStatus("/userdata/.houzzkit-ota-control/confirmed.json", &confirmed)
	if confirmed.State != "confirmed" || confirmed.Version != marker.Firmware || confirmed.Source != marker.SourceCommit {
		return errors.New("固件尚未确认，暂不启动 1Panel")
	}
	if _, err := os.Lstat("/userdata/.houzzkit-ota-control/task.json"); !errors.Is(err, os.ErrNotExist) {
		return errors.New("OTA 正在处理")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	for _, name := range marker.Enabled {
		if !slices.Contains(panelUnits, name) {
			return errors.New("未知的 1Panel 服务")
		}
	}
	if err := panelResult(otaPanelStatus{State: "starting", Version: marker.Version}); err != nil {
		return err
	}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, panelResult(otaPanelStatus{
				State: "failed", Version: marker.Version, Detail: scrubLog(resultErr.Error()),
			}))
		}
	}()
	if err := os.Remove(panelHold); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := syncDirectory(filepath.Dir(panelHold)); err != nil {
		return err
	}
	if len(marker.Enabled) > 0 {
		args := []string{"--no-block", "start"}
		for _, name := range marker.Enabled {
			unit := name + ".service"
			state, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "-p", "ActiveState", "--value", unit).Output()
			if err != nil {
				return fmt.Errorf("无法检查 %s 的启动状态: %w", unit, err)
			}
			if strings.TrimSpace(string(state)) == "failed" {
				if err := exec.CommandContext(ctx, "/usr/bin/systemctl", "reset-failed", unit).Run(); err != nil {
					return fmt.Errorf("无法解除 %s 的启动限流: %w", unit, err)
				}
			}
			args = append(args, unit)
		}
		if err := exec.CommandContext(ctx, "/usr/bin/systemctl", args...).Run(); err != nil {
			return fmt.Errorf("无法启动 1Panel 服务: %w", err)
		}
	}
	var problem error
	for ctx.Err() == nil {
		problem = nil
		for _, name := range marker.Enabled {
			problem = errors.Join(problem, panelProbe(ctx, name))
		}
		if problem == nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	if problem != nil {
		return problem
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	state := "restored"
	if len(marker.Enabled) == 0 {
		state = "disabled"
	}
	if err := panelResult(otaPanelStatus{State: state, Version: marker.Version}); err != nil {
		return err
	}
	if err := os.RemoveAll(panelSnapshot); err != nil {
		return err
	}
	if err := syncDirectory(filepath.Dir(panelSnapshot)); err != nil {
		return err
	}
	if err := os.Remove(panelRootMarker); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(panelRootMarker))
}
