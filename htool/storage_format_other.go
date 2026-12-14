//go:build !linux

package main

import (
	"errors"
	"net/http"
)

func (m *maintenance) formatStorage(w http.ResponseWriter, _ *http.Request, _ string) {
	maintenanceError(w, errors.New("磁盘格式化需要 Linux"))
}
