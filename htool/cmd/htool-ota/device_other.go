//go:build !linux

package main

import "errors"

func downloadDevice(dir string) error { return livePreflight(dir) }
func pruneDevice() error              { return livePreflight("") }
func discardDevice() error            { return livePreflight("") }

func livePreflight(string) error {
	return errors.New("device preflight requires Linux on a provisioned HOUZZkit F1")
}
