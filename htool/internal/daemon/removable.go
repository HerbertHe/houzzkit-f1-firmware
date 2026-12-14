package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var removableUSB = regexp.MustCompile(`^sd[a-z]+$`)
var removableMMC = regexp.MustCompile(`^mmcblk[0-9]+$`)
var removablePartitionName = regexp.MustCompile(`^(sd[a-z]+[0-9]+|mmcblk[0-9]+p[0-9]+)$`)

type removableBlock struct {
	Name       string           `json:"name"`
	Type       string           `json:"type"`
	Transport  string           `json:"tran"`
	PTType     string           `json:"pttype"`
	PTUUID     string           `json:"ptuuid"`
	PartType   string           `json:"parttype"`
	PartLabel  string           `json:"partlabel"`
	FSType     string           `json:"fstype"`
	Label      string           `json:"label"`
	UUID       string           `json:"uuid"`
	PartUUID   string           `json:"partuuid"`
	DevNumber  string           `json:"maj:min"`
	Model      string           `json:"model"`
	Size       int64            `json:"size"`
	SectorSize int64            `json:"log-sec"`
	ReadOnly   bool             `json:"ro"`
	Mounts     []*string        `json:"mountpoints"`
	Children   []removableBlock `json:"children"`
}

type removableVolume struct {
	Name              string   `json:"name"`
	ID                string   `json:"id"`
	FormatID          string   `json:"format_id,omitempty"`
	FormatFilesystems []string `json:"format_filesystems,omitempty"`
	FSType            string   `json:"filesystem"`
	Label             string   `json:"label"`
	Size              int64    `json:"size"`
	ReadOnly          bool     `json:"read_only"`
	Mounts            []string `json:"mounts"`
	CanMount          bool     `json:"can_mount"`
	CanUnmount        bool     `json:"can_unmount"`
}

type removableDisk struct {
	ID         string            `json:"id"`
	FormatID   string            `json:"format_id,omitempty"`
	CanUnmount bool              `json:"can_unmount"`
	InUse      bool              `json:"in_use"`
	Name       string            `json:"name"`
	Kind       string            `json:"kind"`
	Model      string            `json:"model"`
	Size       int64             `json:"size"`
	Volumes    []removableVolume `json:"volumes"`
}

func removableKind(block removableBlock, sys string) string {
	if block.Type != "disk" {
		return ""
	}
	if removableUSB.MatchString(block.Name) && block.Transport == "usb" {
		return "usb"
	}
	if removableMMC.MatchString(block.Name) && textFile(filepath.Join(sys, block.Name, "device", "type"), 16) == "SD" {
		return "sd"
	}
	return ""
}

func removableFilesystem(name string) bool {
	switch name {
	case "ext2", "ext3", "ext4", "vfat", "exfat", "ntfs":
		return true
	default:
		return false
	}
}

func removableMountPath(path string) bool {
	for _, root := range []string{"/media/root", "/run/media/root"} {
		if filepath.Dir(path) == root && filepath.Clean(path) == path {
			return true
		}
	}
	return false
}

func removableInventory(ctx context.Context) ([]removableDisk, error) {
	blocks, err := storageBlocks(ctx)
	if err != nil {
		return nil, errors.New("无法读取可移动存储")
	}
	return removableDisks(blocks, "/sys/class/block"), nil
}

