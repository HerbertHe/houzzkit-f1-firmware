package daemon

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDetectHomeAssistant(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		tls              bool
	}{
		{"HTTP manifest", `{"name":"Home Assistant"}`, "http", false},
		{"HTTPS manifest", `{"name":"Home Assistant"}`, "https", true},
		{"unrelated service", `{"name":"Another service"}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Host != "houzzkit.local:8123" || r.TLS != nil && r.TLS.ServerName != "houzzkit.local" {
					t.Errorf("probe reached the service with the wrong hostname: %q", r.Host)
					http.NotFound(w, r)
					return
				}
				if r.URL.Path != "/manifest.json" {
					http.NotFound(w, r)
					return
				}
				fmt.Fprint(w, tc.body)
			})
			newServer := httptest.NewServer
			if tc.tls {
				newServer = httptest.NewTLSServer
			}
			server := newServer(handler)
			defer server.Close()
			address := strings.SplitN(server.URL, "://", 2)[1]
			if got := detectHomeAssistant(t.Context(), homeAssistantProbeClient(address), "houzzkit.local:8123"); got != tc.want {
				t.Fatalf("detected %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHomeAssistantWorkspaceLink(t *testing.T) {
	var output bytes.Buffer
	render := func(link string) string {
		t.Helper()
		output.Reset()
		if err := workspacePage.ExecuteTemplate(&output, "workspace.html", workspaceLinks{HomeAssistantURL: link}); err != nil {
			t.Fatal(err)
		}
		return output.String()
	}
	if strings.Contains(render(""), ">Home Assistant</span>") {
		t.Fatal("the menu showed an unavailable service")
	}
	for _, tc := range []struct{ host, scheme, target string }{
		{"houzzkit.local", "http", "http://houzzkit.local:8123/"},
		{"192.168.1.2", "http", "http://192.168.1.2:8123/"},
		{"[2001:db8::1]", "https", "https://[2001:db8::1]:8123/"},
	} {
		target := homeAssistantURL(tc.host, tc.scheme)
		if target != tc.target {
			t.Fatalf("target = %q, want %q", target, tc.target)
		}
		if html := render(target); !strings.Contains(html, `href="`+tc.target+`" target="_blank" rel="noopener noreferrer"`) {
			t.Fatalf("missing external menu link to %q", tc.target)
		}
	}
}

type homeAssistantStatusTransport func(*http.Request) (*http.Response, error)

func (f homeAssistantStatusTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestHomeAssistantShortcutRefreshUsesRequestAddress(t *testing.T) {
	for _, tc := range []struct {
		host, ip, zone, name, target string
	}{
		{"192.168.1.2", "192.168.1.2", "", "", "http://192.168.1.2:8123/"},
		{"houzzkit.local", "192.168.1.2", "", "houzzkit.local", "http://houzzkit.local:8123/"},
		{"houzzkit.local", "fe80::2", "eno1", "houzzkit.local", "http://houzzkit.local:8123/"},
	} {
		t.Run(tc.host+"/"+tc.ip, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "https://"+tc.host+"/storage", nil)
			request = request.WithContext(context.WithValue(request.Context(), http.LocalAddrContextKey,
				&net.TCPAddr{IP: net.ParseIP(tc.ip), Port: 443, Zone: tc.zone}))
			for _, running := range []bool{false, true, false} {
				transport := homeAssistantStatusTransport(func(r *http.Request) (*http.Response, error) {
					query := r.URL.Query()
					if r.URL.Path != homeAssistantStatusPath || query.Get("address") != tc.ip ||
						query.Get("zone") != tc.zone || query.Get("hostname") != tc.name {
						t.Fatalf("unexpected request to maintenance service: %s", r.URL)
					}
					body := `{"scheme":""}`
					if running {
						body = `{"scheme":"http"}`
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
				})
				url := workbenchHomeAssistantURL(request, transport)
				want := ""
				if running {
					want = tc.target
				}
				if url != want {
					t.Fatalf("running=%t: link=%q, want %q", running, url, want)
				}
				var html bytes.Buffer
				if err := workspacePage.ExecuteTemplate(&html, "workspace.html", workspaceLinks{HomeAssistantURL: url}); err != nil {
					t.Fatal(err)
				}
				if got := strings.Contains(html.String(), `href="`+tc.target+`"`); got != running {
					t.Fatalf("running=%t, found menu link=%t", running, got)
				}
			}
		})
	}
}
