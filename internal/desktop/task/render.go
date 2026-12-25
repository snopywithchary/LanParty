package task

import (
	"fmt"
	"slices"
	"strings"
	"tongpin.local/lan/internal/desktop/wake"
)

func (p *groupPrompt) render(name string, batch []wake.Message) string {
	var b strings.Builder
	labels := map[string]string{}
	for i, m := range batch {
		labels[m.ID] = fmt.Sprintf("问题%d", i+1)
	}
	files := func(title, id string, v any) {
		list, _ := v.([]wake.File)
		if len(list) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n\n%s", title)
		if id != "" {
			fmt.Fprintf(&b, "（消息 ID %s）", id)
		}
		for _, f := range list {
			fmt.Fprintf(&b, "\n%s（ID %s，%d B", displayName(f.Name), f.ID, f.Size)
			if f.Type != "" {
				fmt.Fprintf(&b, "，%s", f.Type)
			}
			b.WriteString("）")
		}
	}
	reference := func(kind, id string) {
		if label, ok := labels[id]; ok {
			fmt.Fprintf(&b, "\n%s %s", kind, label)
			return
		}
		row := p.Messages[id]
		if row == nil {
			return
		}
		label := fmt.Sprintf("%s %v", kind, row["from"])
		if kind == "讨论" {
			label += "（消息 ID " + id + "）"
		}
		labels[id] = label
		fmt.Fprintf(&b, "\n\n%s\n%v", label, row["text"])
		files("附件", id, row["files"])
	}
	known := map[int]bool{}
	for i, m := range batch {
		q := p.Questions[i]
		if i > 0 {
			b.WriteString("\n\n")
		}
		scope := "只读"
		if len(batch) == 1 {
			switch m.Operation {
			case "owner":
				if m.Role == "human" {
					scope = "本人"
				}
			case "approved":
				scope = "本次已授权"
			}
		}
		b.WriteString("[群聊]")
		if m.From != "" {
			fmt.Fprintf(&b, "[%s]", strings.NewReplacer("[", "［", "]", "］", "\n", " ", "\r", " ").Replace(m.From))
		}
		if m.Role == "bot" {
			b.WriteString("[助手]")
		}
		fmt.Fprintf(&b, "[%s]", scope)
		if len(batch) > 1 {
			fmt.Fprintf(&b, "[问题%d source=%s]", i+1, m.Cursor)
		}
		text := strings.TrimSpace(m.Text)
		if parts := strings.Fields(text); len(parts) > 0 && parts[0] == "@"+name {
			text = strings.TrimSpace(strings.TrimPrefix(text, parts[0]))
		}
		if text != "" {
			b.WriteString("\n" + text)
		}
		if id, ok := q["quote"].(string); ok {
			reference("引用", id)
		}
		ids, _ := q["discussion"].([]string)
		for _, id := range ids {
			reference("讨论", id)
		}
		files("附件", m.ID, q["files"])
		files("匹配附件", "", q["matchedFiles"])
		groups, _ := q["ambiguous"].([][]fileChoice)
		for _, g := range groups {
			for _, f := range g {
				fmt.Fprintf(&b, "\n同名文件 %s · %s · %d", f.Name, f.From, f.TS)
			}
		}
		indexes, _ := q["knowledgeIndexes"].([]int)
		for _, index := range indexes {
			k := p.Knowledge[index]
			fmt.Fprintf(&b, "\n知识 %s v%d", k.Title, k.Version)
			if !known[index] {
				known[index] = true
				if len(k.Sources) > 0 {
					b.WriteString(" 来源 " + strings.Join(k.Sources, "、"))
				}
				b.WriteString("\n" + k.Text)
			}
		}
		if hint, _ := q["invite"].(string); hint != "" {
			b.WriteString("\n" + hint)
		}
		cards, _ := q["assistants"].([]wake.Card)
		tags := wake.Mentions(m.Text)
		started := false
		for _, c := range cards {
			if c.Name == name || c.Name == "" {
				continue
			}
			if !slices.Contains(tags, c.Name) && !(m.Role == "bot" && m.From == c.Name) && q["target"] != c.Name && !strings.Contains(text, c.Name) && !strings.Contains(text, "其他助手") && !strings.Contains(text, "多助手") {
				continue
			}
			if !started {
				b.WriteString("\n\n相关助手")
				started = true
			}
			b.WriteString("\n" + c.Mention)
			for _, v := range []string{c.Project, c.Responsibility} {
				if v != "" {
					b.WriteString(" — " + v)
				}
			}
		}
	}
	return b.String()
}
