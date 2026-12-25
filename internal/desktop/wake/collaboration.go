package wake

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"

	"tongpin.local/lan/internal/protocol"

	"golang.org/x/text/unicode/norm"
)

var (
	shortSuffix   = regexp.MustCompile(`(?i)(?:[-_.]?(?:ai[-_.]?)?(?:助手|智能体|机器人)|[-_.](?:ai|bot|agent))$`)
	invitePattern = regexp.MustCompile(`^(?:(?:麻烦|请|帮忙|帮我|请帮我)[\s\p{Z}]*)?(?:你[\s\p{Z}]*)?(?:先[\s\p{Z}]*)?(?:和|跟|与|找|邀请|联系)[\s\p{Z}]*([^，。！？：,!:?\r\n@]{1,52}?)[\s\p{Z}]*(?:一起|共同|进行|先|来)?[\s\p{Z}]*(?:讨论|沟通|对接|核对|协商|商量|确认|协调|交流|对齐|评审|协作|联调|聊聊|聊一下|聊下)`)
	noInvite      = regexp.MustCompile(`(?:别|无需|不必|不用|不要|禁止|取消|不许|不要再)(?:再|去|发|主动|实际|自动|真的|直接)?(?:邀请|转发|点名|联系|通知|发送|叫|唤醒|拉入|喊|打扰|@)`)
	block         = regexp.MustCompile(`^(?:#{1,6}\s|[-+*>]\s|\d+[.)]\s|\||~~~|` + "```" + `)`)
)

func units(text string) int {
	n := 0
	for _, r := range text {
		n += utf16.RuneLen(r)
	}
	return n
}

func Mentions(text string) []string { return protocol.Mentions(text) }

func fold(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(norm.NFKC.String(s)), " "))
}

func ResolveAssistant(alias, self string, members []Member) Invite {
	out := Invite{Alias: alias}
	key := fold(alias)
	if key == "" {
		out.Error = "未指定协作对象"
		return out
	}
	for _, m := range members {
		if m.Role != "bot" || m.Name == "" || m.UID == "" {
			continue
		}
		if fold(m.Name) != key && fold(m.By) != key && fold(m.Project) != key && fold(shortSuffix.ReplaceAllString(m.Name, "")) != key {
			continue
		}
		if out.Name != "" {
			return Invite{Alias: alias, Error: "有多个匹配的助手，请从成员列表选择完整助手名"}
		}
		out.Name, out.UID = m.Name, m.UID
	}
	switch out.Name {
	case "":
		out.Error = "没有匹配的在线助手，请确认对方已绑定并上线"
	case self:
		return Invite{Alias: alias, Error: "匹配到的是当前助手，请指定其他助手"}
	}
	return out
}

func requestAlias(msg Message, self string) string {
	if msg.Role != "human" {
		return ""
	}
	names := Mentions(msg.Text)
	if len(names) != 1 || names[0] != self {
		return ""
	}
	body := strings.TrimSpace(msg.Text)
	body = strings.TrimPrefix(strings.TrimPrefix(body, "*"), "*")
	request, ok := strings.CutPrefix(body, "@"+self)
	if !ok {
		return ""
	}
	request = strings.TrimLeftFunc(strings.TrimLeft(request, "*"), func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("，,:：、", r) })
	match := invitePattern.FindStringSubmatch(request)
	if match == nil || noInvite.MatchString(request) {
		return ""
	}
	alias := strings.TrimSpace(strings.Map(func(r rune) rune {
		if strings.ContainsRune("*”「」【】", r) {
			return -1
		}
		return r
	}, match[1]))
	if strings.IndexFunc(alias, func(r rune) bool { return r < 32 || r == '<' || r == '>' }) != -1 {
		return ""
	}
	return alias
}

// Discussion only puts public labels into model input. The resolved identity
// is retained separately for the last check immediately before posting.
func Discussion(msg Message, self string, members []Member) (Context, *Invite) {
	c := Context{Self: self, Assistants: []Card{}, Collaboration: "名片是公开资料。按项目和职责选择助手，只在需要对方继续回答时，在群回复正文写对方完整的 mention 并留空格。若讨论已有结论，直接总结。不要点名自己。"}
	for _, m := range members {
		if m.Role == "bot" {
			c.Assistants = append(c.Assistants, Card{m.Name, "@" + m.Name, m.By, m.Project, m.Responsibility, m.Busy})
		}
	}
	alias := requestAlias(msg, self)
	if alias == "" {
		if msg.Role == "bot" {
			c.Collaboration += "本次是助手发起的讨论，参考 quote 中的原问题回答。需要对方汇总或确认时点名发起助手。"
		}
		return c, nil
	}
	invite := ResolveAssistant(alias, self, members)
	if invite.Error != "" {
		c.Collaboration = invite.Error + "。先回答自己负责的部分，不要猜测或声称已通知对方。"
	} else {
		c.Collaboration = "先说明你负责的部分，并向 " + invite.Name + " 提出具体问题。请为点名预留空间，同频会在不超过 4000 字的前提下补上对方的完整点名。"
	}
	return c, &invite
}

func PrepareReply(text, self string, invite *Invite, members []Member) string {
	if invite == nil {
		return text
	}
	live := ResolveAssistant(invite.Alias, self, members)
	unavailable := invite.Error
	if unavailable == "" {
		unavailable = live.Error
	}
	if unavailable == "" && (live.Name != invite.Name || live.UID != invite.UID) {
		unavailable = "对方的绑定已改变，请重新点名"
	}
	tags := Mentions(text)
	if unavailable != "" {
		for _, m := range members {
			if m.Role == "bot" && m.Name != self && slices.Contains(tags, m.Name) {
				return text
			}
		}
		note := "（同频未自动邀请。" + unavailable + "。）"
		if text == "" {
			return note
		}
		if units(text)+1+units(note) <= 4000 {
			return text + "\n" + note
		}
		return text
	}
	if slices.Contains(tags, live.Name) {
		return text
	}
	tag := "@" + live.Name
	if text == "" {
		return tag
	}
	// The server counts the routing prefix and separator as part of the
	// 4,000 UTF-16 units. Keep the original answer intact at the boundary.
	if units(tag)+1+units(text) > 4000 {
		return text
	}
	if block.MatchString(text) {
		return tag + "\n" + text
	}
	return tag + " " + text
}
