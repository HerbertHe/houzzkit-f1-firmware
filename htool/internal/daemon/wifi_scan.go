package daemon

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type wifiNetwork struct {
	SSID     string `json:"ssid"`
	Security string `json:"security"`
	Signal   int    `json:"signal"`
}

// Use one attached control socket so scan completion cannot race the request.
func scanWiFi(ctx context.Context) ([]wifiNetwork, error) {
	dir, err := os.MkdirTemp(wifiRuntime, "scan-")
	if err != nil {
		return nil, errors.New("无线服务暂不可用")
	}
	defer os.RemoveAll(dir)
	conn, err := net.DialUnix("unixgram",
		&net.UnixAddr{Name: filepath.Join(dir, "control"), Net: "unixgram"},
		&net.UnixAddr{Name: filepath.Join(wifiRuntime, "control", wifiInterface), Net: "unixgram"})
	if err != nil {
		return nil, errors.New("无法连接无线控制接口")
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	buffer := make([]byte, 64*1024)
	read := func() (string, error) {
		n, err := conn.Read(buffer)
		return string(buffer[:n]), err
	}
	if _, err := conn.Write([]byte("ATTACH")); err != nil {
		return nil, errors.New("无法监听无线扫描")
	}
	if reply, err := read(); err != nil || strings.TrimSpace(reply) != "OK" {
		return nil, errors.New("无法监听无线扫描")
	}
	defer func() {
		_ = conn.SetWriteDeadline(time.Now().Add(250 * time.Millisecond))
		_, _ = conn.Write([]byte("DETACH"))
	}()
	if _, err := conn.Write([]byte("SCAN")); err != nil {
		return nil, errors.New("无法启动无线扫描")
	}
	started, complete := false, false
	for !started || !complete {
		message, err := read()
		if err != nil {
			return nil, errors.New("无线扫描超时，请重试")
		}
		switch {
		case strings.Contains(message, "CTRL-EVENT-SCAN-RESULTS"):
			complete = true
		case strings.Contains(message, "CTRL-EVENT-SCAN-FAILED"):
			return nil, errors.New("网卡未能完成无线扫描，请重试")
		case strings.TrimSpace(message) == "OK", strings.TrimSpace(message) == "FAIL-BUSY":
			started = true
		case strings.HasPrefix(message, "FAIL"):
			return nil, errors.New("无法启动无线扫描")
		}
	}
	if _, err := conn.Write([]byte("SCAN_RESULTS")); err != nil {
		return nil, errors.New("无法读取无线扫描结果")
	}
	for {
		response, err := read()
		if err != nil {
			return nil, errors.New("无法读取无线扫描结果")
		}
		if strings.HasPrefix(response, "bssid") {
			return parseWiFiScan(response), nil
		}
		if !strings.HasPrefix(response, "<") {
			return nil, errors.New("无线扫描结果格式无效")
		}
	}
}

// wpa_supplicant prints SSIDs as escaped bytes. Decode before validating UTF-8.
func decodeScanSSID(value string) (string, bool) {
	var output strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] != '\\' {
			output.WriteByte(value[i])
			continue
		}
		i++
		if i >= len(value) {
			return "", false
		}
		switch value[i] {
		case 'x':
			if i+2 >= len(value) {
				return "", false
			}
			b, err := strconv.ParseUint(value[i+1:i+3], 16, 8)
			if err != nil {
				return "", false
			}
			output.WriteByte(byte(b))
			i += 2
		case '\\', '"':
			output.WriteByte(value[i])
		default:
			return "", false
		}
	}
	ssid := output.String()
	return ssid, ssid != "" && len(ssid) <= 32 && utf8.ValidString(ssid) && !strings.ContainsAny(ssid, "\x00\r\n")
}

func parseWiFiScan(raw string) []wifiNetwork {
	result := []wifiNetwork{}
	for _, line := range strings.Split(raw, "\n")[1:] {
		fields := strings.SplitN(line, "\t", 5)
		if len(fields) != 5 || strings.Contains(fields[3], "EAP") {
			continue
		}
		ssid, valid := decodeScanSSID(fields[4])
		strength, err := strconv.Atoi(fields[2])
		if !valid || err != nil {
			continue
		}
		if strings.Contains(fields[3], "WPA2-PSK") {
			result = append(result, wifiNetwork{ssid, "wpa2", strength})
		}
		if strings.Contains(fields[3], "SAE") {
			result = append(result, wifiNetwork{ssid, "wpa3", strength})
		}
	}
	return result
}
