package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

func ssdMountSpace(mount ssdMount) (uint64, bool) {
	bytes, _, ok := ssdMountCapacity(mount)
	return bytes, ok
}

func ssdMountCapacity(mount ssdMount) (uint64, uint64, bool) {
	if mount.ID == "" || !filepath.IsAbs(mount.Target) {
		return 0, 0, false
	}
	// Pin the mount before reading space. A path can resolve to eMMC after
	// an unmount, or to a different mount stacked over the recorded one.
	const openPath = 0x200000 // Linux O_PATH
	fd, err := syscall.Open(filepath.Join("/proc/1/root", mount.Target), openPath|syscall.O_CLOEXEC, 0)
	if err != nil {
		return 0, 0, false
	}
	defer syscall.Close(fd)
	info, err := os.ReadFile("/proc/self/fdinfo/" + strconv.Itoa(fd))
	if err != nil || !ssdMountIDMatches(string(info), mount.ID.String()) {
		return 0, 0, false
	}
	var stat syscall.Statfs_t
	if err := syscall.Fstatfs(fd, &stat); err != nil {
		return 0, 0, false
	}
	unit := stat.Frsize
	if unit == 0 {
		unit = stat.Bsize
	}
	return uint64(stat.Bavail) * uint64(unit), stat.Ffree, true
}
