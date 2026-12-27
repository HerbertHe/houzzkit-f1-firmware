package daemon

import (
	"context"
	"encoding/json"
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

func TestTailscaleRemoteRoutesRequireAdmin(t *testing.T) {
	h := newWebHandler()
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		path := tailscaleURL
		if method == http.MethodPost {
			path += "/operate"
		}
		ctx := context.WithValue(context.Background(), http.LocalAddrContextKey,
			&net.TCPAddr{IP: net.ParseIP("100.80.0.2"), Port: 443})
		req := httptest.NewRequestWithContext(ctx, method, "https://100.80.0.2"+path, nil)
		req.Header.Set("X-Htool-Tailscale-Local", "1")
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s returned %d", method, resp.Code)
		}
	}
	if !maintenanceRoutes[tailscaleURL+"/operate"].password {
		t.Fatal("control mutations must recheck the administrator password")
	}
}

func TestTailscaleAddressCanOpenTheAuthenticatedWorkbench(t *testing.T) {
	h := newWebHandler()
	h.request = func(*setupRequest) result { return result{State: "complete"} }
	h.authenticate = func(string) result { return result{State: "authenticated"} }
	ctx := context.WithValue(context.Background(), http.LocalAddrContextKey,
		&net.TCPAddr{IP: net.ParseIP("100.80.0.2"), Port: 443})
	r := httptest.NewRequestWithContext(ctx, "POST", "https://100.80.0.2/api/v1/login",
		strings.NewReader(`{"password":"test-password"}`))
	r.Header.Set("Origin", "https://100.80.0.2")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	cookies := w.Result().Cookies()
	if w.Code != http.StatusOK || len(cookies) != 1 {
		t.Fatalf("could not log in over the tailnet: %d", w.Code)
	}
	r = httptest.NewRequestWithContext(ctx, "GET", "https://100.80.0.2"+tailscalePage, nil)
	r.AddCookie(cookies[0])
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "tailscale-enable") {
		t.Fatalf("could not open the remote maintenance page: %d", w.Code)
	}
}

func TestTailscaleLocalControlUsesConnectionAddresses(t *testing.T) {
	for _, tc := range []struct {
		local, remote string
		want          bool
	}{
		{"192.168.1.2", "192.168.1.10:2345", true},
		{"fd01::2", "[fd01::3]:2345", true},
		{"100.80.0.2", "192.168.1.10:2345", false},
		{"192.168.1.2", "100.80.0.10:2345", false},
		{"fd01::2", "[fd7a:115c:a1e0::2]:2345", false},
		{"192.168.1.2", "8.8.8.8:2345", false},
	} {
		req := httptest.NewRequest("POST", "https://houzzkit.local"+tailscaleURL+"/operate", nil)
		req.Header.Set("X-Htool-Tailscale-Local", "1")
		req.RemoteAddr = tc.remote
		ctx := context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP(tc.local)})
		if got := tailscaleLocalRequest(req.WithContext(ctx)); got != tc.want {
			t.Errorf("local %s remote %s: got %v", tc.local, tc.remote, got)
		}
	}
}

func TestTailscaleStatusAndAuthenticationURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://login.tailscale.com/a/01234":          true,
		"http://login.tailscale.com/a/01234":           false,
		"https://login.tailscale.com.evil.example/a/x": false,
		"https://someone@login.tailscale.com/a/x":      false,
		"https://login.tailscale.com/admin":            false,
	} {
		if validTailscaleLoginURL(raw) != want {
			t.Errorf("invalid URL check for %q", raw)
		}
	}
	status := tailscaleStatus{State: "connecting"}
	applyTailscaleStatus(&status, tailscaleBackend{BackendState: "Running", TailscaleIPs: []string{"100.80.12.34", "fd7a:115c:a1e0::2", "192.168.1.2", "bogus"}})
	if status.State != "connected" || strings.Join(status.Addresses, " ") != "100.80.12.34 fd7a:115c:a1e0::2" {
		t.Fatalf("unexpected status %+v", status)
	}
}

