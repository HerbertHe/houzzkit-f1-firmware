package daemon

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

const maintenanceDir = "/var/lib/htool-maintenance"
const maintenanceSocket = "/run/htool-maintenance.sock"

var opaqueID = regexp.MustCompile("^[a-f0-9]{32}$")
var volumeName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.-]{1,254}$")

type backupSource struct {
	portable.Item
	path       string
	payload    []byte
	files      map[string][]byte
	warn       string
	ssdMountID string
}

type backupAccount struct {
	Name     string
	UID, GID int
	Home     string
}

type dockerVolume struct {
	Name, Driver, Mountpoint string
	Options                  map[string]string
	Labels                   map[string]string
}

func randomID() (string, error) {
	var b [16]byte
	_, err := rand.Read(b[:])
	return hex.EncodeToString(b[:]), err
}

func dataID(kind, name string) string {
	digest := sha256.Sum256([]byte(kind + "\x00" + name))
	return kind + "-" + hex.EncodeToString(digest[:10])
}

func rooted(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/"
}

func infoFile(path string) map[string]string {
	data, _ := os.ReadFile(path)
	values := make(map[string]string)
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = strings.Trim(value, "\"'")
		}
	}
	return values
}

func sourcePlatform() string {
	if _, err := os.Stat("/etc/armbian-release"); err == nil {
		return "armbian:" + infoFile("/etc/os-release")["VERSION_ID"]
	}
	release := infoFile("/etc/os-release")
	return release["ID"] + ":" + release["VERSION_ID"]
}

func backupDeviceIdentity() string {
	for _, path := range []string{"/sys/firmware/devicetree/base/serial-number", "/sys/devices/soc0/serial_number"} {
		data, err := os.ReadFile(path)
		serial := strings.Trim(string(data), "\x00\r\n ")
		if err == nil && serial != "" && strings.Trim(serial, "0") != "" {
			return fmt.Sprintf("%x", sha256.Sum256([]byte(serial)))
		}
	}
	return ""
}

func backupAccounts() ([]backupAccount, error) {
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return nil, err
	}
	var accounts []backupAccount
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Split(line, ":")
		if len(f) != 7 || !usernamePattern.MatchString(f[0]) {
			continue
		}
		uid, _ := strconv.Atoi(f[2])
		gid, _ := strconv.Atoi(f[3])
		if uid >= 1000 && uid < 60000 && gid > 0 && f[5] == accountHome(f[0]) {
			accounts = append(accounts, backupAccount{f[0], uid, gid, f[5]})
		}
	}
	return accounts, nil
}

func dockerCommand(ctx context.Context, arguments ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "/usr/bin/docker", append([]string{"-H", "unix:///run/docker.sock"}, arguments...)...)
}

func docker(ctx context.Context, arguments ...string) ([]byte, error) {
	return dockerCommand(ctx, arguments...).Output()
}

func localVolumes(ctx context.Context) ([]dockerVolume, error) {
	output, err := docker(ctx, "volume", "ls", "-q")
	if err != nil {
		return nil, err
	}
	var all []dockerVolume
	names := strings.Fields(string(output))
	for start := 0; start < len(names); start += 64 {
		end := min(start+64, len(names))
		output, err := docker(ctx, append([]string{"volume", "inspect"}, names[start:end]...)...)
		if err != nil {
			return nil, err
		}
		var batch []dockerVolume
		if err := json.Unmarshal(output, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
	}
	return all, nil
}

func pathSource(kind, name, path string) backupSource {
	s := backupSource{Item: portable.Item{ID: dataID(kind, name), Kind: kind, Name: name, Source: path, Status: "ready"}, path: path}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		s.Status, s.Note = "skipped", "源路径不存在"
	} else if err != nil || !info.IsDir() || !realDirectory(path) {
		s.Status, s.Note = "unavailable", "源路径不可读或包含符号链接"
	}
	return s
}

