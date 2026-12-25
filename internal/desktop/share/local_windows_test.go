package share

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestCommandRequiresLocalClient(t *testing.T) {
	home, _ := caller(t)
	srv, err := Listen(home, func(context.Context, Request, ReadFiles) (any, error) {
		t.Error("unauthenticated command reached the handler")
		return nil, errors.New("forbidden")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	info := srv.info
	bad := info
	bad.Token = "wrong"
	if _, err = bad.dial(t.Context()); !errors.Is(err, refused) {
		t.Fatal(err)
	}
	bad = info
	bad.Proof = "another installation"
	if _, err = bad.dial(t.Context()); !errors.Is(err, refused) {
		t.Fatal(err)
	}
	for _, header := range []string{"Origin", "Sec-Fetch-Site"} {
		req, err := http.NewRequestWithContext(t.Context(), "GET", "http://"+info.Address+endpoint, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+info.Token)
		req.Header.Set(header, "https://example.invalid")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("accepted browser request with %s", header)
		}
	}
}

func TestLostCallerAbortsUnsentShare(t *testing.T) {
	for _, count := range []int{0, 1} {
		home, cwd := caller(t)
		started, stopped := make(chan struct{}), make(chan struct{})
		srv, err := Listen(home, func(ctx context.Context, req Request, read ReadFiles) (any, error) {
			if req.Count > 0 {
				files, err := read(ctx)
				if err != nil || len(files) != 1 {
					return nil, errors.New("missing test file")
				}
			}
			close(started)
			<-ctx.Done()
			close(stopped)
			return nil, ctx.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv.Close)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		t.Cleanup(cancel)
		client, err := srv.info.dial(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.CloseNow() })
		if err := wsjson.Write(ctx, client, Request{Thread: branch, CWD: cwd, Op: "send", Text: "unpublished", Count: count}); err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			var accept reply
			if wsjson.Read(ctx, client, &accept) != nil || !accept.Ready {
				t.Fatal("upload refused")
			}
			if err := wsjson.Write(ctx, client, []fileHeader{{"test.txt", 1}}); err != nil {
				t.Fatal(err)
			}
			if err := client.Write(ctx, websocket.MessageBinary, []byte("a")); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("command not started")
		}
		_ = client.CloseNow()
		select {
		case <-stopped:
		case <-ctx.Done():
			t.Fatalf("caller left before publish, but operation survived (files=%d)", count)
		}
		srv.Close()
	}
}
