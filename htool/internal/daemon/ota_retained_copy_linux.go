package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
	"golang.org/x/sys/unix"
)

var otaProjectName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$")

const otaCopyRoot = userdataSrv + "/compose"

func copyOTARetainedPath(relative string) bool {
	if !filepath.IsLocal(relative) || filepath.Clean(relative) != relative {
		return false
	}
	for _, root := range []string{"opt/", "srv/", "var/lib/"} {
		if len(relative) > len(root) && strings.HasPrefix(relative, root) {
			return true
		}
	}
	return false
}

func (m *maintenance) startOTARetainedCopy(req otaRuntimeRepairRequest, unlock func()) error {
	adopt := req.Action == "copy-docker-root"
	if adopt {
		req.Source, req.Project = "var/lib/docker", "docker-repair"
	}
	id, err := strconv.ParseUint(req.Deployment, 10, 64)
	if err != nil || strconv.FormatUint(id, 10) != req.Deployment || !copyOTARetainedPath(req.Source) || !otaProjectName.MatchString(req.Project) {
		return errors.New("请输入保留部署编号、受支持的相对应用目录和项目名")
	}
	state, err := otarecovery.ReadRuntimeHold("/", otarecovery.RuntimeHoldPath)
	if !adopt && errors.Is(err, os.ErrNotExist) {
		state, err = otarecovery.ReadRuntimeHold("/", otarecovery.RuntimeCleanupPath)
	}
	if err != nil || !state.Protects(id) {
		return errors.New("源部署不在当前保留记录中")
	}
	if adopt && (state.Reason != "docker-root" || state.DataSource != id) {
		return errors.New("该部署不是已识别的活动 Docker 数据源")
	}
	root := filepath.Join("/run/houzzkit/sysroot/deployments", req.Deployment)
	source := filepath.Join(root, req.Source)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !realDirectory(source) {
		return errors.New("原目录不可用，或包含符号链接")
	}
	mounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil {
		return err
	}
	if err := validateOTACopySource(root, source, mounts); err != nil {
		return err
	}
	if err := os.Mkdir(otaCopyRoot, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if !realDirectory(otaCopyRoot) || validateOTACopyTarget(otaCopyRoot, mounts) != nil {
		return errors.New("目标不在已核对的受管存储")
	}
	dest, kind := filepath.Join(otaCopyRoot, req.Project), "ota-repair-copy"
	if adopt {
		dest, kind = managedDockerRoot, "ota-repair-docker"
		if !realDirectory(dest) || validateOTACopyTarget(dest, mounts) != nil || !otaEmptyDir(dest) {
			return errors.New("受管 Docker 目标目录须位于 eMMC 且为空。目标已有数据时请先手动备份和核对两份数据")
		}
		stopped, err := ssdEnginesStopped(ctx)
		if err != nil || !stopped {
			return errors.New("先停用 Docker 和 containerd")
		}
	} else if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		return errors.New("目标项目已存在，请使用新的项目名")
	}
	jobID, err := randomID()
	if err != nil {
		return err
	}
	job := maintenanceJob{ID: jobID, Kind: kind, State: "running", Detail: "正在提取保留部署中的应用数据",
		Paths: map[string]string{"source": source, "target": dest, "deployment": req.Deployment}}
	if err := m.save(job); err != nil {
		return err
	}
	go m.copyOTARetained(job, root, unlock)
	return nil
}

func validateOTACopySource(root, path string, mounts []resetMount) error {
	if !rooted(path) || !mountedUnder(path, root) {
		return errors.New("源不在保留部署内")
	}
	physical := coveringMount(root, mounts)
	if physical.Target != "/run/houzzkit/sysroot" || physical.Fstype != "ext4" || coveringMount(path, mounts) != physical {
		return errors.New("无法确认旧部署原始数据所在的 ext4")
	}
	for _, mount := range mounts {
		if mountedUnder(mount.Target, path) {
			return errors.New("源目录有独立挂载，请先核对原存储")
		}
	}
	return nil
}

