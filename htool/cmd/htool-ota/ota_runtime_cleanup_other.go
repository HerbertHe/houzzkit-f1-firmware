//go:build !linux

package main

import "errors"

func pruneRuntimeRepair(uint64) error { return errors.New("OTA runtime cleanup requires Linux") }
