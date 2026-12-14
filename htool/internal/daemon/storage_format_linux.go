package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type storageFormatPlan struct {
	Device       string   `json:"device"`
	Model        string   `json:"model"`
	Kind         string   `json:"kind"`
	Size         int64    `json:"size"`
	Filesystem   string   `json:"filesystem"`
	Table        string   `json:"table,omitempty"`
	Label        string   `json:"label,omitempty"`
	Affected     []string `json:"affected"`
	Unmount      []string `json:"unmount,omitempty"`
	unmountPaths []string
	unmountIDs   []string
	Token        string `json:"token,omitempty"`
	disk, target removableBlock
	sequence     uint64
}

func storageDiskKind(disk removableBlock) string {
	if isSSDDisk(disk) {
		return "ssd"
	}
	return removableKind(disk, ssdSys)
}

func validStoragePartition(kind string, part removableBlock) bool {
	if part.Type != "part" || len(part.Children) != 0 {
		return false
	}
	if kind == "ssd" {
		return ssdPartitionName.MatchString(part.Name)
	}
	return removablePartitionName.MatchString(part.Name)
}

func storageDiskSequence(disk removableBlock) uint64 {
	sequence, _ := strconv.ParseUint(textFile(filepath.Join(ssdSys, disk.Name, "diskseq"), 24), 10, 64)
	return sequence
}

func findFormatTarget(blocks []removableBlock, req storageFormatRequest) (storageFormatPlan, error) {
	for _, disk := range blocks {
		kind := storageDiskKind(disk)
		if kind == "" {
			continue
		}
		sequence := storageDiskSequence(disk)
		targets := disk.Children
		if req.Action == "rebuild" {
			targets = []removableBlock{disk}
		}
		for _, target := range targets {
			if storageFormatID(disk, target, sequence) != req.ID || req.ID == "" {
				continue
			}
			if req.Action == "partition" && (!validStoragePartition(kind, target) || !validSSDPartitionID(strings.ToLower(target.PartUUID))) {
				return storageFormatPlan{}, errors.New("仅允许格式化分区标识可核对的普通分区")
			}
			if req.Action == "rebuild" && slices.ContainsFunc(disk.Children, func(part removableBlock) bool { return part.ReadOnly }) {
				return storageFormatPlan{}, errors.New("整盘包含只读分区，无法重建")
			}
			if req.Action == "partition" && target.PTType != "" {
				return storageFormatPlan{}, errors.New("目标分区内部仍有分区表，无法按普通分区格式化")
			}
			if err := formatOptions(req, kind, target.Size, disk.SectorSize); err != nil {
				return storageFormatPlan{}, err
			}
			if req.Action == "partition" && !slices.Contains(formatPartitionFilesystems(kind, disk, target), req.Filesystem) {
				return storageFormatPlan{}, errors.New("所选文件系统与现有分区类型不兼容，或目标是保留分区")
			}
			plan := storageFormatPlan{Device: target.Name, Model: strings.TrimSpace(disk.Model), Kind: kind, Size: target.Size,
				Filesystem: req.Filesystem, Table: req.Table, Label: req.Label, disk: disk, target: target, sequence: sequence}
			affected := []removableBlock{target}
			if req.Action == "rebuild" {
				affected = append([]removableBlock{disk}, disk.Children...)
			}
			for _, block := range affected {
				description := "/dev/" + block.Name
				if block.FSType != "" {
					description += " · " + block.FSType
				}
				if block.Label != "" {
					description += " · " + block.Label
				}
				plan.Affected = append(plan.Affected, description)
			}
			return plan, nil
		}
	}
	return storageFormatPlan{}, errors.New("设备或分区已变化，请重新选择")
}

func formatEligibleMounts(plan storageFormatPlan, mounts []ssdMount) (names, paths, ids []string, err error) {
	for _, mount := range mounts {
		for _, block := range append([]removableBlock{plan.disk}, plan.disk.Children...) {
			if !blockMatchesMount(block, mount) {
				continue
			}
			// A protected sibling protects the disk even for a partition operation.
			if plan.Kind == "ssd" || !removableMountPath(mount.Target) ||
				mount.FSRoot != "/" || !removableFilesystem(mount.FSType) &&
				!(mount.FSType == "fuseblk" && block.FSType == "ntfs") {
				return nil, nil, nil, fmt.Errorf("设备有系统或其他服务的挂载：%s", mount.Target)
			}
			if plan.target.Name == plan.disk.Name || block.Name == plan.target.Name {
				for _, child := range mounts {
					if child.ID != mount.ID && mountedUnder(child.Target, mount.Target) {
						return nil, nil, nil, errors.New("待卸载路径仍有其他挂载")
					}
				}
				for _, name := range names {
					if name == block.Name {
						return nil, nil, nil, errors.New("设备有多个挂载点，请先手动卸载")
					}
				}
				names = append(names, block.Name)
				paths = append(paths, mount.Target)
				ids = append(ids, mount.ID.String())
			}
			break
		}
	}
	return names, paths, ids, nil
}

