package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
)

type dockerContainer struct {
	Name   string
	State  struct{ Running bool }
	Mounts []struct {
		Type, Source, Destination, Name, Driver, Mode, Propagation string
		RW                                                         bool
	}
	HostConfig struct {
		Mounts []struct {
			Type, Target  string
			VolumeOptions *struct {
				NoCopy  bool
				Subpath string
			}
		}
	}
	Config struct {
		Image  string
		Labels map[string]string
	}
}

func (c dockerContainer) composeFiles() []string {
	label := c.Config.Labels["com.docker.compose.project.config_files"]
	var files []string
	for _, file := range strings.Split(label, ",") {
		if file = strings.TrimSpace(file); file != "" && file != "-" {
			files = append(files, file)
		}
	}
	return files
}

func scanDockerContainers(ctx context.Context, visit func(dockerContainer)) error {
	raw, err := docker(ctx, "ps", "-aq")
	if err != nil {
		return errors.New("无法列出 Docker 容器")
	}
	ids := strings.Fields(string(raw))
	for start := 0; start < len(ids); start += 64 {
		batch := ids[start:min(start+64, len(ids))]
		data, err := docker(ctx, append([]string{"inspect", "--type", "container"}, batch...)...)
		var containers []dockerContainer
		if err != nil || json.Unmarshal(data, &containers) != nil || len(containers) != len(batch) {
			return errors.New("无法核对全部容器的挂载和 Compose 部署文件")
		}
		for _, container := range containers {
			visit(container)
		}
	}
	return ctx.Err()
}

func resolveDockerHostPath(path string) (string, error) {
	if !rooted(path) {
		return "", errors.New("宿主路径不明确")
	}
	return filepath.EvalSymlinks(path)
}

func fixedDockerRuntimePath(path string, writable bool) bool {
	return path == "/run/docker.sock" || path == "/var/run/docker.sock" ||
		!writable && (path == "/etc/localtime" || path == "/etc/timezone")
}

func dockerRuntimeMount(path, resolved string, writable bool, mount resetMount) bool {
	if mount.Fstype == "devtmpfs" && mountedUnder(resolved, "/dev") ||
		!writable && (mount.Fstype == "sysfs" || mount.Fstype == "proc") {
		return true
	}
	// D-Bus and udev recreate these endpoints under /run on each boot.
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
