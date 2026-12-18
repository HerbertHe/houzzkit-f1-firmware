package daemon

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	wifiInterface = "wl-houzzkit"
	wifiData      = "/userdata/.houzzkit-wifi"
	wifiRuntime   = "/run/htool-wifi"
	wifiUnit      = "htool-wifi.service"
	wifiHeader    = "ctrl_interface=/run/htool-wifi/control\nupdate_config=0\ncountry=CN\n"
)

var wifiOperation atomic.Value

type wifiProfile struct {
	SSID     string `json:"ssid"`
	Security string `json:"security"`
	Password string `json:"password,omitempty"`
	Hidden   bool   `json:"hidden"`
	Paused   bool   `json:"paused"`
	ID       string `json:"id"`
}

type wifiRequest struct {
	Action  string `json:"action"`
	Enabled bool   `json:"enabled"`
	wifiProfile
}

func wifiProfilePath() string { return filepath.Join(wifiData, "profile.json") }

func readWiFiProfile() (wifiProfile, error) {
	var p wifiProfile
	data, err := os.ReadFile(wifiProfilePath())
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	err = json.Unmarshal(data, &p)
	return p, err
}

func (p wifiProfile) config() ([]byte, error) {
	if p.SSID == "" {
		return []byte(wifiHeader), nil
	}
	if len(p.SSID) > 32 || !utf8.ValidString(p.SSID) || strings.ContainsAny(p.SSID, "\x00\r\n") {
		return nil, errors.New("SSID 必须为 1–32 字节的有效文本")
	}
	id, err := hex.DecodeString(p.ID)
	if err != nil || len(id) != 12 {
		return nil, errors.New("无效的无线配置标识")
	}
	if len(p.Password) < 8 || len(p.Password) > 63 {
		return nil, errors.New("Wi-Fi 密码需要 8–63 个 ASCII 字符")
	}
	for _, c := range p.Password {
		if c < 32 || c > 126 || p.Security == "wpa3" && (c == '"' || c == '\\') {
			return nil, errors.New("Wi-Fi 密码包含当前安全模式不支持的字符")
		}
	}
	var auth string
	switch p.Security {
	case "wpa2":
		key, err := pbkdf2.Key(sha1.New, p.Password, []byte(p.SSID), 4096, 32)
		if err != nil {
			return nil, err
		}
		auth = fmt.Sprintf("key_mgmt=WPA-PSK\nproto=RSN\npsk=%x\n", key)
	case "wpa3":
		auth = "key_mgmt=SAE\nieee80211w=2\nsae_password=\"" + p.Password + "\"\n"
	default:
		return nil, errors.New("请选择 WPA2 或 WPA3 Personal")
	}
	if p.Paused {
		return []byte(wifiHeader), nil
	}
	hidden := ""
	if p.Hidden {
		hidden = "scan_ssid=1\n"
	}
	return fmt.Appendf(nil, "%snetwork={\nssid=%x\nid_str=\"%s\"\n%s%s}\n", wifiHeader, p.SSID, p.ID, hidden, auth), nil
}

func prepareWiFi() error {
	p, err := readWiFiProfile()
	if err != nil {
		return err
	}
	config, err := p.config()
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(wifiRuntime, "supplicant.conf"), config)
}

func wifiCLI(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/wpa_cli",
		append([]string{"-p", wifiRuntime + "/control", "-i", wifiInterface}, args...)...).Output()
	if err != nil || strings.HasPrefix(strings.TrimSpace(string(out)), "FAIL") {
		return "", errors.New("无线服务暂不可用")
	}
	return string(out), nil
}

func wifiStatus(ctx context.Context) map[string]string {
	output, _ := wifiCLI(ctx, "status")
	status := make(map[string]string)
	for _, line := range strings.Split(output, "\n") {
		if name, value, ok := strings.Cut(line, "="); ok {
			status[name] = value
		}
	}
	return status
}