func checkFormatDependencies(ctx context.Context, plan storageFormatPlan, mounts []ssdMount) error {
	swaps, err := os.ReadFile("/proc/swaps")
	if err != nil {
		return err
	}
	// Preserve the original tag so a cloned disk with the same UUID
	// is also protected even when the udev symlink names another disk.
	raw, err := exec.CommandContext(ctx, "/usr/bin/findmnt", "--fstab", "--list",
		"--json", "--output", "TARGET,SOURCE").Output()
	var fstab struct{ Filesystems []ssdMount }
	if err == nil {
		if err := json.Unmarshal(raw, &fstab); err != nil {
			return err
		}
	} else {
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != 1 || len(status.Stderr) != 0 {
			return errors.New("无法核对 fstab")
		}
	}
	for _, entry := range fstab.Filesystems {
		if filepath.IsAbs(entry.Source) && !strings.HasPrefix(entry.Source, "/dev/") &&
			formatReferencesDisk(plan, entry.Source, mounts) {
			return errors.New("设备承载 fstab 中登记的目录或 swap 文件")
		}
	}
	for _, line := range strings.Split(string(swaps), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 0 && formatReferencesDisk(plan, fields[0], mounts) {
			return errors.New("设备正在作为 swap 使用")
		}
	}
	for _, block := range append([]removableBlock{plan.disk}, plan.disk.Children...) {
		if block.Name != plan.disk.Name && !validStoragePartition(plan.Kind, block) {
			return errors.New("设备仍有映射或非普通分区")
		}
		holders, err := os.ReadDir(filepath.Join(ssdSys, block.Name, "holders"))
		if err != nil || len(holders) != 0 {
			return errors.New("设备仍被映射、RAID 或其他块设备使用")
		}
		for _, mount := range fstab.Filesystems {
			if formatFstabSourceMatches(block, mount.Source) {
				return errors.New("设备已在 fstab 中登记")
			}
		}
	}
	if plan.Kind == "ssd" {
		binding, err := readSSDBinding(ssdBindingPath())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		key, _, _ := ssdIdentity(plan.disk, ssdSys)
		if key == "" {
			return errors.New("无法核对 SSD 的稳定身份")
		}
		if binding.Disk == key {
			return errors.New("请先迁回 Docker 数据（如适用），然后卸载并清除 SSD 绑定")
		}
		state, err := readSSDMigration()
		if err != nil {
			return err
		}
		if state.blocksRuntime() || state.State == "active" && binding.Disk == "" {
			return errors.New("无法确认活动 SSD，已暂停格式化")
		}
	}
	return nil
}

func formatStoragePreview(ctx context.Context, req storageFormatRequest) (storageFormatPlan, error) {
	blocks, err := storageBlocks(ctx)
	if err != nil {
		return storageFormatPlan{}, err
	}
	plan, err := findFormatTarget(blocks, req)
	if err != nil {
		return plan, err
	}
	mounts, err := readSSDMounts(ctx)
	if err != nil {
		return plan, err
	}
	command, _ := formatFilesystemCommand(req)
	required := []string{command, "/usr/sbin/blkid", "/usr/sbin/wipefs"}
	if req.Action == "rebuild" {
		required = append(required, "/usr/sbin/sfdisk")
	}
	for _, tool := range required {
		if _, err := exec.LookPath(tool); err != nil {
			return plan, fmt.Errorf("当前系统缺少格式化工具 %s", filepath.Base(tool))
		}
	}
	if err := checkFormatDependencies(ctx, plan, mounts); err != nil {
		return plan, err
	}
	plan.Unmount, plan.unmountPaths, plan.unmountIDs, err = formatEligibleMounts(plan, mounts)
	if err != nil {
		return plan, err
	}
	return plan, checkFormatContainerReferences(ctx, plan, mounts)
}

