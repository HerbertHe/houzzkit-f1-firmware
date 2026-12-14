package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFirmwareRoutesRequireAdminAndSameOrigin(t *testing.T) {
	h := newWebHandler()
	h.request = func(*setupRequest) result { return result{State: "complete"} }
	h.authenticate = func(string) result { return result{State: "authenticated"} }
	origin := "https://" + deviceHostname
	for _, path := range []string{"/api/v1/firmware", "/api/v1/firmware/check", "/api/v1/firmware/ota", otaProgressURL, "/api/v1/firmware/ota/preflight", "/api/v1/firmware/ota/stage", "/api/v1/firmware/ota/install", "/api/v1/firmware/ota/discard"} {
		method := http.MethodGet
		if path != "/api/v1/firmware" && path != "/api/v1/firmware/ota" && path != otaProgressURL {
			method = http.MethodPost
		}
		w := workbenchRequest(h, method, path, "", origin, nil)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s returned %d", path, w.Code)
		}
	}
	login := workbenchRequest(h, http.MethodPost, "/api/v1/login", `{"password":"test-password"}`, origin, nil)
	cookies := login.Result().Cookies()
	if login.Code != http.StatusOK || len(cookies) != 1 {
		t.Fatal("test login failed")
	}
	for _, path := range []string{"/api/v1/firmware/check", "/api/v1/firmware/ota/preflight", "/api/v1/firmware/ota/stage", "/api/v1/firmware/ota/install", "/api/v1/firmware/ota/discard"} {
		w := workbenchRequest(h, http.MethodPost, path, "", "https://other.local", cookies[0])
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "请求来源") {
			t.Fatalf("cross-origin %s returned %d: %s", path, w.Code, w.Body)
		}
	}
	for _, path := range []string{"/api/v1/firmware/ota/stage", "/api/v1/firmware/ota/install", "/api/v1/firmware/ota/discard"} {
		w := workbenchRequest(h, http.MethodPost, path, "", origin, cookies[0])
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "管理员密码") {
			t.Fatalf("%s without reauthentication returned %d: %s", path, w.Code, w.Body)
		}
	}
}

func TestOTAProgressStreamsInitialSnapshot(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest(http.MethodGet, otaProgressURL, nil).WithContext(ctx)
	r.Header.Set("Accept", "text/event-stream")
	w := httptest.NewRecorder()
	(&maintenance{}).firmwareProgress(w, r)
	if got := w.Header().Get("Content-Type"); got != "text/event-stream" || !w.Flushed {
		t.Fatalf("expected a flushed event stream, got %q", got)
	}
	body, ok := strings.CutPrefix(w.Body.String(), "data: ")
	var event struct{ Phase string }
	if !ok || !strings.HasSuffix(body, "\n\n") || json.Unmarshal([]byte(body), &event) != nil || event.Phase == "" {
		t.Fatalf("invalid initial progress event: %q", w.Body.String())
	}
}
