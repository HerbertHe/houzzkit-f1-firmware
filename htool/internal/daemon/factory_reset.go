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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const resetFile = "factory-reset.json"
const resetPhrase = "恢复出厂"

type factoryPlan struct {
	Accounts     []backupAccount   `json:"accounts"`
	Paths        []string          `json:"paths"`
	ManualBackup map[string]string `json:"manualBackup,omitempty"`
	RemovePanel  bool              `json:"removePanel,omitempty"`
}

type resetMount struct {
	Target, Source, Fstype string
	Device                 string `json:"maj:min"`
	Options                string `json:"fs-options"`
	FSRoot                 string `json:"fsroot"`
}

var mmcPartition = regexp.MustCompile("^(/dev/(mmcblk[0-9]+)p[0-9]+)$")

var resetCopyPattern = regexp.MustCompile("^\\.htool-(old|stage)-[0-9a-f]{32}-[a-z][a-z0-9-]{0,79}$")
var resetCopyParents = []string{"/", "/home", userdataHome, userdataApps, userdataPanel, userdataZigbee, "/etc", "/opt/1panel"}

func isResetCopy(path string) bool {
	return slices.Contains(resetCopyParents, filepath.Dir(path)) && resetCopyPattern.MatchString(filepath.Base(path))
}

var factoryPaths = []string{
	"/etc/htool/ssd.json", "/etc/htool/mcp.json", "/etc/htool/initialized.json", "/etc/htool/uninitialized", "/etc/htoold", userdataHardware,
	"/root/.ssh", "/srv", "/var/lib/htool-account", "/var/lib/htool-web", "/var/lib/htoold-hardware",
	"/var/lib/docker", "/var/lib/containerd", "/userdata/containerd", "/userdata/docker",
	"/opt/1panel/apps", "/opt/1panel/conf", "/opt/1panel/db", "/opt/1panel/docker",
	"/var/lib/htool-export", tailscaleFallbackDir, "/userdata/.houzzkit-identity", userdataLogs, wifiData, userdataBluetooth, "/var/lib/bluetooth",
	panelSnapshot, panelStatusFile, panelRootMarker, panelHold, otarecovery.ProgressFile,
}

var factoryPanelLinks = map[string]string{
	"/usr/bin/1panel":       "/usr/local/bin/1panel-core",
	"/usr/bin/1panel-core":  "/usr/local/bin/1panel-core",
	"/usr/bin/1panel-agent": "/usr/local/bin/1panel-agent",
	"/usr/bin/1pctl":        "/usr/local/bin/1pctl",
}

func managedFactoryPaths(removePanel bool) []string {
	paths := slices.Clone(factoryPaths)
	if removePanel {
		paths = slices.DeleteFunc(paths, func(path string) bool { return strings.HasPrefix(path, "/opt/1panel/") })
		paths = append(paths, userdataPanel, "/etc/1panel", "/usr/local/bin/1pctl",
			"/usr/local/bin/1panel-core", "/usr/local/bin/1panel-agent")
		for path := range factoryPanelLinks {
			paths = append(paths, path)
		}
		for _, name := range panelUnits {
			unit := name + ".service"
			paths = append(paths, "/etc/systemd/system/"+unit,
				"/etc/systemd/system/"+unit+".d/60-houzzkit-ota.conf")
		}
	}
	for i := range paths {
		paths[i] = hostDataPath(paths[i])
	}
	return paths
}

