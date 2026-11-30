package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestFirmwareRoutesRequireAdminAndSameOrigin(t *testing.T) {
	h := newWebHandler()
	h.request = func(*setupRequest) result { return result{State: "complete"} }
	h.authenticate = func(string) result { return result{State: "authenticated"} }
	origin := "https://" + deviceHostname
	for _, path := range []string{"/api/v1/firmware", "/api/v1/firmware/check", "/api/v1/firmware/ota", "/api/v1/firmware/ota/preflight", "/api/v1/firmware/ota/stage", "/api/v1/firmware/ota/discard"} {
		method := http.MethodGet
		if path != "/api/v1/firmware" && path != "/api/v1/firmware/ota" {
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
	for _, path := range []string{"/api/v1/firmware/check", "/api/v1/firmware/ota/preflight", "/api/v1/firmware/ota/stage", "/api/v1/firmware/ota/discard"} {
		w := workbenchRequest(h, http.MethodPost, path, "", "https://other.local", cookies[0])
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "请求来源") {
			t.Fatalf("cross-origin %s returned %d: %s", path, w.Code, w.Body)
		}
	}
	for _, path := range []string{"/api/v1/firmware/ota/stage", "/api/v1/firmware/ota/discard"} {
		w := workbenchRequest(h, http.MethodPost, path, "", origin, cookies[0])
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "管理员密码") {
			t.Fatalf("%s without reauthentication returned %d: %s", path, w.Code, w.Body)
		}
	}
}
