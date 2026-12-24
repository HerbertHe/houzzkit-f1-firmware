package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	tailscaleURL           = "/api/v1/tailscale"
	tailscalePage          = "/maintenance/tailscale"
	tailscaleControlSocket = "/run/htool-tailscale.sock"
	tailscaleDaemonSocket  = "/run/htool-tailscaled/tailscaled.sock"
	tailscaleUnit          = "htool-tailscaled.service"
	tailscaleDaemonPolicy  = "/usr/lib/htool/tailscaled.json"
	tailscaleFallbackDir   = "/var/lib/htool-tailscale"
)

var (
	tailscaleIPv4 = netip.MustParsePrefix("100.64.0.0/10")
	tailscaleIPv6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

type tailscaleConfig struct {
	Enabled     bool `json:"enabled"`
	StopPending bool `json:"stopPending,omitempty"`
}

func tailscaleDir() string {
	if usesUserdataProfile() {
		return filepath.Join(sharedIdentityRoot, "tailscale")
	}
	return tailscaleFallbackDir
}

func readTailscaleConfig(dir string) (tailscaleConfig, error) {
	var config tailscaleConfig
	path := filepath.Join(dir, "config.json")
	if err := trustedIdentityRecord(path, true); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return config, nil
		}
		return config, err
	}
	if err := checkTailscaleDir(dir); err != nil {
		return config, err
	}
	raw, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(raw, &config)
	}
	return config, err
}

func checkTailscaleDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || info.Mode().Perm() != 0700 || !realDirectory(dir) {
		return errors.New("invalid Tailscale state directory")
	}
	return nil
}

func saveTailscaleConfig(dir string, config tailscaleConfig) error {
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := checkTailscaleDir(dir); err != nil {
		return err
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, "config.json"), raw)
}

func tailscaleResetPending() bool {
	return resetPending(filepath.Join(maintenanceDir, resetFile))
}

func prepareTailscaleBoot() (bool, error) {
	if tailscaleResetPending() {
		return false, nil
	}
	dir := tailscaleDir()
	if dir != tailscaleFallbackDir {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		mounts, err := readResetMounts(ctx)
		if err != nil {
			return false, err
		}
		// A directory visible in the new deployment before /userdata is
		// mounted cannot tell us whether remote maintenance was enabled.
		_, data, err := resetFilesystem(mounts)
		if err != nil || data.Target != "/userdata" {
			return false, errors.New("Tailscale shared eMMC state is not available")
		}
	}
	config, err := readTailscaleConfig(dir)
	return config.Enabled && !config.StopPending, err
}

func runTailscaleDaemon() error {
	dir := tailscaleDir()
	config, err := readTailscaleConfig(dir)
	if err != nil || !config.Enabled || config.StopPending || tailscaleResetPending() {
		return err
	}
	node := filepath.Join(dir, "node")
	if err := os.Mkdir(node, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := checkTailscaleDir(node); err != nil {
		return err
	}
	state := filepath.Join(node, "tailscaled.state")
	if err := trustedIdentityRecord(state, false); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	const binary = "/usr/bin/tailscaled"
	return syscall.Exec(binary, []string{
		binary, "--statedir=" + node, "--state=" + state, "--socket=" + tailscaleDaemonSocket,
		"--config=" + tailscaleDaemonPolicy,
	}, os.Environ())
}

func tailnetAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	return tailscaleIPv4.Contains(ip) || tailscaleIPv6.Contains(ip)
}

func tailscaleLocalAddress(addr string) bool {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	return !tailnetAddress(ip) && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast())
}

func tailscaleLocalRequest(r *http.Request) bool {
	local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	return ok && err == nil && tailscaleLocalAddress(local.IP.String()) && tailscaleLocalAddress(peer)
}

func validTailscaleLoginURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && len(value) <= 2048 && u.Scheme == "https" &&
		u.Host == "login.tailscale.com" && u.User == nil &&
		strings.HasPrefix(u.Path, "/a/") && len(u.Path) > len("/a/")
}

type tailscaleStatus struct {
	Enabled         bool     `json:"enabled"`
	State           string   `json:"state"`
	Addresses       []string `json:"addresses,omitempty"`
	LoginURL        string   `json:"loginURL,omitempty"`
	CanRetryDisable bool     `json:"canRetryDisable"`
	CanCancelLogin  bool     `json:"canCancelLogin"`
	Busy            bool     `json:"busy"`
	Notice          string   `json:"notice,omitempty"`
	Local           bool     `json:"local"`
}

