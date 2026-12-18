package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

var errMaintenanceBusy = errors.New("设备正在执行另一项数据维护操作")

type maintenanceJob struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind"`
	State     string            `json:"state"`
	Updated   time.Time         `json:"updated"`
	Detail    string            `json:"detail,omitempty"`
	Paths     map[string]string `json:"paths,omitempty"`
	SSDCopies map[string]string `json:"ssdCopies,omitempty"`
}

type maintenanceGrant struct {
	owner, kind, profile, job, revision string
	filter                              logFilter
	cutoff, expires                     time.Time
}

type maintenance struct {
	dir                string
	logs               maintenanceLogs
	mu                 sync.Mutex
	grants             map[string]maintenanceGrant
	otaDownload        string
	otaDownloadStarted time.Time
	otaOperationPhase  string
	otaDownloadFailure otarecovery.Progress
	ssdWorking         bool
	restoreActive      bool
}

func newMaintenance(dir string) (*maintenance, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("maintenance state directory must be private")
	}
	for _, child := range []string{"jobs", "uploads"} {
		if err := os.MkdirAll(filepath.Join(dir, child), 0700); err != nil {
			return nil, err
		}
	}
	logDir := filepath.Join(dir, "logs")
	if dir == maintenanceDir && usesUserdataProfile() {
		logDir = userdataLogs + "/maintenance"
	} else if err := os.MkdirAll(logDir, 0700); err != nil {
		return nil, err
	}
	return &maintenance{dir: dir, logs: maintenanceLogs{dir: logDir}, grants: make(map[string]maintenanceGrant)}, nil
}

func (m *maintenance) lock() (func(), error) {
	file, err := os.OpenFile(filepath.Join(m.dir, "maintenance.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errMaintenanceBusy
		}
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}

func (m *maintenance) lockData() (func(), error) {
	unlock, err := m.lock()
	if err != nil {
		return nil, err
	}
	if resetPending(filepath.Join(m.dir, resetFile)) {
		unlock()
		return nil, errors.New("正在恢复出厂，请等待重启完成")
	}
	return unlock, nil
}

func (m *maintenance) save(job maintenanceJob) error {
	job.Updated = time.Now().UTC()
	data, err := json.Marshal(job)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(m.dir, "jobs", job.ID+".json"), data)
}

func (m *maintenance) jobs() ([]maintenanceJob, error) {
	files, err := os.ReadDir(filepath.Join(m.dir, "jobs"))
	if err != nil {
		return nil, err
	}
	jobs := make([]maintenanceJob, 0)
	for _, file := range files {
		if file.Type().IsRegular() && strings.HasSuffix(file.Name(), ".json") {
			b, err := os.ReadFile(filepath.Join(m.dir, "jobs", file.Name()))
			var job maintenanceJob
			if err == nil && json.Unmarshal(b, &job) == nil && opaqueID.MatchString(job.ID) && file.Name() == job.ID+".json" {
				jobs = append(jobs, job)
			}
		}
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].Updated.After(jobs[j].Updated) })
	return jobs, nil
}

func (m *maintenance) recover() error {
	if err := recoverTransaction(m.restoreJournal()); err != nil {
		return err
	}
	return m.recoverJobs()
}

