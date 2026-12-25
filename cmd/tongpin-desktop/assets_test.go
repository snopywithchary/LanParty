package main

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestPackagedClient(t *testing.T) {
	web, err := fs.Sub(packaged, "web")
	if err != nil {
		t.Fatal(err)
	}
	opts, err := assets(web)
	if err != nil {
		t.Fatal(err)
	}
	serve := opts.Middleware(opts.Handler)
	for _, path := range []string{"/", "/index.html", "/guard.js", "/assistant.html", "/assistant.js", "/client.js", "/diagram.html", "/app.ico"} {
		rr := httptest.NewRecorder()
		serve.ServeHTTP(rr, httptest.NewRequest("GET", "http://wails.localhost"+path, nil))
		if rr.Code != http.StatusOK || rr.Body.Len() == 0 {
			t.Fatalf("%s: %d", path, rr.Code)
		}
		if path == "/" || path == "/index.html" || path == "/assistant.html" {
			body := rr.Body.String()
			first := strings.Index(body, `<script src="/guard.js">`)
			if first < 0 || first > strings.Index(body, "<script") {
				t.Fatalf("navigation guard not installed first on %s", path)
			}
		}
		policy := rr.Header().Get("Content-Security-Policy")
		if path == "/diagram.html" {
			if !strings.Contains(policy, "sandbox allow-scripts;") || strings.Contains(policy, "allow-same-origin") {
				t.Fatalf("renderer can access host origin: %s", policy)
			}
			continue
		}
		if !strings.Contains(policy, "script-src 'self';") || !strings.Contains(policy, "connect-src 'self';") || !strings.Contains(policy, "form-action 'none';") {
			t.Fatalf("unsafe %s policy: %s", path, policy)
		}
	}
	if _, err := assets(fstest.MapFS{"index.html": {Data: []byte("<body></body>")}}); err == nil {
		t.Fatal("unguarded client accepted")
	}
}

func TestOnlyLocalBridgeCalls(t *testing.T) {
	handler := localOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	for _, tt := range []struct {
		host, origin, site string
		want               int
	}{
		{"wails.localhost", "http://wails.localhost", "same-origin", 204},
		{"wails.localhost.invalid", "", "same-origin", 403},
		{"wails.localhost", "https://other.invalid", "same-origin", 403},
		{"wails.localhost", "null", "cross-site", 403},
		{"wails.localhost", "", "cross-site", 403},
		{"wails.localhost", "", "", 403},
	} {
		req := httptest.NewRequest("POST", "http://"+tt.host+"/wails/runtime", nil)
		req.Header.Set("Origin", tt.origin)
		req.Header.Set("Sec-Fetch-Site", tt.site)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != tt.want {
			t.Fatalf("unexpected response %d for %+v", rr.Code, tt)
		}
	}
}
