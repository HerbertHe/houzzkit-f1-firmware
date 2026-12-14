package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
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

type emmcPartitionUsage struct {
	Name  string `json:"name"`
	Bytes uint64 `json:"bytes"`
}

type emmcUsage struct {
	Bytes      uint64               `json:"bytes"`
	Partitions []emmcPartitionUsage `json:"partitions"`
}

type directoryUsage struct {
	EMMC        emmcUsage `json:"emmc"`
	Free        uint64    `json:"free"`
	Deployments uint64    `json:"deployments"`
	Userdata    uint64    `json:"userdata"`
	Stage       uint64    `json:"stage"`
}

func blockUsageBytes(path string) (uint64, error) {
	sectors, err := strconv.ParseUint(textFile(filepath.Join(path, "size"), 32), 10, 64)
	if err != nil || sectors == 0 || sectors > ^uint64(0)/512 {
		return 0, errors.New("无法读取 eMMC 容量")
	}
	return sectors * 512, nil
}

func directoryEMMCUsage(ctx context.Context) (emmcUsage, error) {
	const sysroot = "/run/houzzkit/sysroot"
	mounts, err := readResetMounts(ctx)
	if err != nil {
		return emmcUsage{}, err
	}
	mount := coveringMount(sysroot, mounts)
	disk := emmcDevice(mount)
	if mount.Target != sysroot || disk == "" {
		return emmcUsage{}, errors.New("无法识别共享 ext4 所在的 eMMC")
	}
	return readEMMCUsage(filepath.Join("/sys/class/block", disk))
}

func readEMMCUsage(path string) (emmcUsage, error) {
	total, err := blockUsageBytes(path)
	if err != nil {
		return emmcUsage{}, err
	}
	nodes, err := os.ReadDir(path)
	if err != nil {
		return emmcUsage{}, err
	}
	usage := emmcUsage{Bytes: total}
	var allocated uint64
	for _, node := range nodes {
		part := filepath.Join(path, node.Name())
		if !node.IsDir() || textFile(filepath.Join(part, "partition"), 16) == "" {
			continue
		}
		size, err := blockUsageBytes(part)
		if err != nil || size > total-allocated {
			return emmcUsage{}, errors.New("无法核对 eMMC 分区容量")
		}
		name := node.Name()
		for _, line := range strings.Split(textFile(filepath.Join(part, "uevent"), 1024), "\n") {
			if label, ok := strings.CutPrefix(line, "PARTNAME="); ok && label != "" {
				name, _, _ = strings.Cut(label, ":")
				break
			}
		}
		usage.Partitions = append(usage.Partitions, emmcPartitionUsage{Name: name, Bytes: size})
		allocated += size
	}
	if len(usage.Partitions) == 0 {
		return emmcUsage{}, errors.New("未识别到 eMMC 分区")
	}
	if allocated < total {
		usage.Partitions = append(usage.Partitions, emmcPartitionUsage{Name: "预留及未分配", Bytes: total - allocated})
	}
	return usage, nil
}

func directoryStorageUsage(ctx context.Context) (*directoryUsage, error) {
	disk, err := directoryEMMCUsage(ctx)
	if err != nil {
		return nil, err
	}
	_, free, ok := filesystemSpace("/userdata")
	if !ok {
		return nil, errors.New("无法读取共享 ext4 可用空间")
	}
	usage := &directoryUsage{EMMC: disk, Free: free}
	for _, item := range []struct {
		bytes   *uint64
		path    string
		exclude []string
	}{
		{&usage.Deployments, "/run/houzzkit/sysroot/deployments", []string{"--exclude=.candidate-*"}},
		{&usage.Userdata, "/userdata", []string{"--exclude=.houzzkit-ota-stage", "--exclude=.houzzkit-ota-control"}},
		{&usage.Stage, "/userdata/.houzzkit-ota-stage", nil},
		{&usage.Stage, "/userdata/.houzzkit-ota-control", nil},
	} {
		if _, err := os.Lstat(item.path); errors.Is(err, os.ErrNotExist) && item.bytes == &usage.Stage {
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
		*item.bytes += n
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
				usage.Stage += n
			}
		}
	} else {
		return nil, err
	}
	return usage, nil
}

func serveDirectoryStorageUsage(w http.ResponseWriter, r *http.Request) {
	if readFirmwareMetadata().Layout != "rockchip-gpt-directory-ota-v2" {
		writeResult(w, result{Code: http.StatusConflict, Error: "当前固件布局不支持 eMMC 空间总览。"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	usage, err := directoryStorageUsage(ctx)
	if err != nil {
		maintenanceError(w, err)
		return
	}
	maintenanceJSON(w, usage)
}
