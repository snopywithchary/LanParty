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

type toolCall struct {
	id   json.RawMessage
	name string
	args json.RawMessage
}

// Keep RPC reads, approvals and turn/interrupt responsive during a group query.
// Stop and join the consumer before allowing a new turn on the connection.
func (op *operation) serveTools(parent context.Context, c *connection, handle ToolHandler) func() {
	if handle == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(parent)
	op.tools = make(chan toolCall, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.done:
				return
			case call := <-op.tools:
				if ctx.Err() != nil {
					return
				}
				data, err := handle(ctx, call.name, call.args)
				if ctx.Err() != nil {
					return
				}
				ok := err == nil && (data.Text != "" || data.ImageURL != "")
				var items []object
				if !ok {
					notice := data.Notice
					if notice == "" {
						notice = "本次工具调用未完成。请检查参数、资料范围和网络连接。"
					}
					items = []object{{"type": "inputText", "text": notice}}
				} else {
					if data.Text != "" {
						items = append(items, object{"type": "inputText", "text": data.Text})
					}
					if data.ImageURL != "" {
						items = append(items, object{"type": "inputImage", "imageUrl": data.ImageURL})
					}
				}
				result := object{"success": ok, "contentItems": items}
				writeCtx, finish := context.WithTimeout(ctx, rpcTimeout("item/tool/call"))
				err = c.write(writeCtx, object{"id": call.id, "result": result})
				finish()
				if err != nil {
					if ctx.Err() == nil {
						c.fail(ErrDisconnected)
					}
					return
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}
