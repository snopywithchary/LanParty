package summary

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Inspect only tool descriptors from a synthetic turn in an empty home.
// A loopback-only test provider refuses the request before inference.
func TestInstalledToolDescriptors(t *testing.T) {
	if os.Getenv("TONGPIN_SUMMARY_TOOLS") != "1" {
		t.Skip("loopback probe not requested")
	}
	exe := os.Getenv("TONGPIN_SUMMARY_CLI")
	if !filepath.IsAbs(exe) {
		t.Fatal("expected explicit CLI path")
	}
	observed := make(chan int, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer req.Body.Close()
		defer w.WriteHeader(http.StatusBadRequest)
		var request struct {
			Model string
			Input []json.RawMessage
			Tools []json.RawMessage
		}
		if req.Method != "POST" || json.NewDecoder(io.LimitReader(req.Body, 2<<20)).Decode(&request) != nil || request.Model != "gpt-5.4" || len(request.Input) == 0 {
			return
		}
		select {
		case observed <- len(request.Tools):
		default:
		}
	}))
	defer s.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "schema.json"), outputSchema(), 0600); err != nil {
		t.Fatal(err)
	}
	r := runner{webSearch: true, noSubagents: true}
	args := r.arguments()
	args = append(args[:len(args)-1], "--model", "gpt-5.4", "-c", `model_provider="synthetic"`, "-c", `model_providers.synthetic.name="Synthetic"`, "-c", `model_providers.synthetic.base_url="`+s.URL+`/v1"`, "-c", `model_providers.synthetic.wire_api="responses"`, "-c", "model_providers.synthetic.requires_openai_auth=false", "-")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, err := command(ctx, exe, dir, true, []byte("Synthetic test."), args...)
	select {
	case n := <-observed:
		if n != 0 {
			t.Fatalf("CLI advertised %d tools", n)
		}
	default:
		t.Fatalf("missing synthetic request: %v", err)
	}
}
