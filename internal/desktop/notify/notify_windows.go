package notify

import (
	"errors"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmClose        = 0x10
	wmCancelMode   = 0x1f
	wmTimer        = 0x113
	wmLeftUp       = 0x202
	wmRightUp      = 0x205
	wmUpdate       = 0x8001
	wmTray         = 0x8002
	balloonHide    = 0x403
	balloonTimeout = 0x404
	balloonClick   = 0x405
	nimAdd         = 0
	nimModify      = 1
	nimDelete      = 2
	nifMessage     = 1
	nifIcon        = 2
	nifTip         = 4
	nifInfo        = 16
)

var (
	user            = windows.NewLazySystemDLL("user32.dll")
	controls        = windows.NewLazySystemDLL("comctl32.dll")
	defSubclass     = controls.NewProc("DefSubclassProc")
	postMessage     = user.NewProc("PostMessageW")
	shellIcon       = windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconW")
	windowsByHandle sync.Map
	subclass        = windows.NewCallback(windowProc)
)

// NOTIFYICONDATAW, using the default callback format (wParam = icon ID).
type iconData struct {
	size                uint32
	hwnd                uintptr
	id, flags, callback uint32
	icon                uintptr
	tip                 [128]uint16
	state, stateMask    uint32
	info                [256]uint16
	version             uint32
	title               [64]uint16
	infoFlags           uint32
	guid                windows.GUID
	balloonIcon         uintptr
}

type shellFunc func(uintptr, *iconData) bool

type policyCheck struct {
	item  notice
	ready bool
}

// Notifier owns one tray icon and a hidden window. Callbacks run outside the
// window procedure, so onQuit may synchronously close the notifier.
type Notifier struct {
	mu     sync.Mutex
	closed bool
	unread int
	allow  func(string) (bool, bool)
	check  *policyCheck
	queue
	hwnd   uintptr
	done   chan struct{}
	onOpen func(string)
	onQuit func()

	// Only accessed by the window thread.
	shell          shellFunc
	taskbarCreated uintptr
	normal, badged uintptr
	lastUnread     int
	lastGroup      string
	installed      bool
}

// New uses the application's embedded ICO. An empty group in onOpen is a
// tray activation without a group change.
func New(icon []byte, onOpen func(string), onQuit func()) (*Notifier, error) {
	return start(icon, onOpen, onQuit, func(op uintptr, data *iconData) bool {
		ok, _, _ := shellIcon.Call(op, uintptr(unsafe.Pointer(data)))
		return ok != 0
	})
}

func start(icon []byte, onOpen func(string), onQuit func(), shell shellFunc) (*Notifier, error) {
	if onOpen == nil || onQuit == nil {
		return nil, errors.New("缺少托盘回调")
	}
	n := &Notifier{done: make(chan struct{}), onOpen: onOpen, onQuit: onQuit, shell: shell}
	ready := make(chan error, 1)
	go n.run(icon, ready)
	if err := <-ready; err != nil {
		<-n.done
		return nil, err
	}
	return n, nil
}

// SetPolicy installs a live read of the group's unread, mute and privacy
// settings. It is consulted only when a queued notice reaches the front.
func (n *Notifier) SetPolicy(allow func(key string) (enabled, preview bool)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return
	}
	n.allow = allow
	n.check = nil
	postMessage.Call(n.hwnd, wmUpdate, 0, 0)
}

// Called with mu held. Never wait for the manager from the Win32 thread:
// it may be publishing a badge update or waiting for the tray to close.
func (n *Notifier) nextReady() (notice, bool) {
	if n.active != "" || len(n.pending) == 0 || n.allow == nil {
		return n.next()
	}
	if n.check == nil {
		check := &policyCheck{item: n.pending[0]}
		n.check = check
		go n.checkPolicy(check, n.allow)
	}
	if !n.check.ready {
		return notice{}, false
	}
	n.check = nil
	return n.next()
}

func (n *Notifier) checkPolicy(check *policyCheck, allow func(string) (bool, bool)) {
	enabled, preview := allow(check.item.group)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed || n.check != check {
		return
	}
	switch {
	case n.pending[0] != check.item:
		// A newer message replaced this group's pending notice.
		n.check = nil
	case !enabled:
		n.pending[0] = notice{}
		n.pending = n.pending[1:]
		n.check = nil
	default:
		if !preview {
			n.pending[0].preview = ""
		}
		check.ready = true
	}
	postMessage.Call(n.hwnd, wmUpdate, 0, 0)
}

