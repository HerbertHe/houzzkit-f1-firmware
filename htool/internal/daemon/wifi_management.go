package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const wifiManagementPendingFile = "/run/htool-wifi-management-pending"
const wifiReleaseFile = "/run/systemd/network/05-htool-wifi-released.network"
const wifiReleaseConfig = "[Match]\nName=wl-houzzkit\n\n[Link]\nUnmanaged=yes\n"

var errWiFiReleased = errors.New("板载 Wi-Fi 已临时释放，请先恢复管理")

func wifiReleased() bool {
	return resetPending(wifiReleaseFile)
}

func wifiManagementPending() bool {
	return resetPending(wifiManagementPendingFile)
}

func wifiUnavailableForSetup() bool {
	return wifiReleased() || wifiManagementPending()
}

func wiredManagementLink(local netip.Addr, links map[string][]string) string {
	for _, link := range []string{"eno1", "eno2"} {
		for _, value := range links[link] {
			ip, err := netip.ParsePrefix(value)
			if err == nil && ip.Addr().Unmap() == local.Unmap() {
				return link
			}
		}
	}
	return ""
}

func checkWiredWiFiManagement(ctx context.Context, r *http.Request) error {
	local, localErr := netip.ParseAddr(r.Header.Get("X-Htool-Local-IP"))
	peer, peerErr := netip.ParseAddr(r.Header.Get("X-Htool-Peer-IP"))
	if localErr != nil || peerErr != nil {
		return errors.New("请通过 Force1 的有线 IP 打开工作台")
	}
	local, peer = local.Unmap(), peer.Unmap()
	link := wiredManagementLink(local, map[string][]string{"eno1": wifiAddresses("eno1"), "eno2": wifiAddresses("eno2")})
	if link == "" || local.Is4() != peer.Is4() {
		return errors.New("请通过 Force1 的有线 IP 打开工作台")
	}
	family := "6"
	if local.Is4() {
		family = "4"
	}
	out, err := wifiIP(ctx, family, "-json", "route", "get", peer.WithZone("").String(), "from", local.String())
	var routes []wifiRoute
	if err != nil || json.Unmarshal(out, &routes) != nil || len(routes) != 1 || routes[0].Device != link {
		return errors.New("无法确认管理会话的回程走有线网络")
	}
	return nil
}

func checkWiFiIdle(ctx context.Context) error {
	iface, err := net.InterfaceByName(wifiInterface)
	if err != nil {
		return errors.New("未发现板载 Wi-Fi")
	}
	if iface.Flags&net.FlagUp != 0 {
		carrier, err := os.ReadFile("/sys/class/net/" + wifiInterface + "/carrier")
		if err != nil || strings.TrimSpace(string(carrier)) != "0" {
			return errors.New("板载 Wi-Fi 仍在使用，或无法确认已断开")
		}
	}
	addresses, err := iface.Addrs()
	if err != nil {
		return errors.New("无法确认板载 Wi-Fi 地址状态")
	}
	for _, address := range addresses {
		prefix, err := netip.ParsePrefix(address.String())
		if err != nil || !prefix.Addr().IsLinkLocalUnicast() {
			return errors.New("板载 Wi-Fi 仍有业务地址，请先断开连接")
		}
	}
	for _, family := range []string{"4", "6"} {
		out, err := wifiIP(ctx, family, "-json", "route", "show", "table", "all", "default")
		if err != nil {
			return errors.New("无法核对 IPv" + family + " 默认路由")
		}
		referenced, err := wifiDefaultRouteUsesWireless(out)
		if err != nil {
			return errors.New("无法核对 IPv" + family + " 默认路由")
		}
		if referenced {
			return errors.New("板载 Wi-Fi 仍承载默认路由，请先切回有线")
		}
	}
	return nil
}

func wifiDefaultRouteUsesWireless(raw []byte) (bool, error) {
	var routes []struct {
		Device   string      `json:"dev"`
		Nexthops []wifiRoute `json:"nexthops"`
	}
	if err := json.Unmarshal(raw, &routes); err != nil {
		return false, err
	}
	for _, route := range routes {
		if route.Device == wifiInterface {
			return true, nil
		}
		for _, next := range route.Nexthops {
			if next.Device == wifiInterface {
				return true, nil
			}
		}
	}
	return false, nil
}