func validateFactoryPanelLink(path, expected string) error {
	actual, err := os.Readlink(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || actual != expected {
		return fmt.Errorf("1Panel 命令不是受管的安装链接：%s", path)
	}
	return nil
}

var manualFactoryBackup = map[string]string{
	userdataPanel:             "归档覆盖受支持的 1Panel 配置、数据库、应用和 Compose。其他目录和自建文件请单独备份",
	"/root/.ssh":              "归档不包含 root 的 SSH 文件。需要的密钥和配置请单独保存到设备外",
	"/opt/1panel/docker":      "归档只覆盖其中的 Compose 子目录。其他自建文件请单独备份",
	"/var/lib/docker":         "归档覆盖受支持的本地卷。仍在容器可写层的业务文件及未单独导出的自建镜像需要另行备份",
	userdataPanel + "/docker": "归档只覆盖其中的 Compose 子目录。其他自建文件请单独备份",
	"/userdata/docker":        "归档覆盖受支持的本地卷。仍在容器可写层的业务文件及未单独导出的自建镜像需要另行备份",
}

func resetPending(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	return !errors.Is(err, os.ErrNotExist)
}

func readResetMounts(ctx context.Context, options ...string) ([]resetMount, error) {
	args := append([]string{"--json", "--list", "-o", "TARGET,SOURCE,FSTYPE,FS-OPTIONS,FSROOT,MAJ:MIN"}, options...)
	data, err := exec.CommandContext(ctx, "/usr/bin/findmnt", args...).Output()
	if err != nil {
		return nil, errors.New("无法读取当前挂载")
	}
	var mounts struct{ Filesystems []resetMount }
	err = json.Unmarshal(data, &mounts)
	return mounts.Filesystems, err
}

func mountedUnder(path, target string) bool {
	return path == target || target == "/" || strings.HasPrefix(path, target+"/")
}

func coveringMount(path string, mounts []resetMount) resetMount {
	var match resetMount
	for _, m := range mounts {
		if m.Target != "" && mountedUnder(path, m.Target) && len(m.Target) >= len(match.Target) {
			match = m
		}
	}
	return match
}

func emmcDevice(m resetMount) string {
	src := m.Source
	if device, inside, ok := strings.Cut(src, "["); ok && inside == m.FSRoot+"]" {
		src = device
	}
	if !mmcPartition.MatchString(src) && strings.HasPrefix(src, "/dev/") && !strings.Contains(src, "[") {
		if resolved, err := filepath.EvalSymlinks(src); err == nil {
			src = resolved
		}
	}
	fields := mmcPartition.FindStringSubmatch(src)
	if m.Fstype != "ext4" || len(fields) == 0 {
		return ""
	}
	data, err := os.ReadFile("/sys/class/block/" + fields[2] + "/device/type")
	if err != nil || strings.TrimSpace(string(data)) != "MMC" {
		return ""
	}
	return fields[2]
}

var deploymentMountRoot = regexp.MustCompile("^/deployments/[1-9][0-9]*$")

func sharedDirectoryData(root, data resetMount) bool {
	if !deploymentMountRoot.MatchString(root.FSRoot) || data.Target != "/userdata" || data.FSRoot != "/userdata" ||
		root.Fstype != "ext4" || data.Fstype != "ext4" {
		return false
	}
	rootDevice, _, _ := strings.Cut(root.Source, "[")
	dataDevice, _, _ := strings.Cut(data.Source, "[")
	return rootDevice == dataDevice
}

func resetFilesystem(mounts []resetMount) (root resetMount, userdata resetMount, err error) {
	root = coveringMount("/", mounts)
	userdata = coveringMount("/userdata", mounts)
	disk := emmcDevice(root)
	if root.Fstype == "overlay" {
		upper := ""
		for _, o := range strings.Split(root.Options, ",") {
			if v, ok := strings.CutPrefix(o, "upperdir="); ok {
				upper = v
			}
		}
		if !strings.HasPrefix(upper, "/userdata/") || userdata.Target != "/userdata" || emmcDevice(userdata) == "" {
			return root, userdata, errors.New("无法确认系统写入层位于本机 eMMC")
		}
		return root, userdata, nil
	}
	if disk == "" {
		return root, userdata, errors.New("无法确认当前系统从本机 eMMC 启动")
	}
	if userdata.Target != "/userdata" || emmcDevice(userdata) != disk ||
		deploymentMountRoot.MatchString(root.FSRoot) && !sharedDirectoryData(root, userdata) {
		userdata = resetMount{}
	}
	return root, userdata, nil
}

func resetPathSafe(path string, mounts []resetMount, root, userdata resetMount, preview bool) error {
	if !rooted(path) {
		return errors.New("invalid factory reset path")
	}
	// A symlink at the leaf can be unlinked. Never traverse one in a parent.
	for parent := filepath.Dir(path); parent != "/"; parent = filepath.Dir(parent) {
		i, err := os.Lstat(parent)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !i.IsDir() {
			return fmt.Errorf("不安全的重置目录：%s", parent)
		}
	}
	actual := coveringMount(path, mounts)
	if actual != root && (userdata.Target == "" || actual != userdata) {
		return fmt.Errorf("重置范围内存在单独挂载：%s", actual.Target)
	}
	for _, m := range mounts {
		if mountedUnder(m.Target, path) {
			dockerLayer := m.Fstype == "overlay" && (strings.HasPrefix(m.Target, "/var/lib/docker/overlay2/") ||
				strings.HasPrefix(m.Target, "/userdata/docker/overlay2/")) &&
				strings.HasSuffix(m.Target, "/merged")
			dockerSHM := m.Fstype == "tmpfs" && (strings.HasPrefix(m.Target, "/var/lib/docker/containers/") ||
				strings.HasPrefix(m.Target, "/userdata/docker/containers/")) &&
				strings.HasSuffix(m.Target, "/mounts/shm")
			if preview && (dockerLayer || dockerSHM) {
				continue
			}
			return fmt.Errorf("重置范围内存在子挂载：%s", m.Target)
		}
	}
	return nil
}

// Only Docker-managed volumes and their restore siblings are allowed on userdata.
func managedDockerVolume(path string) bool {
	root := "/userdata/docker/volumes"
	leaf := filepath.Base(path)
	return filepath.Dir(filepath.Dir(path)) == root && (leaf == "_data" || resetCopyPattern.MatchString(leaf)) &&
		volumeName.MatchString(filepath.Base(filepath.Dir(path)))
}

func managedUserdataHome(path string) bool {
	base := filepath.Base(path)
	return filepath.Dir(path) == userdataHome &&
		(usernamePattern.MatchString(base) && !reservedNames[base] || resetCopyPattern.MatchString(base))
}

func managedUserdataApp(path string) bool {
	switch path {
	case userdataHardware, userdataSrv, userdataPanel + "/apps", userdataPanel + "/conf",
		userdataPanel + "/db", userdataPanel + "/docker/compose":
		return true
	}
	parent := filepath.Dir(path)
	return (parent == userdataApps || parent == userdataPanel || parent == userdataZigbee) && resetCopyPattern.MatchString(filepath.Base(path))
}

func maintenancePathMount(path string, mounts []resetMount) error {
	root := coveringMount("/", mounts)
	actual := coveringMount(path, mounts)
	if root.Target != "/" {
		return errors.New("无法确认系统挂载")
	}
	if actual != root {
		_, userdata, err := resetFilesystem(mounts)
		if err != nil || userdata.Target == "" || actual != userdata || (!managedDockerVolume(path) && !managedUserdataHome(path) && !managedUserdataApp(path)) {
			return fmt.Errorf("路径位于独立挂载：%s", actual.Target)
		}
	}
	for _, m := range mounts {
		if m.Target != "" && mountedUnder(m.Target, path) {
			return fmt.Errorf("路径内存在子挂载：%s", m.Target)
		}
	}
	return nil
}

func verifyStockRuntime(ctx context.Context) error {
	if data, err := os.ReadFile("/etc/docker/daemon.json"); err == nil {
		var opts struct {
			Root string `json:"data-root"`
		}
		if json.Unmarshal(data, &opts) != nil || opts.Root != "" && opts.Root != "/var/lib/docker" && opts.Root != "/userdata/docker" {
			return errors.New("恢复出厂仅支持固件默认 Docker 存储布局")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if resetPending("/etc/containerd/config.toml") {
		data, err := exec.CommandContext(ctx, "/usr/bin/containerd", "config", "dump").Output()
		if err != nil {
			return errors.New("无法确认 containerd 数据路径")
		}
		cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-c",
			"import sys,tomllib; print(tomllib.loads(sys.stdin.read()).get('root',''))")
		cmd.Stdin = strings.NewReader(string(data))
		root, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(root)) != "/var/lib/containerd" {
			return errors.New("恢复出厂仅支持固件默认 containerd 存储布局")
		}
	}
	for _, unit := range []string{"docker.service", "docker.socket", "containerd.service"} {
		p := filepath.Join("/etc/systemd/system", unit)
		if resetPending(p) {
			return fmt.Errorf("请先检查自定义运行时单元：%s", p)
		}
		overrides, _ := filepath.Glob(p + ".d/*.conf")
		if len(overrides) > 0 {
			return fmt.Errorf("请先检查自定义运行时设置：%s", overrides[0])
		}
	}
	return nil
}

func buildFactoryPlan(ctx context.Context, stateDir string) (factoryPlan, error) {
	var plan factoryPlan
	if err := verifyStockRuntime(ctx); err != nil {
		return plan, err
	}
	// Compare against host mounts so the service's own sandbox mounts
	// do not change the reset plan.
	mounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil {
		return plan, err
	}
	root, userdata, err := resetFilesystem(mounts)
	if err != nil {
		return plan, err
	}
	plan.Accounts, err = backupAccounts()
	if err != nil {
		return plan, err
	}
	panel, _ := inspectPanelInstallation("/", false)
	plan.RemovePanel = panel.State == "supported"
	if plan.RemovePanel {
		if userdata.Target != "/userdata" {
			return plan, errors.New("无法确认 1Panel 数据位于受管 userdata 分区")
		}
		for path, expected := range factoryPanelLinks {
			if err := validateFactoryPanelLink(path, expected); err != nil {
				return plan, err
			}
		}
	}
	candidates := managedFactoryPaths(plan.RemovePanel)
	for _, account := range plan.Accounts {
		candidates = append(candidates, account.Home)
	}
	for _, name := range []string{"jobs", "uploads", "logs", "recovered", "paused-runtime.json"} {
		candidates = append(candidates, filepath.Join(stateDir, name))
	}
	keys, err := filepath.Glob("/etc/ssh/ssh_host_*")
	if err != nil {
		return plan, err
	}
	candidates = append(candidates, keys...)
	for _, parent := range resetCopyParents {
		if !realDirectory(parent) && parent != "/" {
			continue
		}
		entries, err := os.ReadDir(parent)
		if err != nil {
			return plan, err
		}
		for _, entry := range entries {
			name := filepath.Join(parent, entry.Name())
			if isResetCopy(name) {
				candidates = append(candidates, name)
			}
		}
	}
	// At reset boot the SSD service has not started. Include the old
	// eMMC runtime directories, while leaving the external copy untouched.
	state, err := readSSDMigration()
	if err != nil {
		return plan, err
	}
	if state.State == "active" || state.State == "returned" {
		mounts, err = factorySSDPreviewMounts(ctx, state, mounts)
		if err != nil {
			return plan, err
		}
	}
	for _, path := range candidates {
		if !resetPending(path) {
			continue
		}
		if err := resetPathSafe(path, mounts, root, userdata, true); err != nil {
			return plan, err
		}
		plan.Paths = append(plan.Paths, path)
		coverage := manualFactoryBackup[path]
		if state.State == "active" && (path == ssdStorePath("docker") || path == ssdStorePath("containerd")) {
			coverage = "恢复出厂清除 eMMC 副本及 SSD 绑定，保留 SSD 文件"
		}
		if coverage != "" {
			if plan.ManualBackup == nil {
				plan.ManualBackup = make(map[string]string)
			}
			plan.ManualBackup[path] = coverage
		}
	}
	slices.Sort(plan.Paths)
	return plan, nil
}

func factorySSDPreviewMounts(ctx context.Context, state ssdMigration, mounts []resetMount) ([]resetMount, error) {
	hasBind := false
	for _, name := range ssdStoreNames {
		hasBind = hasBind || coveringMount(ssdStorePath(name), mounts).Target == ssdStorePath(name)
	}
	if !hasBind {
		return mounts, nil
	}
	host, err := readSSDMounts(ctx)
	if err != nil {
		return nil, err
	}
	session, err := readSSDMountSession()
	if err != nil {
		return nil, err
	}
	return excludeFactorySSDBinds(state, mounts, host, session)
}

// Ignore only known SSD binds in the preview, including read-only or stale
// binds. The boot-time reset still requires all targets to be on the eMMC.
func excludeFactorySSDBinds(state ssdMigration, mounts []resetMount, host []ssdMount, session ssdMountSession) ([]resetMount, error) {
	var verified []resetMount
	for _, name := range ssdStoreNames {
		target := ssdStorePath(name)
		at := coveringMount(target, mounts)
		current, err := uniqueSSDMount(host, target)
		if err != nil {
			return nil, err
		}
		if at.Target != target && current.Target == "" {
			continue
		}
		if session.MountID == "" || session.DiskSeq == 0 ||
			!ssdStoreMountOwned(state, session.Device, current, name) ||
			at.Target != target || at.FSRoot != current.FSRoot || at.Fstype != current.FSType || at.Source != current.Source {
			return nil, fmt.Errorf("无法确认 %s 的残留 SSD 挂载，未生成恢复出厂计划", target)
		}
		verified = append(verified, at)
	}
	return slices.DeleteFunc(slices.Clone(mounts), func(m resetMount) bool { return slices.Contains(verified, m) }), nil
}

func factoryPlanRevision(p factoryPlan) string {
	data, _ := json.Marshal(p)
	return string(data)
}

func (m *maintenance) factoryReset(w http.ResponseWriter, r *http.Request, owner string) {
	if resetPending(otarecovery.RuntimeHoldPath) || resetPending(otarecovery.RuntimeCleanupPath) {
		maintenanceError(w, errors.New("仍有受保护的旧部署，请先在固件更新页完成数据恢复与清理"))
		return
	}
	path := filepath.Join(m.dir, resetFile)
	if resetPending(path) {
		maintenanceError(w, errors.New("已有恢复出厂任务，请重启继续"))
		return
	}
	if r.Method == http.MethodGet {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		plan, err := buildFactoryPlan(ctx, m.dir)
		if err != nil {
			maintenanceError(w, err)
			return
		}
		key, err := m.newGrant(maintenanceGrant{owner: owner, kind: "reset", revision: factoryPlanRevision(plan)})
		if err != nil {
			maintenanceError(w, err)
			return
		}
		maintenanceJSON(w, map[string]any{"plan": plan, "confirmation": key})
		return
	}
	var request struct {
		Confirmation, Phrase string
		BackupVerified       bool
	}
	if err := decodeLimitedJSON(r.Body, &request, 4096); err != nil || request.Phrase != resetPhrase || !request.BackupVerified {
		maintenanceError(w, errors.New("确认外部备份后输入恢复出厂确认词"))
		return
	}
	unlock, err := m.lock()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	defer unlock()
	if resetPending(path) || resetPending(filepath.Join(m.dir, "restore-transaction.json")) {
		maintenanceError(w, errors.New("已有恢复任务，请完成后重试"))
		return
	}
	g, ok := m.useGrant(request.Confirmation, "reset", owner)
	if !ok {
		maintenanceError(w, errors.New("重置预览已过期，请重新确认"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	plan, err := buildFactoryPlan(ctx, m.dir)
	if err != nil {
		maintenanceError(w, err)
		return
	}
	if factoryPlanRevision(plan) != g.revision {
		maintenanceError(w, errors.New("清理范围已变化，请重新预览"))
		return
	}
	data, err := json.Marshal(plan)
	if err == nil {
		err = atomicWrite(path, data)
	}
	if err != nil {
		maintenanceError(w, err)
		return
	}
	rebootCtx, cancelReboot := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelReboot()
	if output, err := exec.CommandContext(rebootCtx, "/usr/bin/systemctl", "--no-block", "reboot").CombinedOutput(); err != nil {
		log.Printf("factory reset reboot request: %v %s", err, scrubLog(string(output)))
		removeErr := os.Remove(path)
		if removeErr == nil {
			removeErr = syncDirectory(m.dir)
		}
		if removeErr != nil {
			log.Printf("factory reset intent cleanup: %v", removeErr)
			maintenanceError(w, errors.New("重启请求失败，无法确认待重置任务已撤销。请通过当前 SSH 会话或本机终端检查任务标记"))
			return
		}
		maintenanceError(w, errors.New("系统未接受重启请求，已撤销恢复出厂任务。请重新预览后重试"))
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func applyFactoryReset() error {
	m, err := newMaintenance(maintenanceDir)
	if err != nil {
		return err
	}
	unlock, err := m.lock()
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(m.dir, resetFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var plan factoryPlan
	if err := json.Unmarshal(data, &plan); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	// Validate the same host mount boundaries used for the preview.
	mounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil {
		return err
	}
	root, userdata, err := resetFilesystem(mounts)
	if err != nil {
		return err
	}
	if plan.RemovePanel && userdata.Target != "/userdata" {
		return errors.New("无法确认 1Panel 数据位于受管 userdata 分区")
	}
	allowed := managedFactoryPaths(plan.RemovePanel)
	for _, name := range []string{"jobs", "uploads", "logs", "recovered", "paused-runtime.json"} {
		allowed = append(allowed, filepath.Join(m.dir, name))
	}
	for _, a := range plan.Accounts {
		if !usernamePattern.MatchString(a.Name) || a.Home != accountHome(a.Name) || a.UID < 1000 || a.UID >= 60000 {
			return errors.New("invalid factory reset account")
		}
		allowed = append(allowed, a.Home)
	}
	// Validate the complete list before deleting any user data.
	for _, p := range plan.Paths {
		isSSHKey := filepath.Dir(p) == "/etc/ssh" && strings.HasPrefix(filepath.Base(p), "ssh_host_")
		if !slices.Contains(allowed, p) && !isSSHKey && !isResetCopy(p) {
			return fmt.Errorf("unexpected factory reset path %s", p)
		}
		if plan.RemovePanel {
			if expected, ok := factoryPanelLinks[p]; ok {
				if err := validateFactoryPanelLink(p, expected); err != nil {
					return err
				}
			} else if (filepath.Dir(p) == "/usr/local/bin" || strings.HasPrefix(p, "/etc/systemd/system/1panel-")) &&
				resetPending(p) {
				if err := trustedIdentityRecord(p, false); err != nil {
					return err
				}
			}
		}
		if err := resetPathSafe(p, mounts, root, userdata, false); err != nil {
			return err
		}
	}
	// Cancel queued starts of stock 1Panel units before removing their state.
	for _, unit := range []string{"1panel.service", "1panel-core.service", "1panel-agent.service"} {
		result, _ := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "-p", "LoadState", "--value", unit).Output()
		if strings.TrimSpace(string(result)) != "loaded" {
			continue
		}
		if err := exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-block", "stop", unit).Run(); err != nil {
			return err
		}
		if err := exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-reload", "disable", unit).Run(); err != nil {
			return err
		}
		if plan.RemovePanel {
			// Normally the unit has not started because factory reset orders
			// before it. If it was running, leave the journal in place until
			// the service stops so removal cannot race a writer.
			state, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "-p", "ActiveState", "--value", unit).Output()
			if err != nil {
				return fmt.Errorf("无法确认 %s 已停止: %w", unit, err)
			}
			stateName := strings.TrimSpace(string(state))
			if stateName != "inactive" && stateName != "failed" {
				return fmt.Errorf("%s 尚未停止，重启后继续恢复出厂", unit)
			}
		}
	}
	current, err := backupAccounts()
	if err != nil {
		return err
	}
	for _, a := range plan.Accounts {
		for _, c := range current {
			if c.Name != a.Name {
				continue
			}
			if c != a {
				return fmt.Errorf("重置期间账号 %s 已变化", a.Name)
			}
			if output, err := exec.CommandContext(ctx, "/usr/sbin/userdel", "--", a.Name).CombinedOutput(); err != nil {
				return fmt.Errorf("删除账号 %s：%w %s", a.Name, err, scrubLog(string(output)))
			}
		}
	}
	for _, p := range plan.Paths {
		if err := os.RemoveAll(p); err != nil {
			return err
		}
		if realDirectory(filepath.Dir(p)) {
			if err := syncDirectory(filepath.Dir(p)); err != nil {
				return err
			}
		}
	}
	config := map[string]any{"log-driver": "json-file", "log-opts": map[string]string{"max-size": "10m", "max-file": "3"}}
	if resetPending("/usr/lib/systemd/system/docker.service.d/20-houzzkit-userdata.conf") {
		config["data-root"] = "/userdata/docker"
	}
	settings, err := json.Marshal(config)
	if err != nil {
		return err
	}
	if err := atomicWrite("/etc/docker/daemon.json", append(settings, '\n')); err != nil {
		return err
	}
	if err := exec.CommandContext(ctx, "/usr/sbin/usermod", "-p", "!", "root").Run(); err != nil {
		return err
	}
	if err := atomicWrite("/etc/htool/uninitialized", []byte("uninitialized\n")); err != nil {
		return err
	}
	// The reset record is the last state removed. Until then first-boot stays closed.
	if err := os.Remove(path); err != nil {
		return err
	}
	log.Printf("factory reset completed: accounts=%s", strconv.Itoa(len(plan.Accounts)))
	return syncDirectory(m.dir)
}
