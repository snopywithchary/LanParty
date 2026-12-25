package codex

import (
	"errors"
	"strings"
	"testing"

	"tongpin.local/lan/internal/desktop/task"
)

func TestCopyAutomaticImport(t *testing.T) {
	ctx := t.Context()
	cfg := server(t, "copy-ok")
	cfg.DynamicTools = task.GroupTools()
	plan, err := cfg.PlanCopy(ctx, "source")
	if err != nil || len(plan.pairs) != 2 || plan.pairs[0].Question != "最早提问" || plan.pairs[1].Question != "后续问题" || plan.pairs[0].Answer != "最终答复" {
		t.Fatal("wrong copy order or content", err)
	}
	if trace := methods(t, cfg); strings.Count(trace, "thread/turns/list") != 2 || strings.Contains(trace, "thread/start") {
		t.Fatal("expected a single pass over the two source pages", trace)
	}
	if _, err := plan.Prepare(ctx, "managed", "source", "助手"); err == nil {
		t.Fatal("accepted an existing destination")
	}
	id, err := plan.Prepare(ctx, "new", "", "助手")
	if id != "branch" || err != nil {
		t.Fatal("copy failed", err)
	}
	trace := methods(t, cfg)
	if !strings.HasSuffix(trace, "thread/start thread/inject_items thread/name/set exit") ||
		strings.Contains(trace, "thread/resume") || strings.Contains(trace, "turn/start") || strings.Contains(trace, "thread/fork") {
		t.Fatal(trace)
	}
}

func TestCopyDoesNotBindPartialThread(t *testing.T) {
	for _, scenario := range []string{"copy-same", "copy-lost"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := server(t, scenario)
			cfg.DynamicTools = task.GroupTools()
			plan := &CopyPlan{cfg: cfg, source: "source", pairs: []CopyPair{{Question: "问", Answer: "答"}}}
			_, err := plan.Prepare(t.Context(), "new", "", "助手")
			trace := methods(t, cfg)
			if !errors.Is(err, ErrPrepareUnknown) || strings.Count(trace, "thread/start") != 1 ||
				strings.Contains(trace, "thread/name/set") || strings.Contains(trace, "thread/inject_items") != (scenario == "copy-lost") {
				t.Fatal("partial copy was not blocked", trace, err)
			}
		})
	}
	cfg := server(t, "wrong-project")
	cfg.DynamicTools = task.GroupTools()
	if _, err := cfg.PlanCopy(t.Context(), "source"); !errors.Is(err, ErrProject) || strings.Contains(methods(t, cfg), "thread/turns/list") {
		t.Fatal("read source outside project", err)
	}
}