func checkFormatContainerReferences(ctx context.Context, plan storageFormatPlan, mounts []ssdMount) error {
	raw, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--property=ActiveState", "--value", "docker.service").Output()
	if err != nil {
		return errors.New("无法核对 Docker 工作状态")
	}
	switch strings.TrimSpace(string(raw)) {
	case "inactive", "failed":
		return nil
	case "active":
	default:
		return errors.New("Docker 状态正在变化，请稍后重试")
	}
	list, err := docker(ctx, "ps", "-aq", "--no-trunc")
	if err != nil {
		return errors.New("无法核对容器设备和绑定目录")
	}
	var references []string
	ids := strings.Fields(string(list))
	for offset := 0; offset < len(ids); offset += 64 {
		raw, err := docker(ctx, append([]string{"inspect", "--type", "container"}, ids[offset:min(offset+64, len(ids))]...)...)
		if err != nil {
			return errors.New("无法核对容器设备和绑定目录")
		}
		var items []struct {
			Mounts     []struct{ Source string }
			HostConfig struct{ Devices []struct{ PathOnHost string } }
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			return err
		}
		for _, item := range items {
			for _, mount := range item.Mounts {
				references = append(references, mount.Source)
			}
			for _, device := range item.HostConfig.Devices {
				references = append(references, device.PathOnHost)
			}
		}
	}
	volumes, err := localVolumes(ctx)
	if err != nil {
		return errors.New("无法核对 Docker 卷")
	}
	for _, volume := range volumes {
		references = append(references, volume.Options["device"])
	}
	for _, path := range references {
		if formatReferencesDisk(plan, path, mounts) {
			return fmt.Errorf("容器或卷仍引用此设备：%s", path)
		}
	}
	return nil
}

func formatReferencesDisk(plan storageFormatPlan, path string, mounts []ssdMount) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	path = filepath.Clean(path)
	blocks := []removableBlock{plan.disk}
	if plan.target.Name == plan.disk.Name {
		blocks = append(blocks, plan.disk.Children...)
	} else {
		blocks = append(blocks, plan.target)
	}
	for _, block := range blocks {
		if path == "/dev/"+block.Name {
			return true
		}
		if info, err := os.Stat(path); err == nil && sameDeviceNumber(info, block.DevNumber) {
			return true
		}
		for _, mount := range mounts {
			if blockMatchesMount(block, mount) && (mountedUnder(path, mount.Target) || mountedUnder(mount.Target, path)) {
				return true
			}
		}
	}
	return false
}

func storageFormatRevision(req storageFormatRequest, plan storageFormatPlan) string {
	raw, _ := json.Marshal([]string{req.ID, req.Action, req.Filesystem, req.Table, req.Label, strings.Join(plan.Unmount, ","), strings.Join(plan.unmountPaths, "\x00"), strings.Join(plan.unmountIDs, ",")})
	return string(raw)
}

func (m *maintenance) formatStorage(w http.ResponseWriter, r *http.Request, owner string) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var req storageFormatRequest
	if r.Method == http.MethodGet {
		q := r.URL.Query()
		req = storageFormatRequest{ID: q.Get("id"), Action: q.Get("action"), Filesystem: q.Get("filesystem"), Table: q.Get("table"), Label: q.Get("label")}
		plan, err := formatStoragePreview(ctx, req)
		if err != nil {
			maintenanceError(w, err)
			return
		}
		plan.Token, err = m.newGrant(maintenanceGrant{owner: owner, kind: "storage-format", revision: storageFormatRevision(req, plan)})
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, plan)
		return
	}
	if !allowMethod(w, r, http.MethodPost) || !readJSON(w, r, &req) {
		return
	}
	if !req.BackupConfirmed || req.Action == "rebuild" && req.Phrase != formatDiskPhrase {
		maintenanceError(w, errors.New("请确认数据已备份，并输入整盘清空确认词"))
		return
	}
	unlock, err := m.lockData()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	if resetPending("/userdata/.houzzkit-ota-control/task.json") || resetPending(filepath.Join(m.dir, "restore-transaction.json")) {
		maintenanceError(w, errMaintenanceBusy)
		return
	}
	grant, ok := m.useGrant(req.Token, "storage-format", owner)
	if !ok {
		maintenanceError(w, errors.New("格式化预览已过期，请重新确认"))
		return
	}
	plan, err := formatStoragePreview(ctx, req)
	if err != nil {
		maintenanceError(w, err)
		return
	}
	if storageFormatRevision(req, plan) != grant.revision {
		maintenanceError(w, errors.New("设备或影响范围已变化，请重新预览"))
		return
	}
	id, err := randomID()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	job := maintenanceJob{ID: id, Kind: "storage-format", State: "running", Detail: "正在核对 /dev/" + plan.Device}
	if err := m.save(job); err != nil {
		maintenanceError(w, err)
		return
	}
	finish := unlock
	unlock = nil
	go func() {
		defer finish()
		work, stop := context.WithTimeout(context.Background(), 10*time.Minute)
		defer stop()
		update := func(detail string) error {
			job.Detail = "/dev/" + plan.Device + " · " + detail
			return m.save(job)
		}
		err := runStorageFormat(work, req, plan, update)
		job.State = "complete"
		level, detail := "info", "格式化完成，可按需挂载"
		if err != nil {
			job.State, level, detail = "failed", "warning", scrubLog(err.Error())
		}
		if err := update(detail); err != nil {
			m.logs.add("managed", "warning", id, scrubLog(err.Error()))
		}
		m.logs.add("managed", level, id, job.Detail)
	}()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]string{"job": id})
}

