//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func boardNetworkLink(name string, visited map[string]bool) (bool, error) {
	if name == "eno1" || name == "eno2" || name == "wl-houzzkit" {
		return true, nil
	}
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") || visited[name] {
		return false, nil
	}
	visited[name] = true
	entries, err := os.ReadDir(filepath.Join("/sys/class/net", name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		lower, ok := strings.CutPrefix(entry.Name(), "lower_")
		if !ok {
			continue
		}
		board, err := boardNetworkLink(lower, visited)
		if err != nil || board {
			return board, err
		}
	}
	return false, nil
}

func managementAddresses(ctx context.Context) ([]managementAddress, error) {
	output, err := exec.CommandContext(ctx, "/usr/bin/ip", "-json", "address", "show", "up").Output()
	if err != nil {
		return nil, fmt.Errorf("读取管理网口地址失败: %w", err)
	}
	var links []struct {
		Name      string   `json:"ifname"`
		Flags     []string `json:"flags"`
		Addresses []struct {
			IP        string `json:"local"`
			Scope     string `json:"scope"`
			Dynamic   bool   `json:"dynamic"`
			Tentative bool   `json:"tentative"`
			DadFailed bool   `json:"dadfailed"`
		} `json:"addr_info"`
	}
	if err := json.Unmarshal(output, &links); err != nil {
		return nil, err
	}
	var addresses []managementAddress
	for _, link := range links {
		if !slices.Contains(link.Flags, "LOWER_UP") {
			continue
		}
		board, err := boardNetworkLink(link.Name, make(map[string]bool))
		if err != nil {
			return nil, err
		}
		if !board {
			continue
		}
		for _, candidate := range link.Addresses {
			ip, err := netip.ParseAddr(candidate.IP)
			if err == nil && ip.IsGlobalUnicast() && candidate.Scope == "global" && !candidate.Tentative && !candidate.DadFailed {
				addresses = append(addresses, managementAddress{link.Name, ip, candidate.Dynamic})
			}
		}
	}
	// The direct-link fallback must not mask a missing LAN address.
	if slices.ContainsFunc(addresses, func(entry managementAddress) bool { return entry.IP != directConnectIP }) {
		addresses = slices.DeleteFunc(addresses, func(entry managementAddress) bool { return entry.IP == directConnectIP })
	}
	return addresses, nil
}

func currentManagementNetwork(ctx context.Context, probeDNS bool) (managementNetwork, error) {
	var result managementNetwork
	for _, family := range []string{"4", "6"} {
		out, err := exec.CommandContext(ctx, "/usr/bin/ip", "-json", "-"+family, "route", "show", "table", "main", "default").Output()
		if err != nil {
			return result, fmt.Errorf("读取 IPv%s 默认路由失败: %w", family, err)
		}
		var routes []struct {
			Device   string   `json:"dev"`
			Type     string   `json:"type"`
			Flags    []string `json:"flags"`
			Nexthops []struct {
				Device string   `json:"dev"`
				Flags  []string `json:"flags"`
			} `json:"nexthops"`
		}
		if err := json.Unmarshal(out, &routes); err != nil {
			return result, err
		}
		for _, route := range routes {
			if route.Type != "" && route.Type != "unicast" {
				continue
			}
			add := func(device string, flags []string) error {
				if device == "" || slices.Contains(flags, "linkdown") || slices.Contains(flags, "dead") {
					return nil
				}
				board, err := boardNetworkLink(device, make(map[string]bool))
				if board {
					result.Routes = append(result.Routes, managementRoute{device, family})
				}
				return err
			}
			if err := add(route.Device, route.Flags); err != nil {
				return result, err
			}
			for _, hop := range route.Nexthops {
				if err := add(hop.Device, hop.Flags); err != nil {
					return result, err
				}
			}
		}
	}
	// A Wi-Fi-only device can still be managed on its LAN when public DNS
	// is inaccessible. Address restoration remains mandatory.
	hasWiredRoute := slices.ContainsFunc(result.Routes, func(route managementRoute) bool {
		return route.Interface != "wl-houzzkit"
	})
	if probeDNS && hasWiredRoute {
		query, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		result.DNS = exec.CommandContext(query, "/usr/bin/resolvectl", "query", "--cache=no",
			"--protocol=dns", "--type=A", "github.com.").Run() == nil
	}
	return result, nil
}
