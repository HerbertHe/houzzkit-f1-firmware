package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type hardwareSnapshot struct {
	Checked time.Time     `json:"checked"`
	CPU     *float64      `json:"cpu,omitempty"`
	SOC     *float64      `json:"soc,omitempty"`
	Memory  *memorySample `json:"memory,omitempty"`
	Disks   []diskSample  `json:"disks"`
	Mounts  []mountSample `json:"mounts"`
	Network []networkPort `json:"network"`
}

type memorySample struct {
	Total     uint64 `json:"total"`
	Available uint64 `json:"available"`
}

type diskSample struct {
	Name  string `json:"name"`
	Model string `json:"model,omitempty"`
	Size  uint64 `json:"size"`
}

type mountSample struct {
	Path      string `json:"path"`
	Source    string `json:"source"`
	Format    string `json:"format"`
	Total     uint64 `json:"total"`
	Available uint64 `json:"available"`
}

type networkPort struct {
	Name      string   `json:"name"`
	State     string   `json:"state"`
	Speed     int      `json:"speed,omitempty"`
	Addresses []string `json:"addresses"`
}

type cpuTicks struct{ total, idle uint64 }

func parseCPUTicks(line string) (ticks cpuTicks) {
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return cpuTicks{}
	}
	for i, field := range fields[1:min(len(fields), 9)] {
		n, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return cpuTicks{}
		}
		ticks.total += n
		if i == 3 || i == 4 {
			ticks.idle += n
		}
	}
	return ticks
}

func (last cpuTicks) usage(now cpuTicks) *float64 {
	if now.total <= last.total || last.total == 0 || now.idle < last.idle {
		return nil
	}
	total, idle := now.total-last.total, now.idle-last.idle
	if idle > total {
		return nil
	}
	value := float64(total-idle) * 100 / float64(total)
	return &value
}

type hardwareSampler struct {
	mu   sync.Mutex
	last cpuTicks
	data *hardwareSnapshot
}

func (s *hardwareSampler) sample() *hardwareSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data != nil && time.Since(s.data.Checked) < 1800*time.Millisecond {
		return s.data
	}
	line, _, _ := strings.Cut(textFile("/proc/stat", 512), "\n")
	ticks := parseCPUTicks(line)
	now := &hardwareSnapshot{Checked: time.Now(), CPU: s.last.usage(ticks),
		SOC: socTemperature(), Memory: memorySnapshot(), Disks: diskSnapshot(),
		Mounts: mountSnapshot(), Network: networkSnapshot()}
	s.last, s.data = ticks, now
	return now
}

func socTemperature() *float64 {
	zones, _ := filepath.Glob("/sys/class/thermal/thermal_zone*")
	for _, zone := range zones {
		switch textFile(filepath.Join(zone, "type"), 64) {
		case "soc-thermal", "cpu-thermal":
			if n, err := strconv.ParseInt(textFile(filepath.Join(zone, "temp"), 32), 10, 32); err == nil {
				celsius := float64(n) / 1000
				return &celsius
			}
		}
	}
	return nil
}

func memorySnapshot() *memorySample {
	var mem memorySample
	found := false
	for _, line := range strings.Split(textFile("/proc/meminfo", 4096), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			n, _ := strconv.ParseUint(f[1], 10, 64)
			mem.Total = n * 1024
		case "MemAvailable:":
			n, err := strconv.ParseUint(f[1], 10, 64)
			mem.Available, found = n*1024, err == nil
		}
	}
	if mem.Total == 0 || !found {
		return nil
	}
	return &mem
}

var liveStorageDevice = regexp.MustCompile(`^(mmcblk[0-9]+|nvme[0-9]+n[0-9]+)$`)
var liveNVMeSource = regexp.MustCompile(`^/dev/nvme[0-9]+n[0-9]+(?:p[0-9]+)?$`)

func diskSnapshot() []diskSample {
	entries, _ := os.ReadDir("/sys/class/block")
	var disks []diskSample
	for _, entry := range entries {
		name := entry.Name()
		if !liveStorageDevice.MatchString(name) {
			continue
		}
		sys := filepath.Join("/sys/class/block", name)
		if strings.HasPrefix(name, "mmcblk") && textFile(filepath.Join(sys, "device", "type"), 16) != "MMC" {
			continue
		}
		sectors, err := strconv.ParseUint(textFile(filepath.Join(sys, "size"), 32), 10, 64)
		if err != nil {
			continue
		}
		model := textFile(filepath.Join(sys, "device", "model"), 128)
		if model == "" {
			model = textFile(filepath.Join(sys, "device", "name"), 128)
		}
		disks = append(disks, diskSample{name, model, sectors * 512})
	}
	return disks
}

func mountSnapshot() []mountSample {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	mounts, err := readResetMounts(ctx)
	if err != nil {
		return nil
	}
	var result []mountSample
	for _, mount := range mounts {
		source, _, _ := strings.Cut(mount.Source, "[")
		if mount.Target != "/" && mount.Target != "/userdata" && !liveNVMeSource.MatchString(source) {
			continue
		}
		total, available, ok := filesystemSpace(mount.Target)
		if ok {
			result = append(result, mountSample{mount.Target, source, mount.Fstype, total, available})
		}
	}
	return result
}

func networkSnapshot() []networkPort {
	interfaces, _ := net.Interfaces()
	var result []networkPort
	for _, iface := range interfaces {
		path := filepath.Join("/sys/class/net", iface.Name)
		if _, err := os.Stat(filepath.Join(path, "device")); err != nil {
			continue
		}
		p := networkPort{Name: iface.Name, State: "unknown"}
		switch textFile(filepath.Join(path, "carrier"), 4) {
		case "1":
			p.State = "up"
			p.Speed, _ = strconv.Atoi(textFile(filepath.Join(path, "speed"), 32))
			p.Speed = max(p.Speed, 0)
		case "0":
			p.State = "down"
		}
		addresses, _ := iface.Addrs()
		for _, address := range addresses {
			p.Addresses = append(p.Addresses, address.String())
		}
		result = append(result, p)
	}
	return result
}
