package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const ssdTarget = "/mnt/ssd"
const ssdSetupURL = "/api/v1/storage/ssd/setup"

var ssdUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var ssdPartitionID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{2}$`)

func validSSDPartitionID(id string) bool {
	return ssdUUID.MatchString(id) || ssdPartitionID.MatchString(id)
}

var ssdKey = regexp.MustCompile(`^[0-9a-f]{64}$`)

type ssdBinding struct {
	Disk      string `json:"disk"`
	Partition string `json:"partition"`
	UUID      string `json:"uuid"`
	Pending   bool   `json:"pending,omitempty"`
}

type ssdCandidate struct {
	Action string `json:"action"`
	ID     string `json:"id"`
	Disk   string `json:"disk"`
	Model  string `json:"model"`
	Serial string `json:"serial"`
	Device string `json:"device"`
	Size   int64  `json:"size"`
	UUID   string `json:"uuid,omitempty"`
}

type ssdSetupView struct {
	BindingID  string         `json:"binding_id,omitempty"`
	Working    bool           `json:"working"`
	CanForget  bool           `json:"can_forget"`
	Status     string         `json:"status"`
	UUID       string         `json:"uuid,omitempty"`
	Candidates []ssdCandidate `json:"candidates"`
}

type ssdSelection struct {
	ssdCandidate
	disk, part removableBlock
	key        string
	seq        uint64
}

func ssdBindingPath() string {
	if usesUserdataProfile() {
		return filepath.Join(sharedIdentityRoot, "ssd.json")
	}
	return "/etc/htool/ssd.json"
}

func readSSDBinding(path string) (ssdBinding, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ssdBinding{}, err
	}
	return decodeSSDBinding(raw)
}

func decodeSSDBinding(raw []byte) (ssdBinding, error) {
	var binding ssdBinding
	err := json.Unmarshal(raw, &binding)
	if err != nil || !ssdKey.MatchString(binding.Disk) || !validSSDPartitionID(binding.Partition) || !ssdUUID.MatchString(binding.UUID) {
		return ssdBinding{}, errors.New("SSD 绑定记录无效")
	}
	return binding, nil
}

func writeSSDBinding(path string, binding ssdBinding) error {
	raw, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	return atomicWrite(path, raw)
}

func newSSDUUID() (string, error) {
	id, err := randomID()
	if err != nil {
		return "", err
	}
	return id[:8] + "-" + id[8:12] + "-4" + id[13:16] + "-8" + id[17:20] + "-" + id[20:32], nil
}

func ssdIdentity(disk removableBlock, sys string) (key, serial string, seq uint64) {
	base := filepath.Join(sys, disk.Name)
	serial = textFile(filepath.Join(base, "device", "serial"), 128)
	wwid := textFile(filepath.Join(base, "wwid"), 256)
	if wwid == "" {
		nsid := textFile(filepath.Join(base, "nsid"), 32)
		if serial == "" || nsid == "" {
			return "", serial, 0
		}
		wwid = serial + "\x00" + disk.Model + "\x00" + nsid
	}
	seq, _ = strconv.ParseUint(textFile(filepath.Join(base, "diskseq"), 24), 10, 64)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(wwid))), serial, seq
}

func ssdBlockAvailable(block removableBlock, mounts []ssdMount, sys string) bool {
	if block.ReadOnly || block.DevNumber == "" || block.Size <= 0 {
		return false
	}
	holders, err := os.ReadDir(filepath.Join(sys, block.Name, "holders"))
	if err != nil || len(holders) != 0 {
		return false
	}
	for _, mount := range mounts {
		source, _, _ := strings.Cut(mount.Source, "[")
		if mount.DevNumber == block.DevNumber || source == "/dev/"+block.Name {
			return false
		}
	}
	return true
}

func ssdOwnedPartition(disk removableBlock, binding ssdBinding) (removableBlock, bool) {
	for _, part := range disk.Children {
		if part.Type == "part" && ssdPartitionName.MatchString(part.Name) &&
			strings.EqualFold(part.PartUUID, binding.Partition) {
			return part, true
		}
	}
	return removableBlock{}, false
}

func ssdSelections(blocks []removableBlock, mounts []ssdMount, binding ssdBinding, sys string) []ssdSelection {
	var selections []ssdSelection
	for _, disk := range blocks {
		if !isSSDDisk(disk) || !ssdBlockAvailable(disk, mounts, sys) {
			continue
		}
		key, serial, seq := ssdIdentity(disk, sys)
		if key == "" || seq == 0 || (binding.Disk != "" && binding.Disk != key) {
			continue
		}
		appendSelection := func(action string, part removableBlock) {
			target := disk
			if part.Name != "" {
				target = part
			}
			fingerprint := fmt.Sprintf("%s\x00%d\x00%s\x00%s\x00%s\x00%s\x00%d", key, seq, action,
				target.DevNumber, target.PartUUID, target.UUID, target.Size)
			id := fmt.Sprintf("%x", sha256.Sum256([]byte(fingerprint)))
			selections = append(selections, ssdSelection{disk: disk, part: part, key: key, seq: seq,
				ssdCandidate: ssdCandidate{Action: action, ID: id, Disk: disk.Name,
					Model: strings.TrimSpace(disk.Model), Serial: serial, Device: target.Name, Size: target.Size, UUID: target.UUID}})
		}
		if binding.Disk != "" {
			if !binding.Pending {
				continue
			}
			if part, ok := ssdOwnedPartition(disk, binding); ok {
				if len(disk.Children) == 1 && len(part.Children) == 0 && ssdBlockAvailable(part, mounts, sys) {
					appendSelection("resume", part)
				}
				continue
			}
		}
		if disk.PTType == "" && disk.FSType == "" && disk.UUID == "" && len(disk.Children) == 0 {
			action := "initialize"
			if binding.Pending {
				action = "resume"
			}
			appendSelection(action, removableBlock{})
		}
		if binding.Disk == "" {
			for _, part := range disk.Children {
				if part.Type == "part" && ssdPartitionName.MatchString(part.Name) && part.FSType == "ext4" &&
					validSSDPartitionID(strings.ToLower(part.PartUUID)) && ssdUUID.MatchString(strings.ToLower(part.UUID)) &&
					len(part.Children) == 0 && ssdBlockAvailable(part, mounts, sys) {
					appendSelection("reuse", part)
				}
			}
		}
	}
	return selections
}

func ssdPartitionState(probe string, binding ssdBinding) (bool, error) {
	tags := make(map[string]string)
	for _, line := range strings.Split(probe, "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			tags[key] = value
		}
	}
	if binding.Partition == "" || !strings.EqualFold(tags["PART_ENTRY_UUID"], binding.Partition) {
		return false, errors.New("磁盘上的分区标识与确认的 SSD 不一致")
	}
	if tags["TYPE"] == "" && tags["UUID"] == "" {
		return false, nil
	}
	if tags["TYPE"] != "ext4" || !strings.EqualFold(tags["UUID"], binding.UUID) {
		return false, errors.New("磁盘上的文件系统或 UUID 与确认的 SSD 不一致")
	}
	return true, nil
}

func ssdBindingID(binding ssdBinding) string {
	if binding.Disk == "" {
		return ""
	}
	record, _ := json.Marshal(binding) // Plain strings and a boolean.
	return fmt.Sprintf("%x", sha256.Sum256(record))
}

// A stacked or nested mount is considered occupied. It cannot be verified as the managed mount.
func ssdTargetMount(mounts []ssdMount) (ssdMount, bool) {
	var target ssdMount
	for _, mount := range mounts {
		if mount.Target == ssdTarget {
			if target.Target != "" {
				return ssdMount{}, true
			}
			target = mount
		} else if strings.HasPrefix(mount.Target, ssdTarget+"/") {
			return ssdMount{}, true
		}
	}
	return target, target.Target != ""
}

func ssdMountWritable(mount ssdMount) bool {
	vfs := strings.Split(mount.VFSOptions, ",")
	return slices.Contains(vfs, "rw") && slices.Contains(strings.Split(mount.FSOptions, ","), "rw") &&
		slices.Contains(vfs, "nodev") && slices.Contains(vfs, "nosuid")
}

func ssdMountMatches(mount ssdMount, part removableBlock) bool {
	return mount.Target == ssdTarget && mount.FSRoot == "/" &&
		mount.DevNumber == part.DevNumber && part.DevNumber != "" && mount.FSType == "ext4" &&
		ssdMountWritable(mount)
}

func getSSDSetupView(blocks []removableBlock, mounts []ssdMount, known bool) ssdSetupView {
	view := ssdSetupView{Status: "unavailable"}
	if !known {
		return view
	}
	binding, err := readSSDBinding(ssdBindingPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return view
	}
	view.UUID = binding.UUID
	view.BindingID = ssdBindingID(binding)
	if mount, ok := ssdTargetMount(mounts); ok {
		view.Status = "occupied"
		for _, disk := range blocks {
			if !isSSDDisk(disk) || binding.Pending {
				continue
			}
			key, _, _ := ssdIdentity(disk, "/sys/class/block")
			if part, ok := ssdOwnedPartition(disk, binding); key != "" && key == binding.Disk &&
				ok && strings.EqualFold(part.UUID, binding.UUID) && ssdMountMatches(mount, part) {
				view.Status = "mounted"
			}
		}
		return view
	}
	view.Status = "available"
	if binding.Pending {
		view.Status = "pending"
	} else if binding.Disk != "" {
		view.Status = "missing"
		for _, disk := range blocks {
			if !isSSDDisk(disk) {
				continue
			}
			key, _, _ := ssdIdentity(disk, "/sys/class/block")
			if _, ok := ssdOwnedPartition(disk, binding); key == binding.Disk && ok {
				view.Status = "unmounted"
				break
			}
		}
	}
	for _, selected := range ssdSelections(blocks, mounts, binding, "/sys/class/block") {
		view.Candidates = append(view.Candidates, selected.ssdCandidate)
	}
	return view
}

func (m *maintenance) setupSSD(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	var request struct {
		Action string `json:"action"`
		ID     string `json:"id"`
	}
	if !readJSON(w, r, &request) {
		return
	}
	switch request.Action {
	case "initialize", "resume", "reuse", "retry", "forget", "detach":
		if !ssdKey.MatchString(request.ID) {
			maintenanceError(w, errors.New("无效的 SSD 目标"))
			return
		}
	default:
		maintenanceError(w, errors.New("无效的 SSD 操作"))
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
	jobID, err := randomID()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	details := map[string]string{
		"initialize": "初始化 SSD", "resume": "继续初始化 SSD", "reuse": "复用 ext4 分区",
		"retry": "重试挂载 SSD", "forget": "清除 SSD 绑定", "detach": "卸载 SSD 并清除绑定",
	}
	job := maintenanceJob{ID: jobID, Kind: "ssd-setup", State: "running", Detail: details[request.Action]}
	if err := m.save(job); err != nil {
		maintenanceError(w, err)
		return
	}
	m.mu.Lock()
	m.ssdWorking = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.ssdWorking = false
		m.mu.Unlock()
	}()

	// Keep the on-disk transaction running if the browser disconnects.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 110*time.Second)
	defer cancel()
	err = applySSDAction(ctx, request.Action, request.ID)
	job.State = "complete"
	if err != nil {
		job.State = "failed"
		job.Detail += "：" + scrubLog(err.Error())
	}
	if saveErr := m.save(job); saveErr != nil {
		log.Printf("SSD save job state: %v", saveErr)
	}
	if err != nil {
		log.Printf("SSD %s: %v", request.Action, err)
		m.logs.add("managed", "warning", "", fmt.Sprintf("SSD %s：%v", request.Action, err))
		maintenanceError(w, err)
		return
	}
	m.logs.add("managed", "info", "", fmt.Sprintf("SSD %s 完成", request.Action))
	maintenanceJSON(w, map[string]bool{"ok": true})
}
