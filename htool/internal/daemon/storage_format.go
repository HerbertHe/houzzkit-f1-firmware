package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

const storageFormatURL = "/api/v1/storage/format"
const formatDiskPhrase = "清空整盘"

var formatVolumeLabel = regexp.MustCompile(`^[A-Z0-9][A-Z0-9 _-]{0,10}$`)

func storageFormatID(disk, target removableBlock, sequence uint64) string {
	if sequence == 0 || target.DevNumber == "" || target.Size <= 0 || target.ReadOnly || disk.ReadOnly {
		return ""
	}
	// Including the disk snapshot also invalidates a confirmation after a
	// partition or its on-disk identity changes.
	var snapshot func(removableBlock) removableBlock
	snapshot = func(block removableBlock) removableBlock {
		block.Mounts = nil
		children := make([]removableBlock, 0, len(block.Children))
		for _, child := range block.Children {
			children = append(children, snapshot(child))
		}
		block.Children = children
		return block
	}
	raw, _ := json.Marshal(struct {
		Disk     removableBlock
		Target   string
		Sequence uint64
	}{snapshot(disk), target.Name, sequence})
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func storageBlocks(ctx context.Context) ([]removableBlock, error) {
	raw, err := exec.CommandContext(ctx, "/usr/bin/lsblk", "--json", "--bytes", "--tree",
		"--output", "NAME,TYPE,TRAN,PTTYPE,PTUUID,FSTYPE,LABEL,UUID,PARTTYPE,PARTLABEL,PARTUUID,MAJ:MIN,MODEL,SIZE,LOG-SEC,RO,MOUNTPOINTS").Output()
	if err != nil {
		return nil, err
	}
	var inventory struct {
		Devices []removableBlock `json:"blockdevices"`
	}
	err = json.Unmarshal(raw, &inventory)
	return inventory.Devices, err
}

func blockMatchesMount(block removableBlock, mount ssdMount) bool {
	source, _, _ := strings.Cut(mount.Source, "[")
	if block.DevNumber != "" && block.DevNumber == mount.DevNumber || source == "/dev/"+block.Name {
		return true
	}
	if strings.HasPrefix(source, "/dev/") && block.DevNumber != "" {
		info, err := os.Stat(source)
		return err == nil && sameDeviceNumber(info, block.DevNumber)
	}
	return false
}

func formatFstabSourceMatches(block removableBlock, source string) bool {
	tag, value, ok := strings.Cut(source, "=")
	if strings.HasPrefix(source, "/dev/") {
		return blockMatchesMount(block, ssdMount{Source: source})
	}
	if !ok {
		return false
	}
	if len(value) >= 2 && ((value[0] == '"' && value[len(value)-1] == '"') ||
		(value[0] == '\'' && value[len(value)-1] == '\'')) {
		value = value[1 : len(value)-1]
	}
	if value == "" {
		return false
	}
	switch tag {
	case "UUID":
		return strings.EqualFold(value, block.UUID)
	case "PARTUUID":
		return strings.EqualFold(value, block.PartUUID)
	case "LABEL":
		return value == block.Label
	case "PARTLABEL":
		return value == block.PartLabel
	default:
		return false
	}
}

func formatIdentityMatches(block removableBlock, values map[string]string) bool {
	return block.FSType == values["TYPE"] && strings.EqualFold(block.UUID, values["UUID"]) &&
		block.PTType == values["PTTYPE"] && strings.EqualFold(block.PTUUID, values["PTUUID"]) &&
		strings.EqualFold(block.PartUUID, values["PART_ENTRY_UUID"]) &&
		normalizeFormatPartType(block.PartType) == normalizeFormatPartType(values["PART_ENTRY_TYPE"])
}

const (
	formatGPTLinuxData = "0fc63daf-8483-4772-8e79-3d69d8477de4"
	formatGPTBasicData = "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7"
)

func normalizeFormatPartType(partType string) string {
	partType = strings.TrimPrefix(strings.ToLower(partType), "0x")
	if len(partType) == 2 && partType[0] == '0' {
		return partType[1:]
	}
	return partType
}

func formatPartitionFilesystems(kind string, disk, part removableBlock) []string {
	if part.Type != "part" || part.PTType != "" || !validSSDPartitionID(strings.ToLower(part.PartUUID)) {
		return nil
	}
	// Formatting a partition does not change its entry in the table.
	// Keep the filesystem consistent with that entry and exclude special partitions.
	var candidates []string
	switch disk.PTType {
	case "gpt":
		switch normalizeFormatPartType(part.PartType) {
		case formatGPTBasicData:
			candidates = []string{"exfat", "vfat", "ext4"}
		case formatGPTLinuxData:
			candidates = []string{"ext4"}
		}
	case "dos":
		switch normalizeFormatPartType(part.PartType) {
		case "7":
			candidates = []string{"exfat"}
		case "b", "c":
			candidates = []string{"vfat"}
		case "83":
			candidates = []string{"ext4"}
		}
	}
	var available []string
	for _, fs := range candidates {
		if formatOptions(storageFormatRequest{Action: "partition", Filesystem: fs}, kind, part.Size, disk.SectorSize) == nil {
			available = append(available, fs)
		}
	}
	return available
}

type storageFormatRequest struct {
	ID, Action, Filesystem, Table, Label, Token, Phrase string
	BackupConfirmed                                     bool
}

func formatOptions(req storageFormatRequest, kind string, size, sectorSize int64) error {
	if req.Action != "partition" && req.Action != "rebuild" {
		return errors.New("无效的格式化范围")
	}
	if req.Filesystem != "ext4" && (kind == "ssd" || req.Filesystem != "exfat" && req.Filesystem != "vfat") {
		return errors.New("此设备不支持所选文件系统")
	}
	if req.Label != "" && (!formatVolumeLabel.MatchString(req.Label) || strings.TrimSpace(req.Label) != req.Label) {
		return errors.New("卷标限 11 个字符，可用大写字母、数字、空格、下划线和连字符")
	}
	if req.Action == "partition" && req.Table != "" ||
		req.Action == "rebuild" && (req.Table != "gpt" && req.Table != "dos" || kind == "ssd" && req.Table != "gpt") {
		return errors.New("无效的分区表类型")
	}
	if req.Table == "dos" && size >= 2<<40 {
		return errors.New("此容量请选择 GPT")
	}
	// Leave room for partition alignment and the trailing GPT metadata.
	layoutReserve := int64(0)
	if req.Action == "rebuild" {
		layoutReserve = 4 << 20
	}
	if size-layoutReserve < 64<<20 {
		return fmt.Errorf("所选设备至少需要 %d MiB", (64<<20+layoutReserve)>>20)
	}
	if req.Filesystem == "vfat" {
		if req.Label == "NO NAME" {
			return errors.New("FAT32 将 NO NAME 视为空卷标，请留空或更换卷标")
		}
		switch sectorSize {
		case 512, 1024, 2048, 4096:
		default:
			return errors.New("无法确认 FAT32 支持此设备的逻辑扇区大小")
		}
		// Keep enough clusters after FAT metadata and, when rebuilding,
		// normal partition alignment. mkfs.fat can warn yet still succeed
		// on a volume with too few clusters.
		minimum := sectorSize*(1<<17) + layoutReserve
		if size < minimum {
			return fmt.Errorf("此设备的 FAT32 格式化至少需要 %d MiB，请选更大的分区或改用 exFAT", minimum>>20)
		}
		if size >= (1<<32)*sectorSize {
			return errors.New("此容量超出 FAT32 扇区数上限，请改用 exFAT")
		}
	}
	return nil
}

func formatRefreshArgs(sys, diskName, partitionName string, rebuild bool) ([]string, error) {
	args := []string{"trigger", "--action=change", "--subsystem-match=block", "--settle"}
	if !rebuild {
		return append(args, "--sysname-match="+partitionName), nil
	}

	// The old whole-disk filesystem and all partitions may have changed.
	// Kernel partition entries are available even if udev missed the add event.
	diskPath := filepath.Join(sys, diskName)
	children, err := os.ReadDir(diskPath)
	if err != nil {
		return nil, err
	}
	args = append(args, "--sysname-match="+diskName)
	for _, child := range children {
		if child.IsDir() && textFile(filepath.Join(diskPath, child.Name(), "partition"), 16) != "" {
			args = append(args, "--sysname-match="+child.Name())
		}
	}
	return args, nil
}
