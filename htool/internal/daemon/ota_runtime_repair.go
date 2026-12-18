package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const otaRuntimeRepairURL = otaDockerPlanURL + "/operate"

type otaRuntimeRepairRequest struct {
	Action     string `json:"action"`
	Deployment string `json:"deployment"`
	Revision   string `json:"revision"`
	Source     string `json:"source"`
	Project    string `json:"project"`
}

func (m *maintenance) operateOTARuntimeRepair(w http.ResponseWriter, r *http.Request) {
	if !usesUserdataProfile() {
		maintenanceError(w, errors.New("当前固件未使用受管 userdata"))
		return
	}
	var req otaRuntimeRepairRequest
	if !readJSON(w, r, &req) {
		return
	}
	if req.Action == "cleanup" {
		if err := m.queueOTARuntimeCleanup(req.Deployment, req.Revision); err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, result{State: "queued"})
		return
	}
	unlock, err := m.lockData()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	if pendingOTAOrRestore(m.dir) {
		unlock()
		maintenanceError(w, errMaintenanceBusy)
		return
	}
	if req.Action == "copy-project" || req.Action == "copy-docker-root" {
		if err := m.startOTARetainedCopy(req, unlock); err != nil {
			unlock()
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, result{State: "queued"})
		return
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 24*time.Second)
	defer cancel()
	switch req.Action {
	case "repair-config":
		err = m.repairLiveDockerDefaults(ctx)
	case "resume-runtime", "resume-recreated":
		err = resumeOTARepairRuntime(ctx, req.Deployment, req.Action == "resume-recreated")
	case "cleanup-copy":
		var job maintenanceJob
		if opaqueID.MatchString(req.Project) {
			data, readErr := os.ReadFile(filepath.Join(m.dir, "jobs", req.Project+".json"))
			if readErr == nil {
				_ = json.Unmarshal(data, &job)
			}
		}
		if job.ID != req.Project || (job.Kind != "ota-repair-copy" && job.Kind != "ota-repair-docker") || job.State != "cleanup-pending" {
			err = errors.New("该修复任务没有可重试的暂存清理")
		} else {
			err = m.recoverOTACopy(job)
		}
	case "register-ssd-apps":
		err = registerOTAAppsSSD(ctx)
	case "resume-cleanup-apps":
		var pending bool
		pending, err = queueCleanupDockerRecovery(m.dir)
		if err == nil && !pending {
			err = errors.New("没有待恢复的旧部署清理任务，请刷新")
		}
	default:
		err = errors.New("未知的修复动作")
	}
	if err != nil {
		m.logs.add("managed", "warning", "ota-runtime-repair", scrubLog(err.Error()))
		maintenanceError(w, err)
		return
	}
	m.logs.add("managed", "info", "ota-runtime-repair", req.Action+" 已完成")
	maintenanceJSON(w, result{State: "complete"})
}

func (m *maintenance) queueOTARuntimeCleanup(deployment, revision string) error {
	unlock, err := m.lockData()
	if err != nil {
		return err
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	if pendingOTAOrRestore(m.dir) {
		return errMaintenanceBusy
	}
	state, err := otarecovery.ReadRuntimeHold("/", otarecovery.RuntimeCleanupPath)
	if err != nil || !state.Recovered || strconv.FormatUint(state.Deployment, 10) != deployment ||
		state.CleanupRevision() != revision {
		return errors.New("旧部署清理计划已变化，请刷新后重试")
	}
	jobs, err := m.jobs()
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if job.Kind == "ota-repair-prune" && job.State == "running" {
			return errMaintenanceBusy
		}
	}
	id, err := randomID()
	if err != nil {
		return err
	}
	job := maintenanceJob{ID: id, Kind: "ota-repair-prune", State: "running", Detail: "正在核对并清理旧部署。"}
	if err := m.save(job); err != nil {
		return err
	}
	// The child validates the plan and takes the device-wide maintenance lock.
	// Release our copy before starting it.
	unlock()
	unlock = nil
	go func() {
		out, err := exec.Command(otaTool, "prune-runtime-repair", "-deployment", deployment, "-revision", revision).CombinedOutput()
		if err != nil {
			detail := strings.TrimSpace(string(out))
			if detail == "" {
				detail = err.Error()
			}
			// Also covers a worker killed before its deferred start request.
			if _, resumeErr := queueCleanupDockerRecovery(m.dir); resumeErr != nil {
				detail += "。Docker 恢复待重试：" + resumeErr.Error()
			}
			job.State, job.Detail = "failed", "旧部署清理未完整收尾："+scrubLog(detail)
		} else {
			job.State, job.Detail = "complete", "旧部署已清理，Docker 应用恢复已排队。"
		}
		if err := m.save(job); err != nil {
			m.logs.add("managed", "warning", job.ID, "无法保存旧部署清理结果："+scrubLog(err.Error()))
		}
	}()
	return nil
}

