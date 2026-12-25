package main

import (
	"os"
	"testing"

	"tongpin.local/lan/internal/server/store"
)

func TestManagementArgumentsAndDifferences(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{
		{"pause"}, {"resume", "--group", "wrong"}, {"rebuild", "--group", "1234567890"},
		{"verify-owner", "--group", "1234567890"}, {"diff"}, {"status", "--group", "1234567890"},
	} {
		out := execute(t.Context(), append(args, "--source", root))
		if out.OK || out.Issues[0].Code != "usage" {
			t.Fatal(args, out)
		}
	}
	if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
		t.Fatal("invalid command modified source", err)
	}
	a := []store.GroupAudit{{ID: "1"}, {ID: "3"}, {ID: "4", Fingerprint: "old"}, {ID: "5"}}
	b := []store.GroupAudit{{ID: "2"}, {ID: "3"}, {ID: "4", Fingerprint: "new"}}
	if diff := compareGroups(a, a); !diff.Equal || len(diff.Groups) != 0 {
		t.Fatal(diff)
	}
	diff := compareGroups(a, b)
	if diff.Equal || len(diff.Groups) != 4 || diff.Groups[0].After != nil || diff.Groups[1].Before != nil ||
		diff.Groups[2].ID != "4" || diff.Groups[3].After != nil {
		t.Fatal(diff)
	}
}
