package codex

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestWriterBusyClassification(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want error
	}{
		{`{"code":-32600,"message":"private","data":{"reason":"thread_active_writer"}}`, ErrWriterBusy},
		{`{"code":-32600,"message":"private","data":{"reason":"bad_argument"}}`, ErrRequest},
		{`{"code":-32000,"message":"Authentication required","data":"private"}`, ErrAccount},
	} {
		var e rpcError
		if json.Unmarshal([]byte(tc.raw), &e) != nil || !errors.Is(&e, tc.want) || strings.Contains(e.Error(), "private") {
			t.Fatal(e.Error())
		}
	}
}

func TestACPLocalDisplay(t *testing.T) {
	var events []Event
	r := NewRuntime(Config{}, func(e Event) {
		if e.Kind != "progress" {
			events = append(events, e)
		}
	})
	r.op = &operation{}
	a := acpSession{runtime: r, id: "test", tools: map[string]string{}}
	send := func(update string) {
		a.handle(nil, frame{Method: "session/update", Params: json.RawMessage(`{"sessionId":"test","update":` + update + `}`)})
	}
	send(`{"sessionUpdate":"tool_call","toolCallId":"replay"}`)
	a.live = true
	send(`{"sessionUpdate":"agent_thought_chunk","messageId":"s","content":{"type":"text","text":"检查配置"}}`)
	send(`{"sessionUpdate":"tool_call","toolCallId":"a","title":"执行命令","kind":"execute","rawInput":{"command":"echo hello","secret":"private"}}`)
	send(`{"sessionUpdate":"tool_call_update","toolCallId":"a","_meta":{"terminal_output_delta":{"data":"hel"}}}`)
	send(`{"sessionUpdate":"tool_call","toolCallId":"b","title":"编辑文件","kind":"edit"}`)
	send(`{"sessionUpdate":"tool_call_update","toolCallId":"a","status":"completed","_meta":{"terminal_output_delta":{"data":"lo"},"terminal_exit":{"exit_code":0}}}`)
	send(`{"sessionUpdate":"tool_call_update","toolCallId":"b","status":"failed","content":[{"type":"diff","path":"demo","oldText":"before","newText":"after"}]}`)
	send(`{"sessionUpdate":"tool_call","toolCallId":"c","title":"api_key=demo_value_here","content":[{"type":"content","content":{"type":"text","text":"password=demo_value_here"}}]}`)
	if len(events) != 7 || events[0].Kind != "summary" || events[0].Text != "检查配置" || events[4].Detail != "echo hello\n\nhello\n退出码 0" || events[4].Method != "completed" ||
		events[5].Method != "failed" || !strings.Contains(events[5].Detail, "after") || a.text.Len() != 0 {
		t.Fatal(events)
	}
	if strings.Contains(events[6].Text+events[6].Detail, "demo_value_here") {
		t.Fatal("credential exposed")
	}
}
