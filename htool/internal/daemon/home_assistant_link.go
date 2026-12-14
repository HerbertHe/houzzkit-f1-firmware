package daemon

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

func homeAssistantProbeClient(address string) *http.Client {
	dialer := net.Dialer{}
	return &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, address)
			},
			// The probe only identifies the local service and protocol. The
			// browser validates the certificate during navigation.
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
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

func localHomeAssistantAddress(ip net.IP, zone string) string {
	if ip == nil {
		return ""
	}
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		if zone != "" && iface.Name != zone {
			continue
		}
		addresses, _ := iface.Addrs()
		for _, address := range addresses {
			assigned, ok := address.(*net.IPNet)
			if !ok || !assigned.IP.Equal(ip) {
				continue
			}
			target := net.IPAddr{IP: ip}
			if ip.To4() == nil && ip.IsLinkLocalUnicast() {
				target.Zone = iface.Name
			}
			return net.JoinHostPort(target.String(), homeAssistantPort)
		}
	}
	return ""
}

func serveHomeAssistantStatus(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	query := r.URL.Query()
	ip := net.ParseIP(query.Get("address"))
	address := localHomeAssistantAddress(ip, query.Get("zone"))
	if address == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	authority := net.JoinHostPort(ip.String(), homeAssistantPort)
	if host := query.Get("hostname"); isDeviceHostname(host) {
		// Match the browser's Host and TLS server name while dialing only
		// the already verified local interface, without resolving mDNS.
		authority = net.JoinHostPort(host, homeAssistantPort)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 650*time.Millisecond)
	defer cancel()
	maintenanceJSON(w, map[string]string{"scheme": detectHomeAssistant(ctx, homeAssistantProbeClient(address), authority)})
}

func homeAssistantURL(host, scheme string) string {
	if host == "" || scheme != "http" && scheme != "https" {
		return ""
	}
	target := url.URL{Scheme: scheme, Host: net.JoinHostPort(strings.Trim(host, "[]"), homeAssistantPort), Path: "/"}
	return target.String()
}

func workbenchHomeAssistantURL(r *http.Request, transport http.RoundTripper) string {
	host := requestHost(r, r.Host)
	if host == "" {
		return ""
	}
	local := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	query := url.Values{"address": {local.IP.String()}}
	if local.Zone != "" {
		query.Set("zone", local.Zone)
	}
	if isDeviceHostname(host) {
		query.Set("hostname", host)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 800*time.Millisecond)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+homeAssistantStatusPath+"?"+query.Encode(), nil)
	if err != nil {
		return ""
	}
	request.Header.Set("X-Htool-Owner", fmt.Sprintf("%x", sha256.Sum256([]byte(sessionToken(r)))))
	response, err := transport.RoundTrip(request)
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
