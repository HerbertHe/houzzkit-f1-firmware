package daemon

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

type restoreOption struct {
	TargetIdentity  string `json:"targetIdentity,omitempty"`
	StorageIdentity string `json:"storageIdentity,omitempty"`
	portable.Item
	Target string `json:"target,omitempty"`
	Action string `json:"action"`
	Reason string `json:"reason,omitempty"`
	Bytes  int64  `json:"bytes"`
}

type restorePlan struct {
	Archive        portable.Report `json:"archive"`
	TargetPlatform string          `json:"targetPlatform"`
	Options        []restoreOption `json:"options"`
}

func (p restorePlan) revision() string {
	encoded, _ := json.Marshal(p)
	return fmt.Sprintf("%x", sha256.Sum256(encoded))
}

func directoryIdentity(path string) string {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return ""
	}
	if v, ok := info.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%d:%d", v.Dev, v.Ino)
	}
	return ""
}

func findRestorePlan(ctx context.Context, report portable.Report) restorePlan {
	plan := restorePlan{Archive: report, TargetPlatform: sourcePlatform()}
	mounts, mountErr := readResetMounts(ctx)
	compatible := report.Manifest.Distribution == plan.TargetPlatform && report.Manifest.Architecture == runtime.GOARCH
	for _, item := range report.Manifest.Items {
		o := restoreOption{Item: item, Action: "skip", Reason: item.Note, Bytes: report.Items[item.ID].Bytes}
		if item.Status != "ready" {
			plan.Options = append(plan.Options, o)
			continue
		}
		if report.Issues[item.ID] != "" && (item.Kind != "ssd-apps" || item.Source == otaAppsSSDPath) {
			o.Action = "recover-files"
			o.Reason = "归档中的该条目有缺项，只能取回到独立目录"
			plan.Options = append(plan.Options, o)
			continue
		}
		switch item.Kind {
		case "home":
			if usernamePattern.MatchString(item.Name) && !reservedNames[item.Name] && item.UID >= 1000 && item.UID < 60000 && item.GID > 0 && item.GID < 60000 {
				o.Target = accountHome(item.Name)
				account, err := user.Lookup(item.Name)
				if err == nil {
					if account.HomeDir != o.Target || account.Uid != strconv.Itoa(item.UID) || account.Gid != strconv.Itoa(item.GID) {
						o.Target = ""
						o.Reason = "同名账号的 UID、GID 或主目录不同。先核对和调整映射"
					}
				} else {
					if _, ok := err.(user.UnknownUserError); !ok {
						o.Target = ""
						o.Reason = "无法核对目标账号"
					} else if _, err := user.LookupId(strconv.Itoa(item.UID)); err == nil {
						o.Target = ""
						o.Reason = "此 UID 已由另一账号使用"
					} else if group, err := user.LookupGroupId(strconv.Itoa(item.GID)); err == nil && group.Name != item.Name {
						o.Target = ""
						o.Reason = "此 GID 已由另一组使用"
					} else {
						o.Reason = "将创建锁定密码的普通账号，恢复后可由管理员设置密码"
					}
				}
			}
			if o.Target == "" {
				o.Action = "recover-files"
				if o.Reason == "" {
					o.Reason = "源账号无法在目标系统自动创建"
				}
				o.Reason += "，文件只取回到管理员目录"
			}
		case "zigbee":
			o.Reason = "固件固定使用 /dev/ttyUSB0，旧设备映射无需还原"
		case "volume":
			state, err := readSSDMigration()
			if err != nil || state.State == "active" && backupSSDStoreUnavailable() != nil {
				o.Action = "recover-files"
				o.Reason = "Docker 存储未就绪，请挂载 SSD 后重新预览，或先取回卷文件"
				break
			}
			if !compatible {
				o.Action = "recover-files"
				o.Reason = "目标系统或架构不同，先导出卷文件并由应用验证兼容性"
				break
			}
			if !volumeName.MatchString(item.Name) {
				o.Reason = "卷名称无效"
			} else if volume, err := lookupVolume(ctx, item.Name); err == nil {
				o.Target = volume.Mountpoint
			} else if exists, err := volumeExists(ctx, item.Name); err != nil {
				o.Reason = "无法确认 Docker 卷是否存在"
			} else if exists {
				o.Action = "recover-files"
				o.Reason = "同名卷不是普通本地卷，文件只能取回到管理员恢复目录"
			} else {
				o.Action = "create-volume"
				if state.State == "active" {
					path := filepath.Join("/userdata/docker/volumes", item.Name, "_data")
					o.StorageIdentity, _, err = restoreStorage(ctx, path, mounts)
					if err != nil || o.StorageIdentity == "" {
						o.Action, o.Reason = "recover-files", "无法核对目标 SSD，请重新挂载后预览"
						break
					}
				}
				o.Reason = "还原时创建一个同名本地卷"
			}
		case "srv":
			o.Target = hostDataPath("/srv")
		case "ssd-apps":
			if item.Source == otaAppsSSDPath {
				o.Target = otaAppsSSDPath
			} else {
				o.Reason = "旧归档的 SSD 条目仅可在电脑检查"
			}
		case "panel-apps":
			if compatible {
				o.Target = hostDataPath("/opt/1panel/apps")
			} else {
				o.Action = "recover-files"
				o.Reason = "目标系统或架构不同，请核对应用版本后导入"
			}
		case "panel-config", "panel-compose", "panel-db", "local-debs", "packages", "images", "image-files", "software-files", "docker-projects", "docker-binds", "docker-mappings":
			o.Action = "recover-files"
			o.Reason = "导出到管理员恢复目录，供核对后导入。设备不会执行归档中的脚本或替换系统软件"
		default:
			o.Reason = "目标系统没有该数据类型的还原适配器"
		}
		if o.Target != "" {
			o.TargetIdentity = directoryIdentity(filepath.Dir(o.Target)) + "/" + directoryIdentity(o.Target)
			check := mountErr
			if check == nil {
				o.StorageIdentity, _, check = restoreStorage(ctx, o.Target, mounts)
			}
			if check != nil {
				o.Target = ""
				o.Action = "recover-files"
				o.Reason = check.Error() + "，文件只能取回到管理员恢复目录"
			} else if !realDirectory(filepath.Dir(o.Target)) {
				o.Target = ""
				o.Action = "recover-files"
				o.Reason = "目标父目录缺失或包含符号链接，文件只能取回到管理员恢复目录"
			} else if _, err := os.Lstat(o.Target); errors.Is(err, os.ErrNotExist) {
				o.Action = "restore"
			} else if err != nil || !realDirectory(o.Target) {
				o.Target = ""
				o.Action = "skip"
				o.Reason = "目标不是可安全替换的目录"
			} else {
				o.Action = "conflict"
			}
		}
		plan.Options = append(plan.Options, o)
	}
	return plan
}

