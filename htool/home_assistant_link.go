package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	homeAssistantPort       = "8123"
	homeAssistantStatusPath = "/internal/home-assistant-status"
)

var homeAssistantProbe = &http.Client{
	Transport: &http.Transport{
		DisableKeepAlives: true,
		// This credential-free probe only identifies the local service and its
		// protocol. The browser validates the certificate during navigation.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	},
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func detectHomeAssistant(ctx context.Context, client *http.Client, address string) string {
	for _, scheme := range []string{"http", "https"} {
		target := url.URL{Scheme: scheme, Host: address, Path: "/manifest.json"}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return ""
		}
		response, err := client.Do(request)
		if err != nil {
			continue
		}
		var manifest struct {
			Name string `json:"name"`
		}
		err = json.NewDecoder(io.LimitReader(response.Body, 16<<10)).Decode(&manifest)
		response.Body.Close()
		if response.StatusCode == http.StatusOK && err == nil && manifest.Name == "Home Assistant" {
			return scheme
		}
	}
	return ""
}

func serveHomeAssistantStatus(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	ip := net.ParseIP(r.URL.Query().Get("address"))
	addresses, _ := net.InterfaceAddrs()
	for _, address := range addresses {
		assigned, ok := address.(*net.IPNet)
		if !ok || !assigned.IP.Equal(ip) {
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 650*time.Millisecond)
		defer cancel()
		maintenanceJSON(w, map[string]string{"scheme": detectHomeAssistant(ctx, homeAssistantProbe, net.JoinHostPort(ip.String(), homeAssistantPort))})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func homeAssistantURL(host, scheme string) string {
	if host == "" || scheme != "http" && scheme != "https" {
		return ""
	}
	target := url.URL{Scheme: scheme, Host: net.JoinHostPort(strings.Trim(host, "[]"), homeAssistantPort), Path: "/"}
	return target.String()
}

func workbenchHomeAssistantURL(r *http.Request) string {
	host := requestHost(r, r.Host)
	if host == "" {
		return ""
	}
	local := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	query := url.Values{"address": {local.IP.String()}}
	ctx, cancel := context.WithTimeout(r.Context(), 800*time.Millisecond)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+homeAssistantStatusPath+"?"+query.Encode(), nil)
	if err != nil {
		return ""
	}
	request.Header.Set("X-Htool-Owner", fmt.Sprintf("%x", sha256.Sum256([]byte(sessionToken(r)))))
	response, err := maintenanceProxy.Transport.RoundTrip(request)
	if err != nil {
		return ""
	}
	defer response.Body.Close()
	var status struct {
		Scheme string `json:"scheme"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 1024)).Decode(&status) != nil {
		return ""
	}
	return homeAssistantURL(host, status.Scheme)
}
