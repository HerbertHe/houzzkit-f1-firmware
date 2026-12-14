package fwcheck

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

const ProxySettingsPath = "/userdata/.houzzkit-identity/ghproxy"
const proxyPrefixLimit = 512

func NormalizeProxyPrefix(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	u, err := url.Parse(value)
	if err != nil || len(value) > proxyPrefixLimit || u.Scheme != "https" ||
		u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		strings.ContainsAny(value, "#\r\n\t ") {
		return "", errors.New("ghproxy 需要填写不带凭据、查询或片段的 HTTPS 前缀")
	}
	return strings.TrimRight(u.String(), "/") + "/", nil
}

func ReadProxyPrefix() (string, error) {
	file, err := os.Open(ProxySettingsPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, proxyPrefixLimit+2))
	if err != nil {
		return "", err
	}
	return NormalizeProxyPrefix(string(raw))
}

type releaseProxyTransport struct {
	prefix string
	base   http.RoundTripper
}

func (p releaseProxyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Public release downloads can use mirrors that do not accept API calls.
	if req.Response == nil && req.URL.Scheme == "https" &&
		req.URL.Host != "api.github.com" && isReleaseHost(req.URL.Host) {
		proxied, err := url.Parse(p.prefix + req.URL.String())
		if err != nil {
			return nil, err
		}
		req = req.Clone(req.Context())
		req.URL = proxied
		req.Host = proxied.Host
		resp, err := p.base.RoundTrip(req)
		if err == nil {
			// Resolve relative redirects against the actual proxy URL.
			if location := resp.Header.Get("Location"); location != "" {
				if redirect, err := proxied.Parse(location); err == nil {
					resp.Header.Set("Location", redirect.String())
				}
			}
		}
		return resp, err
	}
	return p.base.RoundTrip(req)
}

func isReleaseHost(host string) bool {
	switch host {
	case "api.github.com", "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
		return true
	default:
		return false
	}
}

func NewProxyClient(prefix string) (*http.Client, error) {
	prefix, err := NormalizeProxyPrefix(prefix)
	if err != nil {
		return nil, err
	}
	client := NewClient()
	if prefix == "" {
		return client, nil
	}
	proxyURL, err := url.Parse(prefix)
	if err != nil {
		return nil, err
	}
	client.Transport = releaseProxyTransport{prefix: prefix, base: http.DefaultTransport}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme == "https" && req.URL.User == nil &&
			req.URL.Host == proxyURL.Host && len(via) < 4 {
			return nil
		}
		return checkReleaseRedirect(req, via)
	}
	return client, nil
}

func NewDeviceClient() (*http.Client, error) {
	prefix, err := ReadProxyPrefix()
	if err != nil {
		return nil, err
	}
	return NewProxyClient(prefix)
}
