package codex

import (
	"encoding/json"
	"strconv"
	"strings"

	"tongpin.local/lan/internal/desktop/privacy"
)

// Only project displayable fields into local events. Raw tool payloads can
// contain credentials, binary data and unrelated protocol internals.
type acpUpdate struct {
	SessionUpdate, ToolCallID, Kind, Status, MessageID, Title string
	Content, RawInput                                         json.RawMessage
	Meta                                                      struct {
		airMeta
		Delta    struct{ Data string } `json:"terminal_output_delta"`
		Output   struct{ Data string } `json:"terminal_output"`
		Progress struct{ Data string } `json:"mcp_output_delta"`
		Exit     struct {
			Code *int `json:"exit_code"`
		} `json:"terminal_exit"`
	} `json:"_meta"`
}

type toolDisplay struct {
	title, command, output, status string
}

func displayText(s string) string {
	if privacy.Credential.MatchString(s) {
		return "（含疑似凭据，内容已隐藏）"
	}
	return clipped(s)
}

func toolContent(raw json.RawMessage) string {
	var blocks []struct {
		Type, Path, OldText, NewText string
		Content                      struct{ Type, Text string }
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var b strings.Builder
	for _, v := range blocks {
		if b.Len() >= 32000 {
			break
		}
		switch v.Type {
		case "content":
			if v.Content.Type == "text" {
				b.WriteString(v.Content.Text)
			}
		case "diff":
			b.WriteString("\n" + v.Path + "\n修改前\n" + v.OldText + "\n修改后\n" + v.NewText + "\n")
		}
	}
	return b.String()
}

// Called under the live session lock. ACP content replaces a snapshot,
// whereas terminal deltas append. Concurrent calls have independent buffers.
func (a *acpSession) showTool(u acpUpdate) {
	if a.displays == nil {
		a.displays = make(map[string]*toolDisplay)
	}
	id := u.ToolCallID
	d := a.displays[id]
	if d == nil {
		d = &toolDisplay{status: "in_progress"}
		a.displays[id] = d
	}
	if u.Title != "" {
		d.title = displayText(u.Title)
	}
	if d.title == "" {
		d.title = displayText(u.Kind)
	}
	var input struct{ Command string }
	if json.Unmarshal(u.RawInput, &input) == nil && input.Command != "" {
		d.command = displayText(input.Command)
	}
	if data := toolContent(u.Content); data != "" {
		d.output = clipped(data)
	} else if v := u.Meta.Delta.Data + u.Meta.Output.Data + u.Meta.Progress.Data; v != "" && len(d.output) < 32000 {
		d.output = copyExcerpt(d.output+v, 32000)
	}
	if u.Status != "" {
		d.status = u.Status
	}
	detail := displayText(d.output)
	if d.command != "" {
		detail = strings.TrimSpace(d.command + "\n\n" + detail)
	}
	if code := u.Meta.Exit.Code; code != nil {
		detail += "\n退出码 " + strconv.Itoa(*code)
	}
	a.runtime.emit(Event{Kind: "tool", ID: id, Method: d.status, Text: d.title, Detail: detail})
	if d.status == "completed" || d.status == "failed" {
		delete(a.displays, id)
	}
}