func (m *maintenance) recoverJobs() error {
	if err := os.Remove(filepath.Join(m.dir, otaDockerValidationName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	jobs, err := m.jobs()
	if err != nil {
		return err
	}
	uploads, err := m.reconcileUploads(jobs)
	if err != nil {
		return err
	}
	tx, err := readTransaction(m.restoreJournal())
	if errors.Is(err, os.ErrNotExist) {
		changed, err := m.reconcileRecoveredFiles(jobs)
		if err != nil {
			return err
		}
		if changed {
			jobs, err = m.jobs()
			if err != nil {
				return err
			}
		}
	}
	for i, job := range jobs {
		if uploads[job.ID] || job.Kind == "restore" && job.ID == tx.ID {
			continue
		}
		if (job.Kind == "ota-repair-copy" || job.Kind == "ota-repair-docker") && (job.State == "cleanup-pending" || job.State == "running" || job.State == "publishing") {
			if err := m.recoverOTACopy(job); err != nil {
				return err
			}
			continue
		}
		switch job.State {
		case "running", "transferring", "queued":
			if job.Kind == "ota-repair-prune" {
				job.State, job.Detail = "interrupted", "旧部署清理中断。请刷新保留记录并核对容器服务后重试。"
				if err := m.save(job); err != nil {
					return err
				}
				continue
			}
			if job.Kind == "storage-format" {
				job.State, job.Detail = "interrupted", job.Detail+"。格式化中断，请检查磁盘并重新预览。"
				if err := m.save(job); err != nil {
					return err
				}
				continue
			}
			if job.Kind == "ssd-setup" || job.Kind == "ssd-migration" {
				job.State, job.Detail = "interrupted", "SSD 操作中断，请在 SSD 管理页核对状态后继续。"
				if err := m.save(job); err != nil {
					return err
				}
				continue
			}
			job.State, job.Detail = "interrupted", "设备或服务中断。已检查还原事务，请核对当前数据后再重新预览。"
			if err := m.save(job); err != nil {
				return err
			}
		default:
			if i >= 50 && time.Since(job.Updated) > 24*time.Hour && !m.hasRestoreOutput(job) {
				if job.Kind == "upload" {
					archive := filepath.Join(m.dir, "uploads", job.ID+".tar.gz")
					if err := os.Remove(archive); err != nil && !errors.Is(err, os.ErrNotExist) {
						log.Printf("maintenance: prune upload %s: %v", job.ID, err)
						continue
					}
					if err := syncDirectory(filepath.Dir(archive)); err != nil {
						log.Printf("maintenance: sync pruned upload %s: %v", job.ID, err)
						continue
					}
				}
				if err := os.Remove(filepath.Join(m.dir, "jobs", job.ID+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
					log.Printf("maintenance: prune job %s: %v", job.ID, err)
				}
			}
		}
	}
	return nil
}

func (m *maintenance) newGrant(g maintenanceGrant) (string, error) {
	key, err := randomID()
	if err != nil {
		return "", err
	}
	g.expires = time.Now().Add(5 * time.Minute)
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, old := range m.grants {
		if !old.expires.After(time.Now()) {
			delete(m.grants, key)
		}
	}
	if len(m.grants) >= 64 {
		return "", errors.New("too many pending operations")
	}
	m.grants[key] = g
	return key, nil
}

func (m *maintenance) useGrant(key, kind, owner string) (maintenanceGrant, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.grants[key]
	if !ok || g.kind != kind || g.owner != owner || !g.expires.After(time.Now()) {
		return g, false
	}
	delete(m.grants, key)
	return g, true
}

func maintenanceJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func maintenanceError(w http.ResponseWriter, err error) {
	code := http.StatusBadRequest
	if errors.Is(err, errMaintenanceBusy) {
		code = http.StatusConflict
	}
	writeResult(w, result{Code: code, Error: scrubLog(err.Error())})
}

func readLogFilter(r *http.Request) (logFilter, error) {
	values := r.URL.Query()
	f := logFilter{Source: values.Get("source"), Level: values.Get("level"), Task: values.Get("task"), Boot: values.Get("boot")}
	var err error
	if s := values.Get("start"); s != "" {
		f.Start, err = time.Parse(time.RFC3339, s)
		if err != nil {
			return f, err
		}
	}
	if s := values.Get("end"); s != "" {
		f.End, err = time.Parse(time.RFC3339, s)
		if err != nil {
			return f, err
		}
	}
	if s := values.Get("offset"); s != "" {
		f.Offset, err = strconv.Atoi(s)
		if err != nil || f.Offset < 0 {
			return f, errors.New("invalid log offset")
		}
	}
	return f, nil
}

func (m *maintenance) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	owner := r.Header.Get("X-Htool-Owner")
	if len(owner) != 64 {
		writeResult(w, result{Code: 403, Error: "无效的本地管理员会话"})
		return
	}
	if resetPending(filepath.Join(m.dir, resetFile)) {
		maintenanceError(w, errors.New("正在恢复出厂，请等待重启完成"))
		return
	}
	if r.Method == http.MethodPost && r.URL.Path != mcpURL+"/operate" &&
		!strings.HasPrefix(r.URL.Path, "/api/v1/firmware/ota/") &&
		resetPending("/userdata/.houzzkit-ota-control/task.json") {
		maintenanceError(w, errors.New("固件更新正在处理，请等待更新确认或恢复完成"))
		return
	}
	switch r.URL.Path {
	case mcpURL, mcpURL + "/operate":
		m.handleMCP(w, r, owner)
	case ssdMigrationURL, ssdMigrationURL + "/operate":
		m.handleSSDMigration(w, r, owner)
	case storageFormatURL, storageFormatURL + "/operate":
		m.formatStorage(w, r, owner)
	case ssdSetupURL:
		m.setupSSD(w, r)
	case ssdInventoryURL:
		m.serveSSDInventory(w, r)
	case "/api/v1/storage/removable", "/api/v1/storage/removable/operate":
		m.removable(w, r)
	case "/api/v1/network", "/api/v1/network/scan", "/api/v1/network/configure":
		m.wifi(w, r)
	case panelConfigPath:
		servePanelConfig(w, r)
	case homeAssistantStatusPath:
		serveHomeAssistantStatus(w, r)
	case otaRuntimeRepairURL:
		m.operateOTARuntimeRepair(w, r)
	case otaDockerPlanURL:
		m.serveOTADockerRepairPlan(w, r)
	case otaProgressURL:
		m.firmwareProgress(w, r)
	case "/api/v1/firmware/ota", "/api/v1/firmware/ota/preflight", "/api/v1/firmware/ota/stage", "/api/v1/firmware/ota/install", "/api/v1/firmware/ota/discard", "/api/v1/firmware/ota/retry-panel", "/api/v1/firmware/ota/proxy":
		m.firmwareOTA(w, r)
	case "/api/v1/storage/reset-preview", "/api/v1/storage/reset":
		m.factoryReset(w, r, owner)
	case cleanupInventoryURL:
		m.serveCleanupInventory(w, r)
	case "/api/v1/storage/usage":
		serveDirectoryStorageUsage(w, r)
	case "/api/v1/storage/inventory":
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		manifest, _, err := backupInventory(ctx, r.URL.Query().Get("profile"))
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, manifest)
	case "/api/v1/containers", "/api/v1/containers/logs":
		m.containers(w, r)
	case "/api/v1/storage/tasks":
		jobs, err := m.jobs()
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, m.visibleTasks(jobs))
	case "/api/v1/storage/export":
		profile := r.URL.Query().Get("profile")
		if profile != "full" && profile != "config" {
			maintenanceError(w, errors.New("请选择备份范围"))
			return
		}
		key, err := m.newGrant(maintenanceGrant{kind: "backup", owner: owner, profile: profile})
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, map[string]string{"download": "/api/v1/storage/download?key=" + key})
	case "/api/v1/storage/download":
		m.download(w, r, "backup", owner)
	case "/api/v1/storage/upload":
		m.upload(w, r)
	case "/api/v1/storage/plan":
		_, f, report, err := m.openUpload(r.URL.Query().Get("id"))
		if err != nil {
			maintenanceError(w, err)
			return
		}
		defer f.Close()
		plan := findRestorePlan(r.Context(), report)
		key, err := m.newGrant(maintenanceGrant{owner: owner, kind: "restore", job: r.URL.Query().Get("id"), revision: plan.revision()})
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, struct {
			restorePlan
			Confirmation string `json:"confirmation"`
		}{plan, key})
	case "/api/v1/storage/restore":
		m.startRestore(w, r, owner)
	case retryRestoreURL:
		m.retryRestore(w, r)
	case "/api/v1/storage/cleanup-preview", "/api/v1/storage/cleanup":
		m.cleanupRestoreCopies(w, r, owner)
	case "/api/v1/storage/discard":
		id := r.URL.Query().Get("id")
		if !opaqueID.MatchString(id) {
			maintenanceError(w, errors.New("无效的归档编号"))
			return
		}
		unlock, err := m.lockData()
		if err != nil {
			maintenanceError(w, err)
			return
		}
		defer unlock()
		if err := m.discardUpload(id); err != nil {
			maintenanceError(w, err)
			return
		}
		m.logs.add("audit", "info", id, "已删除设备暂存的上传归档")
		maintenanceJSON(w, map[string]string{"state": "discarded"})

	case "/api/v1/logs":
		f, err := readLogFilter(r)
		if err != nil {
			maintenanceError(w, err)
			return
		}
		page, err := m.logs.query(r.Context(), f)
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, page)
	case "/api/v1/logs/export":
		f, err := readLogFilter(r)
		if err != nil {
			maintenanceError(w, err)
			return
		}
		key, err := m.newGrant(maintenanceGrant{kind: "logs", owner: owner, filter: f})
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, map[string]string{"download": "/api/v1/logs/download?key=" + key})
	case "/api/v1/logs/download":
		m.download(w, r, "logs", owner)
	case "/api/v1/logs/clear-preview":
		cutoff := time.Now().UTC()
		count, size, err := m.logs.clear(cutoff, true)
		if err != nil {
			maintenanceError(w, err)
			return
		}
		key, err := m.newGrant(maintenanceGrant{kind: "clear", owner: owner, cutoff: cutoff})
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, map[string]any{"key": key, "count": count, "bytes": size, "until": cutoff})
	case "/api/v1/logs/clear":
		g, ok := m.useGrant(r.URL.Query().Get("key"), "clear", owner)
		if !ok {
			maintenanceError(w, errors.New("清除预览已过期，请重新预览"))
			return
		}
		count, size, err := m.logs.clear(g.cutoff, false)
		if err != nil {
			maintenanceError(w, err)
			return
		}
		m.logs.add("audit", "info", "", fmt.Sprintf("清除了 %d 条受管日志", count))
		maintenanceJSON(w, map[string]any{"count": count, "bytes": size})
	default:
		http.NotFound(w, r)
	}
}