func probeFormatDevice(ctx context.Context, file *os.File) (map[string]string, error) {
	raw, err := ssdDeviceCommand(ctx, file, "", "/usr/sbin/blkid", "-p", "-o", "export", ssdDeviceFD)
	if err != nil {
		var status *exec.ExitError
		if errors.As(err, &status) && status.ExitCode() == 2 && len(status.Stderr) == 0 {
			return nil, nil // no signature or partition details
		}
		return nil, err
	}
	values := make(map[string]string)
	for _, line := range strings.Split(string(raw), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			values[key] = value
		}
	}
	return values, nil
}

func formatDeviceStillPresent(block removableBlock, seq uint64) error {
	fd, err := openSSDDevice(block, seq)
	if err != nil {
		return err
	}
	return fd.Close()
}

func formatFilesystemCommand(req storageFormatRequest) (string, []string) {
	var command string
	var args []string
	switch req.Filesystem {
	case "ext4":
		command, args = "/usr/sbin/mkfs.ext4", []string{"-E", "nodiscard"}
	case "exfat":
		command = "/usr/sbin/mkfs.exfat"
	case "vfat":
		command, args = "/usr/sbin/mkfs.fat", []string{"-F", "32"}
	default:
		return "", nil
	}
	if req.Label != "" {
		labelFlag := "-L"
		if req.Filesystem == "vfat" {
			labelFlag = "-n"
		}
		args = append(args, labelFlag, req.Label)
	}
	return command, args
}

func formatFilesystem(ctx context.Context, block removableBlock, seq uint64, req storageFormatRequest) error {
	// Keep an identity-checked descriptor through probing and formatting.
	// Each mkfs opens that descriptor's block node exclusively itself.
	pin, err := openSSDDeviceWithFlags(block, seq, syscall.O_RDWR)
	if err != nil {
		return err
	}
	defer pin.Close()
	initial, err := probeFormatDevice(ctx, pin)
	if err != nil || !formatIdentityMatches(block, initial) {
		return errors.New("盘上分区或文件系统标识与预览不一致，未写入")
	}
	// wipefs takes its own exclusive claim. Keep the parent disk's
	// advisory lock across the hand-off to mkfs.
	if _, err := ssdDeviceCommand(ctx, pin, "", "/usr/sbin/wipefs", "--all", "--lock=no", ssdDeviceFD); err != nil {
		return fmt.Errorf("清理目标分区签名失败：%w", err)
	}
	if err := ssdRequireBlank(ctx, pin); err != nil {
		return err
	}
	if err := formatDeviceStillPresent(block, seq); err != nil {
		return err
	}
	command, args := formatFilesystemCommand(req)
	if _, err := ssdDeviceCommand(ctx, pin, "", command, append(args, ssdDeviceFD)...); err != nil {
		return fmt.Errorf("创建文件系统失败，请检查磁盘并重新预览：%w", err)
	}
	if err := pin.Sync(); err != nil {
		return err
	}
	values, err := probeFormatDevice(ctx, pin)
	if err != nil {
		return err
	}
	if values["TYPE"] != req.Filesystem || values["UUID"] == "" ||
		req.Filesystem == "vfat" && values["VERSION"] != "FAT32" ||
		!strings.EqualFold(values["PART_ENTRY_UUID"], block.PartUUID) ||
		normalizeFormatPartType(values["PART_ENTRY_TYPE"]) != normalizeFormatPartType(block.PartType) {
		return errors.New("文件系统、UUID 或分区标识校验失败")
	}
	if req.Label != "" {
		label, err := ssdDeviceCommand(ctx, pin, "", "/usr/sbin/blkid", "-p", "-s", "LABEL", "-o", "value", ssdDeviceFD)
		if err != nil || strings.TrimSuffix(string(label), "\n") != req.Label {
			return errors.Join(errors.New("卷标校验失败"), err)
		}
	}
	return formatDeviceStillPresent(block, seq)
}