const otaDockerValidationName = "ota-docker-validate.json"

func (m *maintenance) repairLiveDockerDefaults(ctx context.Context) error {
	if err := verifyLiveDockerConfigSource(ctx); err != nil {
		return err
	}
	if err := checkOTARuntimeStorage(ctx); err != nil {
		return err
	}
	root, err := docker(ctx, "info", "--format", "{{.DockerRootDir}}")
	if err != nil || strings.TrimSpace(string(root)) != managedDockerRoot {
		return errors.New("实际 Docker 数据目录不符合固件规则，请先迁移活动数据")
	}
	const path = "/etc/" + dockerDaemonSettings
	current, err := readDockerOTASettings(path)
	if err != nil {
		return err
	}
	before, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// Protect against config changes outside the maintenance lock.
	var snapshot map[string]any
	if json.Unmarshal(before, &snapshot) != nil || !dockerSnapshotsEqual(current, snapshot) {
		return errors.New("Docker 配置已变更，请重新检查")
	}
	base, err := readDockerOTASettings("/etc/" + otaDockerDefaults)
	if err != nil {
		return err
	}
	_, repair, err := planDockerSettings(base, current)
	if err != nil {
		return err
	}
	if len(repair) == 0 {
		return nil
	}
	for _, key := range repair {
		if key == "log-opts" && dockerLogDriver(base) == "json-file" {
			baseOptions, err := dockerLoggingOptions(base)
			if err != nil {
				return err
			}
			currentOptions, err := dockerLoggingOptions(current)
			if err != nil {
				return err
			}
			options := make(map[string]any)
			maps.Copy(options, baseOptions)
			maps.Copy(options, currentOptions)
			current[key] = options
		} else {
			current[key] = base[key]
		}
	}
	raw, err := json.MarshalIndent(current, "", "  ")
	if err != nil {
		return err
	}
	staged := filepath.Join(m.dir, otaDockerValidationName)
	if err := atomicWrite(staged, raw); err != nil {
		return err
	}
	defer os.Remove(staged)
	if err := exec.CommandContext(ctx, "/usr/bin/dockerd", "--validate", "--config-file="+staged).Run(); err != nil {
		return errors.New("修复后的 Docker 配置未通过校验")
	}
	latest, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, latest) {
		return errors.New("Docker 配置已改变，请重新检查")
	}
	if err := atomicWrite(filepath.Join(sharedIdentityRoot, "docker-settings-before-repair.json"), before); err != nil {
		return err
	}
	return atomicWrite(path, append(raw, '\n'))
}

func dockerSnapshotsEqual(a, b map[string]any) bool {
	// Parsed JSON contains only standard JSON types. Marshaling sorts keys.
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return bytes.Equal(left, right)
}

func checkOTARuntimeStorage(ctx context.Context) error {
	mounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil {
		return err
	}
	_, userdata, err := resetFilesystem(mounts)
	if err != nil || userdata.Target != "/userdata" {
		return errors.New("无法确认受管 userdata")
	}
	ssd, err := activeSSDMounts(mounts)
	if err != nil {
		return err
	}
	if _, err := otaAppsSSDMount(ctx, mounts); err != nil {
		return err
	}
	for _, component := range ssdStoreNames {
		if err := verifyOTADockerPath(ssdStorePath(component), true, false, userdata, mounts, ssd...); err != nil {
			return fmt.Errorf("%s 存储无法核对：%w", component, err)
		}
	}
	return ssdRuntimeAllowed()
}