func (m *maintenance) download(w http.ResponseWriter, r *http.Request, kind, owner string) {
	g, ok := m.useGrant(r.URL.Query().Get("key"), kind, owner)
	if !ok {
		maintenanceError(w, errors.New("下载授权已过期，请重新申请"))
		return
	}
	var job maintenanceJob
	var manifest portable.Manifest
	var sources []backupSource
	var snapshot *otarecovery.DockerReferences
	var err error
	if kind == "backup" {
		unlock, err := m.lockData()
		if err != nil {
			maintenanceError(w, err)
			return
		}
		defer unlock()
		if resetPending(m.restoreJournal()) {
			maintenanceError(w, errRestorePending)
			return
		}
		snapshot, err = prepareBackupDocker(r.Context(), m.dir)
		if err != nil {
			maintenanceError(w, err)
			return
		}
		manifest, sources, err = backupInventory(r.Context(), g.profile)
		if err != nil {
			maintenanceError(w, err)
			return
		}
		id, err := randomID()
		if err != nil {
			maintenanceError(w, err)
			return
		}
		job = maintenanceJob{ID: id, Kind: "backup", State: "transferring", Detail: "正在生成并下载归档。"}
		if err := m.save(job); err != nil {
			maintenanceError(w, err)
			return
		}
	} else {
		manifest, sources, err = m.logs.archive(r.Context(), g.filter)
		if err != nil {
			maintenanceError(w, err)
			return
		}
	}
	name := "htool-" + kind + "-" + time.Now().Format("2006-01-02_150405") + ".tar.gz"
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", "attachment; filename="+name)
	partial, archiveErr, resumeErr := writeBackup(r.Context(), m.dir, w, manifest, sources, snapshot)
	if job.ID != "" {
		job.State, job.Detail = "complete", "设备已输出归档，请在电脑核验完整性。"
		if partial {
			job.State, job.Detail = "partial", "部分特殊文件或链接未采集，请核对归档报告。"
		}
		for _, item := range manifest.Items {
			if item.Status == "unavailable" {
				job.State, job.Detail = "partial", "部分数据无法采集，请查看归档清单。"
				break
			}
		}
		if archiveErr != nil {
			job.State, job.Detail = "failed", scrubLog(archiveErr.Error())
		}
		if resumeErr != nil {
			if job.State == "complete" {
				job.State = "backup-warning"
			}
			job.Detail += " 应用恢复失败：" + scrubLog(resumeErr.Error())
		}
		_ = m.save(job)
		m.logs.add("managed", "info", job.ID, job.Detail)
	} else if archiveErr == nil {
		m.logs.add("audit", "info", "", "已导出诊断日志")
	}
	if archiveErr != nil {
		// Once streaming has started, closing it signals a truncated archive to the client.
		panic(http.ErrAbortHandler)
	}
}

