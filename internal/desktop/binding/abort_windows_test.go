package binding

import (
	"errors"
	"testing"
)

func TestAbortOnlyReversesTheMatchingUnissuedIntent(t *testing.T) {
	s := Open(t.TempDir())
	a := account(t, "account", "1234567890")
	legacy(t, s, a, "")
	source, err := s.Legacy(a)
	if err != nil || source == nil {
		t.Fatalf("legacy source missing: %v", err)
	}
	intent := Fork{Config: *source, RequestID: "first", Source: original}
	begin := func() {
		t.Helper()
		if err := s.Save(a, State{Fork: &intent}); err != nil {
			t.Fatal(err)
		}
	}
	abort := func() {
		t.Helper()
		if err := Open(s.dir).Abort(a, intent.RequestID); err != nil {
			t.Fatal(err)
		}
		if st, err := s.Load(a); err != nil || st.Fork != nil {
			t.Fatalf("intent not cleared: %v", err)
		}
	}
	begin()
	if err := s.Abort(a, "other"); !errors.Is(err, ErrForkPending) {
		t.Fatal("unrelated request rolled back the intent")
	}
	if c, err := s.Legacy(a); err != nil || c != nil {
		t.Fatal("failed abort exposed original source")
	}
	abort()
	if c, err := s.Legacy(a); err != nil || c == nil || c.Thread != original {
		t.Fatal("known preflight failure did not restore legacy eligibility")
	}

	// Turning off an offline legacy binding suppresses its original file.
	if err := s.Clear(a); err != nil {
		t.Fatal(err)
	}
	intent.RequestID = "second"
	begin()
	abort()
	if c, err := s.Legacy(a); err != nil || c != nil {
		t.Fatal("abort erased a previous offline revocation")
	}

	saved := config(t, a)
	if err := s.Save(a, State{Config: &saved}); err != nil {
		t.Fatal(err)
	}
	intent.RequestID = "third"
	intent.Config.Mode = "new"
	intent.Source, intent.Config.Source, intent.Config.Thread = "", "", ""
	begin()
	abort()
	got, err := Open(s.dir).Load(a)
	if err != nil || got.Config == nil || got.Config.Version != saved.Version || got.Config.Thread != saved.Thread {
		t.Fatalf("previous managed branch not restored: %v", err)
	}

	intent.RequestID = "fourth"
	begin()
	intent.Thread = "01020304-1234-5678-9012-000000000003"
	if err = s.Save(a, State{Fork: &intent}); err != nil {
		t.Fatal(err)
	}
	if err = s.Abort(a, intent.RequestID); !errors.Is(err, ErrForkPending) {
		t.Fatal("confirmed branch rolled back")
	}
	if got, err := Open(s.dir).Load(a); err != nil || got.Fork == nil || got.Fork.Thread != intent.Thread {
		t.Fatal("known branch was lost")
	}
}