func removableDisks(blocks []removableBlock, sys string) []removableDisk {
	disks := []removableDisk{}
	for _, block := range blocks {
		kind := removableKind(block, sys)
		if kind == "" {
			continue
		}
		seq, _ := strconv.ParseUint(textFile(filepath.Join(sys, block.Name, "diskseq"), 24), 10, 64)
		diskID := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%s", block.Name, seq, block.DevNumber))
		diskHolders, err := os.ReadDir(filepath.Join(sys, block.Name, "holders"))
		disk := removableDisk{ID: hex.EncodeToString(diskID[:]), FormatID: storageFormatID(block, block, seq), Name: block.Name, Kind: kind,
			Model: strings.TrimSpace(block.Model), Size: block.Size, Volumes: []removableVolume{},
			InUse: err != nil || len(diskHolders) != 0}
		hasMount, allManaged := false, true
		volumes := block.Children
		if len(volumes) != 0 {
			for _, mount := range block.Mounts {
				disk.InUse = disk.InUse || mount != nil && *mount != ""
			}
		}
		if len(volumes) == 0 && block.FSType != "" {
			volumes = []removableBlock{block}
		}
		for _, device := range volumes {
			if device.Name != block.Name && (device.Type != "part" || !removablePartitionName.MatchString(device.Name)) {
				disk.InUse = true
				continue
			}
			mounts := []string{}
			for _, mount := range device.Mounts {
				if mount != nil && *mount != "" {
					mounts = append(mounts, *mount)
				}
			}
			// The kernel's disk sequence changes on removal and reuse of the same name.
			// Include filesystem and partition identities to reject stale requests after reformatting.
			id := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%s\x00%s\x00%s\x00%s",
				block.Name, seq, device.Name, device.DevNumber, device.UUID, device.PartUUID))
			holders, holderErr := os.ReadDir(filepath.Join(sys, device.Name, "holders"))
			dependent := holderErr != nil || len(holders) != 0 || len(device.Children) != 0
			disk.InUse = disk.InUse || dependent
			safe := seq != 0 && device.Size > 0 && device.DevNumber != "" && !dependent
			canUnmount := safe && len(mounts) == 1 && removableMountPath(mounts[0])
			if len(mounts) > 0 {
				hasMount = true
				allManaged = allManaged && canUnmount
			}
			formatID := ""
			var filesystems []string
			if device.Type == "part" && !dependent {
				filesystems = formatPartitionFilesystems(kind, block, device)
				if len(filesystems) > 0 {
					formatID = storageFormatID(block, device, seq)
				}
			}
			disk.Volumes = append(disk.Volumes, removableVolume{FormatID: formatID, FormatFilesystems: filesystems,
				Name: device.Name, ID: hex.EncodeToString(id[:]), FSType: device.FSType, Label: device.Label,
				Size: device.Size, ReadOnly: device.ReadOnly, Mounts: mounts,
				CanMount:   safe && len(mounts) == 0 && removableFilesystem(device.FSType),
				CanUnmount: canUnmount,
			})
		}
		disk.CanUnmount = seq != 0 && hasMount && allManaged && !disk.InUse
		disks = append(disks, disk)
	}
	return disks
}

func (m *maintenance) removable(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	if r.Method == http.MethodGet {
		disks, err := removableInventory(ctx)
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, disks)
		return
	}
	var req struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if len(req.ID) != 64 || req.Action != "mount" && req.Action != "unmount-disk" {
		maintenanceError(w, errors.New("无效的可移动存储操作"))
		return
	}
	unlock, err := m.lockData()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	defer unlock()
	if resetPending("/userdata/.houzzkit-ota-control/task.json") {
		maintenanceError(w, errMaintenanceBusy)
		return
	}
	disks, err := removableInventory(ctx)
	if err != nil {
		maintenanceError(w, err)
		return
	}
	if req.Action == "unmount-disk" {
		for _, disk := range disks {
			if disk.ID != req.ID {
				continue
			}
			operation, stop := context.WithTimeout(r.Context(), 32*time.Second)
			err := unmountRemovableDisk(operation, disk, removableInventory, func(ctx context.Context, volume removableVolume) error {
				return operateRemovable(ctx, "unmount", volume)
			})
			stop()
			if err != nil {
				m.logs.add("managed", "warning", "", fmt.Sprintf("外部存储 %s 整盘卸载失败: %v", disk.Name, err))
				maintenanceError(w, err)
				return
			}
			m.logs.add("managed", "info", "", fmt.Sprintf("外部存储 %s 已卸载全部分区", disk.Name))
			maintenanceJSON(w, map[string]bool{"ok": true})
			return
		}
		maintenanceError(w, errors.New("设备已移除或发生变化，请刷新后重试"))
		return
	}
	for _, disk := range disks {
		for _, volume := range disk.Volumes {
			if volume.ID != req.ID {
				continue
			}
			err := operateRemovable(r.Context(), req.Action, volume)
			if err != nil {
				m.logs.add("managed", "warning", "", fmt.Sprintf("可移动存储 %s %s 失败: %v", volume.Name, req.Action, err))
				maintenanceError(w, err)
				return
			}
			m.logs.add("managed", "info", "", fmt.Sprintf("可移动存储 %s %s 完成", volume.Name, req.Action))
			maintenanceJSON(w, map[string]bool{"ok": true})
			return
		}
	}
	maintenanceError(w, errors.New("设备已移除或发生变化，请刷新后重试"))
}

