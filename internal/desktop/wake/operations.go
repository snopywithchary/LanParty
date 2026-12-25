package wake

import (
	"regexp"
	"slices"
	"strings"

	"tongpin.local/lan/internal/protocol"
)

// This only requests a review. It never grants write access. Unrecognised
// guest requests remain ordinary read-only questions.
var projectRequest = regexp.MustCompile(`(?i)^(?:请|麻烦|帮忙|帮我|你|能否|可以|先|直接|现在|协助|please|\s)*(?:把.{1,48}?)?` +
	`(?:修改|更新|改动|改写|修复|删除|清理|新建|创建|新增|写入|保存到|编写|生成.{0,12}脚本|写.{0,12}脚本|替换|重构|添加|登记|提交|合并代码|构建|编译|打包|部署|安装|执行|运行|跑一下|跑测试|发布|推送|(?:edit|write|patch|fix|delete|commit|push|deploy|execute|run|build)\b)`)

func asksForOperation(words []string) bool {
	text := strings.Join(words, " ")
	// A question about execution is not itself a request to run anything.
	if strings.HasPrefix(text, "运行日志") || strings.HasPrefix(text, "运行环境") {
		return false
	}
	return projectRequest.MatchString(text)
}

// Recompute the grant for this assistant only. A member can name several
// assistants, but only the human owner can use this assistant's settings.
func classifyOperation(m *Message, cfg Config) bool {
	m.Operation = ""
	names := Mentions(m.Text)
	words := strings.Fields(m.Text)
	single := len(names) == 1 && len(words) >= 2 && words[0] == "@"+cfg.Name
	owner, ok := protocol.AssistantOwner(cfg.UID)
	if ok && owner != "" && m.Role == "human" && m.By == "" && m.UID == owner && slices.Contains(names, cfg.Name) {
		m.Operation = "owner"
		// Priority is a single-target queue command, independent of permissions.
		return single && len(words) > 2 && words[1] == "/优先"
	}
	if single && asksForOperation(words[1:]) {
		m.Operation = "pending"
	}
	return false
}

// Recheck after queueing or reconnect, never trust a saved owner flag alone.
func OperationAllowed(m Message, cfg Config) bool {
	switch m.Operation {
	case "":
		return true
	case "approved":
		return m.Role == "human" || m.Role == "bot"
	case "owner":
		owner, ok := protocol.AssistantOwner(cfg.UID)
		return ok && m.Role == "human" && owner == m.UID
	default:
		return false
	}
}

// Only an explicit insert can combine two of the same owner's direct
// messages. In particular, a one-off grant never covers a second message.
func CanInsert(current, extra Message) bool {
	if extra.Role == "local" {
		return true
	}
	if current.Operation == "" && extra.Operation == "" {
		return true
	}
	return current.Operation == "owner" && extra.Operation == "owner" && current.Role == "human" && extra.Role == "human" && current.UID != "" && current.UID == extra.UID
}

func (q *Queue) ApproveOperation(id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := q.index(id)
	if i < 0 || q.pending[i].msg.Operation != "pending" {
		return errGone
	}
	next := slices.Clone(q.pending)
	item := next[i]
	item.msg.Operation = "approved"
	// Awaiting authorization holds no position ahead of already approved work.
	next = append(slices.Delete(next, i, i+1), item)
	return q.replace(next, q.paused, nil)
}
