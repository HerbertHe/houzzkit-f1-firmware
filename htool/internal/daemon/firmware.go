package daemon

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
)

const firmwareSocket = "/run/htool-firmware-check.sock"
const firmwareCache = "/var/lib/htool-firmware-check/status.json"

type firmwareStatus struct {
	Installed   fwcheck.Metadata `json:"installed"`
	Report      *fwcheck.Report  `json:"report,omitempty"`
	CheckedAt   *time.Time       `json:"checkedAt,omitempty"`
	AttemptedAt *time.Time       `json:"attemptedAt,omitempty"`
	Error       string           `json:"error,omitempty"`
	Checking    bool             `json:"checking,omitempty"`
	ReleasesURL string           `json:"releasesURL"`
}

type firmwareQuery struct {
	Refresh bool `json:"refresh"`
}

type firmwareChecker struct {
	mu        sync.Mutex
	active    chan struct{}
	status    firmwareStatus
	client    *http.Client
	lastProxy string
	cache     string
}

func (f *firmwareChecker) snapshotLocked() firmwareStatus {
	s := f.status
	s.Checking = f.active != nil
	return s
}

func (f *firmwareChecker) query(refresh bool) firmwareStatus {
	f.mu.Lock()
	if !refresh {
		status := f.snapshotLocked()
		f.mu.Unlock()
		return status
	}
	if active := f.active; active != nil {
		f.mu.Unlock()
		<-active
		return f.query(false)
	}
	prefix, err := fwcheck.ReadProxyPrefix()
	if err != nil {
		status := f.snapshotLocked()
		status.Error = "无法读取 ghproxy 设置"
		f.mu.Unlock()
		return status
	}
	if f.status.AttemptedAt != nil && f.lastProxy == prefix {
		elapsed := time.Since(*f.status.AttemptedAt)
		if elapsed >= 0 && elapsed < 30*time.Second {
			status := f.snapshotLocked()
			f.mu.Unlock()
			return status
		}
	}
	f.active = make(chan struct{})
	started := time.Now().UTC()
	installed := f.status.Installed
	f.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 23*time.Second)
	defer cancel()
	client := f.client
	if prefix != "" {
		client, err = fwcheck.NewProxyClient(prefix)
	}
	var report fwcheck.Report
	if err == nil {
		report, err = fwcheck.Check(ctx, client, installed)
	}

	f.mu.Lock()
	f.lastProxy = prefix
	f.status.AttemptedAt = &started
	if err == nil {
		checked := time.Now().UTC()
		f.status.Report, f.status.CheckedAt, f.status.Error = &report, &checked, ""
	} else {
		f.status.Error = err.Error()
	}
	if data, marshalErr := json.Marshal(f.status); marshalErr == nil {
		if err := atomicWrite(f.cache, data); err != nil {
			log.Printf("cannot store firmware check cache: %v", err)
		}
	}
	close(f.active)
	f.active = nil
	status := f.snapshotLocked()
	f.mu.Unlock()
	return status
}

func readFirmwareMetadata() fwcheck.Metadata {
	var installed fwcheck.Metadata
	if data, err := os.ReadFile("/etc/houzzkit-firmware.json"); err == nil {
		if err := json.Unmarshal(data, &installed); err != nil {
			installed = fwcheck.Metadata{}
		}
	}
	return installed
}

func runFirmwareCheck(listener net.Listener) error {
	uid, err := webUID()
	if err != nil {
		return err
	}
	installed := readFirmwareMetadata()
	// Older firmware may have OS identification even when its build record is missing.
	if installed.Flavor == "" {
		flavor, distribution, _ := strings.Cut(sourcePlatform(), ":")
		installed.Distribution = distribution
		switch flavor {
		case "ubuntu":
			installed.Flavor = "ubuntu"
		case "armbian":
			installed.Flavor = "armbian"
		}
	}
	checker := &firmwareChecker{
		status: firmwareStatus{Installed: installed, ReleasesURL: fwcheck.ReleasesURL},
		client: fwcheck.NewClient(), cache: firmwareCache,
	}
	if data, err := os.ReadFile(checker.cache); err == nil {
		var previous firmwareStatus
		if json.Unmarshal(data, &previous) == nil && previous.Installed == installed {
			previous.ReleasesURL = fwcheck.ReleasesURL
			checker.status = previous
		}
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer conn.Close()
			if !isPeer(conn, uid) {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(29 * time.Second))
			var req firmwareQuery
			if decodeJSON(conn, &req) == nil {
				_ = json.NewEncoder(conn).Encode(checker.query(req.Refresh))
			}
		}()
	}
}

func (h webHandler) firmware(w http.ResponseWriter, r *http.Request, host string) {
	refresh := r.URL.Path == "/api/v1/firmware/check"
	method := http.MethodGet
	if refresh {
		method = http.MethodPost
	}
	if !allowMethod(w, r, method) {
		return
	}
	if !h.sessions.valid(r) {
		writeResult(w, result{Code: http.StatusUnauthorized, Error: "请以系统管理员身份登录。"})
		return
	}
	if refresh {
		origin, https := strings.CutPrefix(r.Header.Get("Origin"), "https://")
		if !https || requestHost(r, origin) != host {
			writeResult(w, result{Code: http.StatusForbidden, Error: "无法确认请求来源。"})
			return
		}
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	conn, err := dialer.DialContext(r.Context(), "unix", firmwareSocket)
	if err != nil {
		writeResult(w, unavailable())
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(28 * time.Second))
	if json.NewEncoder(conn).Encode(firmwareQuery{Refresh: refresh}) != nil || conn.(*net.UnixConn).CloseWrite() != nil {
		writeResult(w, unavailable())
		return
	}
	var status firmwareStatus
	// Release notes are capped in the checker. Keep the IPC response bounded as well.
	if err := decodeLimitedJSON(conn, &status, 64<<10); err != nil {
		writeResult(w, unavailable())
		return
	}
	maintenanceJSON(w, status)
}
