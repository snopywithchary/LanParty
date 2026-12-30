package codex

import (
	"context"
	"encoding/json"
)

// ToolHandler is scoped to a single directly controlled turn. Errors never
// expose local paths, server details or credentials to the model.
type ToolHandler func(context.Context, string, json.RawMessage) (ToolResult, error)

type ToolResult struct {
	Text     string
	ImageURL string
	Notice   string // Optional model-safe explanation on failure. Never pass through a raw error.
}
