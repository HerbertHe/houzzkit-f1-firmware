package daemon

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
)

func TestWiFiConfigEncodesCredentials(t *testing.T) {
	p := wifiProfile{SSID: "IEEE", Security: "wpa2", Password: "password", ID: "000011112222333344445555", Hidden: true}
	data, err := p.config()
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"ssid=49454545", "scan_ssid=1", "psk=f42c6fc52df0ebef9ebb4b90b38a5f902e83fe1b135a70e23aed762e9710a12e"} {
		if !strings.Contains(string(data), field) {
			t.Fatalf("missing %q", field)
		}
	}
	if strings.Contains(string(data), "password") {
		t.Fatal("WPA2 runtime config contains cleartext")
	}
	p.Paused = true
	data, err = p.config()
	if err != nil || string(data) != wifiHeader {
		t.Fatal("paused profile still configures a network")
	}
	p.Paused = false
	p.Security = "wpa3"
	p.Password = "invalid\"\nnetwork={"
	if _, err := p.config(); err == nil {
		t.Fatal("WPA3 password may inject supplicant config")
	}
}

func TestWiFiScanPreservesEscapedUTF8AndSecurity(t *testing.T) {
	raw := "bssid / frequency / signal level / flags / ssid\n" +
		"00:11:22:33:44:55\t2437\t-48\t[WPA2-PSK+SAE-CCMP][ESS]\t" +
		`家庭\x2d网络\\5G ` + "\n" +
		"00:11:22:33:44:56\t5180\t-60\t[WPA2-EAP-CCMP][ESS]\tOffice\n"
	result := parseWiFiScan(raw)
	if len(result) != 2 || result[0] != (wifiNetwork{"家庭-网络\\5G ", "wpa2", -48}) ||
		result[1] != (wifiNetwork{"家庭-网络\\5G ", "wpa3", -48}) {
		t.Fatalf("unexpected scan result: %#v", result)
	}
	if _, ok := decodeScanSSID(`bad\xFF`); ok {
		t.Fatal("invalid UTF-8 is not usable by the text form")
	}
}

func TestWiFiManagementOnlyAcceptsBoardEthernetAddresses(t *testing.T) {
	links := map[string][]string{
		"eno1":        {"192.168.55.1/24"},
		"eno2":        {"fd01::2/64"},
		wifiInterface: {"192.168.1.5/24"},
	}
	for ip, want := range map[string]string{
		"192.168.55.1": "eno1", "::ffff:192.168.55.1": "eno1",
		"fd01::2": "eno2", "192.168.1.5": "", "192.168.55.2": "",
	} {
		if got := wiredManagementLink(netip.MustParseAddr(ip), links); got != want {
			t.Errorf("wired link for %s = %q, want %q", ip, got, want)
		}
	}
}

func TestWiFiManagementDetectsWirelessPolicyAndMultipathRoutes(t *testing.T) {
	for routes, want := range map[string]bool{
		`[]`:                                    false,
		`[{"dev":"eno2"}]`:                      false,
		`[{"dev":"wl-houzzkit","table":28426}]`: true,
		`[{"nexthops":[{"dev":"eno2"},{"dev":"wl-houzzkit"}]}]`: true,
	} {
		got, err := wifiDefaultRouteUsesWireless([]byte(routes))
		if err != nil || got != want {
			t.Errorf("%s: got %t, %v; want %t", routes, got, err, want)
		}
	}
	if _, err := wifiDefaultRouteUsesWireless([]byte("unreadable")); err == nil {
		t.Fatal("unreadable route list accepted")
	}
}

func TestWiFiManagementProxyReplacesUntrustedAddresses(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "https://houzzkit.local/api/v1/network/configure", nil)
	req.Header.Set("X-Htool-Local-IP", "127.0.0.1")
	req.Header.Set("X-Htool-Peer-IP", "127.0.0.1")
	req.RemoteAddr = "192.168.55.20:12345"
	forward := req.Clone(req.Context())
	maintenanceProxy.Rewrite(&httputil.ProxyRequest{In: req, Out: forward})
	if got := forward.Header.Get("X-Htool-Local-IP"); got != "" {
		t.Fatalf("forwarded a client-supplied local address: %q", got)
	}

	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey,
		&net.TCPAddr{IP: net.ParseIP("192.168.55.1"), Port: 443}))
	forward = req.Clone(req.Context())
	maintenanceProxy.Rewrite(&httputil.ProxyRequest{In: req, Out: forward})
	if forward.Header.Get("X-Htool-Local-IP") != "192.168.55.1" ||
		forward.Header.Get("X-Htool-Peer-IP") != "192.168.55.20" {
		t.Fatalf("incorrect forwarded socket addresses: %v", forward.Header)
	}
}

func TestWiFiManagementFailedRollbackLeavesRecoveryAvailable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pending")
	failed := errors.New("transition failed")
	rollbackFailed := errors.New("rollback failed")
	err := runWiFiManagementChange(path, false, func() error {
		if !resetPending(path) {
			t.Fatal("operation began before recovery state was recorded")
		}
		return failed
	}, func() error { return rollbackFailed })
	if !errors.Is(err, failed) || !errors.Is(err, rollbackFailed) || !resetPending(path) {
		t.Fatalf("partial state was not retained: %v", err)
	}
	rollbackUnexpected := func() error { t.Fatal("retry attempted to roll back to unknown state"); return nil }
	if err := runWiFiManagementChange(path, true, func() error { return failed }, rollbackUnexpected); !errors.Is(err, failed) || !resetPending(path) {
		t.Fatalf("failed retry lost recovery state: %v", err)
	}
	if err := runWiFiManagementChange(path, true, func() error { return nil }, rollbackUnexpected); err != nil || resetPending(path) {
		t.Fatalf("successful retry did not settle recovery state: %v", err)
	}
}

func TestWiFiManagementClearsPendingAfterConfirmedRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pending")
	failed := errors.New("transition failed")
	rolledBack := false
	err := runWiFiManagementChange(path, false, func() error { return failed }, func() error {
		rolledBack = true
		return nil
	})
	if !errors.Is(err, failed) || !rolledBack || resetPending(path) {
		t.Fatalf("completed rollback left unfinished state: %v", err)
	}
}