func unmountRemovableDisk(ctx context.Context, device removableDisk,
	inventory func(context.Context) ([]removableDisk, error),
	unmount func(context.Context, removableVolume) error) error {
	if !device.CanUnmount {
		return errors.New("有分区由其他服务挂载或正在使用，请先解除占用")
	}
	reload := func() (removableDisk, error) {
		query, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		disks, err := inventory(query)
		if err != nil {
			return removableDisk{}, err
		}
		for _, disk := range disks {
			if disk.ID == device.ID {
				return disk, nil
			}
		}
		return removableDisk{}, errors.New("设备已移除或发生变化")
	}
	for _, initial := range device.Volumes {
		if len(initial.Mounts) == 0 {
			continue
		}
		current, err := reload()
		if err != nil {
			return err
		}
		found := false
		for _, volume := range current.Volumes {
			if volume.ID != initial.ID {
				continue
			}
			found = true
			if len(volume.Mounts) > 0 {
				if err := unmount(ctx, volume); err != nil {
					return fmt.Errorf("%s: %w", volume.Name, err)
				}
			}
			break
		}
		if !found {
			return errors.New("设备的分区已变化，请刷新后重试")
		}
	}
	current, err := reload()
	if err != nil {
		return err
	}
	for _, volume := range current.Volumes {
		if len(volume.Mounts) > 0 {
			return fmt.Errorf("%s 仍处于挂载状态", volume.Name)
		}
	}
	if current.InUse {
		return errors.New("设备仍被其他服务使用，请勿拔出")
	}
	return nil
}

func operateRemovable(ctx context.Context, action string, volume removableVolume) error {
	args := []string{action, "--block-device", filepath.Join("/dev", volume.Name), "--no-user-interaction"}
	if action == "mount" {
		if !volume.CanMount {
			return errors.New("此分区已挂载、格式不受支持或正在被其他服务使用")
		}
		// UDisks delegates fstab entries to the system policy, which can use a
		// different target and mount options. Leave those entries to their owner.
		check := exec.CommandContext(ctx, "/usr/bin/findmnt", "--fstab", "--evaluate", "--noheadings",
			"--source", filepath.Join("/dev", volume.Name))
		if err := check.Run(); err == nil {
			return errors.New("此分区已在 fstab 中声明，请使用系统挂载配置")
		} else {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				return errors.New("无法核对系统挂载配置")
			}
		}
		options := "nodev,nosuid,noexec"
		if volume.ReadOnly {
			options += ",ro"
		}
		args = append(args, "--options", options)
	} else if !volume.CanUnmount {
		return errors.New("此分区由其他服务挂载、存在多个挂载点或正在使用，无法安全卸载")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, "/usr/bin/udisksctl", args...).Run(); err != nil {
		if action == "unmount" {
			return errors.New("卸载未完成。请先停止访问该分区的容器或程序，再重试")
		}
		return errors.New("挂载未完成，请检查磁盘文件系统或写保护状态")
	}
	return nil
}
