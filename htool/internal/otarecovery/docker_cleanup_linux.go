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
func CheckDockerStartGuard(ctx context.Context) error {
	condition, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--value", "--property=ExecCondition", "docker.service").Output()
	if err != nil || !strings.Contains(string(condition), "/usr/local/bin/htool-ota runtime-allowed") {
		return errors.New("Docker 服务缺少维护期间的启动保护")
	}
	return nil
}

func ReadDockerCleanupSnapshot(ctx context.Context) (DockerReferences, error) {
	return readDockerSnapshot(ctx, "check-ota-runtime-cleanup")
}

func ReadDockerBackupSnapshot(ctx context.Context) (DockerReferences, error) {
	return readDockerSnapshot(ctx, "check-docker-backup")
}

func readDockerSnapshot(ctx context.Context, action string) (DockerReferences, error) {
	if err := CheckDockerStartGuard(ctx); err != nil {
		return DockerReferences{}, err
	}
	var snapshot DockerReferences
	out, err := exec.CommandContext(ctx, "/usr/local/bin/htoold", action).CombinedOutput()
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
func WithDockerStopped(ctx context.Context, stateDir string, snapshot DockerReferences, operation func() error) error {
	return WithDockerAndUnitsStopped(ctx, stateDir, snapshot, nil, operation)
}

func WithDockerAndUnitsStopped(ctx context.Context, stateDir string, snapshot DockerReferences, units []string, operation func() error) (result error) {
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
	if err := writeDockerResumeRecord(paused, PausedRuntime{Containers: snapshot.Containers, Units: units, RestartDocker: true}); err != nil {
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
	for _, unit := range units {
		if err := exec.CommandContext(ctx, "/usr/bin/systemctl", "stop", unit).Run(); err != nil {
			return fmt.Errorf("无法停止 %s，数据未写入归档：%w", unit, err)
		}
	}
	if err := exec.CommandContext(ctx, "/usr/bin/systemctl", "stop", "docker.socket", "docker.service").Run(); err != nil {
		return errors.New("无法停止 Docker 和其套接字，数据继续保留")
	}
	if err := verifyDockerStopped(ctx, dockerMaintenanceCommand, true); err != nil {
		return err
	}
	if err := VerifyDockerReferences(ctx, "ota-docker-reference-digest", snapshot); err != nil {
		return err
	}
	return operation()
}

func dockerMaintenanceCommand(ctx context.Context, path string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, path, args...).Output()
}

// CheckDockerOffline is used under the startup guard for an export that
// inventoried no live Docker daemon. An idle containerd is harmless.
func CheckDockerOffline(ctx context.Context) error {
	return verifyDockerStopped(ctx, dockerMaintenanceCommand, false)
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
