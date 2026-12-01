//go:build !linux

package main

import "errors"

func downloadDevice(dir string) error { return livePreflight(dir) }
func pruneDevice() error              { return livePreflight("") }
func discardDevice() error            { return livePreflight("") }

func stageValidation(string) error { return livePreflight("") }

func livePreflight(string) error {
	return errors.New("device preflight requires Linux on a provisioned HOUZZkit F1")
}

func confirmDevice() error {
	return errors.New("OTA boot confirmation requires Linux on a provisioned device")
}

func requestInstall(string) error {
	return errors.New("OTA installation requires Linux on a provisioned device")
}
func runtimeAllowed() error { return errors.New("OTA runtime guard requires Linux") }

func recoveryUSBLoader() error { return errors.New("Rockchip USB Loader requires Linux") }

func recoveryInit() error { return errors.New("OTA Recovery requires Linux") }

func trialDeadline() error { return errors.New("OTA trial deadline requires Linux") }