func wifiAddresses(name string) []string {
	result := []string{}
	iface, err := net.InterfaceByName(name)
	if err != nil || iface.Flags&net.FlagRunning == 0 {
		return result
	}
	addrs, _ := iface.Addrs()
	for _, addr := range addrs {
		ip, _, err := net.ParseCIDR(addr.String())
		if err == nil && ip.IsGlobalUnicast() {
			result = append(result, ip.String())
		}
	}
	return result
}

func wifiDefaultInterface(ctx context.Context, family, destination string) string {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/ip", "-"+family, "-json", "route", "get", destination).Output()
	if err != nil {
		return ""
	}
	var routes []struct {
		Device string `json:"dev"`
	}
	if json.Unmarshal(out, &routes) != nil || len(routes) == 0 {
		return ""
	}
	return routes[0].Device
}

func waitWiFi(ctx context.Context, p wifiProfile) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		state := wifiStatus(ctx)
		if state["id_str"] == p.ID && state["wpa_state"] == "COMPLETED" {
			if len(wifiAddresses(wifiInterface)) != 0 {
				return nil
			}
			wifiOperation.Store("已关联，正在获取 IP 地址…")
		} else {
			wifiOperation.Store("正在连接 Wi-Fi…")
		}
		select {
		case <-ctx.Done():
			return errors.New("连接超时，请检查密码、信号和 DHCP 服务")
		case <-tick.C:
		}
	}
}

func (m *maintenance) wifi(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		p, err := readWiFiProfile()
		if err != nil {
			maintenanceError(w, errors.New("无法读取已保存的 Wi-Fi 配置"))
			return
		}
		_, ifaceErr := net.InterfaceByName(wifiInterface)
		state, signal := "", ""
		released := wifiReleased()
		if ifaceErr == nil && !released {
			state = wifiStatus(r.Context())["wpa_state"]
			if state == "COMPLETED" {
				raw, _ := wifiCLI(r.Context(), "signal_poll")
				for _, line := range strings.Split(raw, "\n") {
					if value, ok := strings.CutPrefix(line, "RSSI="); ok {
						signal = value
						break
					}
				}
			}
		}
		links := map[string][]string{}
		for _, name := range []string{"eno2", "eno1", wifiInterface} {
			links[name] = wifiAddresses(name)
		}
		maintenanceJSON(w, map[string]any{"available": ifaceErr == nil, "released": released, "managementPending": wifiManagementPending(), "ssid": p.SSID, "paused": p.Paused, "state": state, "signal": signal, "links": links,
			"failover": wifiProbeEnabled(), "diagnostics": readWiFiDiagnostics(), "operation": wifiOperation.Load(), "ipv4": wifiDefaultInterface(r.Context(), "4", "1.1.1.1"),
			"ipv6": wifiDefaultInterface(r.Context(), "6", "2606:4700:4700::1111")})
		return
	}
	if r.URL.Path == "/api/v1/network/scan" {
		unlock, err := m.lockData()
		if err != nil {
			maintenanceError(w, err)
			return
		}
		defer unlock()
		if wifiUnavailableForSetup() {
			maintenanceError(w, errWiFiReleased)
			return
		}
		networks, err := scanWiFi(r.Context())
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, map[string]any{"networks": networks})
		return
	}

	var req wifiRequest
	if !readJSON(w, r, &req) {
		return
	}
	unlock, err := m.lockData()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	defer unlock()
	if resetPending(filepath.Join(m.dir, resetFile)) || resetPending("/userdata/.houzzkit-ota-control/task.json") {
		maintenanceError(w, errMaintenanceBusy)
		return
	}
	if req.Action == "export" {
		profile, err := readWiFiProfile()
		if err != nil {
			maintenanceError(w, errors.New("无法导出 Wi-Fi 配置"))
			return
		}
		if !req.Enabled {
			profile.Password = ""
		}
		profile.ID = ""
		m.logs.add("managed", "info", "", "已导出 Wi-Fi 配置")
		maintenanceJSON(w, map[string]any{"version": 1, "wifi": profile, "failover": wifiProbeEnabled()})
		return
	}
	if req.Action == "release-management" || req.Action == "restore-management" {
		release := req.Action == "release-management"
		operation := "恢复板载 Wi-Fi 管理"
		if release {
			operation = "临时释放板载 Wi-Fi"
		}
		wifiOperation.Store(operation + "中…")
		if err := changeWiFiManagement(r, release); err != nil {
			wifiOperation.Store(err.Error())
			m.logs.add("managed", "warning", "", operation+"失败："+err.Error())
			maintenanceError(w, err)
			return
		}
		wifiOperation.Store("")
		m.logs.add("audit", "info", "", operation+"完成")
		maintenanceJSON(w, map[string]bool{"ok": true})
		return
	}
	if wifiUnavailableForSetup() {
		maintenanceError(w, errWiFiReleased)
		return
	}
	if req.Action == "failover" {
		if err := setWiFiFailover(req.Enabled); err != nil {
			maintenanceError(w, errors.New("无法更新外网故障切换策略"))
			return
		}
		m.logs.add("managed", "info", "", "已更新外网故障切换策略")
		maintenanceJSON(w, map[string]bool{"ok": true})
		return
	}
	wifiOperation.Store("正在应用 Wi-Fi 配置…")
	if err := changeWiFi(req); err != nil {
		wifiOperation.Store(err.Error())
		m.logs.add("managed", "warning", "", "Wi-Fi 配置应用失败")
		maintenanceError(w, err)
		return
	}
	wifiOperation.Store("Wi-Fi 配置已应用")
	m.logs.add("managed", "info", "", "已应用 Wi-Fi 配置")
	maintenanceJSON(w, map[string]bool{"ok": true})
}

