// Package notify formats desktop notices and keeps each click tied to the
// original account, even if a second group has the same display name.
package notify

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf16"
)

type notice struct {
	group, title, preview, action string
	unread                        int
	mentioned                     bool
}

func (a notice) body() string {
	if a.action != "" {
		return a.action
	}
	text := fmt.Sprintf("%d 条未读消息", a.unread)
	if a.mentioned {
		text += " · 有人点名"
	}
	if preview := strings.TrimSpace(a.preview); preview != "" {
		text += "  " + preview
	}
	return text
}

func tooltip(unread int) string {
	if unread <= 0 {
		return "同频 LAN"
	}
	return fmt.Sprintf("同频 LAN · %d 条未读消息", unread)
}

// Shell limits include a terminating NUL. Do not split a surrogate pair.
func put(dst []uint16, text string) {
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	units := utf16.Encode([]rune(text))
	if len(units) >= len(dst) {
		units = units[:len(dst)-2]
		if len(units) > 0 && utf16.IsSurrogate(rune(units[len(units)-1])) && units[len(units)-1] < 0xdc00 {
			units = units[:len(units)-1]
		}
		units = append(units, '…')
	}
	dst[copy(dst, units)] = 0
}

// Explorer sends balloon events for an icon, without an application payload.
// Offer one balloon at a time and never overwrite its destination on enqueue.
type queue struct {
	pending []notice
	active  string
	id      uint32
}

func (q *queue) enqueue(a notice) {
	for i, old := range q.pending {
		if old.group == a.group {
			a.mentioned = a.mentioned || old.mentioned
			q.pending[i] = a
			return
		}
	}
	q.pending = append(q.pending, a)
}

func (q *queue) next() (notice, bool) {
	if q.active != "" || len(q.pending) == 0 {
		return notice{}, false
	}
	a := q.pending[0]
	q.pending[0] = notice{}
	q.pending = q.pending[1:]
	q.active = a.group
	return a, true
}

func (q *queue) finish(id uint32) string {
	if id != q.id {
		return ""
	}
	group := q.active
	q.active = ""
	return group
}
