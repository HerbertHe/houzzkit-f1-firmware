//go:build !linux

package main

import (
	"errors"
	"net/http"
)

func (m *maintenance) handleSSDMigration(w http.ResponseWriter, _ *http.Request, _ string) {
	maintenanceError(w, errors.New("SSD migration requires Linux"))
}
func recoverSSDMigration() error            { return nil }
func ssdOTARuntime(string) error            { return errors.New("SSD runtime requires Linux") }
func watchSSDRuntime() error                { return nil }
func ssdRuntimeAllowed() error              { return errors.New("SSD runtime requires Linux") }
func ssdPrepareRuntime(string, bool) error  { return errors.New("SSD runtime requires Linux") }
func resumeSSDMigrationApplications() error { return errors.New("SSD runtime requires Linux") }