func wifiManagementCommand(ctx context.Context, program string, args ...string) error {
	out, err := exec.CommandContext(ctx, program, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s：%w %s", filepath.Base(program), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func waitWiFiManagement(ctx context.Context, released bool) error {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		out, err := exec.CommandContext(ctx, "/usr/bin/networkctl", "--no-legend", "--no-pager", "list", wifiInterface).Output()
		fields := strings.Fields(string(out))
		if err == nil && len(fields) >= 5 && fields[1] == wifiInterface {
			if released && fields[4] == "unmanaged" {
				return nil
			}
			if !released && (fields[4] == "configured" || fields[4] == "configuring") {
				if reply, err := wifiCLI(ctx, "ping"); err == nil && strings.TrimSpace(reply) == "PONG" {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return errors.New("无法在限定时间内确认板载 Wi-Fi 管理状态")
		case <-tick.C:
		}
	}
}

func applyWiFiManagement(ctx context.Context, released bool) error {
	if released {
		if err := os.MkdirAll(filepath.Dir(wifiReleaseFile), 0755); err != nil {
			return err
		}
		if err := atomicWriteMode(wifiReleaseFile, []byte(wifiReleaseConfig), 0644); err != nil {
			return err
		}
		if err := wifiManagementCommand(ctx, "/usr/bin/systemctl", "stop", wifiUnit); err != nil {
			return err
		}
	} else if err := os.Remove(wifiReleaseFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// The only changed .network matches wl-houzzkit. Reload reconfigures
	// matching links without restarting networkd or changing Ethernet files.
	if err := wifiManagementCommand(ctx, "/usr/bin/networkctl", "reload"); err != nil {
		return err
	}
	if !released {
		if err := wifiManagementCommand(ctx, "/usr/bin/systemctl", "start", wifiUnit); err != nil {
			return err
		}
	}
	return waitWiFiManagement(ctx, released)
}

func changeWiFiManagement(r *http.Request, release bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Second)
	defer cancel()
	if err := checkWiredWiFiManagement(ctx, r); err != nil {
		return err
	}
	previous, pending := wifiReleased(), wifiManagementPending()
	if pending && release {
		return errors.New("上次 Wi-Fi 操作未完成，请先恢复管理")
	}
	if !previous && !release && !pending {
		return waitWiFiManagement(ctx, false)
	}
	// A failed rollback may have written the release file without
	// stopping our service. Restoring it does not take the link from
	// another owner, even if that service is already connected.
	owned := false
	if !release && pending && runningServiceProcess(ctx, wifiUnit, "wpa_supplicant") != "" {
		reply, err := wifiCLI(ctx, "ping")
		owned = err == nil && strings.TrimSpace(reply) == "PONG"
	}
	if !owned {
		if err := checkWiFiIdle(ctx); err != nil {
			return err
		}
	}
	return runWiFiManagementChange(wifiManagementPendingFile, pending, func() error {
		if err := applyWiFiManagement(ctx, release); err != nil {
			return err
		}
		return checkWiredWiFiManagement(ctx, r)
	}, func() error {
		rollback, stop := context.WithTimeout(context.Background(), 12*time.Second)
		defer stop()
		return applyWiFiManagement(rollback, previous)
	})
}

func runWiFiManagementChange(path string, pending bool, apply, rollback func() error) error {
	if !pending {
		if err := atomicWrite(path, nil); err != nil {
			return err
		}
	}
	clearPending := func() error {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := apply(); err != nil {
		// On a retry, partial state no longer proves what the original
		// owner was. Leave recovery available instead of guessing.
		if pending {
			return err
		}
		if rollbackErr := rollback(); rollbackErr != nil {
			return errors.Join(err, fmt.Errorf("Wi-Fi 回退未完成，请点击恢复管理：%w", rollbackErr))
		}
		return errors.Join(err, clearPending())
	}
	return clearPending()
}