func resumeOTARepairRuntime(ctx context.Context, value string, recreated bool) error {
	id, err := strconv.ParseUint(value, 10, 64)
	if err != nil || id == 0 || strconv.FormatUint(id, 10) != value {
		return errors.New("部署编号无效")
	}
	state, err := otarecovery.ReadRuntimeHold("/", otarecovery.RuntimeHoldPath)
	alreadyReleased := errors.Is(err, os.ErrNotExist)
	if alreadyReleased {
		state, err = otarecovery.ReadRuntimeHold("/", otarecovery.RuntimeCleanupPath)
	}
	if err != nil || state.Deployment != id {
		return errors.New("恢复计划已变化，请刷新")
	}
	if alreadyReleased && state.Recovered {
		return nil
	}
	if recreated && !alreadyReleased {
		return errors.New("请先执行容器恢复，核对原有容器后再确认重建")
	}
	if err := checkOTARuntimeStorage(ctx); err != nil {
		return err
	}
	if _, err := dockerOTAChanges("/etc"); err != nil {
		return err
	}
	if err := exec.CommandContext(ctx, "/usr/bin/dockerd", "--validate", "--config-file=/etc/docker/daemon.json").Run(); err != nil {
		return errors.New("Docker 配置未通过校验")
	}
	if err := exec.CommandContext(ctx, otaTool, "runtime-allowed").Run(); err != nil {
		return errors.New("请等待固件确认当前部署")
	}
	if state.Reason == "docker-root" && !otaHasAdoptedDocker(state.DataSource) {
		return errors.New("必须先核验并接入保留部署中的活动 Docker 数据")
	}
	if !alreadyReleased {
		if _, err := os.Lstat(otarecovery.RuntimeCleanupPath); !errors.Is(err, os.ErrNotExist) {
			return errors.New("已存在待清理的恢复记录")
		}
		if err := os.Rename(otarecovery.RuntimeHoldPath, otarecovery.RuntimeCleanupPath); err != nil {
			return err
		}
		if err := syncDirectory(filepath.Dir(otarecovery.RuntimeHoldPath)); err != nil {
			return err
		}
	}
	if err := exec.CommandContext(ctx, "/usr/bin/systemctl", "start", "containerd.service", "docker.socket", "docker.service").Run(); err != nil {
		return errors.New("启动容器服务失败，旧部署仍保留，可以重试")
	}
	if err := verifyOTARuntime(ctx); err != nil {
		return fmt.Errorf("容器运行时尚未通过核对，旧部署继续保留：%w", err)
	}
	if resetPending(panelRootMarker) {
		_ = exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-block", "start", "htool-ota-panel.service").Run()
	}
	if len(state.Running) > 0 {
		active, err := docker(ctx, "ps", "-aq", "--no-trunc")
		if err != nil {
			return errors.New("容器服务已请求恢复，无法核对先前容器")
		}
		available := strings.Fields(string(active))
		missing := false
		for _, id := range state.Running {
			if !slices.Contains(available, id) {
				missing = true
				continue
			}
			if _, err := docker(ctx, "start", id); err != nil {
				return fmt.Errorf("容器 %.12s 未能恢复：%w", id, err)
			}
		}
		if missing && !recreated {
			return errors.New("部分原容器 ID 已不存在。若已在容器管理工具中重建并核对数据，可刷新计划后确认重建")
		}
	}
	state.Recovered = true
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err := atomicWrite(otarecovery.RuntimeCleanupPath, raw); err != nil {
		return err
	}
	_ = exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-block", "start", "htool-ssd-resume.service").Run()
	return nil
}

func verifyOTARuntime(ctx context.Context) error {
	return verifyOTARuntimeReferences(ctx, false, nil)
}

func verifyOTARuntimeReferences(ctx context.Context, projects bool, record func(string) error) error {
	// Check the daemon before using the Docker CLI. A stopped daemon may
	// still have saved container references, and its socket can restart it.
	if err := verifyLiveDockerConfigSource(ctx); err != nil {
		return err
	}
	if err := checkOTARuntimeStorage(ctx); err != nil {
		return err
	}
	root, err := docker(ctx, "info", "--format", "{{.DockerRootDir}}")
	if err != nil || strings.TrimSpace(string(root)) != managedDockerRoot || containerdRoot(ctx) != "/userdata/containerd" {
		return errors.New("Docker 或 containerd 未使用预期的受管数据目录")
	}
	return checkDockerOTAReferences(ctx, projects, record)
}

func verifyLiveDockerConfigSource(ctx context.Context) error {
	proc := runningServiceProcess(ctx, "docker.service", "dockerd")
	if proc == "" {
		return errors.New("Docker 已暂停或尚未运行，请先核对活动数据目录")
	}
	cmd, err := os.ReadFile(filepath.Join(proc, "cmdline"))
	if err != nil {
		return errors.New("无法核对 Docker 的实际启动参数")
	}
	for _, arg := range strings.Split(strings.TrimRight(string(cmd), "\x00"), "\x00")[1:] {
		flag, _, _ := strings.Cut(arg, "=")
		switch flag {
		case "--config-file", "--data-root", "-g", "--log-driver", "--log-opt":
			return errors.New("Docker 启动参数覆盖固件受管配置，请先移除覆盖")
		}
		if strings.HasPrefix(arg, "-g") {
			return errors.New("Docker 启动参数覆盖固件数据目录")
		}
	}
	return nil
}
