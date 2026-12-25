package notify

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestNoticeText(t *testing.T) {
	if got := (notice{action: "等待审批", group: "a/id"}).body(); got != "等待审批" {
		t.Fatal("leaked chat or command content", got)
	}
	private := notice{group: "server-private-key", title: "项目群", unread: 6, mentioned: true}
	if got := private.body(); got != "6 条未读消息 · 有人点名" {
		t.Fatal(got)
	}
	private.preview = "小周：正在测试"
	if !strings.Contains(private.body(), private.preview) {
		t.Fatal("missing optional preview")
	}
	var dst [8]uint16
	put(dst[:], "abcde🟠def")
	if got := windows.UTF16ToString(dst[:]); got != "abcde…" {
		t.Fatalf("split surrogate: %q", got)
	}
	put(dst[:], "a\x00\r\nb")
	if got := windows.UTF16ToString(dst[:]); got != "a b" {
		t.Fatalf("control text: %q", got)
	}
}

func TestCoalescePending(t *testing.T) {
	q := queue{id: 42}
	q.enqueue(notice{group: "a", unread: 1})
	q.next()
	q.enqueue(notice{group: "b", unread: 1, mentioned: true})
	q.enqueue(notice{group: "b", unread: 4})
	if _, ok := q.next(); ok {
		t.Fatal("overwrote current notice")
	}
	if q.finish(43) != "" || q.finish(42) != "a" {
		t.Fatal("wrong destination")
	}
	if a, ok := q.next(); !ok || a.group != "b" || a.unread != 4 || !a.mentioned || len(q.pending) != 0 {
		t.Fatalf("pending %v", a)
	}
}

func testICO(t *testing.T) []byte {
	t.Helper()
	ico, err := os.ReadFile(filepath.Join("..", "..", "..", "assets", "app.ico"))
	if err != nil {
		t.Fatal(err)
	}
	return ico
}

func TestUnreadIcon(t *testing.T) {
	ico := testICO(t)
	before := bytes.Clone(ico)
	normal, err := iconImage(ico, false)
	if err != nil {
		t.Fatal(err)
	}
	badge, err := iconImage(ico, true)
	if err != nil || bytes.Equal(normal, badge) || !bytes.Equal(ico, before) {
		t.Fatalf("badged icon: %v", err)
	}
	if _, err = iconImage(ico[:52], true); err == nil {
		t.Fatal("accepted truncated icon")
	}
	if unsafe.Sizeof(uintptr(0)) == 8 && unsafe.Sizeof(iconData{}) != 976 {
		t.Fatalf("NOTIFYICONDATAW size %d", unsafe.Sizeof(iconData{}))
	}
}

