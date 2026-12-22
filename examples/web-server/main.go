// web-server 只启动应用协议服务，不提供网页或工作台。
//
//	go run ./examples/web-server -dir <项目目录>
//
// 模型端点：缺省用内置目录里的 deepseek-chat（需要 DEEPSEEK_API_KEY）；给了 -base（或 TENON_BASE_URL）时
// 走 OpenAI 兼容端点，密钥读 TENON_API_KEY。会话存在内存里，进程结束即丢——示例不需要持久化，
// 持久化实现由应用提供。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"

	"github.com/Sevyn17/tenon"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
	"github.com/Sevyn17/tenon/std"
	web "github.com/Sevyn17/tenon/transport/web"
)

func main() {
	dir := flag.String("dir", ".", "工作目录（智能体读写文件、跑命令的地方）")
	addr := flag.String("addr", "127.0.0.1:0", "监听地址（只允许回环地址）")
	base := flag.String("base", os.Getenv("TENON_BASE_URL"), "OpenAI 兼容端点（空 = 用内置模型目录）")
	model := flag.String("model", os.Getenv("TENON_MODEL"), "模型名或别名（空 = 组件缺省）")
	flag.Parse()
	if err := run(*dir, *addr, *base, *model); err != nil {
		fmt.Fprintln(os.Stderr, "web-server:", err)
		os.Exit(1)
	}
}

func run(dir, addr, base, model string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	db := memstore.New()
	opts := []tenon.Option{std.Default(), tenon.WithStore(db), tenon.WithWorkdir(dir),
		tenon.WithProtocolUI()}
	cfg := map[string]any{}
	if base != "" {
		cfg["base_url"] = base
	}
	if model != "" {
		cfg["model"] = model
	}
	if len(cfg) > 0 {
		opts = append(opts, tenon.WithConfig("models", cfg))
	}
	app, err := tenon.New(opts...)
	if err != nil {
		db.Close()
		return err
	}
	defer app.Close(context.Background()) // 也关掉存储
	if err := app.Start(ctx); err != nil {
		return err
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if ip := ln.Addr().(*net.TCPAddr).IP; !ip.IsLoopback() {
		ln.Close()
		return fmt.Errorf("示例只监听回环地址，%s 不是", addr)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	token, err := web.NewToken()
	if err != nil {
		return err
	}
	srv := web.New(web.Config{API: app.API(), Token: token, Hosts: web.LoopbackHosts(port)})
	hs := &http.Server{Handler: srv, BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() { <-ctx.Done(); _ = hs.Close() }()
	fmt.Printf("仅提供 WebSocket 协议，不含网页。请使用协议客户端连接：\n  ws://%s/ws?token=%s\n  Origin: http://%s\n  会话存在内存里，进程结束即丢。按 Ctrl+C 结束。\n", ln.Addr(), token, ln.Addr())
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
