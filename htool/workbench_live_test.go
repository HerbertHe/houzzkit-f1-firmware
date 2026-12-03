package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLiveCPUUsesCounterDeltas(t *testing.T) {
	previous := parseCPUTicks("cpu 100 0 20 200 10 0 0 0 50 0")
	current := parseCPUTicks("cpu 130 0 30 250 20 0 0 0 60 0")
	if got := previous.usage(current); got == nil || *got != 40 {
		t.Fatalf("CPU usage = %v, want 40%%", got)
	}
	if previous.usage(parseCPUTicks("cpu malformed")) != nil || current.usage(previous) != nil {
		t.Fatal("invalid or reset counters produced a percentage")
	}
}

func TestDockerOutputKeepsOnlyBoundedTail(t *testing.T) {
	for _, sizes := range [][2]int{{maxDockerLogBytes - 1, 100}, {4, maxDockerLogBytes + 200}} {
		first, last := bytes.Repeat([]byte("a"), sizes[0]), bytes.Repeat([]byte("b"), sizes[1])
		var out dockerOutput
		out.Write(first)
		out.Write(last)
		full := append(first, last...)
		if !out.truncated || !bytes.Equal(out.data, full[len(full)-maxDockerLogBytes:]) {
			t.Fatalf("incorrect tail for write sizes %v", sizes)
		}
	}
}

func TestWorkspaceSocketRequiresSessionAndOrigin(t *testing.T) {
	h := newWebHandler()
	h.sessions.expires["admin"] = time.Now().Add(time.Minute)
	ctx := context.WithValue(context.Background(), http.LocalAddrContextKey, &net.TCPAddr{
		IP: net.ParseIP("192.168.55.1"), Port: 443,
	})
	for _, tc := range []struct {
		origin string
		cookie bool
		status int
	}{
		{"https://houzzkit.local", false, http.StatusUnauthorized},
		{"https://other.local", true, http.StatusForbidden},
		{"", true, http.StatusForbidden},
	} {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "https://houzzkit.local/api/v1/workspace/socket?topic=hardware", nil)
		req.Header.Set("Origin", tc.origin)
		if tc.cookie {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "admin"})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("origin %q returned %d, want %d", tc.origin, rec.Code, tc.status)
		}
	}
}

func TestWorkbenchReadinessRequiresSetupOrLogin(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     int
		location string
		ready    bool
	}{
		{"first boot", http.StatusFound, "/welcome", true},
		{"initialized", http.StatusFound, "/login", true},
		{"account service unavailable", http.StatusServiceUnavailable, "", false},
		{"unexpected response", http.StatusOK, "", false},
		{"external redirect", http.StatusFound, "https://elsewhere.invalid/login", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodHead || r.URL.Path != "/" {
					t.Errorf("unexpected readiness request: %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set("Location", tc.location)
				w.WriteHeader(tc.code)
			}))
			defer server.Close()
			client := server.Client()
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			if got := workbenchReady(client, server.URL); got != tc.ready {
				t.Errorf("workbenchReady = %v, want %v", got, tc.ready)
			}
		})
	}
}
