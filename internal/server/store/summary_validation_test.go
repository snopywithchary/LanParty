package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const validSummary = `{
 "batchNotes":[{"text":"本批","sourceIds":["a","a"],"owner":"假名","title":"隐藏","extra":true}],
 "currentSummary":{"progress":[],"openQuestions":[],"actions":[{"text":"复核","owner":"甲","sourceIds":["old","a"]}]},
 "knowledgeCandidates":[{"title":"样机","text":"已交接","sourceIds":["a"]}],
 "fileRefs":["report"]
}`

func TestValidateSummaryScope(t *testing.T) {
	messages := []Message{{Sender: Sender{GroupID: "one"}, ID: "a", From: "甲", Files: []File{{ID: "report"}}}}
	prior := json.RawMessage(`{"progress":[{"text":"早期","sourceIds":["old"]}],"openQuestions":[],"actions":[]}`)
	got, err := validateSummary(json.RawMessage(validSummary), messages, prior)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.BatchNotes) != `[{"text":"本批","sourceIds":["a"]}]` || !strings.Contains(string(got.CurrentSummary), `"owner":"甲"`) || len(got.KnowledgeCandidates) != 1 || !strings.Contains(string(got.KnowledgeCandidates[0]), `"title":"样机"`) || len(got.FileRefs) != 1 || got.FileRefs[0] != "report" {
		t.Fatalf("incorrect sanitized result: %s %s %s %v", got.BatchNotes, got.CurrentSummary, got.KnowledgeCandidates, got.FileRefs)
	}
	if _, err = validateSummary(json.RawMessage(validSummary), messages, nil); !errors.Is(err, ErrInvalid) {
		t.Fatal("unknown previous source accepted")
	}
	if _, err = validateSummary(json.RawMessage(validSummary), append(messages, Message{Sender: Sender{GroupID: "two"}, ID: "b"}), prior); !errors.Is(err, ErrInvalid) {
		t.Fatal("mixed groups accepted")
	}
	for _, tc := range []struct{ name, from, to string }{
		{"batch inherits old", `["a","a"]`, `["old"]`},
		{"candidate inherits old", `"已交接","sourceIds":["a"]`, `"已交接","sourceIds":["old"]`},
		{"alien rolling source", `["old","a"]`, `["old","foreign"]`},
		{"other file", `["report"]`, `["unrelated"]`},
		{"missing file list", `"fileRefs"`, `"fileIds"`},
		{"null file list", `["report"]`, `null`},
		{"null item", `"progress":[]`, `"progress":[null]`},
		{"missing section", `"openQuestions":[]`, `"extra":[]`},
		{"empty source", `["a","a"]`, `[]`},
		{"blank text", "本批", "  "},
		{"blank title", "样机", " "},
		{"long text", "本批", strings.Repeat("😀", 2000) + "x"},
		{"long title", "样机", strings.Repeat("😀", 60) + "x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.Replace(validSummary, tc.from, tc.to, 1)
			if _, err := validateSummary(json.RawMessage(changed), messages, prior); !errors.Is(err, ErrInvalid) {
				t.Fatalf("accepted %s", tc.name)
			}
		})
	}
}

func TestValidateSummarySize(t *testing.T) {
	messages := []Message{{Sender: Sender{GroupID: "g"}, ID: "a"}}
	const empty = `{"batchNotes":[],"currentSummary":{"progress":[],"openQuestions":[],"actions":[]},"knowledgeCandidates":[],"fileRefs":[]}`
	check := func(raw string, valid bool) {
		t.Helper()
		_, err := validateSummary(json.RawMessage(raw), messages, nil)
		if (valid && err != nil) || (!valid && !errors.Is(err, ErrInvalid)) {
			t.Fatalf("length %d: valid %t, got %v", len(raw), valid, err)
		}
	}
	check(empty, true)
	for _, bad := range []string{"", "null", "{}", empty + "{}", empty[:len(empty)-1]} {
		check(bad, false)
	}
	item := `{"text":"x","sourceIds":["a"]}`
	for _, count := range []int{100, 101} {
		list := "[" + strings.TrimSuffix(strings.Repeat(item+",", count), ",") + "]"
		check(strings.Replace(empty, "[]", list, 1), count == 100)
	}
	edge := strings.Replace(empty, "[]", "["+strings.Replace(item, `"x"`, `"`+strings.Repeat("😀", 2000)+`"`, 1)+"]", 1)
	check(edge, true)
	padded := empty[:len(empty)-1] + `,"extra":""}`
	large := strings.Replace(padded, `""`, `"`+strings.Repeat("测", 59999-len(padded))+`"`, 1)
	check(large, true)
	check(strings.Replace(large, "测", "😀", 1), false)
}
