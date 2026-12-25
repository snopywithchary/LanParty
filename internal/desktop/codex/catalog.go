package codex

import (
	"context"
	"slices"
	"strings"
)

type Model struct {
	Model         string   `json:"model"`
	Name          string   `json:"name"`
	Default       bool     `json:"default"`
	Efforts       []string `json:"efforts"`
	DefaultEffort string   `json:"defaultEffort"`
}

// Models and History are read-only. They never resume a thread or copy
// credentials, raw tool calls or internal reasoning into the WebView.
func (cfg Config) Models(ctx context.Context) ([]Model, error) {
	models := []Model{}
	err := cfg.withServer(ctx, func(call Call) error {
		params := object{"limit": 100}
		seen := map[string]bool{}
		for {
			var page struct {
				Data []struct {
					ID, Model, DisplayName, DefaultReasoningEffort string
					IsDefault, Hidden                              bool
					SupportedReasoningEfforts                      []struct{ ReasoningEffort string }
				}
				NextCursor string
			}
			if err := call(ctx, "model/list", params, &page); err != nil {
				return err
			}
			if page.Data == nil {
				return ErrUnsupported
			}
			for _, item := range page.Data {
				if item.Hidden {
					continue
				}
				m := Model{Model: item.Model, Name: item.DisplayName, Default: item.IsDefault, DefaultEffort: item.DefaultReasoningEffort}
				if m.Model == "" {
					m.Model = item.ID
				}
				if m.Name == "" {
					m.Name = m.Model
				}
				for _, v := range item.SupportedReasoningEfforts {
					m.Efforts = append(m.Efforts, v.ReasoningEffort)
				}
				models = append(models, m)
			}
			if page.NextCursor == "" {
				return nil
			}
			if seen[page.NextCursor] {
				return ErrProtocol
			}
			seen[page.NextCursor] = true
			params["cursor"] = page.NextCursor
		}
	})
	return models, err
}

type HistoryPage struct {
	Entries []Event `json:"entries"`
	Next    string  `json:"next"`
}

func (cfg Config) History(ctx context.Context, id, cursor string) (HistoryPage, error) {
	h := HistoryPage{Entries: []Event{}}
	err := cfg.withServer(ctx, func(call Call) error {
		if _, err := cfg.inspect(ctx, call, id); err != nil {
			return err
		}
		params := object{"threadId": id, "sortDirection": "desc", "itemsView": "full", "deferImages": true, "limit": 20}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var page struct {
			Data []struct {
				ID    string
				Items []struct {
					Type, Text, Phase, Command, Status, AggregatedOutput string
					Content                                              []struct{ Type, Text string }
				}
			}
			NextCursor string
		}
		if err := call(ctx, "thread/turns/list", params, &page); err != nil {
			return err
		}
		for _, t := range slices.Backward(page.Data) {
			for _, m := range t.Items {
				switch m.Type {
				case "userMessage":
					var text []string
					for _, part := range m.Content {
						if part.Type == "text" {
							text = append(text, part.Text)
						}
					}
					h.Entries = append(h.Entries, Event{ID: t.ID, Kind: "user", Text: clipped(strings.Join(text, "\n"))})
				case "agentMessage":
					h.Entries = append(h.Entries, Event{ID: t.ID, Kind: "answer", Text: clipped(m.Text)})
				case "commandExecution":
					h.Entries = append(h.Entries, Event{ID: t.ID, Kind: "item", Text: clipped(m.Command + " " + m.Status), Detail: clipped(m.AggregatedOutput)})
				}
			}
		}
		h.Next = page.NextCursor
		return nil
	})
	return h, err
}
