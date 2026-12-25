package desktop

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"

	"tongpin.local/lan/internal/desktop/summary"
)

// The encrypted profile predates the worker protocol and stores an opaque ID.
// Present a stable UUID to the scheduler without exposing the local ID.
func summaryDevice(device string) string {
	if device == "" {
		return ""
	}
	h := sha256.Sum256([]byte("tongpin/summary/" + device))
	h[6] = h[6]&15 | 0x80
	h[8] = h[8]&63 | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

func (m *Manager) startSummary() {
	m.worker = summary.New(m.dir, summaryDevice(m.saved.Device), m.hooks.TestCLI, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if !m.closed {
			m.publish(false)
		}
	})
	m.worker.Set(m.saved.SummaryEnabled)
}

// Persist consent before advertising a slot. Pausing always takes immediate
// effect, including when Windows refuses a profile update.
func (m *Manager) consent(enabled bool) (summary.Status, error) {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	m.mu.Lock()
	if m.closed || m.volatile {
		m.mu.Unlock()
		return summary.Status{}, errors.New("无法保存本机授权，后台摘要未启用。")
	}
	if !enabled {
		m.worker.Set(false)
		m.saved.SummaryEnabled = false
		m.publish(false)
	}
	state := m.saved
	state.Accounts = slices.Clone(state.Accounts)
	state.SummaryEnabled = enabled
	m.mu.Unlock()
	err := m.store.Save(state)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		if !enabled {
			m.checkpoint()
			return m.worker.Status(), errors.New("本次已暂停，未能保存设置。退出前请检查本机存档。")
		}
		return m.worker.Status(), err
	}
	m.saved.SummaryEnabled = enabled
	m.saveFailed = false
	if !m.closed {
		m.worker.Set(enabled)
		m.publish(false)
	}
	return m.worker.Status(), nil
}
