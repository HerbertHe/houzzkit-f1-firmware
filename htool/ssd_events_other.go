//go:build !linux

package main

import "context"

func ssdDeviceEvents(context.Context) <-chan struct{} { return nil }

func ssdMountSpace(ssdMount) (uint64, bool) { return 0, false }
