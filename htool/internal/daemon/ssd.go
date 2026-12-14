package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const ssdInventoryURL = "/api/v1/storage/ssd"

var ssdDiskName = regexp.MustCompile(`^nvme[0-9]+(?:c[0-9]+)?n[0-9]+$`)
var ssdPartitionName = regexp.MustCompile(`^nvme[0-9]+(?:c[0-9]+)?n[0-9]+p[0-9]+$`)

type ssdMount struct {
	ID         json.Number `json:"id"`
	Target     string      `json:"target"`
	Source     string      `json:"source,omitempty"`
	DevNumber  string      `json:"maj:min"`
	FSType     string      `json:"fstype"`
	FSRoot     string      `json:"fsroot"`
	VFSOptions string      `json:"vfs-options"`
	FSOptions  string      `json:"fs-options"`
	Available  *uint64     `json:"available"`
}

type ssdVolume struct {
	Name       string      `json:"name"`
	FormatID   string      `json:"format_id,omitempty"`
	Type       string      `json:"type"`
	Filesystem string      `json:"filesystem"`
	Label      string      `json:"label"`
	UUID       string      `json:"uuid"`
	PartUUID   string      `json:"partuuid"`
	Size       int64       `json:"size"`
	Mounts     []ssdMount  `json:"mounts"`
	Children   []ssdVolume `json:"children"`
}

type ssdDisk struct {
	Model  string    `json:"model"`
	Serial string    `json:"serial"`
	Table  string    `json:"partition_table"`
	Volume ssdVolume `json:"volume"`
}

type ssdSnapshot struct {
	Migration      ssdMigrationView `json:"migration"`
	Setup          ssdSetupView     `json:"setup"`
	Disks          []ssdDisk        `json:"disks"`
	MountsKnown    bool             `json:"mounts_known"`
	DockerRoot     string           `json:"docker_root"`
	ContainerdRoot string           `json:"containerd_root"`
}

func isSSDDisk(block removableBlock) bool {
	return block.Type == "disk" && ssdDiskName.MatchString(block.Name)
}

func ssdDisks(blocks []removableBlock, mounts []ssdMount, sys string) []ssdDisk {
	var volume func(removableBlock, removableBlock, uint64) ssdVolume
	volume = func(disk, block removableBlock, sequence uint64) ssdVolume {
		item := ssdVolume{Name: block.Name, Type: block.Type, Filesystem: block.FSType,
			Label: block.Label, UUID: block.UUID, PartUUID: block.PartUUID, Size: block.Size}
		if block.Name == disk.Name || len(block.Children) == 0 && len(formatPartitionFilesystems("ssd", disk, block)) > 0 {
			item.FormatID = storageFormatID(disk, block, sequence)
		}
		for _, mount := range mounts {
			source, _, _ := strings.Cut(mount.Source, "[")
			// A userspace filesystem can report a virtual device number.
			if (mount.DevNumber != "" && mount.DevNumber == block.DevNumber) || source == "/dev/"+block.Name {
				item.Mounts = append(item.Mounts, mount)
			}
		}
		for _, child := range block.Children {
			item.Children = append(item.Children, volume(disk, child, sequence))
		}
		return item
	}
	disks := []ssdDisk{}
	for _, block := range blocks {
		if isSSDDisk(block) {
			_, _, sequence := ssdIdentity(block, sys)
			disks = append(disks, ssdDisk{
				Model:  strings.TrimSpace(block.Model),
				Table:  block.PTType,
				Serial: textFile(filepath.Join(sys, block.Name, "device", "serial"), 128),
				Volume: volume(block, block, sequence),
			})
		}
	}
	return disks
}

func readSSDBlocks(ctx context.Context) ([]removableBlock, error) {
	return storageBlocks(ctx)
}

func readSSDMounts(ctx context.Context) ([]ssdMount, error) {
	return readSSDProcessMounts(ctx, "1")
}

func readSSDProcessMounts(ctx context.Context, pid string) ([]ssdMount, error) {
	raw, err := exec.CommandContext(ctx, "/usr/bin/findmnt", "--task", pid, "--json", "--list",
		"--output", "TARGET,SOURCE,MAJ:MIN,ID,FSTYPE,FSROOT,VFS-OPTIONS,FS-OPTIONS").Output()
	if err != nil {
		return nil, err
	}
	var table struct {
		Filesystems []ssdMount `json:"filesystems"`
	}
	err = json.Unmarshal(raw, &table)
	return table.Filesystems, err
}