// Show posts only the caller-selected preview. Leave it empty for a private
// notification. No conversation record is retained after a notice is shown.
func (n *Notifier) Show(group, title string, unread int, mentioned bool, preview string) error {
	return n.show(group, title, unread, mentioned, preview, "")
}
func (n *Notifier) Assistant(group, id, title, kind string) error {
	action := map[string]string{"approval": "等待你的审批", "question": "等待你补充信息", "error": "任务需要检查", "localDone": "本机任务已完成"}[kind]
	if action == "" || group == "" {
		return errors.New("无效的助手提醒")
	}
	return n.show(group+"/"+id, title, 1, false, "", action)
}
func (n *Notifier) show(group, title string, unread int, mentioned bool, preview, action string) error {
	if group == "" || unread <= 0 {
		return errors.New("无效的群通知")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return errors.New("托盘已关闭")
	}
	if ok, _, err := postMessage.Call(n.hwnd, wmUpdate, 0, 0); ok == 0 {
		return err
	}
	n.enqueue(notice{group: group, title: title, action: action, unread: unread, mentioned: mentioned, preview: preview})
	if n.check != nil && n.check.ready && n.check.item.group == group {
		n.check = nil
	}
	return nil
}

func (n *Notifier) Badge(unread int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return
	}
	n.unread = max(0, unread)
	if n.unread == 0 {
		n.check = nil
		n.pending = nil
	}
	postMessage.Call(n.hwnd, wmUpdate, 0, 0)
}

func (n *Notifier) Close() {
	n.mu.Lock()
	if !n.closed {
		n.closed = true
		postMessage.Call(n.hwnd, wmCancelMode, 0, 0)
		postMessage.Call(n.hwnd, wmClose, 0, 0)
	}
	n.mu.Unlock()
	<-n.done
}

func utf(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(s)
	return p
}

func (n *Notifier) run(icon []byte, ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(n.done)
	var err error
	n.normal, err = loadIcon(icon, false)
	if err != nil {
		ready <- err
		return
	}
	if len(icon) != 0 {
		defer user.NewProc("DestroyIcon").Call(n.normal)
	}
	n.badged, err = loadIcon(icon, true)
	if err != nil {
		ready <- err
		return
	}
	if len(icon) != 0 {
		defer user.NewProc("DestroyIcon").Call(n.badged)
	}
	n.taskbarCreated, _, err = user.NewProc("RegisterWindowMessageW").Call(uintptr(unsafe.Pointer(utf("TaskbarCreated"))))
	if n.taskbarCreated == 0 {
		ready <- err
		return
	}
	// A hidden top-level window receives Explorer's TaskbarCreated broadcast.
	n.hwnd, _, err = user.NewProc("CreateWindowExW").Call(0x80, uintptr(unsafe.Pointer(utf("STATIC"))), 0, 0x80000000, 0, 0, 0, 0, 0, 0, 0, 0)
	if n.hwnd == 0 {
		ready <- err
		return
	}
	defer user.NewProc("DestroyWindow").Call(n.hwnd)
	windowsByHandle.Store(n.hwnd, n)
	defer windowsByHandle.Delete(n.hwnd)
	if ok, _, e := controls.NewProc("SetWindowSubclass").Call(n.hwnd, subclass, 1, 0); ok == 0 {
		ready <- e
		return
	}
	defer controls.NewProc("RemoveWindowSubclass").Call(n.hwnd, subclass, 1)
	if !n.install(0) {
		ready <- errors.New("无法添加同频托盘图标")
		return
	}
	defer n.remove()
	ready <- nil
	getMessage := user.NewProc("GetMessageW")
	dispatch := user.NewProc("DispatchMessageW")
	var msg struct {
		hwnd    uintptr
		message uint32
		w, l    uintptr
		time    uint32
		x, y    int32
		private uint32
	}
	for {
		ok, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ok) <= 0 {
			break
		}
		dispatch.Call(uintptr(unsafe.Pointer(&msg)))
	}
	n.mu.Lock()
	n.closed = true
	n.check = nil
	n.allow = nil
	n.pending = nil
	n.mu.Unlock()
}

func (n *Notifier) data() iconData {
	return iconData{size: uint32(unsafe.Sizeof(iconData{})), hwnd: n.hwnd, id: n.id, callback: wmTray}
}

