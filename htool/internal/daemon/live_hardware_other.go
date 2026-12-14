//go:build !linux

package daemon

func filesystemSpace(string) (uint64, uint64, bool) { return 0, 0, false }
