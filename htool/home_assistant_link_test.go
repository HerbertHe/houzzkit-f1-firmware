package main

import (
	"bytes"
	"fmt"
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
			if got := detectHomeAssistant(t.Context(), homeAssistantProbe, address); got != tc.want {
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
