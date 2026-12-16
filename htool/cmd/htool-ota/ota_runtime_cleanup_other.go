//go:build !linux

package main

import "errors"

func pruneRuntimeRepair(uint64, string) error {
	return errors.New("OTA runtime cleanup requires Linux")
}
