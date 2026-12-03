//go:build !linux

package main

func filesystemSpace(string) (uint64, uint64, bool) { return 0, 0, false }
