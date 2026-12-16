package main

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

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const runtimeCleanupLock = "/run/houzzkit-ota-runtime-cleanup.lock"

func lockRuntimeCleanup(mode int) (*os.File, error) {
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

func pruneRuntimeRepair(id uint64, revision string) (result error) {
	unlock, err := lockOTAMaintenance()
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Lstat(otaTask); !errors.Is(err, os.ErrNotExist) {
		return errors.New("固件升级尚未收尾")
	}
	active, err := deploymentSequence()
	if err != nil || active != id {
		return errors.New("恢复记录与当前部署不符")
	}
	if _, err := os.Lstat(otarecovery.RuntimeHoldPath); !errors.Is(err, os.ErrNotExist) {
		return errors.New("容器恢复仍处于暂停状态")
	}
	state, err := otarecovery.ReadRuntimeHold("/", otarecovery.RuntimeCleanupPath)
	if err != nil || state.Deployment != active || state.CleanupRevision() != revision {
		return errors.New("没有与当前系统匹配的旧部署清理任务")
	}
	if !state.Recovered {
		return errors.New("请先完成容器恢复并核对数据")
	}
	if err := runtimeAllowed(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	disk, err := runningDirectoryDisk(ctx, active)
	if err != nil {
		return err
	}
	// Use the same start condition as trial boot. If a customized unit has
	// removed it, do not try to exclude competing Docker clients.
	condition, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--value", "--property=ExecCondition", "docker.service").Output()
	if err != nil || !strings.Contains(string(condition), "/usr/local/bin/htool-ota runtime-allowed") {
		return errors.New("Docker 服务缺少清理期间的启动保护")
	}
	var snapshot otarecovery.DockerReferences
	out, err := exec.CommandContext(ctx, "/usr/local/bin/htoold", "check-ota-runtime-cleanup").CombinedOutput()
	if err != nil {
		return fmt.Errorf("无法核对容器引用：%s", strings.TrimSpace(string(out)))
	}
	if json.Unmarshal(out, &snapshot) != nil || len(snapshot.Digest) != 64 {
		return errors.New("无法核对 Docker 配置快照")
	}
	guard, err := lockRuntimeCleanup(syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer guard.Close()
	paused := filepath.Join(maintenanceStatePath, otarecovery.PausedRuntimeName)
	if _, err := os.Lstat(paused); !errors.Is(err, os.ErrNotExist) {
		return errors.New("先完成上一次维护的容器恢复")
	}
	// A running daemon with zero running containers still needs to come back.
	if err := writeDeviceJSON(paused, otarecovery.PausedRuntime{Containers: snapshot.Containers, RestartDocker: true}); err != nil {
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
		return errors.New("无法停止 Docker 和其套接字，旧部署继续保留")
	}
	for _, unit := range []string{"docker.service", "docker.socket"} {
		out, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--value", "--property=ActiveState", unit).Output()
		if err != nil || strings.TrimSpace(string(out)) != "inactive" {
			return errors.New("无法确认 Docker 已停写，旧部署继续保留")
		}
	}
	// Verify that Docker's shutdown did not leave a live containerd task
	// in a private mount namespace after the daemon and socket went away.
	namespaces, err := exec.CommandContext(ctx, "/usr/bin/ctr", "namespaces", "list", "-q").Output()
	if err != nil {
		return errors.New("无法确认容器运行时已停写，旧部署继续保留")
	}
	for _, namespace := range strings.Fields(string(namespaces)) {
		tasks, err := exec.CommandContext(ctx, "/usr/bin/ctr", "--namespace", namespace, "tasks", "list", "-q").Output()
		if err != nil || strings.TrimSpace(string(tasks)) != "" {
			return errors.New("仍有容器任务或无法核对任务状态，旧部署继续保留")
		}
	}
	if err := verifyDockerReferences(ctx, "ota-docker-reference-digest", snapshot); err != nil {
		return err
	}
	for _, deployment := range state.Retained {
		if err := removeCandidateDirectories(disk, deployment, false); err != nil {
			return err
		}
	}
	if err := os.Remove(otarecovery.RuntimeCleanupPath); err != nil {
		return err
	}
	return syncDir(filepath.Dir(otarecovery.RuntimeCleanupPath))
}

func verifyDockerReferences(ctx context.Context, action string, snapshot otarecovery.DockerReferences) error {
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
		return errors.New("Docker 持久配置发生变化，旧部署继续保留")
	}
	return nil
}
