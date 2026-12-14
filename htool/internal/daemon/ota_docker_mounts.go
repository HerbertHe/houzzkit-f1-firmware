package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

type otaContainer struct {
	Name   string
	Mounts []struct {
		Type, Source string
		RW           bool
	}
	Config struct {
		Labels map[string]string
	}
}

func checkDockerOTAMounts(ctx context.Context) error {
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
		return err
	}
	result, err := docker(ctx, "ps", "-aq")
	if err != nil {
		return errors.New("OTA 无法列出容器")
	}
	var blockers []error
	check := func(name, path string, writable, runtimeFiles bool) {
		if err := verifyOTADockerPath(path, writable, runtimeFiles, userdata, mounts, ssdMounts...); err != nil {
			blockers = append(blockers, fmt.Errorf("%s 的 %q：%w", name, path, err))
		}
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
				check(name+" 的 Compose 文件", file, true, false)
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
		if volume.Driver == "local" && (slices.Contains(flags, "bind") || slices.Contains(flags, "rbind") || filepath.IsAbs(device)) {
			check("Docker 卷 "+volume.Name, device, true, false)
		}
	}
	return errors.Join(blockers...)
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
	if slices.Contains(ssdMounts, mount) || mount == userdata && mountedUnder(resolved, userdata.Target) {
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
