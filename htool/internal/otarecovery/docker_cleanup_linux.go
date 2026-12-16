package otarecovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const runtimeCleanupLock = "/run/houzzkit-ota-runtime-cleanup.lock"

func LockDockerCleanup(mode int) (*os.File, error) {
	f, err := os.OpenFile(runtimeCleanupLock, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// ReadDockerCleanupSnapshot verifies the unit guard, then inventories the live daemon.
func ReadDockerCleanupSnapshot(ctx context.Context) (DockerReferences, error) {
	// Use the same start condition as trial boot. If a customized unit has
	// removed it, do not try to exclude competing Docker clients.
	condition, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--value", "--property=ExecCondition", "docker.service").Output()
	if err != nil || !strings.Contains(string(condition), "/usr/local/bin/htool-ota runtime-allowed") {
		return DockerReferences{}, errors.New("Docker 服务缺少清理期间的启动保护")
	}
	var snapshot DockerReferences
	out, err := exec.CommandContext(ctx, "/usr/local/bin/htoold", "check-ota-runtime-cleanup").CombinedOutput()
	if err != nil {
		return snapshot, fmt.Errorf("无法核对容器引用：%s", strings.TrimSpace(string(out)))
	}
	if json.Unmarshal(out, &snapshot) != nil || len(snapshot.Digest) != 64 {
		return snapshot, errors.New("无法核对 Docker 配置快照")
	}
	return snapshot, nil
}

// WithDockerStopped excludes Docker writers and rechecks the approved snapshot.
// The caller holds the shared maintenance lock until the operation finishes.
func WithDockerStopped(ctx context.Context, stateDir string, snapshot DockerReferences, operation func() error) (result error) {
	guard, err := LockDockerCleanup(syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer guard.Close()
	paused := filepath.Join(stateDir, PausedRuntimeName)
	if _, err := os.Lstat(paused); !errors.Is(err, os.ErrNotExist) {
		return errors.New("先完成上一次维护的容器恢复")
	}
	// A running daemon with zero running containers still needs to come back.
	if err := writeDockerResumeRecord(paused, PausedRuntime{Containers: snapshot.Containers, RestartDocker: true}); err != nil {
		return err
	}
	defer func() {
		// Release the start condition before queuing recovery. Docker's
		// ExecStartPost resumes the saved containers after the maintenance lock.
		guard.Close()
		resume, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := exec.CommandContext(resume, "/usr/bin/systemctl", "--no-block", "start", "docker.socket", "docker.service", "htool-ssd-resume.service").Run(); err != nil {
			result = errors.Join(result, fmt.Errorf("无法排队恢复 Docker 服务：%w", err))
		}
	}()
	if err := exec.CommandContext(ctx, "/usr/bin/systemctl", "stop", "docker.socket", "docker.service").Run(); err != nil {
		return errors.New("无法停止 Docker 和其套接字，数据继续保留")
	}
	for _, unit := range []string{"docker.service", "docker.socket"} {
		out, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--value", "--property=ActiveState", unit).Output()
		if err != nil || strings.TrimSpace(string(out)) != "inactive" {
			return errors.New("无法确认 Docker 已停写，数据继续保留")
		}
	}
	// Verify that Docker's shutdown did not leave a live containerd task
	// in a private mount namespace after the daemon and socket went away.
	namespaces, err := exec.CommandContext(ctx, "/usr/bin/ctr", "namespaces", "list", "-q").Output()
	if err != nil {
		return errors.New("无法确认容器运行时已停写，数据继续保留")
	}
	for _, namespace := range strings.Fields(string(namespaces)) {
		tasks, err := exec.CommandContext(ctx, "/usr/bin/ctr", "--namespace", namespace, "tasks", "list", "-q").Output()
		if err != nil || strings.TrimSpace(string(tasks)) != "" {
			return errors.New("仍有容器任务或无法核对任务状态，数据继续保留")
		}
	}
	if err := VerifyDockerReferences(ctx, "ota-docker-reference-digest", snapshot); err != nil {
		return err
	}
	return operation()
}

func writeDockerResumeRecord(path string, record PausedRuntime) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".htool-docker-resume-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func VerifyDockerReferences(ctx context.Context, action string, snapshot DockerReferences) error {
	paths, err := json.Marshal(snapshot.Paths)
	if err != nil {
		return err
	}
	check := exec.CommandContext(ctx, "/usr/local/bin/htoold", action)
	check.Stdin = bytes.NewReader(paths)
	out, err := check.CombinedOutput()
	if err != nil {
		return fmt.Errorf("无法复核 Docker 引用：%s", strings.TrimSpace(string(out)))
	}
	if strings.TrimSpace(string(out)) != snapshot.Digest {
		return errors.New("Docker 持久配置发生变化，数据继续保留")
	}
	return nil
}