func formatPartitionScript(table, filesystem, random string) (script, partID string) {
	if table == "dos" {
		kind := "83"
		switch filesystem {
		case "vfat":
			kind = "0c"
		case "exfat":
			kind = "07"
		}
		return "label: dos\nlabel-id: 0x" + random[:8] + "\nunit: sectors\n\ntype=" + kind + "\n", random[:8] + "-01"
	}
	kind := formatGPTLinuxData
	if filesystem != "ext4" {
		kind = formatGPTBasicData
	}
	return "label: gpt\nunit: sectors\n\ntype=" + kind + ", uuid=" + random + "\n", random
}

func rebuildFormatDisk(ctx context.Context, plan storageFormatPlan, req storageFormatRequest) (removableBlock, error) {
	newID, err := newSSDUUID()
	if err != nil {
		return removableBlock{}, err
	}
	script, partID := formatPartitionScript(req.Table, req.Filesystem, newID)
	claim, err := openSSDDeviceWithFlags(plan.disk, plan.sequence, syscall.O_EXCL|syscall.O_RDWR)
	if err != nil {
		return removableBlock{}, fmt.Errorf("无法独占整盘：%w", err)
	}
	defer claim.Close()
	initial, err := probeFormatDevice(ctx, claim)
	if err != nil || !formatIdentityMatches(plan.disk, initial) {
		return removableBlock{}, errors.New("盘上分区表或文件系统标识与预览不一致，未写入")
	}
	_, err = ssdDeviceCommand(ctx, claim, script, "/usr/sbin/sfdisk", "--no-reread", "--no-tell-kernel", "--lock=no",
		"--wipe", "always", "--wipe-partitions", "always", ssdDeviceFD)
	if err == nil {
		err = claim.Sync()
	}
	if err == nil {
		const blkRereadPart = 0x125f
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, claim.Fd(), blkRereadPart, 0)
		if errno != 0 {
			err = fmt.Errorf("分区表已写入，内核尚未重读：%w", errno)
		}
	}
	if err := errors.Join(err, claim.Close()); err != nil {
		return removableBlock{}, err
	}
	discovery, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		blocks, err := storageBlocks(discovery)
		if err == nil {
			for _, disk := range blocks {
				if disk.Name == plan.disk.Name && disk.DevNumber == plan.disk.DevNumber &&
					storageDiskKind(disk) == plan.Kind && storageDiskSequence(disk) == plan.sequence &&
					len(disk.Children) == 1 {
					part := disk.Children[0]
					if validStoragePartition(plan.Kind, part) {
						file, err := openSSDDevice(part, plan.sequence)
						if err != nil {
							continue
						}
						probe, err := probeFormatDevice(discovery, file)
						file.Close()
						if err == nil && strings.EqualFold(probe["PART_ENTRY_UUID"], partID) {
							if err := formatOptions(storageFormatRequest{Action: "partition", Filesystem: req.Filesystem, Label: req.Label},
								plan.Kind, part.Size, disk.SectorSize); err != nil {
								return removableBlock{}, err
							}
							part.PartUUID, part.PartType = partID, probe["PART_ENTRY_TYPE"]
							part.FSType, part.UUID = probe["TYPE"], probe["UUID"]
							part.PTType, part.PTUUID = probe["PTTYPE"], probe["PTUUID"]
							// The fresh partition must have the type just written, even
							// if udev has not refreshed the disk's partition-table type.
							disk.PTType = req.Table
							if !slices.Contains(formatPartitionFilesystems(plan.Kind, disk, part), req.Filesystem) {
								return removableBlock{}, errors.New("新分区类型与所选文件系统不一致，已停止格式化")
							}
							return part, nil
						}
					}
				}
			}
		}
		select {
		case <-discovery.Done():
			return removableBlock{}, errors.New("未找到本任务创建的新分区，请检查分区表后重试")
		case <-ticker.C:
		}
	}
}

