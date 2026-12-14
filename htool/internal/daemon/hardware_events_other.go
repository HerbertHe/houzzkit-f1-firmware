//go:build !linux

package daemon

import "os"

func sameDeviceNumber(os.FileInfo, string) bool { return false }

func hardwareEvents() <-chan struct{} { return nil }