// Use a real hidden Win32 window and inject only the shell boundary. No
// system tray entries or desktop notifications are produced by this test.
func TestTrayLifecycle(t *testing.T) {
	type event struct {
		op   uintptr
		data iconData
	}
	events := make(chan event, 32)
	opened := make(chan string, 8)
	n, err := start(testICO(t), func(group string) { opened <- group }, func() {}, func(op uintptr, data *iconData) bool {
		events <- event{op, *data}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	wait := func(op uintptr) iconData {
		t.Helper()
		select {
		case e := <-events:
			if e.op != op {
				t.Fatalf("wanted shell op %d got %d", op, e.op)
			}
			return e.data
		case <-time.After(3 * time.Second):
			t.Fatalf("missing shell op %d", op)
		}
		return iconData{}
	}
	send := func(msg, w, l uintptr) {
		t.Helper()
		if ok, _, err := postMessage.Call(n.hwnd, msg, w, l); ok == 0 {
			t.Fatal(err)
		}
	}
	checkOpen := func(group string) {
		t.Helper()
		select {
		case got := <-opened:
			if got != group {
				t.Fatalf("opened %q instead of %q", got, group)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("no click")
		}
	}
	initial := wait(nimAdd)
	n.Badge(8)
	badged := wait(nimModify)
	if badged.icon == initial.icon || windows.UTF16ToString(badged.tip[:]) != "同频 LAN · 8 条未读消息" {
		t.Fatal("missing unread badge")
	}
	if err = n.Show("server-A", "同名群", 1, false, ""); err != nil {
		t.Fatal(err)
	}
	first := wait(nimModify)
	if windows.UTF16ToString(first.info[:]) != "1 条未读消息" {
		t.Fatal("unexpected body")
	}
	if err = n.Show("server-B", "同名群", 7, true, "甲：预览"); err != nil {
		t.Fatal(err)
	}
	send(wmTray, uintptr(first.id), balloonClick)
	checkOpen("server-A")
	wait(nimDelete)
	wait(nimAdd)
	second := wait(nimModify)
	if second.id == first.id || !strings.Contains(windows.UTF16ToString(second.info[:]), "甲：预览") {
		t.Fatal("second group notice")
	}
	send(wmTray, uintptr(first.id), balloonClick)
	send(wmTray, uintptr(second.id), balloonClick)
	checkOpen("server-B")
	send(n.taskbarCreated, 0, 0)
	restored := wait(nimAdd)
	if restored.id == second.id || restored.icon != badged.icon {
		t.Fatal("Explorer restart lost badge or reused stale ID")
	}
	send(wmTray, uintptr(restored.id), wmLeftUp)
	checkOpen("")
	n.Badge(0)
	if d := wait(nimModify); d.icon != initial.icon || windows.UTF16ToString(d.tip[:]) != "同频 LAN" {
		t.Fatal("badge not cleared")
	}
	n.Close()
	wait(nimDelete)
	if _, ok := windowsByHandle.Load(n.hwnd); ok {
		t.Fatal("window retained after shutdown")
	}
	if n.Show("x", "x", 1, false, "") == nil {
		t.Fatal("accepted notice after closing")
	}
}

func TestQueuedNotificationPolicy(t *testing.T) {
	banners := make(chan iconData, 8)
	n, err := start(testICO(t), func(string) {}, func() {}, func(op uintptr, d *iconData) bool {
		if op == nimModify && d.flags&nifInfo != 0 {
			banners <- *d
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	next := func() iconData {
		t.Helper()
		select {
		case data := <-banners:
			return data
		case <-time.After(3 * time.Second):
			t.Fatal("notification queue stalled")
		}
		return iconData{}
	}
	send := func(key string) {
		t.Helper()
		if err := n.Show(key, key, 2, true, "甲：仅预览开启时可见"); err != nil {
			t.Fatal(err)
		}
	}
	dismiss := func(d iconData) {
		t.Helper()
		if ok, _, err := postMessage.Call(n.hwnd, wmTray, uintptr(d.id), balloonHide); ok == 0 {
			t.Fatal(err)
		}
	}
	n.SetPolicy(func(string) (bool, bool) { return true, true })
	send("first")
	first := next()
	send("read")
	send("muted")
	send("private")
	send("public")
	// Change the settings while Explorer still shows the first group.
	n.SetPolicy(func(key string) (bool, bool) {
		n.Badge(4) // a reentrant call may take the notifier lock
		return key != "read" && key != "muted", key != "private"
	})
	dismiss(first)
	private := next()
	if windows.UTF16ToString(private.title[:]) != "private" || windows.UTF16ToString(private.info[:]) != "2 条未读消息 · 有人点名" {
		t.Fatal("read, muted or private text reached the shell")
	}
	dismiss(private)
	public := next()
	if windows.UTF16ToString(public.title[:]) != "public" || !strings.Contains(windows.UTF16ToString(public.info[:]), "仅预览开启时可见") {
		t.Fatal("subsequent permitted preview missing")
	}
}

func TestCloseWhileCheckingPolicy(t *testing.T) {
	n, err := start(testICO(t), func(string) {}, func() {}, func(_ uintptr, d *iconData) bool {
		if d.flags&nifInfo != 0 {
			t.Error("published after shutdown")
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	n.SetPolicy(func(string) (bool, bool) {
		n.Close()
		close(done)
		return true, true
	})
	if err = n.Show("group", "测试", 1, false, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("policy blocked native shutdown")
	}
}
