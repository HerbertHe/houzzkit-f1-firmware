package otarecovery

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

func verifyDockerStopped(ctx context.Context, run func(context.Context, string, ...string) ([]byte, error), socketStopped bool) error {
	state := func(unit string) (string, error) {
		out, err := run(ctx, "/usr/bin/systemctl", "show", "--value", "--property=ActiveState", unit)
		return strings.TrimSpace(string(out)), err
	}
	if status, err := state("docker.service"); err != nil || status != "inactive" && status != "failed" {
		return errors.New("无法确认 Docker 已停写，数据继续保留")
	}
	if socketStopped {
		if status, err := state("docker.socket"); err != nil || status != "inactive" {
			return errors.New("无法确认 Docker 套接字已停止，数据继续保留")
		}
	}
	status, err := state("containerd.service")
	if err != nil {
		return err
	}
	if status == "inactive" || status == "failed" {
		// containerd shims can outlive a failed or stopped containerd.
		output, err := run(ctx, "/usr/bin/ps", "-e", "-o", "comm=")
		if err != nil {
			return err
		}
		for _, name := range strings.Fields(string(output)) {
			if strings.HasPrefix(filepath.Base(name), "containerd-shim") {
				return errors.New("containerd 已停止但仍有容器进程，数据继续保留")
			}
		}
		return nil
	}
	namespaces, err := run(ctx, "/usr/bin/ctr", "namespaces", "list", "-q")
	if err != nil {
		return errors.New("无法确认容器运行时已停写，数据继续保留")
	}
	for _, namespace := range strings.Fields(string(namespaces)) {
		tasks, err := run(ctx, "/usr/bin/ctr", "--namespace", namespace, "tasks", "list", "-q")
		if err != nil || strings.TrimSpace(string(tasks)) != "" {
			return errors.New("仍有容器任务或无法核对任务状态，数据继续保留")
		}
	}
	return nil
}