func validateOTACopyTarget(path string, mounts []resetMount) error {
	_, userdata, err := resetFilesystem(mounts)
	if err != nil || userdata.Target != "/userdata" || coveringMount(path, mounts) != userdata {
		return errors.New("目标未位于已核对的 eMMC userdata")
	}
	if slices.ContainsFunc(mounts, func(m resetMount) bool { return mountedUnder(m.Target, path) }) {
		return errors.New("目标包含额外挂载")
	}
	return nil
}

func otaEmptyDir(path string) bool {
	dir, err := os.Open(path)
	if err != nil {
		return false
	}
	defer dir.Close()
	names, err := dir.Readdirnames(1)
	return len(names) == 0 && errors.Is(err, io.EOF)
}

const otaDockerAdoptionPath = sharedIdentityRoot + "/ota-docker-adoption.json"

type otaDockerAdoption struct {
	Source   uint64
	Identity string
}

func otaHasAdoptedDocker(source uint64) bool {
	if err := trustedIdentityRecord(otaDockerAdoptionPath, true); err != nil {
		return false
	}
	raw, err := os.ReadFile(otaDockerAdoptionPath)
	var record otaDockerAdoption
	return err == nil && len(raw) <= 4096 && json.Unmarshal(raw, &record) == nil &&
		record.Source == source && source != 0 && record.Identity != "" && directoryIdentity(managedDockerRoot) == record.Identity
}

func recordDockerAdoption(job maintenanceJob) error {
	id, err := strconv.ParseUint(job.Paths["deployment"], 10, 64)
	identity := job.Paths["verifiedIdentity"]
	if err != nil || id == 0 || identity == "" || job.Paths["target"] != managedDockerRoot ||
		directoryIdentity(managedDockerRoot) != identity {
		return errors.New("无法确认已发布的 Docker 数据副本")
	}
	raw, err := json.Marshal(otaDockerAdoption{Source: id, Identity: identity})
	if err != nil {
		return err
	}
	return atomicWrite(otaDockerAdoptionPath, raw)
}

func (m *maintenance) copyOTARetained(job maintenanceJob, root string, unlock func()) {
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	stage := filepath.Join(otaCopyRoot, ".htool-ota-"+job.ID)
	src, dst := job.Paths["source"], job.Paths["target"]
	err := func() error {
		if err := otaCopyCapacity(ctx, src); err != nil {
			return err
		}
		if err := os.Mkdir(stage, 0700); err != nil {
			return err
		}
		// Copy into an isolated sibling. No change to the retained deployment.
		args := []string{"-aHAXSx", "--numeric-ids", "--", src + "/", stage + "/"}
		if _, err := runSSDRsync(ctx, args...); err != nil {
			return fmt.Errorf("离线复制失败：%w", err)
		}
		verify := append([]string{"--dry-run", "--checksum", "--itemize-changes", "--delete"}, args...)
		raw, err := runSSDRsync(ctx, verify...)
		if err != nil || len(strings.TrimSpace(string(raw))) != 0 {
			return errors.New("副本内容或属性核验未通过")
		}
		mounts, err := readResetMounts(ctx, "--task", "1")
		if err != nil {
			return err
		}
		if !realDirectory(stage) || validateOTACopyTarget(stage, mounts) != nil || validateOTACopySource(root, src, mounts) != nil {
			return errors.New("复制过程中源或目标挂载发生变化")
		}
		if err := ssdCommand(ctx, "", "/usr/bin/sync", "-f", stage); err != nil {
			return err
		}
		job.Paths["verifiedIdentity"] = directoryIdentity(stage)
		if job.Paths["verifiedIdentity"] == "" {
			return errors.New("无法识别已验证的暂存副本")
		}
		job.State = "publishing"
		if err := m.save(job); err != nil {
			return err
		}
		adopt := job.Kind == "ota-repair-docker"
		if adopt {
			stopped, e := ssdEnginesStopped(ctx)
			if e != nil || !stopped || validateOTACopyTarget(dst, mounts) != nil || !realDirectory(dst) || !otaEmptyDir(dst) {
				return errors.New("Docker 运行时或空目标目录发生变化，未切换数据")
			}
			// Rename replaces an empty directory only. Exchange would move
			// a concurrently populated target into our disposable staging path.
			if err := os.Rename(stage, dst); err != nil {
				return fmt.Errorf("无法发布 Docker 副本：%w", err)
			}
		} else if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, dst, unix.RENAME_NOREPLACE); err != nil {
			return err
		}
		if err := errors.Join(syncDirectory(otaCopyRoot), syncDirectory(filepath.Dir(dst))); err != nil {
			return err
		}
		if adopt {
			if err := recordDockerAdoption(job); err != nil {
				return err
			}
			if err := cleanupOTACopyStage(ctx, job.ID); err != nil {
				return err
			}
		}
		return nil
	}()
	job.State, job.Detail = "complete", "副本已保存，请核对项目配置并更新 Compose 路径。旧部署仍受保护。"
	if err != nil {
		job.State, job.Detail = "failed", scrubLog(err.Error())
		if err := cleanupOTACopyStage(ctx, job.ID); err != nil || (job.Kind == "ota-repair-docker" && job.Paths["verifiedIdentity"] != "" && directoryIdentity(dst) == job.Paths["verifiedIdentity"]) {
			job.State, job.Detail = "cleanup-pending", job.Detail+"。暂存目录待清理。"
		}
	}
	if err := m.save(job); err != nil {
		m.logs.add("managed", "warning", job.ID, "无法保存数据提取结果："+scrubLog(err.Error()))
	}
}

