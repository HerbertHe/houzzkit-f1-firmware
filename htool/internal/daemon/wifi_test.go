package daemon

import (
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
