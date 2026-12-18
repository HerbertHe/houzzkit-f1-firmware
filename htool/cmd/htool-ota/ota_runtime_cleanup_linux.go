package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

func pruneRuntimeRepair(id uint64, revision string) error {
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
	if err := checkDormantDeploymentReferences(ctx, state.Retained); err != nil {
		return err
	}
	snapshot, err := otarecovery.ReadDockerCleanupSnapshot(ctx)
	if err != nil {
		return err
	}
	return otarecovery.WithDockerStopped(ctx, maintenanceStatePath, snapshot, func() error {
		if err := checkDormantDeploymentReferences(ctx, state.Retained); err != nil {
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
	})
}

func checkDormantDeploymentReferences(ctx context.Context, retained []uint64) error {
	args := []string{"check-ota-compose-cleanup"}
	for _, seq := range retained {
		args = append(args, strconv.FormatUint(seq, 10))
	}
	out, err := exec.CommandContext(ctx, "/usr/local/bin/htoold", args...).CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail == "" {
			detail = err.Error()
		}
		return fmt.Errorf("无法核对旧部署的 Compose 引用：%s", detail)
	}
	return nil
}