func refreshFormattedDevice(ctx context.Context, plan storageFormatPlan, rebuild bool) {
	if storageDiskSequence(plan.disk) != plan.sequence {
		return
	}
	args, err := formatRefreshArgs(ssdSys, plan.disk.Name, plan.target.Name, rebuild)
	if err == nil {
		refresh, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		err = ssdCommand(refresh, "", "/usr/bin/udevadm", args...)
	}
	if err != nil {
		log.Printf("storage format: could not refresh block metadata for /dev/%s: %v", plan.Device, err)
	}
}

func runStorageFormat(ctx context.Context, req storageFormatRequest, plan storageFormatPlan, update func(string) error) error {
	if plan.Kind == "ssd" {
		unlock, err := lockSSDMount()
		if err != nil {
			return err
		}
		defer unlock()
	}
	// Serialize with udev and cooperative storage commands for this disk.
	disk, err := openSSDDevice(plan.disk, plan.sequence)
	if err != nil {
		return err
	}
	defer disk.Close()
	current, err := formatStoragePreview(ctx, req)
	if err != nil {
		return err
	}
	if storageFormatRevision(req, current) != storageFormatRevision(req, plan) {
		return errors.New("设备或影响范围已变化")
	}
	for i, name := range plan.Unmount {
		mounts, err := readSSDMounts(ctx)
		if err != nil {
			return err
		}
		names, paths, ids, err := formatEligibleMounts(plan, mounts)
		if err != nil {
			return err
		}
		if !slices.Equal(names, plan.Unmount[i:]) || !slices.Equal(paths, plan.unmountPaths[i:]) ||
			!slices.Equal(ids, plan.unmountIDs[i:]) {
			return errors.New("待卸载挂载项已变化，请重新预览")
		}
		if err := checkFormatContainerReferences(ctx, plan, mounts); err != nil {
			return err
		}
		if err := update("正在卸载 /dev/" + name); err != nil {
			return err
		}
		for _, block := range append([]removableBlock{plan.disk}, plan.disk.Children...) {
			if block.Name == name {
				if err := formatDeviceStillPresent(block, plan.sequence); err != nil {
					return err
				}
				break
			}
		}
		if err := ssdCommand(ctx, "", "/usr/bin/udisksctl", "unmount", "--block-device", "/dev/"+name, "--no-user-interaction"); err != nil {
			return fmt.Errorf("无法安全卸载，已停止格式化：%w", err)
		}
	}
	if err := syscall.Flock(int(disk.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("设备正在被其他操作使用：%w", err)
	}
	mounts, err := readSSDMounts(ctx)
	if err != nil {
		return err
	}
	if err := checkFormatDependencies(ctx, plan, mounts); err != nil {
		return err
	}
	if pending, _, _, err := formatEligibleMounts(plan, mounts); err != nil || len(pending) != 0 {
		return errors.Join(errors.New("设备仍有挂载，已停止格式化"), err)
	}
	if err := checkFormatContainerReferences(ctx, plan, mounts); err != nil {
		return err
	}
	target := plan.target
	rebuild := req.Action == "rebuild"
	writeAttempted := false
	defer func() {
		// udev skips probing while the parent disk is locked. Refresh
		// after releasing it, including when a command failed during writing.
		if err := syscall.Flock(int(disk.Fd()), syscall.LOCK_UN); err != nil {
			log.Printf("storage format: could not unlock /dev/%s: %v", plan.disk.Name, err)
			_ = disk.Close()
		}
		if writeAttempted {
			refreshFormattedDevice(ctx, plan, rebuild)
		}
	}()
	if rebuild {
		if err := update("正在重建分区表"); err != nil {
			return err
		}
		writeAttempted = true
		target, err = rebuildFormatDisk(ctx, plan, req)
		if err != nil {
			return err
		}
	}
	if err := update("正在创建并校验文件系统"); err != nil {
		return err
	}
	writeAttempted = true
	return formatFilesystem(ctx, target, plan.sequence, req)
}
