package main

import (
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestMissingWebView2(t *testing.T) {
	// Exercise the same Wails loader as the GUI, with an empty fixed browser
	// directory. This leaves the machine's installed runtime untouched.
	app := application.New(application.Options{Windows: application.WindowsOptions{WebviewBrowserPath: t.TempDir()}})
	if webviewAvailable(app.Env.Info().PlatformInfo) {
		t.Fatal("missing runtime accepted")
	}
	for version, want := range map[string]bool{"": false, "0.0.0.0": false, "159.0.4402.72": true, "159.0.4402.72 Beta": true} {
		if got := webviewAvailable(map[string]any{"WebView2": version}); got != want {
			t.Errorf("version %q got %v", version, got)
		}
	}
}
