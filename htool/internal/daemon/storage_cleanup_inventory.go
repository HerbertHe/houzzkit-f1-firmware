package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const cleanupInventoryURL = "/api/v1/storage/cleanup-inventory"
const cleanupInventoryLimit = 60

type cleanupItem struct {
	Kind    string     `json:"kind"`
	ID      string     `json:"id,omitempty"`
	Updated *time.Time `json:"updated,omitempty"`
	Title   string     `json:"title"`
	State   string     `json:"state"`
	Detail  string     `json:"detail"`
	Device  string     `json:"device,omitempty"`
	Bytes   *uint64    `json:"bytes,omitempty"`
}

type cleanupInventory struct {
	Items   []cleanupItem     `json:"items"`
	Totals  map[string]uint64 `json:"totals"`
	Notices []string          `json:"notices"`
}

func (p *cleanupInventory) add(item cleanupItem) {
	if item.State == "ready" && item.Bytes != nil && item.Device != "" {
		p.Totals[item.Device] += *item.Bytes
	}
	p.Items = append(p.Items, item)
}

func cleanupDevice(path string, mounts []resetMount, ssd []resetMount) string {
	if !rooted(path) {
		return ""
	}
	actual := coveringMount(path, mounts)
	if disk := emmcDevice(actual); disk != "" && disk == emmcDevice(coveringMount("/", mounts)) {
		return "emmc"
	}
	for _, mount := range ssd {
		if actual.Target != "" && actual == mount {
			return "ssd"
		}
	}
	return ""
}

func cleanupUsage(ctx context.Context, path string, mounts []resetMount) *uint64 {
	if len(mounts) == 0 || !realDirectory(path) {
		return nil
	}
	for _, mount := range mounts {
		if mount.Target != "" && mountedUnder(mount.Target, path) {
			return nil
		}
	}
	out, err := exec.CommandContext(ctx, "/usr/bin/du", "-sx", "-B1", "--", path).Output()
	fields := strings.Fields(string(out))
	if err != nil || len(fields) == 0 {
		return nil
	}
	bytes, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return nil
	}
	return &bytes
}

func allocatedCleanupFile(path string) *uint64 {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 || stat.Blocks < 0 {
		return nil
	}
	bytes := uint64(stat.Blocks) * 512
	return &bytes
}

func restoreCleanupItem(ctx context.Context, paths, ssdCopies map[string]string, kind, id string, busy bool, mounts []resetMount, device func(string) string) (cleanupItem, bool) {
	if len(paths) == 0 {
		return cleanupItem{}, false
	}
	title, detail := "还原前的旧副本", "核验当前数据后，预览旧副本清单。"
	if kind == recoveredKind {
		title, detail = "还原取回文件", "确认所取回的文件已转存或导入后再删除。"
	}
	item := cleanupItem{Kind: kind, ID: id, Title: title, State: "review",
		Detail: detail}
	if busy {
		item.State = "protected"
	}
	if len(mounts) == 0 {
		item.State, item.Detail = "protected", "暂时无法核对还原产物的挂载。"
	} else {
		var total uint64
		known, mixed, found := true, false, false
		for id, path := range paths {
			if _, err := restoreCopyStorage(ctx, restoreCopy{Path: path, StorageIdentity: ssdCopies[id]}, mounts); err != nil {
				found = true
				item.State, item.Detail, item.Device = "protected", err.Error(), ""
				known = false
				break
			}
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
				continue
			}
			found = true
			location := device(path)
			if location == "" || item.Device != "" && item.Device != location {
				known, mixed = false, true
			}
			if !mixed {
				item.Device = location
			} else {
				item.Device = ""
			}
			bytes := cleanupUsage(ctx, path, mounts)
			if bytes == nil {
				known = false
				continue
			}
			total += *bytes
		}
		if !found {
			return cleanupItem{}, false
		}
		if known {
			item.Bytes = &total
		}
	}
	return item, true
}