func TestTailscaleDefaultsAndIsolatedUnits(t *testing.T) {
	cfg, err := readTailscaleConfig(filepath.Join(t.TempDir(), "absent"))
	if err != nil || cfg.Enabled || cfg.StopPending {
		t.Fatalf("unexpected default config %+v, %v", cfg, err)
	}
	raw, err := os.ReadFile("../../systemd/htool-tailscaled.json")
	if err != nil {
		t.Fatal(err)
	}
	var policy struct {
		AcceptDNS, AcceptRoutes, RunSSHServer, RunWebClient bool
		AdvertiseRoutes                                     []string
		ExitNode, NetfilterMode                             string
	}
	if err := json.Unmarshal(raw, &policy); err != nil {
		t.Fatal(err)
	}
	if policy.AcceptDNS || policy.AcceptRoutes || policy.RunSSHServer || policy.RunWebClient ||
		len(policy.AdvertiseRoutes) != 0 || policy.ExitNode != "" || policy.NetfilterMode != "off" {
		t.Fatalf("unexpected native node policy: %+v", policy)
	}
	for _, name := range []string{"htoold.service", "htool-web.socket", "htool-ota-confirm.service", "htool-userdata-identity.service"} {
		data, err := os.ReadFile(filepath.Join("../../systemd", name))
		if err != nil || strings.Contains(string(data), "tailscale") {
			t.Fatalf("%s depends on optional remote maintenance: %v", name, err)
		}
	}
	for _, name := range []string{"htool-tailscale.service", "htool-tailscaled.service"} {
		data, err := os.ReadFile(filepath.Join("../../systemd", name))
		if err != nil || strings.Contains(string(data), "docker") ||
			strings.Contains(string(data), "ssd") || strings.Contains(string(data), "htool-maintenance") {
			t.Fatalf("%s depends on application services: %v", name, err)
		}
	}
}

func TestTailscaleDisableCancelsPendingLogin(t *testing.T) {
	var c tailscaleController
	loginStarted := make(chan struct{})
	loginCanceled := make(chan struct{})
	run := func(ctx context.Context, input tailscaleChange) error {
		switch input.Action {
		case "enable", "login":
			c.mu.Lock()
			c.loginURL = "https://login.tailscale.com/a/old"
			c.mu.Unlock()
			close(loginStarted)
			<-ctx.Done()
			close(loginCanceled)
			return ctx.Err()
		case "disable":
			select {
			case <-loginCanceled:
			default:
				return errors.New("disable raced with live login")
			}
			return nil
		default:
			return errors.New("unexpected operation")
		}
	}
	first, err := c.start(tailscaleChange{Action: "enable"}, "first-admin", run)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(first.cancel)
	select {
	case <-loginStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("login did not start")
	}
	if _, err := c.start(tailscaleChange{Action: "access"}, "other-admin", run); err == nil {
		t.Fatal("unrelated operation must not interrupt a pending login")
	}
	stop, err := c.start(tailscaleChange{Action: "disable"}, "other-admin", run)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop.cancel)
	select {
	case <-stop.done:
	case <-time.After(2 * time.Second):
		t.Fatal("disable waited for the pending login timeout")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active != nil || c.loginURL != "" || c.notice != "" || c.owner != "other-admin" {
		t.Fatal("the canceled login left stale operation state")
	}
}