func otaCopyCapacity(ctx context.Context, source string) error {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(otaCopyRoot, &fs); err != nil {
		return err
	}
	for _, mode := range []string{"-sxB1", "--inodes"} {
		args := []string{"-s", "-x", mode, "--", source}
		data, err := exec.CommandContext(ctx, "/usr/bin/du", args...).Output()
		values := strings.Fields(string(data))
		if err != nil || len(values) == 0 {
			return errors.New("无法预估应用数据副本的空间")
		}
		count, err := strconv.ParseUint(values[0], 10, 64)
		if err != nil {
			return err
		}
		if mode == "--inodes" && count >= fs.Ffree || mode != "-sxB1" && fs.Ffree == 0 {
			return errors.New("目标存储 inode 不足")
		}
		if mode == "-sxB1" {
			free := fs.Bavail * uint64(fs.Bsize)
			if free <= 16<<20 || count > free-(16<<20) {
				return errors.New("可用空间不足，原数据已保留")
			}
		}
	}
	return nil
}

func cleanupOTACopyStage(ctx context.Context, id string) error {
	if !opaqueID.MatchString(id) {
		return errors.New("无效的迁移任务编号")
	}
	stage := filepath.Join(otaCopyRoot, ".htool-ota-"+id)
	if _, err := os.Lstat(stage); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	mounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil || !realDirectory(stage) || maintenancePathMount(stage, mounts) != nil {
		return errors.New("无法核对待清理的暂存目录")
	}
	if slices.ContainsFunc(mounts, func(mount resetMount) bool { return mountedUnder(mount.Target, stage) }) {
		return errors.New("暂存目录包含独立挂载")
	}
	if err := os.RemoveAll(stage); err != nil {
		return err
	}
	return syncDirectory(otaCopyRoot)
}

func (m *maintenance) recoverOTACopy(job maintenanceJob) error {
	if (job.Kind != "ota-repair-copy" && job.Kind != "ota-repair-docker") || (job.State != "running" && job.State != "publishing" && job.State != "cleanup-pending") {
		return nil
	}
	job.State, job.Detail = "interrupted", "设备或服务中断，原部署仍保留。请核对目标项目后重试。"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := cleanupOTACopyStage(ctx, job.ID); err != nil {
		job.State, job.Detail = "cleanup-pending", "暂存目录待清理，请重试清理。"
	} else if target := job.Paths["target"]; job.Paths["verifiedIdentity"] != "" && realDirectory(target) && directoryIdentity(target) == job.Paths["verifiedIdentity"] {
		if job.Kind == "ota-repair-docker" {
			if err := recordDockerAdoption(job); err != nil {
				job.State, job.Detail = "cleanup-pending", "Docker 副本已发布，恢复凭证待写入。"
				return m.save(job)
			}
		}
		job.State, job.Detail = "complete", "已发现发布后的副本，请核对服务配置。原部署仍保留。"
	}
	return m.save(job)
}
