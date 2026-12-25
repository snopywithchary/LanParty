package main

import (
	"bytes"
	"embed"
	"errors"
	"io/fs"
	"net/http"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed web/index.html web/assistant.html web/assistant.js web/app.ico web/client.js web/diagram.html web/diagram.js web/style.css web/mark.svg web/THIRD-PARTY.txt
var packaged embed.FS

//go:embed guard.js
var guard []byte

const contentPolicy = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"connect-src 'self'; img-src 'self' data: blob:; font-src 'self' data:; " +
	"frame-src 'self'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'; " +
	"sandbox allow-scripts allow-same-origin allow-forms"

func assets(web fs.FS) (application.AssetOptions, error) {
	index, err := fs.ReadFile(web, "index.html")
	if err != nil {
		return application.AssetOptions{}, err
	}
	if !bytes.Contains(index, []byte("<head>")) {
		return application.AssetOptions{}, errors.New("桌面入口缺少 head")
	}
	index = bytes.Replace(index, []byte("<head>"), []byte(`<head><script src="/guard.js"></script>`), 1)
	files := application.BundledAssetFileServer(web)
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/index.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(index)
		case "/guard.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Write(guard)
		default:
			files.ServeHTTP(w, r)
		}
	})
	return application.AssetOptions{Handler: serve, Middleware: localOnly, DisableLogging: true}, nil
}

// Wails' HTTP transport shares the WebView origin with the assets. Check the
// host and caller before dispatching any bridge request, including runtime calls.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		site := r.Header.Get("Sec-Fetch-Site")
		if r.Host != "wails.localhost" || (origin != "" && origin != "http://wails.localhost") ||
			(r.URL.Path == "/wails/runtime" && (r.Method != http.MethodPost || origin == "")) ||
			(strings.HasPrefix(r.URL.Path, "/wails/") && site != "" && site != "same-origin") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		policy := contentPolicy
		if r.URL.Path == "/diagram.html" {
			// The renderer has an opaque origin and cannot use the bridge.
			policy = "sandbox allow-scripts; default-src 'none'; frame-ancestors 'self'; " +
				"script-src 'self'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'"
		}
		w.Header().Set("Content-Security-Policy", policy)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}
