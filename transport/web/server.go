// Package web 网页传输：把应用协议（appapi）和前端静态文件经 HTTP + WebSocket 提供给浏览器等本机客户端。
// 令牌鉴权、Host / Origin 检查、CSP、心跳、背压、大附件上传都在这里；监听地址、TLS、令牌怎么交给用户由应用决定。
// 切工作区时用 SwapAPI 换上新的 App。
package web

// 网页服务的 HTTP / WebSocket 处理：静态前端 + /ws（别名 /api）上的命令与事件。
// 协议见 docs/90 - 归档/10 - 框架模块/12 - 应用接口层.md §二；安全规则见 docs/90 - 归档/10 - 框架模块/14 - 网页服务.md。

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"

	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/Sevyn17/tenon/appapi"
	"github.com/Sevyn17/tenon/appapi/guard"
	"github.com/Sevyn17/tenon/appapi/wire"
)

const (
	// CookieName 令牌 cookie（HttpOnly + SameSite=Strict），首个带 ?token= 的页面请求设置，之后静态资源与 WebSocket 都凭它通过。
	CookieName = "tenon_token"
	// MaxFrame 单个请求帧上限。
	MaxFrame = 4 << 20
	// MaxInflight 每个连接同时执行的命令数上限；满了暂停读帧（背压）。
	MaxInflight = 16
	// WriteTimeout 单帧写超时；超时视为连接坏掉，关闭。
	WriteTimeout = 10 * time.Second
	// IdleTimeout 连接上多久没收到任何帧就视为断开（穿插项 9）。前端每 HeartbeatInterval 发一次心跳帧 {"ping":n}，
	// 服务端回 {"pong":n}；电脑休眠、网络断了留下的半开连接在这个时间内被关掉，订阅随之释放。
	IdleTimeout = 60 * time.Second
	// HeartbeatInterval 前端发心跳的间隔（web/src/client/transport.ts 同值）。
	HeartbeatInterval = 25 * time.Second
)

// NewToken 生成随机令牌：32 字节 crypto/rand，base64url 无填充（43 字符）。
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// LoopbackHosts 本机访问允许的 Host 头（防 DNS 重绑定：只认这几个名字 + 实际端口）。
func LoopbackHosts(port int) []string {
	p := strconv.Itoa(port)
	return []string{"127.0.0.1:" + p, "localhost:" + p, "[::1]:" + p}
}

// Config 服务配置。
type Config struct {
	API    *appapi.App
	Token  string
	Hosts  []string      // 允许的 Host 头（host:port），大小写不敏感
	TLS    bool          // 走 HTTPS：Origin 须为 https，cookie 加 Secure
	Static fs.FS         // 前端构建产物（web.Dist()）
	Idle   time.Duration // 空闲断开时间；0 = IdleTimeout
}

func (s *Server) idle() time.Duration {
	if s.cfg.Idle > 0 {
		return s.cfg.Idle
	}
	return IdleTimeout
}

// Server 网页服务（http.Handler）。
type Server struct {
	cfg    Config
	hosts  map[string]bool
	static http.Handler

	// 应用接口层可热切换（切工作区）：api 在锁下读写，切换时关掉当下的全部连接，客户端重连到新的 App。
	mu   sync.Mutex
	api  *appapi.App
	live map[*conn]struct{}
}

// New 构造服务。
func New(c Config) *Server {
	s := &Server{cfg: c, hosts: map[string]bool{}, api: c.API, live: map[*conn]struct{}{}}
	for _, h := range c.Hosts {
		s.hosts[strings.ToLower(h)] = true
	}
	if c.Static != nil {
		s.static = http.FileServerFS(c.Static)
	}
	return s
}

// API 当前的应用接口层。
func (s *Server) API() *appapi.App {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.api
}

// SwapAPI 换上新的应用接口层并关掉现有连接（workspace.reload 重建运行时后调用）：客户端的连接断开，
// 重连时连到新的 App 并重新 hello。
func (s *Server) SwapAPI(api *appapi.App) {
	s.mu.Lock()
	s.api = api
	live := make([]*conn, 0, len(s.live))
	for c := range s.live {
		live = append(live, c)
	}
	s.live = map[*conn]struct{}{}
	s.mu.Unlock()
	// 稍后再断：发起重建的那条 workspace.reload 应答还要在旧连接上写回去。
	time.AfterFunc(200*time.Millisecond, func() {
		for _, c := range live {
			c.mu.Lock()
			_ = c.ws.Close() // 读循环退出，连接清理
			c.mu.Unlock()
		}
	})
}

func (s *Server) track(c *conn)   { s.mu.Lock(); s.live[c] = struct{}{}; s.mu.Unlock() }
func (s *Server) untrack(c *conn) { s.mu.Lock(); delete(s.live, c); s.mu.Unlock() }

