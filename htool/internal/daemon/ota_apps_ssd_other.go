//go:build !linux

package daemon

import (
	"context"
	"errors"
)

func registerOTAAppsSSD(context.Context) error                          { return errors.New("SSD 登记需要 Linux") }
func otaAppsSSDMount(context.Context, []resetMount) (resetMount, error) { return resetMount{}, nil }
func isOTAAppsPath(string) bool                                         { return false }

func ssdAppsBackupExpected() bool { return false }

func ssdAppsBackupMount(context.Context, string, resetMount) (string, string, error) {
	return "", "", errors.New("SSD 应用数据需要 Linux")
}
