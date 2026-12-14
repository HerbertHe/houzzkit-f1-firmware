package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const ssdMigrationState = sharedIdentityRoot + "/ssd-runtime.json"
const ssdMigrationURL = "/api/v1/storage/ssd/migration"
const ssdMigrationRoot = ssdTarget + "/.houzzkit-runtime"
const ssdLowerData = "/run/houzzkit/sysroot/userdata"
const ssdCopyReserve = 64 << 20
const ssdCopyInodeReserve = 128

func ssdCopyFits(bytes, inodes, freeBytes, freeInodes uint64) bool {
	return freeBytes >= ssdCopyReserve && bytes <= freeBytes-ssdCopyReserve &&
		freeInodes >= ssdCopyInodeReserve && inodes <= freeInodes-ssdCopyInodeReserve
}

func referencesSSDLower(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	path = filepath.Clean(path)
	for _, name := range ssdStoreNames {
		lower := filepath.Join(ssdLowerData, name)
		if mountedUnder(path, lower) || mountedUnder(lower, path) {
			return true
		}
	}
	return false
}

var ssdStoreNames = []string{"docker", "containerd"}
var ssdContainerID = regexp.MustCompile(`^[0-9a-f]{64}$`)

type ssdMigration struct {
	ID             string   `json:"id"`
	State          string   `json:"state"`
	Binding        string   `json:"binding"`
	Running        []string `json:"running,omitempty"`
	Panels         []string `json:"panels,omitempty"`
	Recovery       bool     `json:"recovery,omitempty"`
	OldCopyCleared bool     `json:"old_copy_cleared,omitempty"`
}

func readSSDMigration() (ssdMigration, error) {
	var state ssdMigration
	if err := trustedIdentityRecord(ssdMigrationState, true); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return state, nil
		}
		return state, err
	}
	raw, err := os.ReadFile(ssdMigrationState)
	if err != nil {
		return state, err
	}
	if len(raw) > 1<<20 || json.Unmarshal(raw, &state) != nil ||
		!opaqueID.MatchString(state.ID) || !ssdKey.MatchString(state.Binding) {
		return state, errors.New("SSD 迁移记录无效")
	}
	switch state.State {
	case "copying", "interrupted", "active", "returning", "returned":
	default:
		return state, errors.New("SSD 迁移状态无效")
	}
	for _, id := range state.Running {
		if !ssdContainerID.MatchString(id) {
			return state, errors.New("SSD 迁移记录包含无效容器标识")
		}
	}
	for _, unit := range state.Panels {
		switch unit {
		case "1panel.service", "1panel-core.service", "1panel-agent.service":
		default:
			return state, errors.New("SSD 迁移记录包含未知服务")
		}
	}
	return state, nil
}

func saveSSDMigration(state ssdMigration) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if len(data) > 64<<10 {
		return errors.New("SSD 迁移状态超出允许大小")
	}
	return atomicWrite(ssdMigrationState, data)
}

// OTA records only containers that were running before reboot. Merge with
// any unfinished migration recovery without duplicating IDs on retries.
func (state *ssdMigration) addRunning(ids []string) error {
	for _, id := range ids {
		if !ssdContainerID.MatchString(id) {
			return errors.New("SSD 恢复记录包含无效容器标识")
		}
	}
	known := make(map[string]bool, len(state.Running)+len(ids))
	for _, id := range state.Running {
		known[id] = true
	}
	for _, id := range ids {
		if !known[id] {
			state.Running = append(state.Running, id)
			known[id] = true
		}
	}
	if len(state.Running) != 0 {
		state.Recovery = true
	}
	data, err := json.Marshal(state)
	if err != nil || len(data) > 64<<10 {
		return errors.New("SSD 恢复记录超出允许大小")
	}
	return nil
}

func (state *ssdMigration) beginReturn(running, panels []string) error {
	if err := state.addRunning(running); err != nil {
		return err
	}
	for _, unit := range panels {
		if !slices.Contains(state.Panels, unit) {
			state.Panels = append(state.Panels, unit)
		}
	}
	state.State, state.Recovery, state.OldCopyCleared = "returning", true, false
	return nil
}

func (state ssdMigration) blocksRuntime() bool {
	return state.State == "copying" || state.State == "returning"
}

// A copy never becomes authoritative until its final state is persisted.
func (state ssdMigration) afterInterruption() ssdMigration {
	switch state.State {
	case "copying":
		state.State = "interrupted"
	case "returning":
		state.State = "active"
	}
	return state
}

func (state ssdMigration) source(name string) string {
	return filepath.Join(ssdMigrationRoot, state.ID, name)
}

func ssdStorePath(name string) string { return filepath.Join("/userdata", name) }

func (state ssdMigration) expectedRoot(name string) string {
	return fmt.Sprintf("/.houzzkit-runtime/%s/%s", state.ID, name)
}

// Compare the backing device and filesystem-relative root. Equal path names
// alone cannot distinguish an active SSD bind from the eMMC directories below.
func ssdStoreMountOwned(state ssdMigration, device string, mount ssdMount, name string) bool {
	return device != "" && mount.DevNumber == device && mount.FSType == "ext4" &&
		mount.Target == ssdStorePath(name) && mount.FSRoot == state.expectedRoot(name)
}

