// Tongpin LAN standalone server. No desktop, Node runtime or Codex required.
package main

import (
	"bufio"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/signal"

	"tongpin.local/lan/internal/server"
	"tongpin.local/lan/internal/server/backup"
	"tongpin.local/lan/internal/server/data"
	"tongpin.local/lan/internal/server/store"
	"tongpin.local/lan/internal/version"
)

//go:embed all:web
var resources embed.FS

func main() {
	if version.Requested() {
		return
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ip := flag.String("ip", "127.0.0.1", "监听本机或内网 IPv4 地址")
	port := flag.Int("port", 7799, "HTTP 和 WebSocket 端口（0 自动分配）")
	dir := flag.String("data", "", "独立的服务端数据目录")
	demo := flag.Bool("demo", false, "在本机随机端口启动临时演示群，退出时清理")
	web := flag.String("web", "", "外置网页版资源目录，更新清单后刷新生效")
	control := flag.Bool("stdin-control", false, "允许父进程通过标准输入发送 quit")
	flag.Parse()
	addr, err := netip.ParseAddr(*ip)
	if *demo {
		if *dir != "" || !addr.IsLoopback() || !addr.Is4() || flag.NArg() != 0 {
			return errors.New("演示群仅限本机，不能指定持久化目录")
		}
		*port = 0
		// Only the private directory created by this invocation is disposable.
		tmp, e := os.MkdirTemp("", "tongpin-demo-")
		if e != nil {
			return e
		}
		defer os.RemoveAll(tmp)
		*dir = tmp
	}
	if flag.NArg() != 0 || *dir == "" || err != nil || !server.LocalIPv4(addr) || (*port != 0 && *port < 1024) || *port > 65535 {
		return errors.New("请指定 --data 独立目录，使用本机或内网 IPv4 地址以及有效端口")
	}
	if backup.IsPending(*dir) {
		return errors.New("该目录仍处于离线转换或恢复阶段，不能用于启动服务")
	}
	assets, err := fs.Sub(resources, "web")
	if err != nil {
		return err
	}
	if *web != "" {
		bundle, err := server.OpenWeb(*web)
		if err != nil {
			return err
		}
		defer bundle.Close()
		assets = bundle
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ln, err := net.Listen("tcp4", netip.AddrPortFrom(addr, uint16(*port)).String())
	if err != nil {
		return err
	}
	defer ln.Close()
	d, err := data.Open(*dir)
	if err != nil {
		return err
	}
	defer d.Close()
	db, err := store.Open(*dir, d.Key)
	if err != nil {
		return err
	}
	defer db.Close()
	app, err := server.New(db, ln.Addr().String(), assets)
	if err != nil {
		return err
	}
	if *control {
		go func() {
			input := bufio.NewScanner(os.Stdin)
			for input.Scan() {
				if input.Text() == "quit" {
					break
				}
			}
			stop()
		}()
	}
	info := map[string]string{"address": ln.Addr().String(), "serverId": db.ServerID()}
	if *demo {
		// The synthetic owner is offline. Every browser joins as a guest.
		g, e := db.CreateGroup(ctx, "同频体验群", "demo-owner", "演示群主")
		if e != nil {
			return e
		}
		info["invite"] = "http://" + ln.Addr().String() + "/#room=" + g.ID
	}
	if err = json.NewEncoder(os.Stdout).Encode(info); err != nil {
		return err
	}
	return app.Serve(ctx, ln)
}
