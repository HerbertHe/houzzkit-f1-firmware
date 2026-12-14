package daemon

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"syscall"
)

func ssdDeviceEvents(ctx context.Context) <-chan struct{} {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return nil
	}
	mask := uint32(syscall.IN_CREATE | syscall.IN_DELETE | syscall.IN_ATTRIB | syscall.IN_MOVED_TO | syscall.IN_MOVED_FROM)
	if _, err := syscall.InotifyAddWatch(fd, "/dev", mask); err != nil {
		_ = syscall.Close(fd)
		return nil
	}
	file := os.NewFile(uintptr(fd), "ssd-device-events")
	events := make(chan struct{}, 1)
	stop := context.AfterFunc(ctx, func() { _ = file.Close() })
	go func() {
		defer stop()
		defer file.Close()
		buffer := make([]byte, 8192)
		for {
			n, err := file.Read(buffer)
			if err != nil {
				return
			}
			if containsSSDDeviceEvent(buffer[:n]) {
				select {
				case events <- struct{}{}:
				default:
				}
			}
		}
	}()
	return events
}

func containsSSDDeviceEvent(records []byte) bool {
	for len(records) >= syscall.SizeofInotifyEvent {
		size := int(binary.NativeEndian.Uint32(records[12:16]))
		records = records[syscall.SizeofInotifyEvent:]
		if size < 0 || size > len(records) {
			break
		}
		name := bytes.TrimRight(records[:size], "\x00")
		// Whole-disk and partition nodes arrive independently. Either can
		// invalidate the snapshot, which always reconciles against the mount table.
		if ssdDiskName.Match(name) || ssdPartitionName.Match(name) {
			return true
		}
		records = records[size:]
	}
	return false
}
