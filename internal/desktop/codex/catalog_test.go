package codex

import (
	"strings"
	"testing"
)

func TestCatalogAndHistory(t *testing.T) {
	cfg := server(t, "catalog")
	models, err := cfg.Models(t.Context())
	if err != nil || len(models) != 1 || models[0].Model != "sample" || len(models[0].Efforts) != 1 {
		t.Fatal(err, models)
	}
	h, err := cfg.History(t.Context(), "branch", "")
	if err != nil || len(h.Entries) != 2 || h.Entries[0].Text != "你好" || h.Entries[1].Text != "答复" {
		t.Fatal(err, h)
	}
	if trace := methods(t, cfg); strings.Contains(trace, "resume") || strings.Contains(trace, "turn/start") {
		t.Fatal(trace)
	}
}