type tailscaleBackend struct {
	BackendState string
	TailscaleIPs []string
}

func applyTailscaleStatus(status *tailscaleStatus, backend tailscaleBackend) {
	switch backend.BackendState {
	case "Running":
		for _, value := range backend.TailscaleIPs {
			if ip, err := netip.ParseAddr(value); err == nil && tailnetAddress(ip) {
				status.Addresses = append(status.Addresses, ip.String())
			}
		}
		if len(status.Addresses) != 0 {
			status.State = "connected"
		}
	case "NeedsLogin", "NoState", "Stopped":
		status.State = "login"
	case "NeedsMachineAuth":
		status.State = "approval"
	}
}

type tailscaleController struct {
	mu       sync.Mutex
	active   *tailscaleOperation
	owner    string
	loginURL string
	notice   string
}

func tailscaleCLI(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "/usr/bin/tailscale", append([]string{"--socket=" + tailscaleDaemonSocket}, args...)...)
}

func (c *tailscaleController) status(r *http.Request) (tailscaleStatus, error) {
	cfg, err := readTailscaleConfig(tailscaleDir())
	if err != nil {
		return tailscaleStatus{}, errors.New("无法读取远程维护设置")
	}
	local := r.Header.Get("X-Htool-Tailscale-Local") == "1"
	status := tailscaleStatus{Enabled: cfg.Enabled, State: "disabled", Local: local}
	c.mu.Lock()
	status.Busy, status.Notice = c.active != nil, c.notice
	status.CanCancelLogin = c.active != nil && c.active.login()
	if local && r.Header.Get("X-Htool-Owner") == c.owner {
		status.LoginURL = c.loginURL
	}
	c.mu.Unlock()
	if applyTailscaleStopStatus(&status, cfg) {
		return status, nil
	}
	if !cfg.Enabled {
		return status, nil
	}
	status.State = "connecting"
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	raw, _ := tailscaleCLI(ctx, "status", "--json", "--peers=false").Output()
	var backend tailscaleBackend
	if json.Unmarshal(raw, &backend) == nil {
		applyTailscaleStatus(&status, backend)
	}
	return status, nil
}

func applyTailscaleStopStatus(status *tailscaleStatus, cfg tailscaleConfig) bool {
	if !cfg.StopPending {
		return false
	}
	status.State = "disable_failed"
	status.CanRetryDisable = status.Local
	if status.Busy {
		status.State = "disabling"
	}
	return true
}

func tailscaleService(ctx context.Context, action string) error {
	if err := exec.CommandContext(ctx, "/usr/bin/systemctl", action, tailscaleUnit).Run(); err != nil {
		return errors.New("无法改变 Tailscale 服务状态")
	}
	return nil
}

func (c *tailscaleController) connect(ctx context.Context) error {
	cmd := tailscaleCLI(ctx, "up", "--json", "--timeout=110s", "--reset",
		"--netfilter-mode=off", "--accept-dns=false", "--accept-routes=false", "--ssh=false", "--advertise-routes=",
		"--advertise-exit-node=false", "--exit-node=")
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return errors.New("无法启动 Tailscale 登录")
	}
	decode := json.NewDecoder(io.LimitReader(out, 256<<10))
	for {
		var status struct{ AuthURL string }
		if err := decode.Decode(&status); err != nil {
			break
		}
		if validTailscaleLoginURL(status.AuthURL) {
			c.mu.Lock()
			if ctx.Err() == nil {
				c.loginURL = status.AuthURL
			}
			c.mu.Unlock()
		}
	}
	_ = out.Close()
	if err := cmd.Wait(); err != nil {
		return errors.New("Tailscale 尚未连接，可再次尝试登录")
	}
	return nil
}

type tailscaleChange struct {
	Action string `json:"action"`
}

