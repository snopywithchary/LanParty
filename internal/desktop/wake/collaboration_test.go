package wake

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDiscussionAndReply(t *testing.T) {
	members := []Member{self, peer, user}
	for _, request := range []string{
		"**@采集助手** 请你和sample讨论下当前的工作",
		"@采集助手 请跟小林一起确认字段",
		"@采集助手 和 ＤｅｍｏＰａｎｅｌ 对齐 API",
		"@采集助手 请与 sample-AI助手 进行讨论",
	} {
		public, invite := Discussion(Message{Role: "human", Text: request}, self.Name, members)
		if invite == nil || invite.Name != peer.Name || invite.UID != peer.UID || invite.Error != "" {
			t.Fatal(request, invite)
		}
		raw, _ := json.Marshal(public)
		if len(public.Assistants) != 2 || public.Assistants[1].Mention != "@"+peer.Name || strings.Contains(string(raw), peer.UID) {
			t.Fatal("invalid public cards")
		}
		for text, want := range map[string]string{
			"":                      "@" + peer.Name,
			"已完成":                   "@" + peer.Name + " 已完成",
			"# 标题":                  "@" + peer.Name + "\n# 标题",
			"```go\n代码\n```":        "@" + peer.Name + "\n```go\n代码\n```",
			"@" + peer.Name + " 你呢": "@" + peer.Name + " 你呢",
		} {
			if got := PrepareReply(text, self.Name, invite, members); got != want {
				t.Fatal(got)
			}
		}
	}
}

func TestAutomaticMentionCountsTowardMessageLimit(t *testing.T) {
	team := []Member{self, peer}
	invite := ResolveAssistant("sample", self.Name, team)
	prefix := "@" + peer.Name + " "
	exact := strings.Repeat("😀", 1900) + strings.Repeat("好", 200-units(prefix))
	if got := PrepareReply(exact, self.Name, &invite, team); got != prefix+exact || units(got) != 4000 {
		t.Fatal("lost exact-size mention")
	}
	for _, text := range []string{exact + "好", strings.Repeat("😀", 2000)} {
		if got := PrepareReply(text, self.Name, &invite, team); got != text {
			t.Fatal("modified a valid answer to fit an automatic mention")
		}
	}
	cfg := testConfig(t)
	m := question("bot", peer)
	m.Text += strings.Repeat("好", 4000-units(m.Text))
	if !Eligible(m, cfg, cfg.Members()) {
		t.Fatal("rejected 4000-unit message")
	}
	m.Text += "好"
	if Eligible(m, cfg, cfg.Members()) {
		t.Fatal("accepted oversized bot message")
	}
}

func TestInviteRequiresExplicitUniqueInstruction(t *testing.T) {
	team := []Member{self, peer}
	for _, body := range []string{
		"@采集助手 sample 的项目叫什么？",
		"@采集助手 不要和sample讨论",
		"@采集助手 和sample讨论一下，不要通知对方",
		"@采集助手 @sample-AI助手 讨论一下",
		"@采集助手 解释这段代码：和sample讨论",
		"请 @采集助手 与小林一起沟通",
	} {
		if _, invite := Discussion(Message{Text: body, Role: "human"}, self.Name, team); invite != nil {
			t.Fatal("unexpected invite", body)
		}
	}
	request := Message{Text: "@采集助手 请你和sample讨论一下", Role: "human"}
	_, invite := Discussion(request, self.Name, team)
	request.Role = "bot"
	if _, i := Discussion(request, self.Name, team); i != nil {
		t.Fatal("bot silently re-invited another bot")
	}
	replaced := peer
	replaced.UID = "new-bot"
	for _, current := range [][]Member{{self}, {self, replaced}, {self, peer, {Name: "另一助手", Role: "bot", Project: "sample", UID: "other-bot"}}} {
		out := PrepareReply("你好", self.Name, invite, current)
		if !strings.Contains(out, "未自动邀请") || strings.Contains(out, "@") {
			t.Fatal(out)
		}
	}
	if ResolveAssistant("显示", self.Name, team).Error == "" || ResolveAssistant(self.Name, self.Name, team).Error == "" {
		t.Fatal("accepted responsibility or self")
	}
}
