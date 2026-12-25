package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"golang.org/x/sys/windows"
	"tongpin.local/lan/internal/desktop"
	"tongpin.local/lan/internal/desktop/notify"
	"tongpin.local/lan/internal/desktop/share"
	"tongpin.local/lan/internal/version"
)

const title = "同频 LAN"

// Empty in normal builds. The opt-in desktop_smoke build uses a loopback
// debugging port for integration tests against an isolated profile.
var browserArgs []string
var testCLI string

func main() {
	if version.Requested() {
		return
	}
	args := os.Args[1:]
	if len(args) >= 3 && args[0] == "--data" && strings.HasPrefix(args[2], "--tongpin-") {
		dir, err := filepath.Abs(args[1])
		if err != nil || args[1] == "" || os.Setenv("TONGPIN_HOME", dir) != nil {
			fmt.Fprintln(os.Stderr, "请指定同频数据目录。")
			os.Exit(1)
		}
		args = args[2:]
	}
	if len(args) > 0 && strings.HasPrefix(args[0], "--tongpin-") {
		result, err := share.Command(context.Background(), args)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(string(result))
		return
	}
	opts, err := parseLaunch(args)
	if errors.Is(err, flag.ErrHelp) || (opts.quit && errors.Is(err, os.ErrNotExist)) {
		return
	}
	if err != nil {
		log.Fatal(err)
	}
	if err := run(opts); err != nil {
		log.Fatal(err)
	}
}

// Wails resolves both fixed and installed runtimes. Check the same runtime
// before creating a window or loading the desktop profile.
func webviewAvailable(platform map[string]any) bool {
	version, _ := platform["WebView2"].(string)
	major, _, ok := strings.Cut(version, ".")
	n, err := strconv.Atoi(major)
	return ok && err == nil && n > 0
}

