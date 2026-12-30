package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"tongpin.local/lan/test/fixtures/acp"
)

func TestMain(m *testing.M) {
	if scenario := os.Getenv("TP_ACP_FIXTURE"); scenario != "" {
		dir, _ := os.Getwd()
		root := dir
		if scenario == "foreign" {
			root = filepath.Dir(dir)
		}
		acp.Run(dir, acp.Fixture{Scenario: scenario, Sessions: []acp.Session{{Branch: "branch", Cwd: root, Source: "source", Reply: "答复"}}})
		return
	}
	os.Exit(m.Run())
}
func server(t *testing.T, scenario string) Config {
	t.Helper()
	t.Setenv("TP_ACP_FIXTURE", scenario)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = os.Mkdir(filepath.Join(dir, "branch-0"), 0700); err != nil {
		t.Fatal(err)
	}
	return Config{ACP: &Adapter{Path: exe}, CWD: dir}
}
func methods(t *testing.T, cfg Config) string {
	b, err := os.ReadFile(filepath.Join(cfg.CWD, "trace"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}
func TestDeadlineDoesNotKillConnection(t *testing.T) {
	cfg := server(t, "slow")
	err := cfg.withACP(t.Context(), func(a *acpSession, c *connection) error {
		ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
		defer cancel()
		if err := c.call(ctx, "probe/slow", object{}, &struct{}{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		_, err := a.inspect(t.Context(), c, "branch")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
func TestProtocolErrorOverStdio(t *testing.T) {
	cfg := server(t, "wrong-id")
	if err := cfg.CheckACP(t.Context()); !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
}
func TestProtocolErrors(t *testing.T) {
	// Exercise the real JSON writer, reader and request dispatcher without
	// charging Windows process creation to a protocol test's deadline.
	for _, tc := range []struct {
		name, reply string
		want        error
	}{
		{"wrong-id", `{"id":2,"result":{}}`, ErrProtocol},
		{"malformed", "{broken", ErrProtocol},
		{"unknown", `{"id":1,"error":{"code":-32601,"message":"private message"}}`, ErrUnsupported},
		{"stall", "", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, peer := net.Pipe()
			defer client.Close()
			defer peer.Close()
			if err := peer.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			s := &connection{wait: make(map[int]chan frame), done: make(chan struct{}), writes: make(chan outgoing)}
			defer s.fail(ErrDisconnected)
			go s.reader(client)
			go s.writer(client)
			ctx := t.Context()
			if tc.reply == "" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 250*time.Millisecond)
				defer cancel()
			}
			result := make(chan error, 1)
			go func() { result <- s.call(ctx, "initialize", object{}, &struct{}{}) }()
			// A timeout is meaningful only after a request actually reached the peer.
			var request struct {
				ID     int
				Method string
			}
			if err := json.NewDecoder(peer).Decode(&request); err != nil || request.ID != 1 || request.Method != "initialize" {
				t.Fatalf("initialize not received: %+v, %v", request, err)
			}
			if tc.reply != "" {
				if _, err := fmt.Fprintln(peer, tc.reply); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-result; !errors.Is(err, tc.want) || strings.Contains(err.Error(), "private") {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
