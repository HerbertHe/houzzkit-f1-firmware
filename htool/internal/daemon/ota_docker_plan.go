package daemon

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const otaDockerPlanURL = "/api/v1/firmware/ota/repair-plan"
const maxOTADataRows = 300

type otaDockerData struct {
	Name   string `json:"name"`
	Path   string `json:"path,omitempty"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

type otaDockerRepairPlan struct {
	DockerRoot        string           `json:"dockerRoot,omitempty"`
	ContainerdRoot    string           `json:"containerdRoot,omitempty"`
	CandidateDefaults []string         `json:"candidateDefaults,omitempty"`
	RuntimeHold       *otaRuntimeView  `json:"runtimeHold,omitempty"`
	RuntimeCleanup    *otaRuntimeView  `json:"runtimeCleanup,omitempty"`
	DockerResume      bool             `json:"dockerResume,omitempty"`
	CopyJobs          []maintenanceJob `json:"copyJobs,omitempty"`
	Items             []otaDockerData  `json:"items"`
	ReviewCount       int              `json:"reviewCount"`
	Truncated         bool             `json:"truncated"`
}

func (p *otaDockerRepairPlan) add(item otaDockerData) {
	if item.State == "review" || item.State == "manual" {
		p.ReviewCount++
	}
	if len(p.Items) >= maxOTADataRows {
		p.Truncated = true
		// Preserve findings in preference to verified inventory rows.
		if item.State == "review" || item.State == "manual" {
			for i := len(p.Items) - 1; i >= 0; i-- {
				if p.Items[i].State != "review" && p.Items[i].State != "manual" {
					p.Items[i] = item
					break
				}
			}
		}
		return
	}
	p.Items = append(p.Items, item)
}

func (m *maintenance) serveOTADockerRepairPlan(w http.ResponseWriter, r *http.Request) {
	if !usesUserdataProfile() {
		maintenanceError(w, errors.New("当前固件未使用受管 userdata"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 17*time.Second)
	defer cancel()
	plan := otaDockerRepairPlan{Items: []otaDockerData{}}

	dockerRunning := runningServiceProcess(ctx, "docker.service", "dockerd") != ""
	if dockerRunning {
		root, err := docker(ctx, "info", "--format", "{{.DockerRootDir}}")
		if err == nil {
			plan.DockerRoot = strings.TrimSpace(string(root))
		}
	}
	plan.ContainerdRoot = containerdRoot(ctx)
	if plan.DockerRoot != managedDockerRoot {
		plan.add(otaDockerData{Name: "Docker 实际数据目录", Path: plan.DockerRoot, State: "review",
			Detail: "请核对 Docker 服务和活动数据副本，并通过受管迁移或 Docker 救援恢复数据目录"})
	}
	if plan.ContainerdRoot != "/userdata/containerd" {
		plan.add(otaDockerData{Name: "containerd 实际数据目录", Path: plan.ContainerdRoot, State: "review",
			Detail: "尚未确认使用固件管理的 containerd 目录，请核对服务和 SSD 挂载"})
	}
	if _, repairs, err := planDockerOTASettings("/etc"); err != nil {
		plan.add(otaDockerData{Name: "Docker 配置", Path: "/etc/docker/daemon.json", State: "review", Detail: err.Error()})
	} else if plan.DockerRoot == managedDockerRoot {
		if err := verifyLiveDockerConfigSource(ctx); err != nil {
			plan.add(otaDockerData{Name: "Docker 实际启动配置", State: "review", Detail: err.Error()})
		} else {
			plan.CandidateDefaults = repairs
		}
	}

	panel, _ := inspectOTAPanel("/")
	if panel.State != "absent" {
		state := "supported"
		if panel.State != "supported" {
			state = "manual"
		}
		plan.add(otaDockerData{Name: "1Panel 面板数据", Path: "/opt/1panel", State: state, Detail: panel.Detail})
	}
	if err := inspectDockerOTAMounts(ctx, true, dockerRunning, plan.add); err != nil {
		plan.add(otaDockerData{Name: "容器与存储盘点", State: "review", Detail: err.Error()})
	}
	if state, err := otarecovery.ReadRuntimeHold("/", otarecovery.RuntimeHoldPath); err == nil {
		plan.RuntimeHold = runtimeView(state)
	}
	if state, err := otarecovery.ReadRuntimeHold("/", otarecovery.RuntimeCleanupPath); err == nil {
		plan.RuntimeCleanup = runtimeView(state)
	}
	if state, err := readPausedRuntime(m.dir); err == nil {
		plan.DockerResume = state.RestartDocker
	}
	if jobs, err := m.jobs(); err == nil {
		for _, job := range jobs {
			if strings.HasPrefix(job.Kind, "ota-repair-") &&
				(len(plan.CopyJobs) < 10 || job.State == "cleanup-pending" || job.State == "running" || job.State == "publishing") {
				plan.CopyJobs = append(plan.CopyJobs, job)
			}
		}
	}
	maintenanceJSON(w, plan)
}

type otaRuntimeView struct {
	Deployment string   `json:"deployment"`
	DataSource string   `json:"dataSource,omitempty"`
	Retained   []string `json:"retained"`
	Reason     string   `json:"reason"`
	Manual     bool     `json:"manual"`
	Recovered  bool     `json:"recovered"`
	Revision   string   `json:"revision"`
}

func runtimeView(state otarecovery.RuntimeHold) *otaRuntimeView {
	view := &otaRuntimeView{Deployment: strconv.FormatUint(state.Deployment, 10), Reason: state.Reason,
		Manual: state.Manual, Recovered: state.Recovered, Revision: state.CleanupRevision()}
	if state.DataSource != 0 {
		view.DataSource = strconv.FormatUint(state.DataSource, 10)
	}
	for _, seq := range state.Retained {
		view.Retained = append(view.Retained, strconv.FormatUint(seq, 10))
	}
	return view
}
