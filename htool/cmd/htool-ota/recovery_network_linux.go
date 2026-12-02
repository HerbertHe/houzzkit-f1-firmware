//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func recoveryEthernet() (string, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	for _, iface := range interfaces {
		path, err := filepath.EvalSymlinks(filepath.Join("/sys/class/net", iface.Name, "device"))
		if err != nil || filepath.Base(path) != "fe2a0000.ethernet" {
			continue
		}
		for _, args := range [][]string{
			{"link", "set", "dev", iface.Name, "up"},
			{"address", "add", recoveryAddress + "/24", "dev", iface.Name},
		} {
			if out, err := exec.Command("/usr/bin/ip", args...).CombinedOutput(); err != nil {
				return "", fmt.Errorf("配置 Recovery 网口失败: %w: %s", err, strings.TrimSpace(string(out)))
			}
		}
		return iface.Name, nil
	}
	return "", errors.New("找不到 F1 Recovery 直连管理网口")
}

func recoverySocket(iface string, broadcast bool) net.ListenConfig {
	return net.ListenConfig{Control: func(_, _ string, raw syscall.RawConn) error {
		var err error
		if controlErr := raw.Control(func(fd uintptr) {
			err = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, iface)
			if err == nil && broadcast {
				err = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
			}
		}); controlErr != nil {
			return controlErr
		}
		return err
	}}
}

func listenRecovery(iface, address string) (net.Listener, error) {
	config := recoverySocket(iface, false)
	return config.Listen(context.Background(), "tcp4", address)
}

func openRecoveryDHCP(iface string) (net.PacketConn, error) {
	config := recoverySocket(iface, true)
	return config.ListenPacket(context.Background(), "udp4", "0.0.0.0:67")
}

// Recovery is a point-to-point network. Offer one address and no router or DNS.
func serveRecoveryDHCP(conn net.PacketConn) {
	ip := net.IPv4(192, 168, 55, 2).To4()
	server := net.ParseIP(recoveryAddress).To4()
	magic := []byte{99, 130, 83, 99}
	buffer := make([]byte, 1500)
	for {
		n, _, err := conn.ReadFrom(buffer)
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				fmt.Fprintln(os.Stderr, err)
			}
			return
		}
		if n < 241 || buffer[0] != 1 || buffer[1] != 1 || buffer[2] != 6 ||
			!bytes.Equal(buffer[236:240], magic) || !bytes.Equal(buffer[24:28], []byte{0, 0, 0, 0}) {
			continue
		}
		request := recoveryDHCPOptions(buffer[240:n])
		if len(request[53]) != 1 || len(request[54]) > 0 && !bytes.Equal(request[54], server) {
			continue
		}
		kind := byte(2)
		switch request[53][0] {
		case 1: // Discover
		case 3: // Request
			target := request[50]
			if len(target) == 0 {
				target = buffer[12:16]
			}
			if !bytes.Equal(target, ip) {
				continue
			}
			kind = 5
		default:
			continue
		}
		response := make([]byte, 240, 300)
		copy(response[:12], buffer[:12])
		response[0] = 2
		copy(response[16:20], ip)
		copy(response[20:24], server)
		copy(response[28:44], buffer[28:44])
		copy(response[236:240], magic)
		response = append(response, 53, 1, kind, 54, 4)
		response = append(response, server...)
		response = append(response, 1, 4, 255, 255, 255, 0, 51, 4, 0, 0, 14, 16, 255)
		response = append(response, make([]byte, 300-len(response))...)
		_, _ = conn.WriteTo(response, &net.UDPAddr{IP: net.IPv4bcast, Port: 68})
	}
}

func recoveryDHCPOptions(data []byte) map[byte][]byte {
	options := make(map[byte][]byte)
	for len(data) > 0 {
		code := data[0]
		data = data[1:]
		switch code {
		case 0:
			continue
		case 255:
			return options
		}
		if len(data) < 1 || int(data[0]) >= len(data) {
			return nil
		}
		size := int(data[0])
		options[code] = data[1 : 1+size]
		data = data[1+size:]
	}
	return nil
}