func inspectRestoreVolume(ctx context.Context, name string) (dockerVolume, error) {
	data, err := docker(ctx, "volume", "inspect", name)
	if err != nil {
		return dockerVolume{}, err
	}
	var volumes []dockerVolume
	if err := json.Unmarshal(data, &volumes); err != nil || len(volumes) != 1 {
		return dockerVolume{}, errors.New("invalid Docker volume inspection")
	}
	if volumes[0].Name != name {
		return dockerVolume{}, errors.New("unexpected Docker volume identity")
	}
	return volumes[0], nil
}

func lookupVolume(ctx context.Context, name string) (dockerVolume, error) {
	v, err := inspectRestoreVolume(ctx, name)
	if err != nil {
		return dockerVolume{}, err
	}
	if v.Driver != "local" || len(v.Options) != 0 || !realDirectory(v.Mountpoint) ||
		filepath.Base(v.Mountpoint) != "_data" {
		return dockerVolume{}, errors.New("volume is not an ordinary local volume")
	}
	return v, nil
}

func provisionAccount(ctx context.Context, option restoreOption, marker string) error {
	if account, err := user.Lookup(option.Name); err == nil {
		if account.HomeDir != option.Target || account.Uid != strconv.Itoa(option.UID) || account.Gid != strconv.Itoa(option.GID) {
			return errors.New("target account changed after preview")
		}
		return nil
	}
	if option.GID < 1000 {
		return errors.New("create the target account and group before importing this home")
	}

	gid := strconv.Itoa(option.GID)
	if group, err := user.LookupGroupId(gid); err == nil {
		if group.Name != option.Name {
			return errors.New("target group changed")
		}
	} else if err := exec.CommandContext(ctx, "/usr/sbin/groupadd", "-g", gid, "--", option.Name).Run(); err != nil {
		return fmt.Errorf("create group %s: %w", option.Name, err)
	}
	if err := exec.CommandContext(ctx, "/usr/sbin/useradd", "-M", "-u", strconv.Itoa(option.UID), "-g", gid,
		"-d", option.Target, "-s", "/bin/bash", "-c", marker, "--", option.Name).Run(); err != nil {
		return fmt.Errorf("create account %s: %w", option.Name, err)
	}
	return nil
}

