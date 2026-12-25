package desktop

import (
	"context"
	"errors"
	"os"

	"tongpin.local/lan/internal/desktop/assistant"
	"tongpin.local/lan/internal/desktop/share"
)

type sharing struct {
	service      *share.Service
	instructions *share.Instruction
	enabled      bool
	problem      string
}

func (m *Manager) startSharing() {
	if m.hooks.ShareHome == "" {
		return
	}
	service, err := share.Listen(m.dir, m.fromAssistant)
	if err != nil {
		m.sharing.problem = "无法启动本机主动分享入口，群内点名仍可使用。"
		return
	}
	m.sharing.service = service
	exe, err := os.Executable()
	if err != nil {
		m.sharing.problem = "无法识别同频安装位置。"
		return
	}
	var custom string
	if m.hooks.ShareHome == m.dir {
		custom = m.dir
	}
	m.sharing.instructions = share.NewInstruction(m.hooks.ShareHome, exe, custom)
}

// The pump serializes registration for the entire process. One departing
// room must not remove the command used by the other connected groups.
func (m *Manager) refreshSharing() {
	s := &m.sharing
	if s.instructions == nil {
		return
	}
	m.mu.Lock()
	enabled := false
	for _, room := range m.sessions {
		if room.enabled() && room.online {
			enabled = true
			break
		}
	}
	m.mu.Unlock()
	if enabled == s.enabled {
		return
	}
	s.enabled = enabled
	var detail string
	if enabled {
		if err := s.instructions.Install(); err != nil {
			detail = err.Error()
		}
	} else {
		s.instructions.Remove()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.problem != detail {
		s.problem = detail
		m.publish(false)
	}
}

func (m *Manager) stopSharing() {
	if s := m.sharing.service; s != nil {
		s.Close()
	}
	if m.sharing.instructions != nil && m.sharing.enabled {
		m.sharing.instructions.Remove()
	}
}

// The active sidebar selection never participates in routing. Neither the
// caller nor the WebView can supply an arbitrary destination group.
func (m *Manager) fromAssistant(ctx context.Context, req share.Request, read share.ReadFiles) (any, error) {
	m.mu.Lock()
	var bot *assistant.Controller
	var problem error
	if m.closed {
		problem = errors.New("同频正在退出。")
	} else {
		for _, room := range m.sessions {
			slot := room.byThread(req.Thread)
			if slot == nil {
				continue
			}
			if !room.online {
				problem = errors.New("绑定的群聊已断开，本次未发送。")
			} else if !slot.status.Enabled || !slot.status.Registered {
				problem = errors.New("助手尚未启用，当前会话未获发送授权。")
			} else {
				bot = slot.controller
			}
			break
		}
	}
	m.mu.Unlock()
	if problem != nil {
		return nil, problem
	}
	if bot == nil {
		return nil, errors.New("当前 Codex 会话未绑定群助手，请在已启用的助手会话中操作。")
	}
	return bot.Share(ctx, req, read)
}