func (c *tailscaleController) change(ctx context.Context, input tailscaleChange) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if tailscaleResetPending() {
		return errors.New("正在恢复出厂，请等待设备重启")
	}
	dir := tailscaleDir()
	cfg, err := readTailscaleConfig(dir)
	if err != nil {
		return errors.New("无法读取远程维护设置")
	}
	if cfg.StopPending && input.Action != "disable" {
		return errors.New("请先重试停用 Tailscale")
	}
	switch input.Action {
	case "enable", "login":
		if !cfg.Enabled {
			if input.Action == "login" {
				return errors.New("请先启用 Tailscale")
			}
			cfg.Enabled = true
			if err := saveTailscaleConfig(dir, cfg); err != nil {
				return errors.New("无法保存远程维护设置")
			}
		}
		if err := tailscaleService(ctx, "start"); err != nil {
			return err
		}
		// The daemon is Type=exec, so its local socket may appear later.
		for range 30 {
			if _, err := os.Stat(tailscaleDaemonSocket); err == nil {
				return c.connect(ctx)
			}
			select {
			case <-ctx.Done():
				return errors.New("Tailscale 启动超时")
			case <-time.After(time.Second):
			}
		}
		return errors.New("无法连接 Tailscale 后台服务")
	case "disable":
		return stopTailscale(ctx, func(next tailscaleConfig) error {
			if err := saveTailscaleConfig(dir, next); err != nil {
				return errors.New("无法保存远程维护设置")
			}
			return nil
		}, func(ctx context.Context) error {
			return tailscaleService(ctx, "stop")
		})
	}
	return nil
}

func stopTailscale(ctx context.Context, save func(tailscaleConfig) error, stop func(context.Context) error) error {
	// Persist the stop intent before stopping the unit. A reboot must not
	// restart it if systemd cannot confirm the stop on this boot.
	saveErr := save(tailscaleConfig{StopPending: true})
	stopCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if err := errors.Join(saveErr, stop(stopCtx)); err != nil {
		return err
	}
	return save(tailscaleConfig{})
}

type tailscaleOperation struct {
	action string
	cancel context.CancelFunc
	done   chan struct{}
}

func (o *tailscaleOperation) login() bool {
	return o.action == "login" || o.action == "enable"
}

func (c *tailscaleController) start(input tailscaleChange, owner string, run func(context.Context, tailscaleChange) error) (*tailscaleOperation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	previous := c.active
	if previous != nil {
		if !previous.login() || input.Action != "disable" {
			return nil, errors.New("正在处理远程维护操作，请稍候")
		}
		previous.cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	op := &tailscaleOperation{action: input.Action, cancel: cancel, done: make(chan struct{})}
	c.active, c.owner, c.loginURL, c.notice = op, owner, "", ""
	go func() {
		defer close(op.done)
		defer cancel()
		if previous != nil {
			// Wait for the cancelled login command to release its pipes.
			// Do not change durable intent in parallel with that operation.
			select {
			case <-previous.done:
			case <-ctx.Done():
			}
		}
		err := ctx.Err()
		if err == nil {
			err = run(ctx, input)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.active == op {
			c.active, c.loginURL = nil, ""
			if err != nil {
				c.notice = err.Error()
			}
		}
		log.Printf("tailscale: action=%s actor=%.12s success=%t", input.Action, owner, err == nil)
	}()
	return op, nil
}

func runTailscaleController(listener net.Listener) error {
	uid, err := webUID()
	if err != nil {
		return err
	}
	var c tailscaleController
	type peerKey struct{}
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: 8 * time.Second,
		MaxHeaderBytes: 4096,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, peerKey{}, isPeer(conn, uid))
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if r.Context().Value(peerKey{}) != true || len(r.Header.Get("X-Htool-Owner")) != 64 {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			switch {
			case r.URL.Path == tailscaleURL && r.Method == http.MethodGet:
				status, err := c.status(r)
				if err != nil {
					maintenanceError(w, err)
					return
				}
				maintenanceJSON(w, status)
			case r.URL.Path == tailscaleURL+"/operate" && r.Method == http.MethodPost:
				var input tailscaleChange
				r.Body = http.MaxBytesReader(w, r.Body, 1024)
				if !readJSON(w, r, &input) {
					return
				}
				if r.Header.Get("X-Htool-Tailscale-Local") != "1" {
					writeResult(w, result{Code: 403, Error: "请从局域网工作台修改远程维护设置。"})
					return
				}
				switch input.Action {
				case "enable", "disable", "login":
				default:
					maintenanceError(w, errors.New("未知的远程维护操作"))
					return
				}
				if _, err := c.start(input, r.Header.Get("X-Htool-Owner"), c.change); err != nil {
					maintenanceError(w, err)
					return
				}
				w.WriteHeader(http.StatusAccepted)
			default:
				http.NotFound(w, r)
			}
		}),
	}
	return server.Serve(listener)
}
