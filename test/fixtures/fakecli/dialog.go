package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Only active for synthetic branches containing an explicit interaction marker.
type dialog struct {
	branch, turn, dir string
	step              int
}

func (d *dialog) request(out *json.Encoder, method string, id int, params object) {
	params["turnId"] = d.turn
	params["threadId"] = d.branch
	if err := out.Encode(object{"id": id, "method": method, "params": params}); err != nil {
		panic(err)
	}
}
func (d *dialog) begin(out *json.Encoder, dir string, f fixture, req request, response object) {
	if req.Method != "turn/start" || response == nil {
		return
	}
	for i, s := range f.Sessions {
		if req.Params.ThreadID != s.Branch {
			continue
		}
		path := filepath.Join(dir, fmt.Sprintf("branch-%d", i))
		if req.Params.ApprovalsReviewer == "auto_review" {
			review := object{"status": "denied", "rationale": "模拟权限范围不符"}
			params := object{"threadId": s.Branch, "turnId": response["turn"].(object)["id"], "review": review}
			if err := out.Encode(object{"method": "item/autoApprovalReview/completed", "params": params}); err != nil {
				panic(err)
			}
			return
		}
		if _, err := os.Stat(filepath.Join(path, "interactive")); err != nil {
			return
		}
		d.branch, d.dir, d.turn, d.step = s.Branch, path, response["turn"].(object)["id"].(string), 1
		d.request(out, "item/commandExecution/requestApproval", 700, object{"command": "模拟读取项目文件", "reason": "检查联调记录", "availableDecisions": []string{"accept", "decline"}})
		out.Encode(object{"method": "item/agentMessage/delta", "params": object{"threadId": s.Branch, "turnId": d.turn, "itemId": "intro", "delta": "等待本机确认，另一助手可继续工作。"}})
		return
	}
}
func (d *dialog) respond(out *json.Encoder, req request) bool {
	if req.Method != "" || d.step == 0 {
		return false
	}
	if fmt.Sprint(req.ID) != fmt.Sprint(699+d.step) {
		panic("wrong synthetic prompt")
	}
	if err := os.WriteFile(filepath.Join(d.dir, fmt.Sprintf("response-%d.json", d.step)), req.Result, 0600); err != nil {
		panic(err)
	}
	if d.step == 1 {
		d.step = 2
		d.request(out, "item/tool/requestUserInput", 701, object{"questions": []object{{"id": "format", "header": "格式", "question": "需要哪种格式？", "isOther": true, "options": []object{{"label": "表格", "description": "列表查看"}}}}})
	} else {
		d.step = 0
		out.Encode(object{"method": "turn/completed", "params": object{"threadId": d.branch, "turn": object{"id": d.turn, "status": "completed"}}})
	}
	return true
}
func (d *dialog) update(turns []object, path string, req request) (object, object) {
	if len(turns) == 0 {
		return nil, object{"code": -32602, "message": "no turn"}
	}
	last := turns[len(turns)-1]
	id := last["id"]
	p := req.Params
	switch req.Method {
	case "turn/steer":
		if p.ExpectedTurnID != id || p.ClientUserMessageID == "" {
			return nil, object{"code": -32600, "message": "wrong turn"}
		}
		items := last["items"].([]any)
		msg := object{"type": "userMessage", "clientId": p.ClientUserMessageID, "content": p.Input}
		last["items"] = append(items[:len(items)-1:len(items)-1], msg, items[len(items)-1])
	case "turn/interrupt":
		if p.TurnID != id {
			return nil, object{"code": -32600, "message": "wrong interruption"}
		}
		last["status"] = "interrupted"
		last["completedAt"] = time.Now().Unix()
		d.step = 0
	}
	data, _ := json.Marshal(turns)
	if os.WriteFile(path, data, 0600) != nil {
		panic("failed to update synthetic turns")
	}
	return object{"turnId": id}, nil
}
