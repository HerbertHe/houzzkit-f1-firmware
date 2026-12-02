package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFixedCoordinatorStatus(t *testing.T) {
	alias := filepath.Join(t.TempDir(), "zigbee_dongle")
	check := func(device, want string) {
		t.Helper()
		if got := inspectCoordinator(device, alias); got.State != want || got.Device != device {
			t.Fatalf("inspectCoordinator(%q) = %+v, want state %q", device, got, want)
		}
	}
	check(filepath.Join(filepath.Dir(alias), "ttyUSB0"), "missing")
	check("/dev/null", "waiting")
	check(filepath.Dir(alias), "error")
	if err := os.Symlink("/dev/zero", alias); err != nil {
		t.Fatal(err)
	}
	check("/dev/null", "error")
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", alias); err != nil {
		t.Fatal(err)
	}
	check("/dev/null", "connected")
}

func TestRetainLastThreeBoots(t *testing.T) {
	var history []bootReport
	for _, id := range []string{"a", "b", "c", "d", "c"} {
		history = retainBootReport(history, bootReport{BootID: id})
	}
	if len(history) != 3 || history[0].BootID != "d" || history[1].BootID != "c" || history[2].BootID != "b" {
		t.Fatalf("unexpected retained order: %+v", history)
	}
}

func TestRecoverBootReports(t *testing.T) {
	m := &hardwareManager{stateDir: t.TempDir()}
	active := filepath.Join(m.stateDir, bootReportsFile)
	backup := filepath.Join(m.stateDir, invalidBootReportsFile)
	corrupt := []byte(`[{"bootId":`)
	if err := os.WriteFile(active, corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.loadReports(); !errors.Is(err, errInvalidBootReports) {
		t.Fatalf("expected invalid history, got %v", err)
	}
	if _, err := os.Stat(backup); !os.IsNotExist(err) {
		t.Fatalf("read-only lookup moved the invalid history: %v", err)
	}
	if history, err := m.recoverReports(); err != nil || len(history) != 0 {
		t.Fatalf("invalid history did not recover: %+v, %v", history, err)
	}
	if data, err := os.ReadFile(backup); err != nil || string(data) != string(corrupt) {
		t.Fatalf("invalid history was not preserved: %q, %v", data, err)
	}
	report := bootReport{
		BootID:  "12345678-1234-1234-1234-123456789abc",
		Checked: time.Now().UTC(),
		Checks:  []bootCheck{{Name: "eMMC", State: "ready"}},
	}
	if err := saveHardwareState(active, retainBootReport(nil, report)); err != nil {
		t.Fatal(err)
	}
	if history, err := m.recoverReports(); err != nil || len(history) != 1 || history[0].BootID != report.BootID {
		t.Fatalf("new report was not retained: %+v, %v", history, err)
	}
}

func TestBootReportReadFailureIsNotQuarantined(t *testing.T) {
	m := &hardwareManager{stateDir: t.TempDir()}
	active := filepath.Join(m.stateDir, bootReportsFile)
	if err := os.Mkdir(active, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.recoverReports(); err == nil || errors.Is(err, errInvalidBootReports) {
		t.Fatalf("expected filesystem error, got %v", err)
	}
	if info, err := os.Stat(active); err != nil || !info.IsDir() {
		t.Fatalf("unreadable path was moved: %v", err)
	}
}

func TestHardwareEndpointsRejectAnonymousRequests(t *testing.T) {
	h := newWebHandler()
	h.request = func(*setupRequest) result {
		t.Fatal("anonymous hardware request reached the account or hardware backend")
		return result{}
	}
	ctx := context.WithValue(context.Background(), http.LocalAddrContextKey,
		&net.TCPAddr{IP: net.ParseIP("192.168.55.1"), Port: 443})
	for _, tc := range []struct {
		method, path, origin string
		code                 int
	}{
		{"GET", "/api/v1/hardware", "", 401},
		{"GET", "/api/v1/hardware/boot-reports", "", 401},
		{"POST", "/api/v1/hardware/binding", "https://houzzkit.local", 404},
	} {
		r := httptest.NewRequestWithContext(ctx, tc.method, "https://houzzkit.local"+tc.path, strings.NewReader(""))
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Fatalf("%s %s returned %d, want %d", tc.method, tc.path, w.Code, tc.code)
		}
	}
}

func TestBootChecksRetrySlowHardware(t *testing.T) {
	if !checksNeedRetry([]bootCheck{{Name: "Wi-Fi", State: "missing"}}) ||
		!checksNeedRetry([]bootCheck{{Name: "蓝牙", State: "enumerated"}}) ||
		!checksNeedRetry([]bootCheck{{Name: "Zigbee", State: "missing"}}) {
		t.Fatal("late enumeration did not request another sample")
	}
	if checksNeedRetry([]bootCheck{
		{Name: "NVMe", State: "optional-absent"},
		{Name: "Wi-Fi", State: "enumerated"},
	}) {
		t.Fatal("optional hardware delayed reporting")
	}
}