func (s *Server) scheme() string {
	if s.cfg.TLS {
		return "https"
	}
	return "http"
}

// ServeHTTP 先查 Host，再按路径分到 WebSocket 或静态页；两者都要令牌。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer") // URL 里可能带令牌
	h.Set("Cache-Control", "no-store")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	if !s.hosts[strings.ToLower(r.Host)] {
		deny(w, http.StatusForbidden, "Host 不允许")
		return
	}
	// 严格 CSP：只同源；WebSocket 只连本服务。不发任何 CORS 头。
	ws := "ws://" + r.Host
	if s.cfg.TLS {
		ws = "wss://" + r.Host
	}
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self' "+ws+
		"; object-src 'none'; base-uri 'none'; form-action 'none'; frame-src 'none'; frame-ancestors 'none'")
	switch r.URL.Path {
	case "/ws", "/api": // /api 是前端 transport.ts 的缺省路径
		s.serveWS(w, r)
	case appapi.UploadPath: // 大附件上传（06 10.9）：与 WebSocket 一样要令牌与同源 Origin
		s.serveUpload(w, r)
	default:
		s.serveStatic(w, r)
	}
}

func deny(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	b, _ := json.Marshal(appapi.Errorf(appapi.CodeUnauthorized, "%s", msg))
	_, _ = w.Write(b)
}

// tokenOK 常量时间比较。
func (s *Server) tokenOK(t string) bool {
	return t != "" && subtle.ConstantTimeCompare([]byte(t), []byte(s.cfg.Token)) == 1
}

// authorized 令牌来源：?token=、cookie、Authorization: Bearer。返回是否通过与是否来自查询串。
func (s *Server) authorized(r *http.Request) (ok, fromQuery bool) {
	if q := r.URL.Query().Get("token"); q != "" {
		return s.tokenOK(q), true
	}
	if c, err := r.Cookie(CookieName); err == nil && s.tokenOK(c.Value) {
		return true, false
	}
	if a, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); found && s.tokenOK(a) {
		return true, false
	}
	return false, false
}

func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		deny(w, http.StatusMethodNotAllowed, "只支持 GET")
		return
	}
	ok, fromQuery := s.authorized(r)
	if !ok {
		deny(w, http.StatusUnauthorized, "令牌错误或缺失：请用启动时打印的地址打开")
		return
	}
	if fromQuery {
		// 把令牌换成 cookie，再跳到不带令牌的地址（?token= 留空：前端据此选 WebSocket 传输），
		// 避免令牌留在地址栏和浏览历史里。
		http.SetCookie(w, &http.Cookie{Name: CookieName, Value: s.cfg.Token, Path: "/", HttpOnly: true,
			Secure: s.cfg.TLS, SameSite: http.SameSiteStrictMode})
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			http.Redirect(w, r, "/?token=", http.StatusSeeOther)
			return
		}
	}
	if s.static == nil {
		http.NotFound(w, r)
		return
	}
	s.static.ServeHTTP(w, r)
}

