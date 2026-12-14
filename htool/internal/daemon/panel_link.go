package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/web"
)

const (
	panelPagePath   = "/1panel"
	panelConfigPath = "/internal/1panel-config"
	panelControl    = "/usr/local/bin/1pctl"
)

var workspacePage = template.Must(template.ParseFS(web.Files, "pages/workspace.html"))

// Read only the network settings needed to build the login URL. The official
// user-info command can also print the initial password.
const panelSettingsQuery = `
import json
from pathlib import Path
import sqlite3
import sys

with sqlite3.connect(Path(sys.argv[1]).as_uri() + "?mode=ro", uri=True, timeout=1) as db:
    rows = db.execute(
        "SELECT key, value FROM settings WHERE key IN (?, ?, ?)",
        ("ServerPort", "SecurityEntrance", "SSL"),
    )
    print(json.dumps(dict(rows)))
`

type panelSettings struct {
	ServerPort, SecurityEntrance, SSL string
}

func panelInstalled() bool {
	info, err := os.Stat("/usr/local/bin/1panel-core")
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}

func installedPanelDatabase() (string, error) {
	if _, err := panelOwnedFile(panelControl, 256<<10); err != nil {
		return "", err
	}
	script, err := os.ReadFile(panelControl)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(script), "\n") {
		if value, ok := strings.CutPrefix(line, "BASE_DIR="); ok {
			base := strings.Trim(strings.TrimSpace(value), "\"'")
			if filepath.IsAbs(base) {
				database, err := filepath.EvalSymlinks(filepath.Join(base, "1panel/db/core.db"))
				if err != nil {
					return "", err
				}
				_, err = panelOwnedFile(database, 1<<62)
				return database, err
			}
			break
		}
	}
	return "", errors.New("1Panel 安装路径不可用")
}

func servePanelConfig(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	database, err := installedPanelDatabase()
	if err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		output, queryErr := exec.CommandContext(ctx, "/usr/bin/python3", "-I", "-c", panelSettingsQuery, database).Output()
		var settings panelSettings
		if queryErr == nil && json.Unmarshal(output, &settings) == nil {
			maintenanceJSON(w, settings)
			return
		}
	}
	writeResult(w, result{Code: http.StatusServiceUnavailable})
}

func getPanelSettings(r *http.Request) (panelSettings, error) {
	var settings panelSettings
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+panelConfigPath, nil)
	if err != nil {
		return settings, err
	}
	request.Header.Set("X-Htool-Owner", fmt.Sprintf("%x", sha256.Sum256([]byte(sessionToken(r)))))
	response, err := maintenanceProxy.Transport.RoundTrip(request)
	if err != nil {
		return settings, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return settings, errors.New("1Panel 设置不可用")
	}
	err = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&settings)
	return settings, err
}

func (settings panelSettings) loginURL(host string, workbenchPort int) string {
	port, err := strconv.ParseUint(settings.ServerPort, 10, 16)
	if err != nil || port == 0 || int(port) == workbenchPort {
		return ""
	}
	entrance := strings.Trim(settings.SecurityEntrance, "/")
	// The official installer accepts a single path segment.
	if entrance == "." || entrance == ".." || strings.ContainsAny(entrance, "/\\\r\n") {
		return ""
	}
	scheme := "http"
	if strings.EqualFold(settings.SSL, "enable") {
		scheme = "https"
	}
	address := url.URL{
		Scheme: scheme,
		Host:   net.JoinHostPort(strings.Trim(host, "[]"), strconv.FormatUint(port, 10)),
		Path:   "/" + entrance,
	}
	return address.String()
}

func servePanelLogin(w http.ResponseWriter, r *http.Request) {
	if !panelInstalled() {
		http.NotFound(w, r)
		return
	}
	settings, err := getPanelSettings(r)
	if err == nil {
		local := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
		if target := settings.loginURL(requestHost(r, r.Host), local.Port); target != "" {
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
	}
	http.Error(w, "暂时无法读取 1Panel 的安全入口。请确认面板安装已完成，再刷新此页。", http.StatusServiceUnavailable)
}

type workspaceLinks struct {
	PanelInstalled   bool
	HomeAssistantURL string
}

func serveWorkspace(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodGet {
		_ = workspacePage.ExecuteTemplate(w, "workspace.html", workspaceLinks{PanelInstalled: panelInstalled(), HomeAssistantURL: workbenchHomeAssistantURL(r, maintenanceProxy.Transport)})
	}
}
