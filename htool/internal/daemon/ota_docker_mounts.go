package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type otaContainer struct {
	Name   string
	State  struct{ Running bool }
	Mounts []struct {
		Type, Source string
		RW           bool
	}
	Config struct {
		Labels map[string]string
	}
}

func checkDockerOTAMounts(ctx context.Context) error {
	return checkDockerOTAReferences(ctx, false, nil)
}

func checkDockerOTAReferences(ctx context.Context, projects bool, record func(string) error) error {
	var blockers []error
	err := inspectDockerOTAMounts(ctx, projects, true, func(item otaDockerData) {
		if item.State == "review" {
			blockers = append(blockers, fmt.Errorf("%s 的 %q：%s", item.Name, item.Path, item.Detail))
		} else if record != nil && item.State == "protected" {
			if err := record(item.Path); err != nil {
				blockers = append(blockers, err)
			}
		}
	})
	return errors.Join(err, errors.Join(blockers...))
}

func inspectDockerOTAMounts(ctx context.Context, projects, dockerRunning bool, emit func(otaDockerData)) error {
	mounts, err := readResetMounts(ctx, "--task", "1")
	if err != nil {
		return err
	}
	_, userdata, err := resetFilesystem(mounts)
	if err != nil || userdata.Target != "/userdata" {
		return errors.New("OTA 无法确认 Docker 数据所在的 eMMC userdata 挂载")
	}
	ssdMounts, err := activeSSDMounts(mounts)
	if err != nil {
		if !projects {
			return err
		}
		emit(otaDockerData{Name: "SSD 存储", State: "review", Detail: err.Error()})
	}
	apps, appsErr := otaAppsSSDMount(ctx, mounts)
	if appsErr != nil {
		if !projects {
			return appsErr
		}
		emit(otaDockerData{Name: "SSD 应用数据", State: "review", Detail: appsErr.Error()})
	} else if apps.Target != "" {
		ssdMounts = append(ssdMounts, apps)
	}
	check := func(name, path string, writable, runtimeFiles bool) bool {
		item := otaDockerData{Name: name, Path: path, State: "protected"}
		if err := verifyOTADockerPath(path, writable, runtimeFiles, userdata, mounts, ssdMounts...); err != nil {
			item.State, item.Detail = "review", err.Error()
		} else if runtimeFiles && !isOTAManagedPath(path, userdata, mounts, ssdMounts...) {
			item.State = "runtime"
		}
		emit(item)
		return item.State == "protected"
	}
	var scanner *otaComposeScan
	if projects {
		scanner = newOTAComposeScan(ctx, check, emit)
		scanner.scanDefaultProjects()
		if _, err := os.Stat(userdataPanel); err == nil {
			check("1Panel 数据目录", "/opt/1panel", false, false)
			for _, part := range []string{"db", "apps", "conf", "docker", "backup", "www", "log"} {
				path := filepath.Join(userdataPanel, part)
				if composeFileExists(path) {
					check("1Panel "+part, path, false, false)
				}
			}
		}
		if !dockerRunning {
			return errors.New("Docker 未运行，已盘点本机项目文件，容器与卷暂无法核对")
		}
	}
	result, err := docker(ctx, "ps", "-aq")
	if err != nil {
		return errors.New("OTA 无法列出容器")
	}
	ids := strings.Fields(string(result))
	for start := 0; start < len(ids); start += 64 {
		batch := ids[start:min(start+64, len(ids))]
		data, err := docker(ctx, append([]string{"inspect", "--type", "container"}, batch...)...)
		var containers []otaContainer
		if err != nil || json.Unmarshal(data, &containers) != nil || len(containers) != len(batch) {
			return errors.New("OTA 无法核对全部容器的挂载和 Compose 部署文件")
		}
		for _, container := range containers {
			name := "容器 " + strings.TrimPrefix(container.Name, "/")
			if projects {
				state := "stopped"
				if container.State.Running {
					state = "running"
				}
				emit(otaDockerData{Name: name, State: state})
			}
			for _, mount := range container.Mounts {
				if mount.Type == "bind" {
					check(name, mount.Source, mount.RW, true)
				}
			}
			label := container.Config.Labels["com.docker.compose.project.config_files"]
			directory := container.Config.Labels["com.docker.compose.project.working_dir"]
			if directory != "" {
				check(name+" 的 Compose 工作目录", directory, true, false)
			}
			for _, file := range strings.Split(label, ",") {
				if file = strings.TrimSpace(file); file == "" || file == "-" {
					continue
				}
				if scanner != nil {
					scanner.scan(name, file, directory)
				} else {
					check(name+" 的 Compose 文件", file, true, false)
				}
			}
		}
	}
	volumes, err := localVolumes(ctx)
	if err != nil {
		return errors.New("OTA 无法核对 Docker 本地卷")
	}
	for _, volume := range volumes {
		device := volume.Options["device"]
		flags := strings.Split(volume.Options["o"], ",")
		name := "Docker 卷 " + volume.Name
		switch {
		case volume.Driver == "local" && (slices.Contains(flags, "bind") || slices.Contains(flags, "rbind") || filepath.IsAbs(device)):
			check(name, device, true, false)
		case !projects:
			if filepath.IsAbs(volume.Mountpoint) {
				check(name, volume.Mountpoint, true, false)
			}
		case volume.Driver != "local" || device != "" || len(volume.Options) != 0:
			emit(otaDockerData{Name: name, State: "review", Detail: "请核对外部卷的后端、凭据和升级后可用性"})
		default:
			check(name, volume.Mountpoint, true, false)
		}
	}
	return ctx.Err()
}

