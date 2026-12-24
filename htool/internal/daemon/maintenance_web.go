package daemon

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

type maintenanceRoute struct {
	method   string
	password bool
	transfer bool
}

var maintenanceRoutes = map[string]maintenanceRoute{
	otaRuntimeRepairURL:                 {method: "POST", password: true, transfer: true},
	otaDockerPlanURL:                    {method: "GET"},
	tailscaleURL:                        {method: "GET"},
	tailscaleURL + "/operate":           {method: "POST", password: true},
	mcpURL:                              {method: "GET"},
	mcpURL + "/operate":                 {method: "POST", password: true},
	ssdMigrationURL:                     {method: "GET", transfer: true},
	ssdMigrationURL + "/operate":        {method: "POST", password: true, transfer: true},
	ssdSetupURL:                         {method: "POST", password: true, transfer: true},
	ssdInventoryURL:                     {method: "GET"},
	storageFormatURL:                    {method: "GET", transfer: true},
	storageFormatURL + "/operate":       {method: "POST", password: true, transfer: true},
	"/api/v1/storage/removable":         {method: "GET"},
	"/api/v1/storage/removable/operate": {method: "POST", password: true},
	"/api/v1/network":                   {method: "GET"},
	"/api/v1/network/scan":              {method: "POST"},
	"/api/v1/network/configure":         {method: "POST", password: true},
	otaProgressURL:                      {method: "GET"},
	"/api/v1/firmware/ota":              {method: "GET"},
	"/api/v1/firmware/ota/proxy":        {method: "POST", password: true},
	"/api/v1/firmware/ota/preflight":    {method: "POST"},
	"/api/v1/firmware/ota/retry-panel":  {method: "POST", password: true},
	"/api/v1/firmware/ota/install":      {method: "POST", password: true},
	"/api/v1/firmware/ota/stage":        {method: "POST", password: true},
	"/api/v1/firmware/ota/discard":      {method: "POST", password: true},
	"/api/v1/storage/reset-preview":     {method: "GET"},
	"/api/v1/storage/reset":             {method: "POST", password: true},
	cleanupInventoryURL:                 {method: "GET"},
	"/api/v1/storage/usage":             {method: "GET"},
	"/api/v1/storage/inventory":         {method: "GET"},
	"/api/v1/containers":                {method: "GET"},
	"/api/v1/containers/logs":           {method: "GET"},
	"/api/v1/storage/tasks":             {method: "GET"},
	"/api/v1/storage/export":            {method: "POST", password: true},
	"/api/v1/storage/download":          {method: "GET", transfer: true},
	"/api/v1/storage/upload":            {method: "POST", password: true, transfer: true},
	"/api/v1/storage/plan":              {method: "GET", transfer: true},
	"/api/v1/storage/restore":           {method: "POST", password: true},
	retryRestoreURL:                     {method: "POST", password: true, transfer: true},
	"/api/v1/storage/cleanup-preview":   {method: "GET"},
	"/api/v1/storage/cleanup":           {method: "POST", password: true, transfer: true},
	"/api/v1/storage/discard":           {method: "POST", password: true},
	"/api/v1/logs":                      {method: "GET"},
	"/api/v1/logs/export":               {method: "POST", password: true},
	"/api/v1/logs/download":             {method: "GET", transfer: true},
	"/api/v1/logs/clear-preview":        {method: "GET"},
	"/api/v1/logs/clear":                {method: "POST", password: true},
}

var maintenanceProxy = localMaintenanceProxy(maintenanceSocket)
var tailscaleProxy = localMaintenanceProxy(tailscaleControlSocket)

func localMaintenanceProxy(socket string) httputil.ReverseProxy {
	return httputil.ReverseProxy{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", socket)
			},
			IdleConnTimeout: 15 * time.Second,
		},
		FlushInterval: -1,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme = "http"
			p.Out.URL.Host = "localhost"
			p.Out.Host = "localhost"
			p.Out.Header.Del("Cookie")
			p.Out.Header.Del("X-Htool-Password")
			p.Out.Header.Del("X-Htool-Owner")
			p.Out.Header.Del("Authorization")
			p.Out.Header.Del("X-Htool-Local-IP")
			p.Out.Header.Del("X-Htool-Peer-IP")
			p.Out.Header.Del("X-Htool-Tailscale-Local")
			if socket == tailscaleControlSocket {
				if tailscaleLocalRequest(p.In) {
					p.Out.Header.Set("X-Htool-Tailscale-Local", "1")
				}
			}
			if p.In.URL.Path == "/api/v1/network/configure" {
				if local, ok := p.In.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok {
					p.Out.Header.Set("X-Htool-Local-IP", local.IP.String())
				}
				if peer, _, err := net.SplitHostPort(p.In.RemoteAddr); err == nil {
					p.Out.Header.Set("X-Htool-Peer-IP", peer)
				}
			}
			p.Out.Header.Set("X-Htool-Owner", fmt.Sprintf("%x", sha256.Sum256([]byte(sessionToken(p.In)))))
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { writeResult(w, unavailable()) },
	}
}

func (h webHandler) maintain(w http.ResponseWriter, r *http.Request, host string, policy maintenanceRoute) {
	if !allowMethod(w, r, policy.method) {
		return
	}
	if !h.sessions.valid(r) {
		writeResult(w, result{Code: 401, Error: "请以系统管理员身份登录。"})
		return
	}
	if policy.method == "POST" {
		origin, https := strings.CutPrefix(r.Header.Get("Origin"), "https://")
		if !https || requestHost(r, origin) != host {
			writeResult(w, result{Code: 403, Error: "无法确认请求来源。"})
			return
		}
	}
	if policy.password {
		password, err := url.PathUnescape(r.Header.Get("X-Htool-Password"))
		if err != nil || !validLoginPassword(password) {
			writeResult(w, result{Code: 403, Error: "请重新验证管理员密码。"})
			return
		}
		reply := h.authenticate(password)
		if reply.State != "authenticated" || reply.Code != 0 {
			if reply.Code == 401 {
				reply.Code = 403
			}
			writeResult(w, reply)
			return
		}
	}
	if policy.transfer {
		controller := http.NewResponseController(w)
		deadline := time.Now().Add(2 * time.Hour)
		_ = controller.SetReadDeadline(deadline)
		_ = controller.SetWriteDeadline(deadline)
	}
	if r.URL.Path == tailscaleURL || r.URL.Path == tailscaleURL+"/operate" {
		tailscaleProxy.ServeHTTP(w, r)
		return
	}
	maintenanceProxy.ServeHTTP(w, r)
}