func realDirectory(path string) bool {
	if !rooted(path) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func payloadSource(kind, name string, payload []byte) backupSource {
	return backupSource{Item: portable.Item{ID: dataID(kind, name), Kind: kind, Name: name, Status: "ready"}, payload: payload}
}

func backupInventory(ctx context.Context, profile string) (portable.Manifest, []backupSource, error) {
	if profile != "config" && profile != "full" {
		return portable.Manifest{}, nil, errors.New("invalid backup profile")
	}
	var fw struct{ Version string }
	if data, err := os.ReadFile("/etc/houzzkit-firmware.json"); err == nil {
		_ = json.Unmarshal(data, &fw)
	}
	m := portable.Manifest{Version: portable.Version, Created: time.Now().UTC(), Kind: "backup", Profile: profile,
		Distribution: sourcePlatform(), Architecture: runtime.GOARCH, Firmware: fw.Version, Device: backupDeviceIdentity(), Sensitive: true}
	sources := []backupSource{
		pathSource("panel-config", "1Panel 配置", hostDataPath("/opt/1panel/conf")),
		pathSource("panel-db", "1Panel 数据库备份", hostDataPath("/opt/1panel/db")),
		pathSource("panel-compose", "1Panel 编排", hostDataPath("/opt/1panel/docker/compose")),
		pathSource("local-debs", "本机 APT 安装包", "/var/cache/apt/archives"),
		pathSource("software-files", "管理员预选的离线安装包", "/var/lib/htool-export/software"),
	}
	packages, err := exec.CommandContext(ctx, "/usr/bin/apt-mark", "showmanual").Output()
	packageItem := payloadSource("packages", "手动安装软件清单", packages)
	if err != nil {
		packageItem.Status, packageItem.Note = "unavailable", "无法读取 APT 清单"
	}
	sources = append(sources, packageItem)
	mounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil {
		return m, nil, err
	}
	dockerReady := false
	var volumes []dockerVolume
	if profile == "full" {
		accounts, err := backupAccounts()
		if err != nil {
			return m, nil, err
		}
		for _, account := range accounts {
			s := pathSource("home", account.Name, account.Home)
			s.UID, s.GID = account.UID, account.GID
			if s.Status == "skipped" {
				s.Status = "unavailable"
			}
			sources = append(sources, s)
		}
		sources = append(sources, pathSource("srv", "/srv 中的业务文件", hostDataPath("/srv")), pathSource("panel-apps", "1Panel 应用数据", hostDataPath("/opt/1panel/apps")), pathSource("image-files", "管理员预选的 Docker 镜像归档", "/var/lib/htool-export/images"))
		if source := backupSSDApps(ctx, mounts); source != nil {
			sources = append(sources, *source)
		}
		runtimeErr := backupSSDStoreUnavailable()
		err = runtimeErr
		if runtimeErr == nil {
			volumes, err = localVolumes(ctx)
		}
		if err != nil {
			item := payloadSource("docker", "Docker 卷清单", nil)
			item.Status, item.Note = "unavailable", "Docker 无法连接。未采集容器数据"
			if runtimeErr != nil {
				item.Note = runtimeErr.Error()
			}
			sources = append(sources, item)
		} else {
			dockerReady = true
			for _, volume := range volumes {
				s := pathSource("volume", volume.Name, volume.Mountpoint)
				if volume.Driver != "local" || len(volume.Options) != 0 || !volumeName.MatchString(volume.Name) {
					s.Status, s.Note = "unavailable", "远程卷或带挂载选项的卷需要应用自己的导出"
					if localBindVolume(volume) {
						// Coverage is evaluated against the host source below.
						continue
					}
				} else if s.Status == "skipped" {
					s.Status = "unavailable"
				}
				sources = append(sources, s)
			}
			images, err := docker(ctx, "image", "ls", "--format", "{{.Repository}}:{{.Tag}} {{.ID}}")
			item := payloadSource("images", "Docker 镜像清单", images)
			item.Note = "自建镜像需另行使用 docker save 导出。容器可写层不在归档内。"
			if err != nil {
				item.Status = "unavailable"
			}
			sources = append(sources, item)
		}
	}
	for i := range sources {
		source := &sources[i]
		if source.Status == "ready" && source.path != "" {
			if _, err := backupStorageMount(ctx, source.path, mounts, source.Kind); err != nil {
				source.Status, source.Note = "unavailable", err.Error()
			}
		}
	}
	if dockerReady {
		sources = append(sources, dockerBackupGaps(ctx, sources, mounts, volumes)...)
	}
	m, err = backupManifestForSources(m, sources)
	return m, sources, err
}

// Record user data outside the supported trees so a valid archive is not
// mistaken for a complete copy of a container with arbitrary bind mounts.
func dockerBackupGaps(ctx context.Context, sources []backupSource, mounts []resetMount, volumes []dockerVolume) []backupSource {
	var missing []backupSource
	seen := make(map[string]bool)
	add := func(kind, name, detail string) {
		item := payloadSource(kind, name, nil)
		if seen[item.ID] {
			return
		}
		seen[item.ID] = true
		item.Status, item.Note = "unavailable", detail
		missing = append(missing, item)
	}
	check := func(path, kind string, writable, bind bool) {
		if bind && fixedDockerRuntimePath(path, writable) {
			return
		}
		resolved, err := resolveDockerHostPath(path)
		if err == nil {
			if bind && dockerRuntimeMount(path, resolved, writable, coveringMount(resolved, mounts)) {
				return
			}
			if covered, aliasPreserved := backupDockerPathCoverage(hostDataPath(path), resolved, sources, mounts); covered {
				if !aliasPreserved {
					add(kind, path, "目标数据会归档，部署使用的链接或绑定挂载需单独记录或重建")
				}
				return
			}
		}
		add(kind, path, "该宿主路径未纳入自动归档，请单独导出")
	}
	for _, volume := range volumes {
		if localBindVolume(volume) {
			check(volume.Options["device"], "docker-binds", true, false)
		}
	}
	var mappings []backupContainerMapping
	projects := newOTAComposeScan(ctx, func(_ string, path string, writable, bind bool) bool {
		check(path, "docker-projects", writable, bind)
		// A project file outside the archive can still point to other data.
		return true
	}, func(item otaDockerData) {
		name := item.Name
		if item.Path != "" {
			name += "（" + item.Path + "）"
		}
		add("docker-projects", name, item.Detail)
	})
	if err := scanDockerContainers(ctx, func(container dockerContainer) {
		mapping := backupContainerMounts(container, sources, mounts)
		if len(mapping.Mounts) > 0 || len(mapping.ComposeFiles) > 0 {
			mappings = append(mappings, mapping)
		}
		for _, mount := range container.Mounts {
			if mount.Type == "bind" {
				check(mount.Source, "docker-binds", mount.RW, true)
			}
		}
		base := container.Config.Labels["com.docker.compose.project.working_dir"]
		for _, name := range container.composeFiles() {
			projects.scan("Compose 项目 "+strings.TrimPrefix(container.Name, "/"), name, base)
		}
	}); err != nil {
		add("docker-binds", "Docker 挂载盘点", err.Error())
	}
	if len(mappings) > 0 || len(volumes) > 0 {
		missing = append(missing, dockerMappingSource(mappings, volumes, sources))
	}
	projects.scanDefaultProjects()
	if ctx.Err() != nil {
		add("docker-projects", "Compose 项目盘点", "盘点未完成，请核对项目依赖")
	}
	return missing
}

func backupDockerPathCoverage(path, resolved string, sources []backupSource, mounts []resetMount) (covered, aliasPreserved bool) {
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() && !info.Mode().IsRegular() {
		return false, false
	}
	for _, item := range sources {
		// Ready directory sources were already checked for independent mounts.
		if item.Status != "ready" || item.path == "" || !backupPathWithin(resolved, item.path, mounts) {
			continue
		}
		covered = true
		// The archive can restore an in-tree name or a supported relative
		// link. A separate bind mount has to be recreated by the operator.
		if mountedUnder(resolved, item.path) && (path == resolved || backupKeepsLocalAlias(item.path, path, resolved)) {
			return true, true
		}
	}
	return covered, false
}

func backupKeepsLocalAlias(root, path, resolved string) bool {
	if !mountedUnder(path, root) {
		return false
	}
	// Follow only links that the archive can recreate. EvalSymlinks alone
	// also follows absolute and escaping links, which copySource skips.
	for links := 0; links < 40; links++ {
		if path == resolved {
			return true
		}
		relative := strings.TrimPrefix(path, root+"/")
		parts := strings.Split(relative, "/")
		current := root
		found := false
		for i, part := range parts {
			current = filepath.Join(current, part)
			info, err := os.Lstat(current)
			if err != nil {
				return false
			}
			if info.Mode()&os.ModeSymlink == 0 {
				continue
			}
			link, err := os.Readlink(current)
			target, allowed := backupLinkTarget(strings.Join(parts[:i+1], "/"), link)
			if err != nil || !allowed {
				return false
			}
			path = filepath.Join(root, target, filepath.Join(parts[i+1:]...))
			found = true
			break
		}
		if !found {
			return false
		}
	}
	return false
}

func backupLinkTarget(name, link string) (string, bool) {
	target := filepath.Clean(filepath.Join(filepath.Dir(name), link))
	return target, !filepath.IsAbs(link) && target != ".." && !strings.HasPrefix(target, "../")
}

func readDirectoryMetadata(path string) (*portable.DirectoryMetadata, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || !realDirectory(path) {
		return nil, errors.New("备份路径已变化")
	}
	return directoryBackupMetadata(path, info)
}

func directoryBackupMetadata(path string, info os.FileInfo) (*portable.DirectoryMetadata, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, errors.New("无法读取备份目录属主")
	}
	acl, err := readBackupACL(path)
	if err != nil {
		return nil, err
	}
	mode := int64(info.Mode().Perm())
	if info.Mode()&os.ModeSetgid != 0 {
		mode |= 02000
	}
	if info.Mode()&os.ModeSticky != 0 {
		mode |= 01000
	}
	return &portable.DirectoryMetadata{UID: int(stat.Uid), GID: int(stat.Gid), Mode: mode, ModTime: info.ModTime(), ACL: acl}, nil
}

