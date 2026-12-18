package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func restoreStorage(ctx context.Context, target string, mounts []resetMount) (identity, mountID string, err error) {
	if target == otaAppsSSDPath {
		return ssdAppsBackupStorage(ctx, target, mounts)
	}
	if managedDockerVolume(target) {
		mountID, err = backupStorageMount(ctx, target, mounts, "volume")
		if err != nil || mountID == "" {
			return "", "", err
		}
		binding, err := readSSDBinding(ssdBindingPath())
		if err != nil || binding.Pending || ssdBindingID(binding) == "" {
			return "", "", errors.New("无法确认卷所在的 SSD")
		}
		return ssdBindingID(binding), mountID, nil
	}
	return "", "", maintenancePathMount(target, mounts)
}

func hasSSDRestoreChanges(tx restoreTransaction) bool {
	for _, change := range tx.Changes {
		if change.StorageIdentity != "" {
			return true
		}
	}
	return false
}

func pendingSSDRestore() (bool, error) {
	tx, err := readTransaction(filepath.Join(maintenanceDir, "restore-transaction.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return hasSSDRestoreChanges(tx), err
}

func recoverMountedSSDRestore() error {
	pending, err := pendingSSDRestore()
	if err != nil || !pending {
		return err
	}
	return recoverRestoreStartup(false)
}

func verifyRestoreStorage(ctx context.Context, change restoreChange, mounts []resetMount) (string, error) {
	identity, mountID, err := restoreStorage(ctx, change.Target, mounts)
	if err != nil {
		return "", err
	}
	if identity != change.StorageIdentity {
		return "", errors.New("还原目标所在的 SSD 已变化，请接回本次还原使用的 SSD")
	}
	if identity == "" {
		return "", maintenancePathMount(change.Stage, mounts)
	}
	for _, path := range []string{change.Stage, change.Previous} {
		if coveringMount(path, mounts) != coveringMount(change.Target, mounts) {
			return "", fmt.Errorf("还原暂存或旧副本路径有独立挂载：%s", path)
		}
		if err := rejectNestedStorage(path, mounts); err != nil {
			return "", err
		}
	}
	return mountID, nil
}

func pinRestoreStorage(ctx context.Context, change restoreChange, mounts []resetMount) (*os.File, error) {
	mountID, err := verifyRestoreStorage(ctx, change, mounts)
	if err != nil || mountID == "" {
		return nil, err
	}
	file, _, err := pinSSDBackupDir(filepath.Dir(change.Target), mountID)
	return file, err
}
