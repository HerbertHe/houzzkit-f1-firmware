//go:build !linux

package daemon

import (
	"context"
	"errors"
)

func (*maintenance) startOTARetainedCopy(otaRuntimeRepairRequest, func()) error {
	return errors.New("数据提取需要设备端 Linux")
}
func (*maintenance) recoverOTACopy(maintenanceJob) error { return nil }
func otaHasAdoptedDocker(uint64) bool                    { return false }
func cleanupOTACopyStage(context.Context, string) error {
	return errors.New("数据提取需要设备端 Linux")
}