func (m *maintenance) serveCleanupInventory(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("docker") == "1" {
		m.serveCleanupDockerUsage(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
	defer cancel()
	plan := cleanupInventory{Items: []cleanupItem{}, Totals: map[string]uint64{}, Notices: []string{}}
	mounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil {
		mounts = nil
		plan.Notices = append(plan.Notices, "暂时无法确认存储位置，部分占用未知。")
	} else if emmcDevice(coveringMount("/", mounts)) != "" {
		plan.Totals["emmc"] = 0
	}
	ssd, ssdErr := activeSSDMounts(mounts)
	apps, appsErr := otaAppsSSDMount(ctx, mounts)
	if ssdErr != nil || appsErr != nil {
		plan.Notices = append(plan.Notices, "暂时无法核对已登记的 SSD，SSD 占用待确认。")
		ssd = nil
	} else {
		if apps.Target != "" {
			ssd = append(ssd, apps)
		}
		if len(ssd) != 0 {
			plan.Totals["ssd"] = 0
		}
	}
	device := func(path string) string { return cleanupDevice(path, mounts, ssd) }
	archiveBusy := resetPending("/userdata/.houzzkit-ota-control/task.json") || resetPending(filepath.Join(m.dir, resetFile))
	if unlock, err := m.lock(); err == nil {
		unlock()
	} else {
		archiveBusy = true
	}
	restorePending := resetPending(m.restoreJournal())
	busy := archiveBusy || restorePending
	if restorePending {
		plan.Notices = append(plan.Notices, errRestorePending.Error())
	}
	m.mu.Lock()
	downloading := m.otaDownload != ""
	m.mu.Unlock()
	if busy || downloading {
		plan.Notices = append(plan.Notices, "有维护任务进行中或待收尾，相关数据会保留。")
	}
	jobs, err := m.jobs()
	if err != nil {
		plan.Notices = append(plan.Notices, "暂时无法读取归档和还原任务。")
	}
	for _, job := range jobs {
		if ctx.Err() != nil || len(plan.Items) >= cleanupInventoryLimit {
			plan.Notices = append(plan.Notices, "未列完的归档和还原副本可在维护任务中核对。")
			break
		}
		switch {
		case isStagedUpload(job):
			path := filepath.Join(m.dir, "uploads", job.ID+".tar.gz")
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			item := cleanupItem{Kind: "upload", ID: job.ID, Updated: &job.Updated, Title: "上传的备份归档", State: "ready",
				Detail: "仅删除设备暂存的归档。", Device: device(path), Bytes: allocatedCleanupFile(path)}
			if job.State == uploadNeedsReview {
				item.Detail = "已从磁盘重新登记。可在维护任务重新核验，或删除设备暂存的归档。"
			}
			if archiveBusy || err != nil || !info.Mode().IsRegular() {
				item.State = "protected"
				item.Detail = "归档状态无法确认，或仍有维护任务。"
			}
			plan.add(item)
		case job.Kind == "restore":
			for _, kind := range []string{oldRestoreKind, recoveredKind} {
				item, ok := restoreCleanupItem(ctx, m.restoreOutput(job, kind), job.SSDCopies, kind, job.ID, busy, mounts, device)
				if ok && len(plan.Items) < cleanupInventoryLimit {
					plan.add(item)
				}
			}
		case (job.Kind == "ota-repair-copy" || job.Kind == "ota-repair-docker") && job.State == "cleanup-pending":
			plan.add(cleanupItem{Kind: "ota-repair", Title: "OTA 数据提取暂存", ID: job.ID, State: "review",
				Detail: "在固件更新的修复计划中核对中断任务。"})
		}
	}
	if count, size, err := m.logs.clear(time.Now().UTC(), true); err == nil && count > 0 {
		bytes := uint64(size)
		plan.add(cleanupItem{Kind: "logs", Title: "工作台历史日志", State: "ready",
			Detail: fmt.Sprintf("%d 条受管记录。", count), Device: device(m.logs.dir), Bytes: &bytes})
	}
	const stage = "/userdata/.houzzkit-ota-stage"
	if info, err := os.Lstat(stage); err == nil && info.IsDir() {
		item := cleanupItem{Kind: "ota-stage", Title: "OTA 下载暂存", State: "review",
			Detail: "在固件更新页确认是否还需要续传或安装。", Device: device(stage), Bytes: cleanupUsage(ctx, stage, mounts)}
		if busy || downloading {
			item.State = "protected"
			item.Detail = "待下载、升级或恢复任务结束后再核对。"
		}
		plan.add(item)
	}
	holdPending := resetPending(otarecovery.RuntimeHoldPath)
	runtime, _ := readPausedRuntime(m.dir)
	for _, path := range []string{otarecovery.RuntimeHoldPath, otarecovery.RuntimeCleanupPath} {
		state, err := otarecovery.ReadRuntimeHold("/", path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		item := cleanupItem{Kind: "ota-repair", Title: "OTA 保留部署", State: "protected", Device: "emmc",
			Detail: "暂时无法读取保留记录。"}
		if err == nil {
			item.Detail = fmt.Sprintf("%d 个部署保留用于修复或找回数据。", len(state.Retained))
			if !busy && !holdPending && !runtime.RestartDocker && path == otarecovery.RuntimeCleanupPath && state.Recovered {
				item.State = "review"
				item.Detail = fmt.Sprintf("共 %d 个部署。清理前需核对容器、卷、Compose 项目和挂载。", len(state.Retained))
			}
			var total uint64
			known := true
			for _, id := range state.Retained {
				for _, root := range []string{"/run/houzzkit/sysroot/deployments", "/boot/deployments"} {
					source := filepath.Join(root, strconv.FormatUint(id, 10))
					if device(root) != "emmc" {
						known = false
						break
					}
					if _, err := os.Lstat(source); errors.Is(err, os.ErrNotExist) {
						continue
					}
					bytes := cleanupUsage(ctx, source, mounts)
					if bytes == nil {
						known = false
						break
					}
					total += *bytes
				}
				if !known {
					break
				}
			}
			if known {
				item.Bytes = &total
			}
		}
		plan.add(item)
	}
	if state, err := readSSDMigration(); err == nil && state.State == "active" && !state.OldCopyCleared {
		item := cleanupItem{Kind: "ssd-old", Title: "Docker 迁移前的 eMMC 副本", Device: "emmc", State: "review",
			Detail: "在 SSD 管理核对实际挂载及空间，再预览清理。"}
		if busy || state.Recovery {
			item.State = "protected"
			item.Detail = "升级、还原或容器恢复仍待完成。"
		} else if err := ssdRuntimeAllowed(); err != nil {
			item.State = "protected"
			item.Detail = "SSD 容器存储尚未就绪，旧副本继续保留。"
		}
		if device(ssdLowerData) == "emmc" {
			var total uint64
			known := true
			for _, name := range ssdStoreNames {
				path := filepath.Join(ssdLowerData, name)
				if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
					continue
				}
				bytes := cleanupUsage(ctx, path, mounts)
				if device(path) != "emmc" || bytes == nil {
					known = false
					break
				}
				total += *bytes
			}
			if known {
				item.Bytes = &total
			}
		}
		plan.add(item)
	}
	maintenanceJSON(w, plan)
}