// originOK Origin 必须存在且与 Host 同源（同协议、同 host:port）。
func (s *Server) originOK(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	u, err := url.Parse(o)
	if err != nil || u.Scheme != s.scheme() || u.Path != "" && u.Path != "/" || u.User != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (s *Server) serveUpload(w http.ResponseWriter, r *http.Request) {
	if ok, _ := s.authorized(r); !ok {
		deny(w, http.StatusUnauthorized, "令牌错误或缺失")
		return
	}
	if !s.originOK(r) { // 防跨站表单提交（cookie 是 SameSite=Strict，这里再挡一层）
		deny(w, http.StatusForbidden, "Origin 与 Host 不同源")
		return
	}
	s.API().UploadHandler().ServeHTTP(w, r)
}

func (s *Server) serveWS(w http.ResponseWriter, r *http.Request) {
	if ok, _ := s.authorized(r); !ok {
		deny(w, http.StatusUnauthorized, "令牌错误或缺失")
		return
	}
	if !s.originOK(r) {
		deny(w, http.StatusForbidden, "Origin 与 Host 不同源")
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		deny(w, http.StatusBadRequest, "需要 WebSocket 升级请求")
		return
	}
	websocket.Server{
		Handshake: func(*websocket.Config, *http.Request) error { return nil }, // Origin 已在上面检查
		Handler:   s.handleConn,
	}.ServeHTTP(w, r)
}

type request struct {
	ID   json.RawMessage `json:"id"`
	Cmd  string          `json:"cmd"`
	Args json.RawMessage `json:"args"`
	Ping json.RawMessage `json:"ping"` // 心跳帧：只有 ping，原样回 {"pong":…}，不进应用接口层
}

type pong struct {
	Pong json.RawMessage `json:"pong"`
}

type response struct {
	ID     json.RawMessage `json:"id"`
	OK     bool            `json:"ok"`
	Result any             `json:"result,omitempty"`
	Error  *appapi.Error   `json:"error,omitempty"`
}

type eventFrame struct {
	Event wire.Envelope `json:"event"`
}

// conn 一个 WebSocket 连接；写串行化。
type conn struct {
	ws *websocket.Conn
	mu sync.Mutex
}

func (c *conn) send(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		if r, ok := v.(response); ok {
			b, _ = json.Marshal(response{ID: r.ID, Error: appapi.Errorf(appapi.CodeInternal, "结果编码失败：%v", err)})
		} else {
			return
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.ws.SetWriteDeadline(time.Now().Add(WriteTimeout))
	if err := websocket.Message.Send(c.ws, string(b)); err != nil {
		_ = c.ws.Close() // 读循环随之退出
	}
}

func (s *Server) handleConn(ws *websocket.Conn) {
	ws.MaxPayloadBytes = MaxFrame
	// 请求上下文派生自 http.Server.BaseContext：服务关闭时取消，连接随之关闭。
	ctx, cancel := context.WithCancel(ws.Request().Context())
	defer cancel()
	c := &conn{ws: ws}
	s.track(c)
	defer s.untrack(c)
	// protocol 2（06 10.8、10.9）：每个连接一个 appapi.Conn，身份由本服务的令牌鉴权得出（单机固定 local / operator）；
	// 事件只推这个连接订阅了的会话。
	api := s.API()
	ac := api.NewConn(ctx, appapi.LocalPrincipal)
	// reconnect_event（客户端改进 M5）：SwapAPI 会关掉这条连接，前端 wsTransport 重连后发 local.reconnected。
	ac.AddCapabilities(appapi.CapReconnectEvent)
	defer ac.Close()
	// callConn 执行命令用的连接。SwapAPI 换上新 App 后约 200ms 才断开旧连接（让发起切换的应答写回去），
	// 这段时间里客户端在旧连接上发的命令不能落到旧 App 上：旧运行时已经关了，存储也关了（2026-11-22
	// 「单独启停模型」报 sql: database is closed）。换过就在新 App 上补建一个连接执行命令；它的事件不转发
	// （连接马上断开，客户端重连后重新订阅），随 ctx 结束关闭。
	var amu sync.Mutex
	cmdConn, cmdFor := ac, api
	callConn := func() *appapi.Conn {
		now := s.API()
		amu.Lock()
		defer amu.Unlock()
		if now != nil && now != cmdFor {
			cmdConn, cmdFor = now.NewConn(ctx, appapi.LocalPrincipal), now
			cmdConn.AddCapabilities(appapi.CapReconnectEvent)
		}
		return cmdConn
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer guard.Recover("web关闭监听", nil)
		<-ctx.Done()
		_ = ws.Close()
	}()
	go func() {
		defer wg.Done()
		defer guard.Recover("web事件泵", func() {
			cancel()
			ac.Close()
			_ = ws.Close()
		})
		s.events(ctx, c, ac)
	}()
	sem := make(chan struct{}, MaxInflight)
	for {
		var text string
		// 读截止时间只在等下一帧时生效：排并发槽位（背压）的时间不算空闲。
		_ = ws.SetReadDeadline(time.Now().Add(s.idle()))
		if err := websocket.Message.Receive(ws, &text); err != nil {
			break
		}
		var f request
		err := json.Unmarshal([]byte(text), &f)
		if err == nil && f.Cmd == "" && len(f.Ping) > 0 {
			c.send(pong{Pong: f.Ping})
			continue
		}
		if err != nil || f.Cmd == "" {
			c.send(response{ID: f.ID, Error: appapi.Errorf(appapi.CodeBadRequest, "请求帧须为 {\"id\",\"cmd\",\"args\"}")})
			continue
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(f request) {
			defer wg.Done()
			defer func() { <-sem }()
			defer guard.Recover("web命令 "+f.Cmd, func() {
				c.send(response{ID: f.ID, Error: appapi.Errorf(appapi.CodeInternal, "命令 %s执行发生内部错误", f.Cmd)})
			})
			res, err := callConn().Call(ctx, f.Cmd, f.Args)
			if err != nil {
				c.send(response{ID: f.ID, Error: appapi.AsError(err)})
				return
			}
			c.send(response{ID: f.ID, OK: true, Result: res})
		}(f)
	}
	cancel()
	wg.Wait()
}

// events 把连接的出站事件（订阅了的会话的持久与易失事件、连接级 sessions.changed）推给客户端。
// 背压在 Conn 里处理（合并、丢弃、断开订阅并发 session.lagged），这里只管按序写。
func (s *Server) events(ctx context.Context, c *conn, ac *appapi.Conn) {
	for {
		evs, err := ac.Next(ctx)
		if err != nil {
			return
		}
		for _, e := range evs {
			c.send(eventFrame{Event: e})
		}
	}
}