func TestTailscaleFailedDisablePersistsAndCanRetry(t *testing.T) {
	serviceFailure := errors.New("systemctl stop failed")
	cfg := tailscaleConfig{Enabled: true}
	commit := func(next tailscaleConfig) error {
		cfg = next
		return nil
	}
	err := stopTailscale(context.Background(), commit, func(context.Context) error {
		return serviceFailure
	})
	if !errors.Is(err, serviceFailure) || cfg.Enabled || !cfg.StopPending {
		t.Fatalf("unconfirmed shutdown must remain pending: %+v, %v", cfg, err)
	}
	wire, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var reloaded tailscaleConfig
	if err := json.Unmarshal(wire, &reloaded); err != nil {
		t.Fatal(err)
	}
	for _, local := range []bool{false, true} {
		status := tailscaleStatus{Local: local}
		if !applyTailscaleStopStatus(&status, reloaded) || status.CanRetryDisable != local || status.State != "disable_failed" {
			t.Fatalf("unexpected pending shutdown status: %+v", status)
		}
	}
	if err := stopTailscale(context.Background(), commit, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled || cfg.StopPending {
		t.Fatalf("retry did not converge to disabled: %+v", cfg)
	}
}

func TestTailscaleLoginOutputWarningsAndSuccessiveJSON(t *testing.T) {
	input := strings.NewReader(`Warning: informational message
{"BackendState":"NeedsLogin","AuthURL":"https://evil.example/a/secret"}
{bad json
{
 "AuthURL": "https://login.tailscale.com/a/example",
 "BackendState": "NeedsLogin"
}
{"BackendState":"Running"}
{"Error":"x509: certificate invalid (private <secret>)"}
`)
	var urls []string
	diagnostic := readTailscaleLoginOutput(input, func(value string) { urls = append(urls, value) })
	if len(urls) != 1 || urls[0] != "https://login.tailscale.com/a/example" {
		t.Fatalf("did not recover valid authorization URL: %d URLs", len(urls))
	}
	if !strings.Contains(diagnostic, "TLS") || strings.Contains(diagnostic, "secret") {
		t.Fatalf("diagnostic was not safely classified")
	}
}

func TestTailscaleBoundedDiagnostics(t *testing.T) {
	b := tailscaleBuffer{limit: 5}
	if n, err := b.Write([]byte("abcdefgh")); n != 8 || err != nil {
		t.Fatalf("writer interrupted child: %d %v", n, err)
	}
	if n, err := b.Write([]byte("ijkl")); n != 4 || err != nil || b.buffer.String() != "abcde" {
		t.Fatal("output not bounded")
	}
	for _, raw := range []string{
		"lookup example.invalid: no such host (tskey-auth-secret)",
		"x509: certificate expired https://login.tailscale.com/a/secret",
		"timeout waiting for control server: tskey-auth-secret",
		"permission denied: tskey-auth-secret",
		"private data not classifiable",
	} {
		d := tailscaleDiagnostic(raw)
		if strings.Contains(d, "secret") || strings.Contains(d, "example.invalid") || strings.Contains(d, "https://") {
			t.Fatal("diagnostic leaked private content")
		}
		if raw != "private data not classifiable" && d == "" {
			t.Fatalf("missing known diagnostic")
		}
	}
}

func TestTailscaleLoginURLFromStatusOwnerExpiryAndCompletion(t *testing.T) {
	now := time.Now()
	const url = "https://login.tailscale.com/a/example"
	c := tailscaleController{owner: "origin", loginUntil: now.Add(tailscaleLoginTTL), generation: 4, notice: "login timeout"}
	backend := tailscaleBackend{BackendState: "NeedsLogin", AuthURL: url}
	get := func(local bool, owner string, gen uint64, when time.Time, backend tailscaleBackend) *tailscaleStatus {
		s := &tailscaleStatus{Local: local, Enabled: true, State: "connecting"}
		applyTailscaleStatus(s, backend)
		c.applyLoginStatus(s, backend, true, owner, gen, when)
		return s
	}
	if got := get(false, "origin", 4, now, backend); got.LoginURL != "" {
		t.Fatal("remote session received authorization URL")
	}
	if got := get(true, "other", 4, now, backend); got.LoginURL != "" {
		t.Fatal("another local session received authorization URL")
	}
	if got := get(true, "origin", 3, now, backend); got.LoginURL != "" {
		t.Fatal("outdated poll returned URL")
	}
	if got := get(true, "origin", 4, now, backend); got.LoginURL != url || got.Busy {
		t.Fatal("status fallback failed after CLI exit")
	}
	backend.AuthURL = ""
	if got := get(true, "origin", 4, now, backend); got.LoginURL != url {
		t.Fatal("pending URL lost before expiry")
	}
	if got := get(true, "origin", 4, now.Add(tailscaleLoginTTL), backend); got.LoginURL != "" || c.loginURL != "" {
		t.Fatal("expired URL retained")
	}
	c.loginUntil = now.Add(tailscaleLoginTTL)
	c.loginURL = url
	for _, state := range []string{"Stopped", "NoState"} {
		if got := get(true, "origin", 4, now, tailscaleBackend{BackendState: state}); got.LoginURL != "" {
			t.Fatal("stale URL shown for unavailable backend")
		}
	}
	got := get(true, "origin", 4, now, tailscaleBackend{BackendState: "Running", TailscaleIPs: []string{"100.64.1.2"}})
	if got.LoginURL != "" || got.Notice != "" || c.loginURL != "" || !c.loginUntil.IsZero() {
		t.Fatal("connected state retained authorization or stale error")
	}
	c.loginUntil = now.Add(tailscaleLoginTTL)
	c.loginURL = url
	got = get(true, "origin", 4, now, tailscaleBackend{BackendState: "NeedsMachineAuth", AuthURL: url})
	if got.LoginURL != "" || c.loginURL != "" || got.State != "approval" {
		t.Fatal("approval state retained login URL")
	}
}

func TestTailscaleLoginFailureKeepsOwnerWindowButDisableClears(t *testing.T) {
	var c tailscaleController
	run := func(ctx context.Context, input tailscaleChange) error {
		if input.Action == "login" {
			c.mu.Lock()
			c.loginURL = "https://login.tailscale.com/a/fixture"
			c.mu.Unlock()
			return errors.New("safe test failure")
		}
		return nil
	}
	first, err := c.start(tailscaleChange{Action: "login"}, "origin", run)
	if err != nil {
		t.Fatal(err)
	}
	<-first.done
	c.mu.Lock()
	if c.active != nil || c.loginURL == "" || c.loginUntil.IsZero() || c.notice == "" {
		c.mu.Unlock()
		t.Fatal("failed command lost pending owner window")
	}
	c.mu.Unlock()
	stop, err := c.start(tailscaleChange{Action: "disable"}, "other", run)
	if err != nil {
		t.Fatal(err)
	}
	<-stop.done
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loginURL != "" || !c.loginUntil.IsZero() || c.notice != "" {
		t.Fatal("disable left authorization state")
	}
}