func run(opts launch) error {
	// The application must never serve a developer proxy in place of its
	// embedded client, even for local builds without the production tag.
	if err := os.Unsetenv("FRONTEND_DEVSERVER_URL"); err != nil {
		return err
	}
	web, err := fs.Sub(packaged, "web")
	if err != nil {
		return err
	}
	assetOptions, err := assets(web)
	if err != nil {
		return err
	}
	icon, err := fs.ReadFile(web, "app.ico")
	if err != nil {
		return err
	}

	// Wails forwards second launches inside New, before accessing client
	// credentials, creating a tray icon or opening another WebView profile.
	var show func(string)
	var quit func()
	ready := make(chan struct{})
	app := application.New(application.Options{
		Name: title, Assets: assetOptions, Icon: icon,
		Windows: application.WindowsOptions{
			WebviewUserDataPath:           filepath.Join(opts.dir, "WebView2"),
			AdditionalBrowserArgs:         browserArgs,
			DisableQuitOnLastWindowClosed: true,
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID:       opts.instanceID(),
			AdditionalData: map[string]string{"quit": strconv.FormatBool(opts.quit)},
			OnSecondInstanceLaunch: func(data application.SecondInstanceData) {
				<-ready
				if data.AdditionalData["quit"] == "true" {
					quit()
				} else {
					show("")
				}
			},
		},
	})
	if opts.quit {
		return nil
	}
	if !webviewAvailable(app.Env.Info().PlatformInfo) {
		const message = "未检测到可用的 Microsoft Edge WebView2 运行时。请安装或修复 WebView2 常青版运行时（x64）后重新打开同频。"
		body, _ := windows.UTF16PtrFromString(message)
		caption, _ := windows.UTF16PtrFromString(title)
		_, _ = windows.MessageBox(0, body, caption, windows.MB_OK|windows.MB_ICONERROR)
		return errors.New(message)
	}

	win := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name: "main", Title: title, URL: "/",
		Width: 1160, Height: 800, MinWidth: 840, MinHeight: 600,
		DefaultContextMenuDisabled: true,
		Permissions: map[application.PermissionType]application.Permission{
			application.PermissionCamera:        application.PermissionDeny,
			application.PermissionMicrophone:    application.PermissionDeny,
			application.PermissionGeolocation:   application.PermissionDeny,
			application.PermissionNotifications: application.PermissionDeny,
		},
	})
	// ApplicationStarted can precede WebView2 controller creation. Posting
	// WM_QUIT inside its nested message loop aborts the first window.
	navigated := make(chan struct{})
	markReady := sync.OnceFunc(func() { close(navigated) })
	win.OnWindowEvent(events.Windows.WebViewNavigationCompleted, func(*application.WindowEvent) { markReady() })
	var stopping atomic.Bool
	quit = func() {
		if stopping.CompareAndSwap(false, true) {
			// Never block a tray or window callback on the UI thread.
			go func() {
				select {
				case <-navigated:
					application.InvokeAsync(app.Quit)
				case <-app.Context().Done():
				}
			}()
		}
	}
	var manager *desktop.Manager
	var studio atomic.Pointer[application.WebviewWindow]
	openStudio := func() {
		application.InvokeAsync(func() {
			if stopping.Load() {
				return
			}
			view := studio.Load()
			if view == nil {
				view = app.Window.NewWithOptions(application.WebviewWindowOptions{
					Name: "assistant", Title: "项目助手 · 同频 LAN", URL: "/assistant.html",
					Width: 1180, Height: 820, MinWidth: 840, MinHeight: 600, DefaultContextMenuDisabled: true,
					Permissions: map[application.PermissionType]application.Permission{
						application.PermissionCamera:        application.PermissionDeny,
						application.PermissionMicrophone:    application.PermissionDeny,
						application.PermissionGeolocation:   application.PermissionDeny,
						application.PermissionNotifications: application.PermissionDeny,
					},
				})
				studio.Store(view)
				view.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
					if stopping.Load() {
						return
					}
					e.Cancel()
					application.InvokeAsync(func() {
						if !stopping.Load() {
							view.Hide()
						}
					})
				})
			}
			view.Show()
			if view.IsMinimised() {
				view.UnMinimise()
			}
			view.Focus()
		})
	}

	// Focus can move from the frame into WebView2 without leaving the
	// application. Only count a visible foreground window as read.
	syncFocus := func() {
		if !stopping.Load() {
			manager.Focus(win.IsVisible() && !win.IsMinimised() && win.IsFocused())
		}
	}
	show = func(key string) {
		application.InvokeAsync(func() {
			if stopping.Load() {
				return
			}
			if group, id, ok := strings.Cut(key, "/"); ok {
				manager.ShowAssistant(group, id)
				return
			}
			if key != "" {
				manager.Activate(key)
			}
			win.Show()
			// Windows may honour the launcher's SW_HIDE instead of the
			// first ShowWindow call. An explicit tray activation must win.
			if !win.IsVisible() {
				win.Show()
			}
			if win.IsMinimised() {
				win.UnMinimise()
			}
			win.Focus()
			syncFocus()
		})
	}
	tray, err := notify.New(icon, show, func() {
		if manager != nil && manager.ActiveWork() {
			body, _ := windows.UTF16PtrFromString("正在执行的助手任务可能中断。未投递的队列会保留，重启后核对已投递的任务。确定退出同频吗？")
			title, _ := windows.UTF16PtrFromString("退出同频")
			result, _ := windows.MessageBox(0, body, title, windows.MB_YESNO|windows.MB_ICONWARNING|windows.MB_DEFBUTTON2)
			const idYes = 6 // Win32 IDYES (MessageBox)
			if result != idYes {
				return
			}
		}
		quit()
	})
	if err != nil {
		return err
	}
	manager = desktop.New(opts.dir, desktop.Hooks{
		OpenURL:       app.Browser.OpenURL,
		TestCLI:       testCLI,
		ShowAssistant: openStudio,
		AssistantNotice: func(key, id, name, kind string) {
			if !stopping.Load() {
				if err := tray.Assistant(key, id, name, kind); err != nil {
					log.Print(err)
				}
			}
		},
		ShareHome: opts.shareHome,
		Changed: func(revision uint64) {
			if !stopping.Load() {
				win.EmitEvent("desktop:changed", revision)
				if view := studio.Load(); view != nil {
					view.EmitEvent("assistant:changed", revision)
				}
			}
		},
		Badge: tray.Badge,
		Notify: func(key, title string, unread int, mention bool, preview string) {
			if err := tray.Show(key, title, unread, mention, preview); err != nil {
				log.Print(err)
			}
		},
		Quit: quit, Dialogs: fileDialogs(app.Context()),
	})
	tray.SetPolicy(manager.NotificationPolicy)
	cleanup := sync.OnceFunc(func() {
		stopping.Store(true)
		if err := manager.Close(); err != nil {
			log.Print(err)
		}
		tray.Close()
	})
	defer cleanup()
	app.OnShutdown(cleanup)
	app.RegisterService(application.NewService(manager.Bridge()))

	// A hidden first launch can activate before the actual show event.
	for _, event := range []events.WindowEventType{
		events.Common.WindowFocus, events.Common.WindowLostFocus,
		events.Windows.WindowShow, events.Common.WindowMinimise, events.Common.WindowUnMinimise,
	} {
		win.OnWindowEvent(event, func(*application.WindowEvent) { application.InvokeAsync(syncFocus) })
	}
	win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if stopping.Load() {
			return
		}
		e.Cancel()
		application.InvokeAsync(func() {
			if stopping.Load() {
				return
			}
			win.Hide()
			manager.Focus(false)
		})
	})
	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		manager.Start()
		application.InvokeAsync(syncFocus)
		close(ready)
	})
	return app.Run()
}