func ssdStoreMountMatches(state ssdMigration, source, mount ssdMount, name string) bool {
	return ssdStoreMountOwned(state, source.DevNumber, mount, name) && ssdMountWritable(mount)
}

func ssdBindingCanBeForgotten(state string, recovery bool) bool {
	return state == "" || !recovery && (state == "interrupted" || state == "returned")
}

type ssdMigrationView struct {
	State          string `json:"state"`
	Ready          bool   `json:"ready"`
	Resume         bool   `json:"resume"`
	Detail         string `json:"detail,omitempty"`
	Storage        string `json:"storage,omitempty"`
	OldCopyCleared bool   `json:"old_copy_cleared,omitempty"`
}

func (m *maintenance) ssdMigrationStatus(ctx context.Context, setup ssdSetupView) ssdMigrationView {
	state, err := readSSDMigration()
	if err != nil {
		return ssdMigrationView{State: "error", Detail: "无法核对 SSD 迁移记录"}
	}
	view := ssdMigrationView{State: state.State, Resume: state.Recovery, OldCopyCleared: state.OldCopyCleared}
	if state.ID != "" {
		raw, err := os.ReadFile(filepath.Join(m.dir, "jobs", state.ID+".json"))
		var job maintenanceJob
		if err == nil && json.Unmarshal(raw, &job) == nil {
			view.Detail = job.Detail
		}
	}
	if state.State == "active" {
		if setup.Status != "mounted" || setup.BindingID != state.Binding {
			return view
		}
		mounts, err := readSSDMounts(ctx)
		if err != nil {
			return view
		}
		source, err := uniqueSSDMount(mounts, ssdTarget)
		if err != nil {
			return view
		}
		for _, name := range ssdStoreNames {
			mount, err := uniqueSSDMount(mounts, ssdStorePath(name))
			if err != nil || !ssdStoreMountMatches(state, source, mount, name) {
				return view
			}
		}
		view.Ready = true
		view.Storage = filepath.Dir(state.source("docker"))
	} else {
		view.Ready = setup.Status == "mounted"
	}
	return view
}

func uniqueSSDMount(mounts []ssdMount, path string) (ssdMount, error) {
	var result ssdMount
	for _, mount := range mounts {
		if mount.Target != path {
			continue
		}
		if result.Target != "" {
			return ssdMount{}, fmt.Errorf("%s 存在叠加挂载", path)
		}
		result = mount
	}
	return result, nil
}

func activeSSDMounts(mounts []resetMount) ([]resetMount, error) {
	state, err := readSSDMigration()
	if err != nil || state.State != "active" {
		return nil, err
	}
	if err := ssdRuntimeAllowed(); err != nil {
		return nil, err
	}
	verified := make([]resetMount, 0, len(ssdStoreNames))
	for _, name := range ssdStoreNames {
		target := ssdStorePath(name)
		mount := coveringMount(target, mounts)
		if mount.Target != target || mount.FSRoot != state.expectedRoot(name) {
			return nil, fmt.Errorf("无法确认 %s 的 SSD 挂载", target)
		}
		verified = append(verified, mount)
	}
	return verified, nil
}

func checkSSDDeploymentSupport(root string) error {
	state, err := readSSDMigration()
	if err != nil || state.State != "active" {
		return err
	}
	for _, component := range ssdStoreNames {
		path := filepath.Join(root, "usr/lib/systemd/system", component+".service.d", "20-houzzkit-userdata.conf")
		if err := trustedIdentityRecord(path, false); err != nil {
			return errors.New("目标固件缺少 SSD 容器存储保护，已取消升级")
		}
		data, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(data), "\nExecCondition=/usr/local/bin/htoold ssd-runtime-allowed\n") {
			return errors.New("目标固件缺少 SSD 容器存储保护，已取消升级")
		}
	}
	return nil
}

type ssdMountSession struct {
	MountID string
	Device  string
	DiskSeq uint64
}

func (session ssdMountSession) matches(mount ssdMount, sequence uint64) bool {
	return session.MountID != "" && session.MountID == mount.ID.String() &&
		session.Device == mount.DevNumber && sequence != 0 && session.DiskSeq == sequence
}

// The mount ID identifies the mount we created; the disk sequence also
// detects removal and reinsertion between timer ticks with the same major/minor.
func ssdMountReplaced(session ssdMountSession, mount ssdMount, sequence uint64) bool {
	return session.MountID != "" && session.MountID == mount.ID.String() &&
		session.Device == mount.DevNumber && session.DiskSeq != 0 && session.DiskSeq != sequence
}

func ssdRuntimeMountStatus(state ssdMigration, source ssdMount, mounts []ssdMount) (present, ready int, err error) {
	for _, name := range ssdStoreNames {
		mount, err := uniqueSSDMount(mounts, ssdStorePath(name))
		if err != nil {
			return 0, 0, err
		}
		if mount.Target != "" {
			present++
		}
		if ssdStoreMountMatches(state, source, mount, name) {
			ready++
		}
	}
	return present, ready, nil
}

const ssdMountSessionPath = "/run/htool-ssd-mount.json"

func readSSDMountSession() (ssdMountSession, error) {
	var session ssdMountSession
	raw, err := os.ReadFile(ssdMountSessionPath)
	if errors.Is(err, os.ErrNotExist) {
		return session, nil
	}
	if err != nil {
		return session, err
	}
	err = json.Unmarshal(raw, &session)
	return session, err
}
