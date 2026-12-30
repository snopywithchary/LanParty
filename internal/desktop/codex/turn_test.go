package codex

import (
	"errors"
	"testing"
)

func TestMatchSteeringAndFinal(t *testing.T) {
	ref := TurnRef{ClientID: "x", TurnID: "acp-x", InputIDs: []string{"y"}}
	q := record{Kind: "user", Text: acpMarker("x") + "Q"}
	s := record{Kind: "user", Text: acpMarker("y") + "S"}
	f := record{Kind: "answer", Phase: "final_answer", Text: "verified"}
	for _, bad := range [][]record{{q, f}, {q, s, s, f}, {q, s, {Kind: "user", Text: "foreign"}, f}, {q, s, f, f}, {q, s, f, q}} {
		if _, err := matchAnswer(bad, ref, false); !errors.Is(err, ErrMismatch) {
			t.Fatal(bad, err)
		}
	}
	if a, err := matchAnswer([]record{q, s, f}, ref, false); err != nil || a.Text != "verified" {
		t.Fatal(a, err)
	}
}