type restoreChange struct {
	ID, Target, Stage, Previous string
	HadDirectory                bool
	Switching                   bool
	Identity                    string
	StorageIdentity             string `json:",omitempty"`
}

type restoreResource struct {
	Kind, Name string
	UID, GID   int
	NewGroup   bool
}

type restoreTransaction struct {
	ID             string
	Changes        []restoreChange
	Resources      []restoreResource
	Committed      bool
	CommittedPaths map[string]string
}

func (tx restoreTransaction) ssdCopies() map[string]string {
	if !tx.Committed {
		return nil
	}
	copies := make(map[string]string)
	for _, change := range tx.Changes {
		if change.StorageIdentity != "" && change.Previous != "" && tx.CommittedPaths[change.ID] == change.Previous {
			copies[change.ID] = change.StorageIdentity
		}
	}
	return copies
}

func saveTransaction(path string, tx restoreTransaction) error {
	data, err := json.Marshal(tx)
	if err != nil {
		return err
	}
	return atomicWrite(path, data)
}

func readTransaction(path string) (restoreTransaction, error) {
	var tx restoreTransaction
	b, err := os.ReadFile(path)
	if err != nil {
		return tx, err
	}
	err = json.Unmarshal(b, &tx)
	return tx, err
}

func recoverTransaction(path string) error {
	return recoverRestoreTransaction(path, rollbackRestoreResources)
}