func (n *Notifier) install(unread int) bool {
	n.id++
	data := n.data()
	data.flags = nifMessage | nifIcon | nifTip
	data.icon = n.normal
	if unread > 0 {
		data.icon = n.badged
	}
	put(data.tip[:], tooltip(unread))
	n.installed = n.shell(nimAdd, &data)
	n.lastUnread = unread
	return n.installed
}

func (n *Notifier) remove() {
	if n.installed {
		data := n.data()
		n.installed = false
		n.shell(nimDelete, &data)
	}
}

func (n *Notifier) update() {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return
	}
	unread := n.unread
	item, show := n.nextReady()
	n.mu.Unlock()
	// A delayed Explorer callback carries the old icon ID. Retire that ID
	// before changing destinations, including after a timeout.
	if show && n.lastGroup != "" && n.lastGroup != item.group {
		n.remove()
	}
	if !n.installed && !n.install(unread) {
		n.active = ""
		user.NewProc("SetTimer").Call(n.hwnd, 1, 2000, 0)
		return
	}
	if !show && n.lastUnread == unread {
		return
	}
	data := n.data()
	if n.lastUnread != unread {
		data.flags = nifIcon | nifTip
		data.icon = n.normal
		if unread > 0 {
			data.icon = n.badged
		}
		put(data.tip[:], tooltip(unread))
	}
	if show {
		n.lastGroup = item.group
		data.flags |= nifInfo
		data.infoFlags = 0x80 | 1 // NIIF_RESPECT_QUIET_TIME | NIIF_INFO
		put(data.title[:], item.title)
		put(data.info[:], item.body())
	}
	if !n.shell(nimModify, &data) {
		n.remove()
		n.active = ""
		user.NewProc("SetTimer").Call(n.hwnd, 1, 2000, 0)
		return
	}
	n.lastUnread = unread
	// Some shell settings suppress both the banner and its dismissal event.
	if show {
		user.NewProc("SetTimer").Call(n.hwnd, 2, 60000, 0)
	}
}

func (n *Notifier) finishNotice(id uint32, clicked bool) {
	group := n.finish(id)
	if group == "" {
		return
	}
	user.NewProc("KillTimer").Call(n.hwnd, 2)
	if clicked {
		go n.onOpen(group)
	}
	postMessage.Call(n.hwnd, wmUpdate, 0, 0)
}

func windowProc(hwnd, msg, w, l, _, _ uintptr) uintptr {
	if value, ok := windowsByHandle.Load(hwnd); ok {
		n := value.(*Notifier)
		switch msg {
		case wmClose:
			user.NewProc("PostQuitMessage").Call(0)
			return 0
		case n.taskbarCreated:
			n.installed = false
			n.active = ""
			n.lastGroup = ""
			n.update()
			return 0
		case wmUpdate:
			n.update()
			return 0
		case wmTimer:
			user.NewProc("KillTimer").Call(hwnd, w)
			if w == 1 {
				n.update()
			} else if w == 2 {
				n.finishNotice(n.id, false)
			}
			return 0
		case wmTray:
			if !n.installed || w != uintptr(n.id) {
				return 0
			}
			switch l {
			case wmLeftUp:
				go n.onOpen("")
			case wmRightUp:
				n.menu()
			case balloonClick, balloonHide, balloonTimeout:
				n.finishNotice(uint32(w), l == balloonClick)
			}
			return 0
		}
	}
	result, _, _ := defSubclass.Call(hwnd, msg, w, l)
	return result
}

func (n *Notifier) menu() {
	menu, _, _ := user.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		return
	}
	defer user.NewProc("DestroyMenu").Call(menu)
	add := user.NewProc("AppendMenuW")
	add.Call(menu, 0, 1, uintptr(unsafe.Pointer(utf("显示同频"))))
	add.Call(menu, 0, 2, uintptr(unsafe.Pointer(utf("退出"))))
	var point struct{ X, Y int32 }
	user.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&point)))
	user.NewProc("SetForegroundWindow").Call(n.hwnd)
	cmd, _, _ := user.NewProc("TrackPopupMenu").Call(menu, 0x102, uintptr(point.X), uintptr(point.Y), 0, n.hwnd, 0)
	postMessage.Call(n.hwnd, 0, 0, 0)
	switch cmd {
	case 1:
		go n.onOpen("")
	case 2:
		go n.onQuit()
	}
}
