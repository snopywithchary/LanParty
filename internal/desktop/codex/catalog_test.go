package codex

import (
	"errors"
	"strings"
	"testing"
)

func TestCatalogAndHistory(t *testing.T) {
	cfg := server(t, "catalog")
	models, err := cfg.Models(t.Context())
	if err != nil || len(models) != 1 || models[0].Model != "fixture" || len(models[0].Efforts) != 2 {
		t.Fatal(err, models)
	}
	h, err := cfg.History(t.Context(), "source", "")
	if err != nil || len(h.Entries) != 4 || h.Entries[0].Text != "复制 <示例>" || h.Entries[3].Text != "第二条答复" {
		t.Fatal(err, h)
	}
	if trace := methods(t, cfg); strings.Contains(trace, "resume") || strings.Contains(trace, "prompt") {
		t.Fatal(trace)
	}
}
func TestProjectBoundary(t *testing.T) {
	for scenario, want := range map[string]error{"foreign": ErrProject, "archive": ErrArchived} {
		cfg := server(t, scenario)
		if _, err := cfg.History(t.Context(), "branch", ""); !errors.Is(err, want) || strings.Contains(methods(t, cfg), "_session/read") {
			t.Fatal(scenario, err)
		}
	}
}