// A nil rollback defers Docker and account operations until normal services are available.
func recoverRestoreTransaction(path string, rollback func(restoreTransaction) error) error {
	tx, err := readTransaction(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if hasSSDRestoreChanges(tx) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		mounts, err := readResetMounts(ctx)
		if err != nil {
			return err
		}
		for _, change := range tx.Changes {
			if change.StorageIdentity == "" {
				continue
			}
			pinned, err := pinRestoreStorage(ctx, change, mounts)
			if err != nil {
				return err
			}
			defer pinned.Close()
			if tx.Committed && change.Target == otaAppsSSDPath {
				if err := registerOTAAppsSSD(ctx); err != nil {
					return fmt.Errorf("SSD 数据已写入，应用盘登记待收尾：%w", err)
				}
			}
		}
	}
	if !tx.Committed {
		for i := len(tx.Changes) - 1; i >= 0; i-- {
			c := tx.Changes[i]
			if !c.Switching {
				continue
			}
			if !realDirectory(filepath.Dir(c.Target)) {
				return fmt.Errorf("restore parent path changed: %s", filepath.Dir(c.Target))
			}
			if c.HadDirectory && realDirectory(c.Previous) {
				if realDirectory(c.Target) {
					if _, err := os.Lstat(c.Stage); !errors.Is(err, os.ErrNotExist) {
						return fmt.Errorf("restore recovery target and stage both exist: %s", c.Target)
					}
					if err := os.Rename(c.Target, c.Stage); err != nil {
						return err
					}
				}
				if err := os.Rename(c.Previous, c.Target); err != nil {
					return err
				}
			} else if !c.HadDirectory && !realDirectory(c.Stage) && realDirectory(c.Target) {
				if err := os.Rename(c.Target, c.Stage); err != nil {
					return err
				}
			}
			if err := syncDirectory(filepath.Dir(c.Target)); err != nil {
				return err
			}
		}
	}
	for _, c := range tx.Changes {
		if c.Stage != "" {
			if err := os.RemoveAll(c.Stage); err != nil {
				return err
			}
			if err := syncDirectory(filepath.Dir(c.Stage)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if !tx.Committed && len(tx.Resources) > 0 {
		if len(tx.Changes) != 0 {
			// Persist the completed directory phase before trying Docker. A
			// subsequent interruption only needs to retry resource cleanup.
			tx.Changes = nil
			if err := saveTransaction(path, tx); err != nil {
				return err
			}
		}
		if rollback == nil {
			return nil
		}
		if err := rollback(tx); err != nil {
			return err
		}
	}
	if opaqueID.MatchString(tx.ID) {
		jobPath := filepath.Join(filepath.Dir(path), "jobs", tx.ID+".json")
		if data, err := os.ReadFile(jobPath); err == nil {
			var job maintenanceJob
			if err := json.Unmarshal(data, &job); err != nil {
				return err
			}
			if job.State == "running" || job.State == "queued" {
				job.State, job.Detail = "interrupted", "还原已中断，设备已撤销未完成的切换。"
				if tx.Committed {
					job.State, job.Detail = "committed-warning", "目录切换已经提交，请核对应用服务。"
				}
				job.Paths, job.Updated = tx.CommittedPaths, time.Now().UTC()
				job.SSDCopies = tx.ssdCopies()
				data, err := json.Marshal(job)
				if err != nil {
					return err
				}
				if err := atomicWrite(jobPath, data); err != nil {
					return err
				}
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func rollbackRestoreResources(tx restoreTransaction) error {
	if !opaqueID.MatchString(tx.ID) {
		return errors.New("invalid restore resource journal")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	marker := "htool-restore-" + tx.ID
	for i := len(tx.Resources) - 1; i >= 0; i-- {
		resource := tx.Resources[i]
		switch resource.Kind {
		case "home":
			if !usernamePattern.MatchString(resource.Name) || reservedNames[resource.Name] {
				return errors.New("invalid restore account journal")
			}
			comment, exists, err := (systemAccounts{}).comment(resource.Name)
			if err != nil {
				return err
			}
			if exists {
				if comment != marker {
					continue
				}
				if err := exec.CommandContext(ctx, "/usr/sbin/userdel", "--", resource.Name).Run(); err != nil {
					return err
				}
			}
			if resource.NewGroup {
				g, err := user.LookupGroup(resource.Name)
				if err == nil && g.Gid == strconv.Itoa(resource.GID) {
					if err := exec.CommandContext(ctx, "/usr/sbin/groupdel", "--", resource.Name).Run(); err != nil {
						return err
					}
				}
			}
		case "volume":
			if !volumeName.MatchString(resource.Name) {
				return errors.New("invalid restore volume journal")
			}
			if runningServiceProcess(ctx, "docker.service", "dockerd") == "" {
				return errors.New("Docker 尚未运行，等待容器卷还原收尾")
			}
			present, err := volumeExists(ctx, resource.Name)
			if err != nil {
				return err
			}
			if !present {
				continue
			}
			v, err := inspectRestoreVolume(ctx, resource.Name)
			if err != nil {
				return err
			}
			if v.Labels["houzzkit.restore"] != tx.ID {
				continue
			}
			if v.Driver != "local" || len(v.Options) != 0 || filepath.Base(v.Mountpoint) != "_data" ||
				!realDirectory(filepath.Dir(v.Mountpoint)) {
				return fmt.Errorf("还原卷 %s 的存储位置已变化，请检查 Docker 卷配置", resource.Name)
			}
			if _, err := os.Lstat(v.Mountpoint); !errors.Is(err, os.ErrNotExist) && !realDirectory(v.Mountpoint) {
				return fmt.Errorf("还原卷 %s 的数据目录不再是普通目录", resource.Name)
			}
			// Rollback only removes a volume created by this transaction. It
			// may be empty or lack its data directory after an interruption.
			if out, err := dockerCommand(ctx, "volume", "rm", "--", resource.Name).CombinedOutput(); err != nil {
				return fmt.Errorf("未能清理还原卷 %s，请检查卷是否仍被容器引用：%s", resource.Name, strings.TrimSpace(string(out)))
			}
		}
	}
	return nil
}

func volumeExists(ctx context.Context, name string) (bool, error) {
	names, err := docker(ctx, "volume", "ls", "-q")
	if err != nil {
		return false, err
	}
	for _, n := range strings.Fields(string(names)) {
		if n == name {
			return true, nil
		}
	}
	return false, nil
}

type stageDirectory struct {
	name   string
	header tar.Header
}

type stageTarget struct {
	change restoreChange
	dirs   []stageDirectory
}

func restoreArchive(ctx context.Context, stateDir string, job *maintenanceJob, file *os.File, plan restorePlan, selected map[string]bool, overwrite bool, progress func(string)) (paths map[string]string, resultErr error) {
	id := job.ID
	if !opaqueID.MatchString(id) || len(selected) == 0 {
		return nil, errors.New("请选择需要还原的条目")
	}
	txPath := filepath.Join(stateDir, "restore-transaction.json")
	if err := recoverTransaction(txPath); err != nil {
		return nil, err
	}
	targets := make(map[string]*stageTarget)
	rootMetadata := make(map[string]*portable.DirectoryMetadata)
	mounts, err := readResetMounts(ctx)
	if err != nil {
		return nil, err
	}
	recovered := filepath.Join(stateDir, "recovered", id)
	if err := maintenancePathMount(recovered, mounts); err != nil {
		return nil, err
	}
	tx := restoreTransaction{ID: id}
	if err := saveTransaction(txPath, tx); err != nil {
		return nil, err
	}
	resume := func() error { return nil }
	defer func() {
		if err := recoverTransaction(txPath); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("restore recovery: %w", err))
			return
		}
		if paths != nil && progress != nil {
			progress("正在恢复应用服务。")
		}
		resultErr = errors.Join(resultErr, resume())
	}()
	used := make(map[string]bool)
	allocated := make(map[uint64]uint64)
	var selectedSources []backupSource
	recoveryDirReady := false
	for _, option := range plan.Options {
		if !selected[option.ID] {
			continue
		}
		target := option.Target
		if target != "" && directoryIdentity(filepath.Dir(target))+"/"+directoryIdentity(target) != option.TargetIdentity {
			return nil, errors.New("还原目标已变化，请重新预览确认")
		}
		switch option.Action {
		case "skip":
			return nil, fmt.Errorf("%s: 当前不能还原", option.Name)
		case "conflict":
			if !overwrite {
				return nil, fmt.Errorf("%s: 目标已有数据", option.Name)
			}
		case "recover-files":
			if !recoveryDirReady {
				if err := os.MkdirAll(recovered, 0700); err != nil {
					return nil, err
				}
				if !realDirectory(recovered) {
					return nil, errors.New("还原取回目录不安全")
				}
				if err := syncDirectory(filepath.Dir(recovered)); err != nil {
					return nil, err
				}
				if err := syncDirectory(stateDir); err != nil {
					return nil, err
				}
				recoveryDirReady = true
			}
			target = filepath.Join(recovered, option.ID)
		case "create-volume":
			path := filepath.Join("/userdata/docker/volumes", option.Name, "_data")
			identity, _, err := restoreStorage(ctx, path, mounts)
			if err != nil || identity != option.StorageIdentity {
				return nil, errors.New("卷存储已变化，请重新预览确认")
			}
			exists, err := volumeExists(ctx, option.Name)
			if err != nil || exists {
				return nil, errors.New("卷状态已变化，请重新预览确认")
			}
			tx.Resources = append(tx.Resources, restoreResource{Kind: "volume", Name: option.Name})
			if err := saveTransaction(txPath, tx); err != nil {
				return nil, err
			}
			if _, err := docker(ctx, "volume", "create", "--label", "houzzkit.restore="+id, "--", option.Name); err != nil {
				return nil, err
			}
			vol, err := lookupVolume(ctx, option.Name)
			if err != nil || vol.Labels["houzzkit.restore"] != id {
				return nil, errors.New("无法确定卷由本次还原创立")
			}
			target = vol.Mountpoint
		}
		if !rooted(target) || !realDirectory(filepath.Dir(target)) || used[target] {
			return nil, errors.New("还原目标重复或不安全")
		}
		for previous := range used {
			if strings.HasPrefix(target, previous+"/") || strings.HasPrefix(previous, target+"/") {
				return nil, errors.New("不能同时还原相互包含的路径")
			}
		}
		used[target] = true
		if err := reserveRestoreSpace(filepath.Dir(target), plan.Archive.Items[option.ID], allocated); err != nil {
			return nil, fmt.Errorf("%s: %w", option.Name, err)
		}
		if option.Kind == "home" && option.Action != "recover-files" {
			if _, err := user.Lookup(option.Name); err != nil {
				if _, ok := err.(user.UnknownUserError); !ok {
					return nil, err
				}
				_, groupErr := user.LookupGroup(option.Name)
				_, newGroup := groupErr.(user.UnknownGroupError)
				if groupErr != nil && !newGroup {
					return nil, groupErr
				}
				tx.Resources = append(tx.Resources, restoreResource{Kind: "home", Name: option.Name, UID: option.UID, GID: option.GID, NewGroup: newGroup})
				if err := saveTransaction(txPath, tx); err != nil {
					return nil, err
				}
			}
			if err := provisionAccount(ctx, option, "htool-restore-"+id); err != nil {
				return nil, err
			}
		}
		stage := filepath.Join(filepath.Dir(target), ".htool-stage-"+id+"-"+option.ID)
		previous := filepath.Join(filepath.Dir(target), ".htool-old-"+id+"-"+option.ID)
		if _, err := os.Lstat(previous); !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s: 还原保留的旧副本已存在", option.Name)
		}
		change := restoreChange{ID: option.ID, Target: target, Stage: stage, Previous: previous, HadDirectory: realDirectory(target), Identity: directoryIdentity(target)}
		if option.Action != "recover-files" {
			change.StorageIdentity = option.StorageIdentity
		}
		pinned, err := pinRestoreStorage(ctx, change, mounts)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", option.Name, err)
		}
		if pinned != nil {
			defer pinned.Close()
		}
		tx.Changes = append(tx.Changes, change)
		targets[option.ID] = &stageTarget{change: change}
		if option.Action != "recover-files" {
			rootMetadata[option.ID] = option.Root
			selectedSources = append(selectedSources, backupSource{Item: option.Item, path: target})
		}
	}
	if len(targets) != len(selected) {
		return nil, errors.New("归档中没有选定的条目")
	}
	if err := saveTransaction(txPath, tx); err != nil {
		return nil, err
	}
	for _, st := range targets {
		if err := os.Mkdir(st.change.Stage, 0700); err != nil {
			return nil, err
		}
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if progress != nil {
		progress("正在解包并核验暂存文件。")
	}
	_, err = portable.Read(file, func(item portable.Item, name string, h *tar.Header, data io.Reader) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		target := targets[item.ID]
		if target == nil {
			return nil
		}
		fileName := filepath.Join(target.change.Stage, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.Mkdir(fileName, 0700); err != nil {
				return err
			}
			target.dirs = append(target.dirs, stageDirectory{fileName, *h})
			return nil
		case tar.TypeSymlink:
			return os.Symlink(h.Linkname, fileName)
		case tar.TypeLink:
			from := strings.TrimPrefix(h.Linkname, "data/"+item.ID+"/")
			return os.Link(filepath.Join(target.change.Stage, filepath.FromSlash(from)), fileName)
		case tar.TypeReg:
			f, err := os.OpenFile(fileName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return err
			}
			_, writeErr := io.Copy(f, data)
			if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
				return err
			}
			return applyEntryMetadata(fileName, h)
		}
		return errors.New("unknown entry")
	})
	if err != nil {
		return nil, err
	}
	for _, t := range targets {
		sort.Slice(t.dirs, func(i, j int) bool { return len(t.dirs[i].name) > len(t.dirs[j].name) })
		for _, directory := range t.dirs {
			if err := applyEntryMetadata(directory.name, &directory.header); err != nil {
				return nil, err
			}
			if err := syncDirectory(directory.name); err != nil {
				return nil, err
			}
		}
		if err := syncDirectory(t.change.Stage); err != nil {
			return nil, err
		}
		if t.change.HadDirectory && rootMetadata[t.change.ID] == nil {
			info, err := os.Stat(t.change.Target)
			if err != nil {
				return nil, err
			}
			if sys, ok := info.Sys().(*syscall.Stat_t); ok {
				if err := os.Chown(t.change.Stage, int(sys.Uid), int(sys.Gid)); err != nil {
					return nil, err
				}
			}
			if err := os.Chmod(t.change.Stage, info.Mode().Perm()); err != nil {
				return nil, err
			}
		}
	}
	for _, o := range plan.Options {
		if t := targets[o.ID]; t != nil && o.Kind == "home" && o.Action != "recover-files" && o.Root == nil {
			if err := os.Chown(t.change.Stage, o.UID, o.GID); err != nil {
				return nil, err
			}
			if err := os.Chmod(t.change.Stage, 0750); err != nil {
				return nil, err
			}
		}
	}
	if progress != nil {
		progress("正在暂停受影响的应用。")
	}
	resume, err = pauseApplications(ctx, stateDir, selectedSources)
	if err != nil {
		return nil, err
	}
	mounts, err = readResetMounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, change := range tx.Changes {
		if _, err := verifyRestoreStorage(ctx, change, mounts); err != nil {
			return nil, err
		}
	}
	if progress != nil {
		progress("正在切换已核验的数据目录。")
	}
	paths = make(map[string]string)
	for i, c := range tx.Changes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !realDirectory(filepath.Dir(c.Target)) || !realDirectory(c.Stage) {
			return nil, errors.New("还原暂存或目标父目录发生变化")
		}
		metadata := rootMetadata[c.ID]
		if c.Target == hostDataPath("/srv") {
			// The target controls access to the shared application directory.
			// Restore archive permissions only for entries below it.
			metadata = &portable.DirectoryMetadata{UID: 0, GID: 0, Mode: 0755}
			if c.HadDirectory {
				var err error
				metadata, err = readDirectoryMetadata(c.Target)
				if err != nil {
					return nil, err
				}
				if metadata.UID != 0 || metadata.Mode&0700 != 0700 || metadata.Mode&0002 != 0 {
					return nil, errors.New("/srv 入口须由 root 管理且其他用户不可写；可以使用业务组或 ACL")
				}
			}
		}
		if metadata != nil {
			if err := applyDirectoryMetadata(c.Stage, metadata); err != nil {
				return nil, err
			}
		}
		if err := syncDirectory(c.Stage); err != nil {
			return nil, err
		}
		if c.HadDirectory && c.Identity != directoryIdentity(c.Target) {
			return nil, errors.New("还原目标已变化，请重新预览确认")
		}
		if !c.HadDirectory {
			if _, err := os.Lstat(c.Target); !errors.Is(err, os.ErrNotExist) {
				return nil, errors.New("target appeared after restore preview")
			}
		}
		tx.Changes[i].Switching = true
		if err := saveTransaction(txPath, tx); err != nil {
			return nil, err
		}
		if c.HadDirectory {
			if err := os.Rename(c.Target, c.Previous); err != nil {
				return nil, err
			}
			paths[c.ID] = c.Previous
		}
		if err := os.Rename(c.Stage, c.Target); err != nil {
			return nil, err
		}
		if err := syncDirectory(filepath.Dir(c.Target)); err != nil {
			return nil, err
		}
		if strings.HasPrefix(c.Target, recovered+"/") {
			paths[c.ID] = c.Target
		}
	}
	tx.Committed = true
	tx.CommittedPaths = paths
	if err := saveTransaction(txPath, tx); err != nil {
		return nil, err
	}
	job.SSDCopies = tx.ssdCopies()
	return paths, nil
}

func reserveRestoreSpace(parent string, digest portable.Digest, allocated map[uint64]uint64) error {
	const transactionReserve = 64 << 20
	info, err := os.Stat(parent)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	var space syscall.Statfs_t
	if !ok || syscall.Statfs(parent, &space) != nil || space.Bsize <= 0 {
		return errors.New("无法确认还原目标的可用空间")
	}
	device := uint64(stat.Dev)
	blockSize := uint64(space.Bsize)
	required := uint64(digest.Bytes) + uint64(digest.Entries)*blockSize
	free := uint64(space.Bavail) * blockSize
	if free < transactionReserve || allocated[device]+required > free-transactionReserve {
		return errors.New("同一文件系统待还原数据合计超出可用空间")
	}
	allocated[device] += required
	return nil
}

func applyDirectoryMetadata(path string, d *portable.DirectoryMetadata) error {
	if err := os.Chown(path, d.UID, d.GID); err != nil {
		return err
	}
	mode := os.FileMode(d.Mode & 0777)
	if d.Mode&02000 != 0 {
		mode |= os.ModeSetgid
	}
	if d.Mode&01000 != 0 {
		mode |= os.ModeSticky
	}
	if err := os.Chmod(path, mode); err != nil {
		return err
	}
	if err := applyBackupACL(path, d.ACL); err != nil {
		return err
	}
	if !d.ModTime.IsZero() {
		return os.Chtimes(path, time.Now(), d.ModTime)
	}
	return nil
}

func applyEntryMetadata(path string, h *tar.Header) error {
	if err := os.Chown(path, h.Uid, h.Gid); err != nil {
		return err
	}
	if err := os.Chmod(path, os.FileMode(h.Mode)&0777); err != nil {
		return err
	}
	if err := applyBackupACL(path, h.Xattrs); err != nil {
		return err
	}
	if !h.ModTime.IsZero() {
		return os.Chtimes(path, time.Now(), h.ModTime)
	}
	return nil
}