func readSSDDisks(ctx context.Context) ([]ssdDisk, ssdSetupView, bool, error) {
	blocks, err := readSSDBlocks(ctx)
	if err != nil {
		return nil, ssdSetupView{}, false, err
	}
	mounts, err := readSSDMounts(ctx)
	disks := ssdDisks(blocks, mounts, "/sys/class/block")
	setup := getSSDSetupView(blocks, mounts, err == nil)
	// Only query filesystems backed by the detected SSDs.
	var updateSpace func(*ssdVolume)
	updateSpace = func(vol *ssdVolume) {
		for i := range vol.Mounts {
			mount := &vol.Mounts[i]
			if available, ok := ssdMountSpace(*mount); ok {
				mount.Available = &available
			}
		}
		for i := range vol.Children {
			updateSpace(&vol.Children[i])
		}
	}
	for i := range disks {
		updateSpace(&disks[i].Volume)
	}
	return disks, setup, err == nil, nil
}

func ssdMountIDMatches(info, id string) bool {
	for _, line := range strings.Split(info, "\n") {
		if value, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			return strings.TrimSpace(value) == id
		}
	}
	return false
}

func runningServiceProcess(ctx context.Context, service, daemon string) string {
	raw, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--property=MainPID",
		"--value", service).Output()
	if err != nil {
		return ""
	}
	pid, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 32)
	if err != nil || pid == 0 {
		return ""
	}
	proc := filepath.Join("/proc", strconv.FormatUint(pid, 10))
	exe, err := os.Readlink(filepath.Join(proc, "exe"))
	if err != nil || filepath.Base(strings.TrimSuffix(exe, " (deleted)")) != daemon {
		return ""
	}
	return proc
}

// The firmware wrapper passes the running containerd daemon's effective
// root explicitly, including when it selects a fallback path.
func containerdRoot(ctx context.Context) string {
	proc := runningServiceProcess(ctx, "containerd.service", "containerd")
	if proc == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(proc, "cmdline"))
	if err != nil {
		return ""
	}
	return containerdRootArgument(strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00"))
}

func containerdRootArgument(args []string) string {
	root := ""
	for i := 1; i < len(args); i++ {
		name, value, joined := strings.Cut(args[i], "=")
		switch name {
		case "--":
			return root
		case "--root":
			if !joined && i+1 < len(args) {
				i++
				value = args[i]
			}
			root = ""
			if filepath.IsAbs(value) {
				root = filepath.Clean(value)
			}
		case "--config", "-c", "--state", "--address", "-a", "--log-level":
			if !joined && i+1 < len(args) {
				i++
			}
		}
	}
	return root
}

func (m *maintenance) serveSSDInventory(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	disks, setup, mountsKnown, err := readSSDDisks(ctx)
	if err != nil {
		maintenanceError(w, errors.New("无法读取 SSD 设备"))
		return
	}
	runtimeCtx, cancelRuntime := context.WithTimeout(ctx, time.Second)
	defer cancelRuntime()
	dockerResult := make(chan string, 1)
	go func() {
		if runningServiceProcess(runtimeCtx, "docker.service", "dockerd") == "" {
			dockerResult <- ""
			return
		}
		root, err := docker(runtimeCtx, "info", "--format", "{{.DockerRootDir}}")
		path := strings.TrimSpace(string(root))
		if err != nil || !filepath.IsAbs(path) {
			path = ""
		}
		dockerResult <- path
	}()
	containerd := containerdRoot(runtimeCtx)
	m.mu.Lock()
	setup.Working = m.ssdWorking
	m.mu.Unlock()
	migration := m.ssdMigrationStatus(ctx, setup)
	setup.CanForget = setup.BindingID != "" && ssdBindingCanBeForgotten(migration.State, migration.Resume)
	maintenanceJSON(w, ssdSnapshot{Disks: disks, Setup: setup, Migration: migration, MountsKnown: mountsKnown, DockerRoot: <-dockerResult, ContainerdRoot: containerd})
}
