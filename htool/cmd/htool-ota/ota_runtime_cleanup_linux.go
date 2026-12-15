package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

func pruneRuntimeRepair(id uint64) error {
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
	if err != nil || state.Deployment != active {
		return errors.New("没有与当前系统匹配的旧部署清理任务")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	// Compose and container data must all be outside the old deployments.
	if err := checkOTAIdentity(ctx); err != nil {
		return err
	}
	disk, err := runningDirectoryDisk(ctx, active)
	if err != nil {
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
