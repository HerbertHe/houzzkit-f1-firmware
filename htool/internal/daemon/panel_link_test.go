package daemon

import (
	"bytes"
	"strings"
	"testing"
)

func TestPanelLoginURLUsesPanelSSLAndWorkbenchHost(t *testing.T) {
	settings := panelSettings{ServerPort: "18443", SecurityEntrance: "/safe-entry/"}
	for _, tc := range []struct{ ssl, host, want string }{
		{"", "houzzkit.local", "http://houzzkit.local:18443/safe-entry"},
		{"Disable", "192.168.1.2", "http://192.168.1.2:18443/safe-entry"},
		{"Enable", "[2001:db8::1]", "https://[2001:db8::1]:18443/safe-entry"},
	} {
		settings.SSL = tc.ssl
		if got := settings.loginURL(tc.host, 443); got != tc.want {
			t.Errorf("login URL = %q, want %q", got, tc.want)
		}
	}
	settings.ServerPort = "443"
	if got := settings.loginURL("houzzkit.local", 443); got != "" {
		t.Fatalf("link to the workbench port should be rejected: %q", got)
	}
}

func TestPanelWorkspaceMenu(t *testing.T) {
	var output bytes.Buffer
	render := func(installed bool) string {
		t.Helper()
		output.Reset()
		if err := workspacePage.ExecuteTemplate(&output, "workspace.html", workspaceLinks{PanelInstalled: installed}); err != nil {
			t.Fatal(err)
		}
		return output.String()
	}
	if html := render(false); strings.Contains(html, `href="/1panel"`) {
		t.Fatal("an absent panel must not appear in the workbench")
	}
	if html := render(true); !strings.Contains(html, `href="/1panel" target="_blank" rel="noopener noreferrer"`) ||
		!strings.Contains(html, "/icons.svg#external-link") || strings.Contains(html, "<iframe") {
		t.Fatal("expected an external link in place of the iframe")
	}
}
