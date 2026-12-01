package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func directoryUserPackages(ctx context.Context) ([]string, error) {
	defaults, err := os.ReadFile("/etc/htool/ota-stock-packages")
	if err != nil {
		return nil, err
	}
	stock := make(map[string]bool)
	for _, name := range strings.Fields(string(defaults)) {
		stock[name] = true
	}
	raw, err := exec.CommandContext(ctx, "/usr/bin/apt-mark", "showmanual").Output()
	if err != nil {
		return nil, err
	}
	var added []string
	for _, name := range strings.Fields(string(raw)) {
		base, _, _ := strings.Cut(name, ":")
		if !stock[base] {
			added = append(added, name)
		}
	}
	return added, nil
}

func directoryStorageUsage(ctx context.Context) (map[string]uint64, error) {
	stats, err := exec.CommandContext(ctx, "/usr/bin/df", "-B1", "--output=avail", "/userdata").Output()
	free, parseErr := lastUsageNumber(stats)
	if err != nil || parseErr != nil {
		return nil, errors.New("无法读取共享 ext4 可用空间")
	}
	usage := map[string]uint64{"free": free, "stage": 0}
	for _, item := range []struct {
		key, path string
		exclude   []string
	}{
		{"deployments", "/run/houzzkit/sysroot/deployments", []string{"--exclude=.candidate-*"}},
		{"userdata", "/userdata", []string{"--exclude=.houzzkit-ota-stage", "--exclude=.houzzkit-ota-control"}},
		{"stage", "/userdata/.houzzkit-ota-stage", nil},
		{"stage", "/userdata/.houzzkit-ota-control", nil},
	} {
		if _, err := os.Lstat(item.path); errors.Is(err, os.ErrNotExist) && item.key == "stage" {
			continue
		}
		args := append([]string{"-sx", "-B1"}, item.exclude...)
		raw, err := exec.CommandContext(ctx, "/usr/bin/du", append(args, "--", item.path)...).Output()
		fields := strings.Fields(string(raw))
		if err != nil || len(fields) < 2 {
			return nil, errors.New("空间统计未完成")
		}
		n, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return nil, err
		}
		usage[item.key] += n
	}
	// Candidate deployment directories also occupy temporary update space.
	if nodes, err := os.ReadDir("/run/houzzkit/sysroot/deployments"); err == nil {
		for _, node := range nodes {
			if node.IsDir() && strings.HasPrefix(node.Name(), ".candidate-") {
				raw, err := exec.CommandContext(ctx, "/usr/bin/du", "-sx", "-B1", "--",
					"/run/houzzkit/sysroot/deployments/"+node.Name()).Output()
				fields := strings.Fields(string(raw))
				if err != nil || len(fields) < 2 {
					return nil, errors.New("候选部署空间统计未完成")
				}
				n, err := strconv.ParseUint(fields[0], 10, 64)
				if err != nil {
					return nil, err
				}
				usage["stage"] += n
			}
		}
	} else {
		return nil, err
	}
	return usage, nil
}

func lastUsageNumber(raw []byte) (uint64, error) {
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0, errors.New("missing filesystem capacity")
	}
	return strconv.ParseUint(fields[len(fields)-1], 10, 64)
}
