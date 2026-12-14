package daemon

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/web"
)

func TestWorkbenchAssetsKeepPublicPaths(t *testing.T) {
	handler := newWebHandler()
	for _, test := range []struct {
		path string
		dir  string
	}{
		{"/style.css", "styles"},
		{"/icons.svg", "icons"},
		{"/app.js", "scripts"},
		{"/login.js", "scripts"},
		{"/workspace.js", "scripts"},
		{"/live.js", "scripts"},
		{"/hardware.js", "scripts"},
		{"/maintenance.js", "scripts"},
		{"/firmware.js", "scripts"},
		{"/removable.js", "scripts"},
		{"/storage-format.js", "scripts"},
		{"/ssd.js", "scripts"},
		{"/serial.js", "scripts"},
		{"/wifi.js", "scripts"},
	} {
		want, err := web.Files.ReadFile(test.dir + test.path)
		if err != nil {
			t.Fatal(err)
		}
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(method+test.path, func(t *testing.T) {
				request := httptest.NewRequest(method, "https://houzzkit.local"+test.path, nil)
				ctx := context.WithValue(request.Context(), http.LocalAddrContextKey, &net.TCPAddr{Port: 443})
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request.WithContext(ctx))
				if response.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", response.Code)
				}
				if method == http.MethodGet && !bytes.Equal(response.Body.Bytes(), want) {
					t.Fatal("response did not include the expected asset")
				}
				if method == http.MethodHead && response.Body.Len() != 0 {
					t.Fatal("HEAD response included a body")
				}
			})
		}
	}
}
