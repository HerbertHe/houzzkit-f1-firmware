package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const otaAppsSSDPath = "/mnt/ssd/apps"

func backupSSDApps(ctx context.Context, mounts []resetMount) *backupSource {
	expected := ssdAppsBackupExpected()
	binding, bindingErr := readSSDBinding(ssdBindingPath())
	if !expected && (bindingErr != nil || binding.Pending) && coveringMount(otaAppsSSDPath, mounts).Target == "/" {
		return nil
	}
	source := pathSource("ssd-apps", "SSD 应用数据", otaAppsSSDPath)
	if !expected && source.Status == "skipped" && coveringMount(otaAppsSSDPath, mounts).Target == ssdTarget {
		return nil
	}
	if _, _, err := ssdAppsBackupStorage(ctx, otaAppsSSDPath, mounts); err != nil {
		source.Status, source.Note = "unavailable", err.Error()
	} else if expected && source.Status == "skipped" {
		source.Status, source.Note = "unavailable", "已登记的 SSD 应用目录不存在"
	}
	return &source
}

func rejectNestedStorage(path string, mounts []resetMount) error {
	for _, mount := range mounts {
		if mount.Target != "" && mount.Target != path && mountedUnder(mount.Target, path) {
			return fmt.Errorf("路径内存在子挂载：%s", mount.Target)
		}
	}
	return nil
}

func ssdAppsBackupStorage(ctx context.Context, path string, mounts []resetMount) (string, string, error) {
	if path != otaAppsSSDPath {
		return "", "", errors.New("无效的 SSD 应用目录")
	}
	if err := rejectNestedStorage(path, mounts); err != nil {
		return "", "", err
	}
	if info, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) &&
		(err != nil || !info.IsDir() || !realDirectory(path)) {
		return "", "", errors.New("SSD 应用目录不可用或包含符号链接")
	}
	return ssdAppsBackupMount(ctx, filepath.Dir(path), coveringMount(path, mounts))
}