func changeWiFi(req wifiRequest) error {
	old, err := readWiFiProfile()
	if err != nil {
		return errors.New("无法读取已保存的 Wi-Fi 配置")
	}
	next := old
	switch req.Action {
	case "connect":
		next = req.wifiProfile
		next.Paused = false
		if next.SSID == "" {
			return errors.New("请选择或输入网络名称")
		}
		id := make([]byte, 12)
		if _, err := rand.Read(id); err != nil {
			return err
		}
		next.ID = hex.EncodeToString(id)
	case "pause", "resume":
		if old.SSID == "" {
			return errors.New("没有已保存的 Wi-Fi")
		}
		next.Paused = req.Action == "pause"
	case "forget":
		next = wifiProfile{}
	default:
		return errors.New("未知的 Wi-Fi 操作")
	}
	config, err := next.config()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(wifiData, 0700); err != nil {
		return errors.New("无法准备 Wi-Fi 配置目录")
	}
	apply := func(data []byte) error {
		if err := atomicWrite(filepath.Join(wifiRuntime, "supplicant.conf"), data); err != nil {
			return err
		}
		_, err := wifiCLI(context.Background(), "reconfigure")
		return err
	}
	_, ifaceErr := net.InterfaceByName(wifiInterface)
	if ifaceErr != nil && req.Action != "pause" && req.Action != "forget" {
		return errors.New("未发现板载 Wi-Fi")
	}
	rollback := func() {
		if previous, err := old.config(); err == nil {
			if err := apply(previous); err == nil {
				return
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, "/usr/bin/systemctl", "restart", wifiUnit).Run()
	}
	if ifaceErr == nil {
		if err := apply(config); err != nil {
			rollback()
			return errors.New("无法应用 Wi-Fi 配置")
		}
		if next.SSID != "" && !next.Paused {
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			err := waitWiFi(ctx, next)
			cancel()
			if err != nil {
				rollback()
				return err
			}
		}
	}
	var saveErr error
	if next.SSID == "" {
		saveErr = os.Remove(wifiProfilePath())
		if saveErr == nil {
			saveErr = syncDirectory(wifiData)
		}
		if errors.Is(saveErr, os.ErrNotExist) {
			saveErr = nil
		}
	} else {
		data, _ := json.Marshal(next)
		saveErr = atomicWrite(wifiProfilePath(), data)
	}
	if saveErr != nil {
		if ifaceErr == nil {
			rollback()
		}
		return errors.New("无法保存 Wi-Fi 配置")
	}
	return nil
}