func copySource(ctx context.Context, archive *portable.Writer, source backupSource) error {
	if source.path == "" {
		files := source.files
		if files == nil {
			files = map[string][]byte{"data.txt": source.payload}
		}
		for _, name := range slices.Sorted(maps.Keys(files)) {
			data := files[name]
			if err := archive.Add(&tar.Header{Name: "data/" + source.ID + "/" + name, Typeflag: tar.TypeReg, Mode: 0600,
				Size: int64(len(data)), ModTime: time.Unix(0, 0)}, bytes.NewReader(data)); err != nil {
				return err
			}
		}
		return nil
	}
	path := source.path
	if source.ssdMountID != "" {
		file, pinned, err := pinSSDBackupDir(path, source.ssdMountID)
		if err != nil {
			return err
		}
		defer file.Close()
		path = pinned
	} else if !realDirectory(path) {
		return errors.New("backup source changed")
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	links := make(map[[2]uint64]string)
	return fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&os.ModeSymlink != 0 {
			link, err = os.Readlink(filepath.Join(path, name))
			if err != nil {
				return err
			}
			if _, allowed := backupLinkTarget(name, link); !allowed {
				archive.Warn(source.ID, "已跳过指向本数据目录之外的符号链接或特殊文件")
				return nil
			}
		}
		if !info.IsDir() && !info.Mode().IsRegular() && link == "" {
			archive.Warn(source.ID, "已跳过指向本数据目录之外的符号链接或特殊文件")
			return nil
		}
		header, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		header.Name = "data/" + source.ID + "/" + name
		header.Mode &= 0777
		header.ModTime = header.ModTime.Truncate(time.Second)
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink > 1 && info.Mode().IsRegular() {
			key := [2]uint64{uint64(stat.Dev), uint64(stat.Ino)}
			if first := links[key]; first != "" {
				header.Typeflag, header.Linkname, header.Size = tar.TypeLink, first, 0
				return archive.Add(header, nil)
			}
			links[key] = header.Name
		}
		if header.Typeflag == tar.TypeReg || header.Typeflag == tar.TypeDir {
			header.Xattrs, err = readBackupACL(filepath.Join(path, name))
			if err != nil {
				return err
			}
		}
		if header.Typeflag != tar.TypeReg {
			return archive.Add(header, nil)
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		current, err := f.Stat()
		if err != nil || !os.SameFile(info, current) || info.Size() != current.Size() {
			return fmt.Errorf("source changed during backup: %s", name)
		}
		return archive.Add(header, f)
	})
}