func isOTAManagedPath(path string, userdata resetMount, mounts []resetMount, ssdMounts ...resetMount) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	mount := coveringMount(resolved, mounts)
	return otaProtectedMount(resolved, mount, userdata, ssdMounts)
}

func verifyOTADockerPath(path string, writable, runtimeFiles bool, userdata resetMount, mounts []resetMount, ssdMounts ...resetMount) error {
	if !rooted(path) {
		return errors.New("宿主路径不明确")
	}
	if runtimeFiles {
		if !writable && (path == "/etc/localtime" || path == "/etc/timezone") {
			return nil
		}
		if path == "/run/docker.sock" || path == "/var/run/docker.sock" {
			return nil
		}
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return errors.New("无法定位宿主路径")
	}
	mount := coveringMount(resolved, mounts)
	if otaProtectedMount(resolved, mount, userdata, ssdMounts) {
		return nil
	}
	if runtimeFiles && (mount.Fstype == "devtmpfs" && mountedUnder(resolved, "/dev") ||
		!writable && (mount.Fstype == "sysfs" || mount.Fstype == "proc") ||
		isOTAReadOnlyHostRuntimeDir(path, resolved, writable, mount)) {
		return nil
	}
	return errors.New("该路径未位于受保护的 userdata，在线升级前请迁移数据并更新容器配置")
}

// D-Bus and udev recreate these endpoints under /run on each boot. Keep the
// exception limited to the supported read-only binds, even if /run is tmpfs.
func isOTAReadOnlyHostRuntimeDir(path, resolved string, writable bool, mount resetMount) bool {
	if writable || mount.Target != "/run" || mount.Fstype != "tmpfs" {
		return false
	}
	switch path {
	case "/run/dbus", "/var/run/dbus":
		return resolved == "/run/dbus"
	case "/run/udev", "/var/run/udev":
		return resolved == "/run/udev"
	default:
		return false
	}
}

func otaProtectedMount(path string, mount, userdata resetMount, ssd []resetMount) bool {
	if mount == userdata && mountedUnder(path, userdata.Target) {
		return true
	}
	return slices.Contains(ssd, mount) && (mount.Target != ssdTarget || isOTAAppsPath(path))
}