func (m *maintenance) upload(w http.ResponseWriter, r *http.Request) {
	unlock, err := m.lockData()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	defer unlock()
	if r.ContentLength > portable.MaxBytes {
		maintenanceError(w, errors.New("归档超过设备上传上限"))
		return
	}
	var free syscall.Statfs_t
	if r.ContentLength <= 0 || syscall.Statfs(m.dir, &free) != nil ||
		uint64(r.ContentLength)+(64<<20) > uint64(free.Bavail)*uint64(free.Bsize) {
		maintenanceError(w, errors.New("无法确认归档长度或设备空间不足，可从外接盘用 CLI 还原"))
		return
	}
	id, err := randomID()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	job := maintenanceJob{ID: id, Kind: "upload", State: "transferring", Detail: "正在接收归档。"}
	if err := m.save(job); err != nil {
		maintenanceError(w, err)
		return
	}
	fail := func(err error) {
		job.State, job.Detail = "failed", scrubLog(err.Error())
		_ = m.save(job)
		maintenanceError(w, err)
	}
	f, err := os.CreateTemp(filepath.Join(m.dir, "uploads"), ".upload-")
	if err != nil {
		fail(err)
		return
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := io.Copy(f, http.MaxBytesReader(w, r.Body, portable.MaxBytes)); err != nil {
		fail(err)
		return
	}
	if err := f.Sync(); err != nil {
		fail(err)
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		fail(err)
		return
	}
	job.State, job.Detail = "running", "正在核验上传归档。"
	if err := m.save(job); err != nil {
		log.Printf("save upload progress: %v", err)
	}
	report, err := portable.Read(f, nil)
	if err != nil {
		fail(err)
		return
	}
	if report.Manifest.Kind != "backup" {
		fail(errors.New("请选择数据备份归档"))
		return
	}
	dest := filepath.Join(m.dir, "uploads", id+".tar.gz")
	if err := os.Rename(f.Name(), dest); err != nil {
		fail(err)
		return
	}
	if err := syncDirectory(filepath.Dir(dest)); err != nil {
		fail(err)
		return
	}
	job.State, job.Detail = "ready", "归档已核验，可以预览。"
	if err := m.save(job); err != nil {
		fail(err)
		return
	}
	maintenanceJSON(w, map[string]any{"id": id, "report": report})
}

func (m *maintenance) openUpload(id string) (string, *os.File, portable.Report, error) {
	if !opaqueID.MatchString(id) {
		return "", nil, portable.Report{}, errors.New("无效的归档编号")
	}
	file, err := os.Open(filepath.Join(m.dir, "uploads", id+".tar.gz"))
	if err != nil {
		return "", nil, portable.Report{}, errors.New("归档不存在，请重新上传")
	}
	report, err := portable.Read(file, nil)
	if err != nil || report.Manifest.Kind != "backup" {
		file.Close()
		return "", nil, portable.Report{}, errors.New("备份归档完整性检查失败")
	}
	return id, file, report, nil
}

func (m *maintenance) startRestore(w http.ResponseWriter, r *http.Request, owner string) {
	var request struct {
		ID           string
		Selected     []string
		Overwrite    bool
		Confirmation string
	}
	if err := decodeLimitedJSON(r.Body, &request, 64<<10); err != nil || len(request.Selected) == 0 || len(request.Selected) > 1024 {
		maintenanceError(w, errors.New("请选择需要还原的条目"))
		return
	}
	unlock, err := m.lockData()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	if resetPending(m.restoreJournal()) {
		unlock()
		maintenanceError(w, errRestorePending)
		return
	}
	grant, ok := m.useGrant(request.Confirmation, "restore", owner)
	if !ok || grant.job != request.ID {
		unlock()
		maintenanceError(w, errors.New("还原预览已过期，请重新确认"))
		return
	}
	id, err := randomID()
	if err != nil {
		unlock()
		maintenanceError(w, err)
		return
	}
	job := maintenanceJob{ID: id, Kind: "restore", State: "queued"}
	if err := m.save(job); err != nil {
		unlock()
		maintenanceError(w, err)
		return
	}
	m.mu.Lock()
	m.restoreActive = true
	m.mu.Unlock()
	go func(job maintenanceJob) {
		defer unlock()
		defer func() {
			m.mu.Lock()
			m.restoreActive = false
			m.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
		defer cancel()
		job.State, job.Detail = "running", "正在核验归档与还原目标。"
		_ = m.save(job)
		_, f, report, err := m.openUpload(request.ID)
		if err == nil {
			defer f.Close()
			selected := make(map[string]bool)
			for _, id := range request.Selected {
				selected[id] = true
			}
			plan := findRestorePlan(ctx, report)
			if plan.revision() != grant.revision {
				err = errors.New("还原目标已变化，请重新预览确认")
			} else {
				job.Paths, err = restoreArchive(ctx, m.dir, &job, f, plan, selected, request.Overwrite, func(detail string) {
					job.Detail = detail
					if err := m.save(job); err != nil {
						log.Printf("save restore progress: %v", err)
					}
				})
			}
		}
		if err != nil {
			if job.Paths != nil {
				job.State, job.Detail = "committed-warning", "数据已写入，启动或收尾失败："+scrubLog(err.Error())
			} else {
				job.State, job.Detail = "failed", scrubLog(err.Error())
			}
		} else {
			job.State, job.Detail = "complete", logRestoreResult(job.Paths)
		}
		_ = m.save(job)
		m.logs.add("managed", "info", job.ID, job.Detail)
	}(job)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(job)
}

type maintenancePeerKey struct{}

func runMaintenance(listener net.Listener) error {
	uid, err := webUID()
	if err != nil {
		return err
	}
	m, err := newMaintenance(maintenanceDir)
	if err != nil {
		return err
	}
	unlock, err := m.lock()
	if err != nil {
		return err
	}
	// Recovery keeps the write lock, but the workbench can read tasks and logs
	// even when Docker cannot finish rolling back a previously created volume.
	go func() {
		defer unlock()
		restoreErr := recoverTransaction(m.restoreJournal())
		if restoreErr != nil {
			log.Printf("maintenance: restore recovery pending: %v", restoreErr)
		}
		jobsErr := m.recoverJobs()
		if jobsErr != nil {
			log.Printf("maintenance: job recovery: %v", jobsErr)
		}
		if restoreErr == nil && jobsErr == nil {
			m.resumeMaintenanceRuntime()
		}
	}()
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 20 * time.Second,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, maintenancePeerKey{}, isPeer(conn, uid))
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if accepted, _ := r.Context().Value(maintenancePeerKey{}).(bool); !accepted {
				writeResult(w, result{Code: 403, Error: "无权访问维护服务"})
				return
			}
			m.ServeHTTP(w, r)
		}),
	}
	return server.Serve(listener)
}