type runningContainer struct {
	ID         string
	HostConfig struct{ AutoRemove bool }
	Mounts     []struct{ Type, Name, Source string }
}

func containersToStop(containers []runningContainer, sources []backupSource, mounts []resetMount, volumes map[string]dockerVolume) ([]string, error) {
	var ids []string
	for _, container := range containers {
		related := false
		for _, mount := range container.Mounts {
			sourcePath := mount.Source
			if mount.Type == "volume" {
				volume, ok := volumes[mount.Name]
				if !ok {
					return nil, fmt.Errorf("无法确认容器 %.12s 使用的卷 %q", container.ID, mount.Name)
				}
				if localBindVolume(volume) {
					sourcePath = volume.Options["device"]
				}
			}
			if !filepath.IsAbs(sourcePath) {
				continue
			}
			mountPath := filepath.Clean(sourcePath)
			if resolved, err := filepath.EvalSymlinks(mountPath); err == nil {
				mountPath = resolved
			}
			for _, source := range sources {
				if source.Status == "ready" && source.path != "" &&
					backupMountOverlaps(mountPath, source.path, mounts) {
					related = true
					break
				}
			}
			if related {
				break
			}
		}
		if related {
			if container.HostConfig.AutoRemove {
				return nil, fmt.Errorf("容器 %.12s 使用本次维护的数据且会在停止后删除，请先正常结束该任务", container.ID)
			}
			ids = append(ids, container.ID)
		}
	}
	return ids, nil
}

func pauseApplications(ctx context.Context, stateDir string, sources []backupSource) (func() error, error) {
	runtimeErr := backupSSDStoreUnavailable()
	if runtimeErr != nil {
		stopped, err := ssdEnginesStopped(ctx)
		if err != nil || !stopped {
			return nil, fmt.Errorf("无法确认缺盘时容器服务已停写：%w", errors.Join(runtimeErr, err))
		}
		if resetPending(filepath.Join(stateDir, otarecovery.PausedRuntimeName)) {
			return nil, fmt.Errorf("上次维护的应用恢复清单仍在等待 SSD：%w", runtimeErr)
		}
	} else if err := resumeApplications(stateDir); err != nil {
		return nil, fmt.Errorf("上次维护暂停的应用尚未全部恢复：%w", err)
	}
	checkDocker, pausePanel := false, false
	for _, source := range sources {
		if source.Status != "ready" || source.path == "" {
			continue
		}
		checkDocker = true
		switch source.Kind {
		case "panel-apps", "panel-config", "panel-compose", "panel-db":
			pausePanel = true
		}
	}

	state := pausedRuntime{}
	if checkDocker && runtimeErr == nil {
		if _, err := os.Stat("/run/docker.sock"); err == nil {
			mounts, err := readResetMounts(ctx, "--task", "1")
			if err != nil {
				return nil, err
			}
			list, err := docker(ctx, "ps", "-q", "--no-trunc")
			if err != nil {
				return nil, fmt.Errorf("无法确认运行中的容器：%w", err)
			}
			ids := strings.Fields(string(list))
			var volumeByName map[string]dockerVolume
			if len(ids) != 0 {
				volumes, err := localVolumes(ctx)
				if err != nil {
					return nil, fmt.Errorf("无法核对容器卷的实际挂载：%w", err)
				}
				volumeByName = make(map[string]dockerVolume, len(volumes))
				for _, volume := range volumes {
					volumeByName[volume.Name] = volume
				}
			}
			for start := 0; start < len(ids); start += 64 {
				data, err := docker(ctx, append([]string{"inspect", "--type", "container"}, ids[start:min(start+64, len(ids))]...)...)
				if err != nil {
					return nil, fmt.Errorf("无法核对容器挂载和停止策略：%w", err)
				}
				var containers []runningContainer
				if err := json.Unmarshal(data, &containers); err != nil {
					return nil, err
				}
				stop, err := containersToStop(containers, sources, mounts, volumeByName)
				if err != nil {
					return nil, err
				}
				state.Containers = append(state.Containers, stop...)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if pausePanel {
		units, err := runningBackupPanelUnits(ctx)
		if err != nil {
			return nil, err
		}
		state.Units = units
	}

	if len(state.Containers)+len(state.Units) == 0 {
		return func() error { return nil }, nil
	}
	data, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	if err := atomicWrite(filepath.Join(stateDir, otarecovery.PausedRuntimeName), data); err != nil {
		return nil, err
	}
	resume := func() error { return resumeApplications(stateDir) }
	for _, unit := range state.Units {
		if err := exec.CommandContext(ctx, "/usr/bin/systemctl", "stop", unit).Run(); err != nil {
			return nil, errors.Join(fmt.Errorf("cannot stop %s", unit), resume())
		}
	}
	for _, id := range state.Containers {
		if _, err := docker(ctx, "stop", id); err != nil {
			return nil, errors.Join(fmt.Errorf("cannot stop container %s", id), resume())
		}
	}
	return resume, nil
}

type pausedRuntime = otarecovery.PausedRuntime

func readPausedRuntime(stateDir string) (pausedRuntime, error) {
	var state pausedRuntime
	raw, err := os.ReadFile(filepath.Join(stateDir, otarecovery.PausedRuntimeName))
	if err != nil {
		return state, err
	}
	err = json.Unmarshal(raw, &state)
	return state, err
}

// queueCleanupDockerRecovery reuses the persistent resume record after a
// worker or maintenance-service interruption. The normal unit consumes it
// only after the daemon and its configured storage are available.
func queueCleanupDockerRecovery(stateDir string) (bool, error) {
	state, err := readPausedRuntime(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !state.RestartDocker {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, otaTool, "runtime-allowed").Run(); err != nil {
		return true, err
	}
	if resetPending(otarecovery.RuntimeHoldPath) {
		return true, errors.New("容器服务仍在等待 OTA 受管恢复")
	}
	return true, exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-block", "start",
		"docker.socket", "docker.service", "htool-ssd-resume.service").Run()
}

func resumeApplications(stateDir string) error {
	file := filepath.Join(stateDir, otarecovery.PausedRuntimeName)
	state, err := readPausedRuntime(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if state.RestartDocker {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if runningServiceProcess(ctx, "docker.service", "dockerd") == "" {
			return errors.New("Docker 尚未启动，保留应用恢复记录")
		}
	}
	remaining := pausedRuntime{RestartDocker: state.RestartDocker}
	var result error
	var knownContainers []string
	if len(state.Containers) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		list, err := docker(ctx, "ps", "-aq", "--no-trunc")
		cancel()
		if err == nil {
			knownContainers = append([]string{}, strings.Fields(string(list))...)
		}
	}
	for _, id := range state.Containers {
		if knownContainers != nil && !containerListed(knownContainers, id) {
			fmt.Fprintf(os.Stderr, "maintenance: skip removed container %s\n", id)
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		_, err := docker(ctx, "start", id)
		cancel()
		if err != nil {
			remaining.Containers = append(remaining.Containers, id)
			result = errors.Join(result, fmt.Errorf("failed to restart container %s", id))
		}
	}
	for _, unit := range state.Units {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		err := exec.CommandContext(ctx, "/usr/bin/systemctl", "start", unit).Run()
		if err != nil {
			state, _ := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "-p", "LoadState", "--value", unit).Output()
			if strings.TrimSpace(string(state)) == "not-found" {
				fmt.Fprintf(os.Stderr, "maintenance: skip removed service %s\n", unit)
				err = nil
			}
		}
		cancel()
		if err != nil {
			remaining.Units = append(remaining.Units, unit)
			result = errors.Join(result, fmt.Errorf("failed to restart %s", unit))
		}
	}
	if len(remaining.Containers)+len(remaining.Units) > 0 {
		data, err := json.Marshal(remaining)
		if err != nil {
			return errors.Join(result, err)
		}
		return errors.Join(result, atomicWrite(file, data))
	}
	if err := os.Remove(file); err != nil {
		return err
	}
	return syncDirectory(stateDir)
}

func containerListed(ids []string, id string) bool {
	for _, candidate := range ids {
		if id != "" && strings.HasPrefix(candidate, id) {
			return true
		}
	}
	return false
}

func runningBackupPanelUnits(ctx context.Context) ([]string, error) {
	output, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "list-units", "--type=service", "--state=running",
		"--plain", "--no-legend", "1panel*.service").Output()
	if err != nil {
		return nil, fmt.Errorf("无法确认运行中的 1Panel 服务：%w", err)
	}
	var units []string
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && strings.HasPrefix(fields[0], "1panel") && strings.HasSuffix(fields[0], ".service") {
			units = append(units, fields[0])
		}
	}
	return units, nil
}

func prepareBackupDocker(ctx context.Context, stateDir string) (*otarecovery.DockerReferences, error) {
	if backupSSDStoreUnavailable() != nil {
		return nil, nil
	}
	if err := resumeApplications(stateDir); err != nil {
		return nil, err
	}
	if _, err := os.Stat("/run/docker.sock"); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	snapshot, err := otarecovery.ReadDockerBackupSnapshot(ctx)
	return &snapshot, err
}

func writeBackup(ctx context.Context, stateDir string, dst io.Writer, m portable.Manifest, sources []backupSource, snapshot *otarecovery.DockerReferences) (partial bool, archiveErr, resumeErr error) {
	if m.Kind != "backup" {
		partial, archiveErr = writeBackupArchive(ctx, dst, m, sources)
		return
	}
	copyData := func() error {
		partial, archiveErr = writeBackupArchive(ctx, dst, m, sources)
		return archiveErr
	}
	if snapshot != nil {
		var units []string
		for _, source := range sources {
			if source.Status == "ready" && strings.HasPrefix(source.Kind, "panel-") {
				units, archiveErr = runningBackupPanelUnits(ctx)
				if archiveErr != nil {
					return
				}
				break
			}
		}
		completed := false
		err := otarecovery.WithDockerAndUnitsStopped(ctx, stateDir, *snapshot, units, func() error {
			err := copyData()
			completed = err == nil
			return err
		})
		if completed {
			resumeErr = err
		} else {
			archiveErr = err
		}
		return
	}
	// No online daemon was available during the inventory. Fence Docker
	// startup and refuse to copy if a daemon appeared in the meantime.
	if err := otarecovery.CheckDockerStartGuard(ctx); err != nil {
		return false, err, nil
	}
	guard, err := otarecovery.LockDockerCleanup(syscall.LOCK_EX)
	if err != nil {
		return false, err, nil
	}
	defer guard.Close()
	if err := otarecovery.CheckDockerOffline(ctx); err != nil {
		return false, err, nil
	}
	resume, err := pauseOfflineBackupPanel(ctx, stateDir, sources)
	if err != nil {
		guard.Close()
		if resume != nil {
			return false, err, resume()
		}
		return false, err, nil
	}
	defer func() {
		guard.Close()
		resumeErr = resume()
	}()
	_ = copyData()
	return
}

func pauseOfflineBackupPanel(ctx context.Context, stateDir string, sources []backupSource) (func() error, error) {
	resume := func() error { return resumeApplications(stateDir) }
	// Do not overwrite a Docker recovery record while its daemon is offline.
	if resetPending(filepath.Join(stateDir, otarecovery.PausedRuntimeName)) {
		return nil, errors.New("先完成上一次维护的应用恢复")
	}
	for _, source := range sources {
		if source.Status != "ready" || !strings.HasPrefix(source.Kind, "panel-") {
			continue
		}
		units, err := runningBackupPanelUnits(ctx)
		if err != nil {
			return nil, err
		}
		if len(units) == 0 {
			break
		}
		data, err := json.Marshal(pausedRuntime{Units: units})
		if err != nil {
			return nil, err
		}
		if err := atomicWrite(filepath.Join(stateDir, otarecovery.PausedRuntimeName), data); err != nil {
			return nil, err
		}
		for _, unit := range units {
			if err := exec.CommandContext(ctx, "/usr/bin/systemctl", "stop", unit).Run(); err != nil {
				return resume, fmt.Errorf("无法暂停 %s：%w", unit, err)
			}
		}
		return resume, nil
	}
	return func() error { return nil }, nil
}

func writeBackupArchive(ctx context.Context, dst io.Writer, m portable.Manifest, sources []backupSource) (bool, error) {
	if m.Kind == "backup" {
		mounts, err := readResetMounts(ctx)
		if err != nil {
			return false, err
		}
		for i, source := range sources {
			if source.Status == "ready" && source.path != "" {
				mountID, err := backupStorageMount(ctx, source.path, mounts, source.Kind)
				if err != nil {
					return false, fmt.Errorf("%s: %w", source.Name, err)
				}
				sources[i].ssdMountID = mountID
				metadata, err := backupSourceMetadata(sources[i])
				if err != nil {
					return false, fmt.Errorf("%s: %w", source.Name, err)
				}
				sources[i].Root = metadata
			}
		}
		m, err = backupManifestForSources(m, sources)
		if err != nil {
			return false, err
		}
	}
	writer, err := portable.NewWriter(dst, m)
	if err != nil {
		return false, err
	}
	for _, source := range sources {
		if source.Status == "ready" {
			if source.warn != "" {
				writer.Warn(source.ID, source.warn)
			}
			if err := copySource(ctx, writer, source); err != nil {
				return false, fmt.Errorf("%s: %w", source.Kind, err)
			}
		}
	}
	return writer.HasIssues(), writer.Close()
}

func backupSourceMetadata(source backupSource) (*portable.DirectoryMetadata, error) {
	if source.ssdMountID == "" {
		return readDirectoryMetadata(source.path)
	}
	file, path, err := pinSSDBackupDir(source.path, source.ssdMountID)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	return directoryBackupMetadata(path, info)
}

func backupSSDStoreUnavailable() error {
	state, err := readSSDMigration()
	if err != nil {
		return err
	}
	if state.blocksRuntime() {
		return errors.New("容器存储迁移进行中，未采集容器数据")
	}
	if state.State == "active" {
		if err := ssdRuntimeAllowed(); err != nil {
			return fmt.Errorf("SSD 容器存储未就绪，未采集容器数据：%w", err)
		}
	}
	return nil
}

func backupStorageMount(ctx context.Context, path string, mounts []resetMount, kind string) (string, error) {
	if kind == "ssd-apps" {
		_, mountID, err := ssdAppsBackupStorage(ctx, path, mounts)
		return mountID, err
	}
	if kind != "volume" {
		return "", maintenancePathMount(path, mounts)
	}
	state, err := readSSDMigration()
	if err != nil {
		return "", err
	}
	if state.State != "active" {
		return "", maintenancePathMount(path, mounts)
	}
	if !managedDockerVolume(path) {
		return "", errors.New("Docker 卷未使用固件管理的 SSD 路径")
	}
	// While the SSD is authoritative, the lower eMMC path can have the
	// same name. Never apply the ordinary userdata fallback to a volume.
	verified, err := activeSSDMounts(mounts)
	if err != nil {
		return "", err
	}
	active := coveringMount(path, mounts)
	if !slices.Contains(verified, active) {
		return "", errors.New("Docker 卷未位于活动 SSD，已跳过 eMMC 旧副本")
	}
	for _, mount := range mounts {
		if mount.Target != "" && mountedUnder(mount.Target, path) {
			return "", fmt.Errorf("备份卷包含独立挂载：%s", mount.Target)
		}
	}
	return ssdBackupMountID(ctx, active)
}
