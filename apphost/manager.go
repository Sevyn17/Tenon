package apphost

// 运行时管理器（appapi.Reloader）：一个进程里一套运行时服务所有目录的会话（Mortise docs/89 K9：组件按会话取工作目录）。
// 重建 = 关掉旧的运行时，在启动目录上重新 Start + BuildApp，换上新的应用接口层（workspace.reload：改了 profile、
// 插件包、模型等之后不重启进程就生效）。
//
// 传输层（网页服务 / 桌面端）通过 Current 取当前的 App；OnRebuild 在换上新 App 之后调用，传输层据此断开旧连接，
// 客户端重连后重新 hello。最近打开的目录记在用户级目录（Home）的 workspaces.json（启动目录的候选，见 RecentWorkspaces）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/Sevyn17/tenon/appapi"
	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/runtime/appid"
	"github.com/Sevyn17/tenon/runtime/resmgr"
	"github.com/Sevyn17/tenon/runtime/sessioncfg"
)

// MaxRecentWorkspaces 最近列表最多记几个目录。
const MaxRecentWorkspaces = 20

// ManagerOptions 管理器参数：每次建运行时（启动、重建）都用同一份。
type ManagerOptions struct {
	Flags      Flags
	SleepAfter time.Duration
	// Upload 同 AppOptions.Upload。
	Upload bool
	// OnRebuild 重建后新 App 换上之后调用（传输层断开旧连接、改用新 App）；可空。
	OnRebuild func(api *appapi.App)
	// RecentPath 最近列表文件；空 = 用户级目录（Home）的 workspaces.json（取不到用户目录时不记）。
	RecentPath string
	// Extensions 产品扩展（appapi.Options.Extensions）；重建后新 App 沿用同一组。
	Extensions []appapi.Extension
	// DefaultAgent 同 AppOptions；重建后新 App 沿用。
	DefaultAgent string
	// Agents 同 AppOptions.Agents（每次建运行时共用同一组）。
	Agents []sessioncfg.Resolver
	// NewAgents 每次建运行时取一组新的 Resolver（Resolver 会经 sessioncfg.StoreBinder 绑到该运行时的存储，
	// 不宜跨运行时共享）；非 nil 时取代 Agents。
	NewAgents func() []sessioncfg.Resolver
	// Contrib 同 AppOptions.Contrib：每次建运行时（启动、重建）调一次。
	Contrib ContribFunc
	// ResourceIdle 统一资源管理器里没有引用的实例（如 MCP 进程）多久回收；0 = resmgr.DefaultIdle（5 分钟），<0 = 立即回收。
	ResourceIdle time.Duration
	// ResourceMax 资源管理器的实例数上限；0 = 不限。
	ResourceMax int
}

// Running 一套在跑的运行时：运行时 + 应用接口层。
type Running struct {
	Runtime *Runtime
	Built   *Built
}

// RuntimeManager 实现 appapi.Reloader。
type RuntimeManager struct {
	o ManagerOptions

	mu      sync.Mutex // 串行化重建
	cur     *Running
	curRoot string
	view    sync.RWMutex // 保护 cur 的读（Current）
	// res 统一资源管理器（docs/50 5.1）：跨重建存活，每次建运行时 Bind 一份视图注入给组件（service:resources）。
	res *resmgr.Manager
}

// OpenRuntimeManager 在启动目录（o.Flags.Workdir）上建运行时。失败时没有任何资源残留。
func OpenRuntimeManager(o ManagerOptions) (*RuntimeManager, error) {
	m := &RuntimeManager{o: o, res: resmgr.New(resmgr.Options{Idle: o.ResourceIdle, Max: o.ResourceMax})}
	ws, err := m.start(o.Flags.Workdir)
	if err != nil {
		m.res.Close()
		return nil, err
	}
	m.cur, m.curRoot = ws, ws.Runtime.Root
	m.remember(ws.Runtime.Root)
	return m, nil
}

// Current 当前的运行时；没有（已关闭、重建失败且回不去）时为 nil。
func (m *RuntimeManager) Current() *Running {
	m.view.RLock()
	defer m.view.RUnlock()
	return m.cur
}

// Close 关掉当前运行时与资源管理器里的全部实例（进程退出时）。
func (m *RuntimeManager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.view.Lock()
	ws := m.cur
	m.cur = nil
	m.view.Unlock()
	if ws != nil {
		ws.Runtime.Close()
	}
	if m.res != nil {
		m.res.Close()
	}
}

// hold 暂缓资源回收（见 resmgr.Manager.Hold）；没有管理器时什么也不做。
func (m *RuntimeManager) hold() func() {
	if m.res == nil {
		return func() {}
	}
	return m.res.Hold()
}

// Resources 统一资源管理器：列出在跑的实例（管理页、协议用）。管理器关闭后仍可调 List（为空）。
func (m *RuntimeManager) Resources() *resmgr.Manager { return m.res }

// start 在 dir 上装配并接线一套运行时，跑 ready 点位，把装配提示发成 notice。
func (m *RuntimeManager) start(dir string) (*Running, error) { return m.startWith(dir, nil) }

// startWith 见 start；pre 非空时用已经读好的 profile（Reload 回落用）。
func (m *RuntimeManager) startWith(dir string, pre *loaded) (*Running, error) {
	f := m.o.Flags
	f.Workdir = dir
	// 本运行时在资源管理器里的视图：运行时关掉时交还它取过的全部引用（Runtime.Close）。
	var bound *resmgr.Bound
	if m.res != nil {
		bound = m.res.Bind(resmgr.Owner{})
	}
	agents := m.o.Agents
	if m.o.NewAgents != nil {
		agents = m.o.NewAgents()
	}
	// 网页端、桌面端都没有终端可问：界面走协议（UI 为 nil）。
	rt, err := start(StartOptions{Flags: f, SleepAfter: m.o.SleepAfter,
		App: AppOptions{MaxSteps: f.MaxSteps, Upload: m.o.Upload, Reloader: m, Extensions: m.o.Extensions,
			DefaultAgent: m.o.DefaultAgent, Agents: agents, Contrib: m.o.Contrib},
		resources: bound}, pre)
	if err != nil {
		if bound != nil {
			bound.Close()
		}
		return nil, err
	}
	built, err := rt.BuildApp()
	if err != nil {
		rt.Close()
		return nil, err
	}
	// 这时还没有连接：提示记在 App 上，客户端连上、hello 之后补发（客户端改进 M10 T19，能力 notices）。
	for _, e := range built.Ready(context.Background()) {
		built.API.NoticeKey("", wire.NoticeError, "ready", appapi.NoticeKeyReadyFailed, map[string]string{"error": e.Error()}, "ready: "+e.Error())
	}
	for _, n := range rt.Notes {
		built.API.NoticeFrom("", wire.NoticeInfo, "startup", n)
	}
	return &Running{Runtime: rt, Built: built}, nil
}

// Reload 在启动目录上重建运行时（appapi.Reloader，workspace.reload）：重读各层 profile、插件包，插件 Setup
// 读的外部配置（自定义模型、登录令牌等）也随之重读。先关旧的再开新的（会话库同时只能有一套运行时在写），
// 换上后通知传输层，客户端重连后重新 hello。
// 新配置起不来时用上一次成功读到的 profile 再开一次，返回 *appapi.ReloadReverted（运行时照常可用）；
// 这也起不来就没有当前运行时，返回错误（只能重启进程）。有回合在跑时由调用方（appapi）先拦下或先取消。
func (m *RuntimeManager) Reload(_ context.Context) (wire.WorkspaceInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cur == nil {
		return wire.WorkspaceInfo{}, ErrNoRuntime
	}
	root, prev := m.curRoot, m.cur.Runtime.loaded
	defer m.hold()() // 重建期间全局实例不回收
	m.swap(nil, "")
	ws, err := m.start(root)
	if err != nil {
		if prev == nil {
			return wire.WorkspaceInfo{}, err
		}
		back, err2 := m.startWith(root, prev)
		if err2 != nil {
			return wire.WorkspaceInfo{}, fmt.Errorf("%v; reverting to the previous config also failed: %v", err, err2)
		}
		back.Built.API.NoticeKey("", wire.NoticeWarn, "runtime", appapi.NoticeKeyReloadReverted, map[string]string{"error": err.Error()},
			"runtime rebuild failed, reverted to the previous config: "+err.Error())
		m.swap(back, back.Runtime.Root)
		return wire.WorkspaceInfo{}, &appapi.ReloadReverted{Err: err}
	}
	m.swap(ws, ws.Runtime.Root)
	return m.info(ws.Runtime.Root, true), nil
}

// swap 关掉当前运行时（若有），换上 ws（nil = 暂时没有）；换上新的时通知传输层。调用方持有 m.mu。
func (m *RuntimeManager) swap(ws *Running, root string) {
	m.view.Lock()
	old := m.cur
	m.cur = ws
	if ws != nil {
		m.curRoot = root
	}
	m.view.Unlock()
	if old != nil && old != ws {
		old.Runtime.Close()
	}
	if ws != nil && m.o.OnRebuild != nil {
		m.o.OnRebuild(ws.Built.API)
	}
}

func (m *RuntimeManager) info(path string, current bool) wire.WorkspaceInfo {
	return wire.WorkspaceInfo{ID: wire.WorkspaceID(WorkspaceKey(path)), Path: path, Name: filepath.Base(path), Current: current}
}

// —— 最近列表 ——

type recentEntry struct {
	Path string `json:"path"`
	At   int64  `json:"at"` // 毫秒
}

func (m *RuntimeManager) recentPath() string { return recentFile(m.o.RecentPath) }

// recentFile 最近列表文件：path 非空就用它，否则是用户级目录（Home）的 workspaces.json；取不到用户目录时为空。
func recentFile(path string) string {
	if path != "" {
		return path
	}
	return appid.UserPath(appid.FileRecent)
}

// RecentWorkspaces 最近的启动目录，最近的在前。
// path 同 ManagerOptions.RecentPath（空 = 用户级目录的 workspaces.json）。文件不存在或读不了时返回 nil；
// 不检查目录是否还在，调用方自己判断（桌面端不带 -dir 启动时取第一个还在的目录）。
func RecentWorkspaces(path string) []string {
	var out []string
	for _, r := range readRecent(recentFile(path)) {
		out = append(out, r.Path)
	}
	return out
}

func (m *RuntimeManager) recent() []recentEntry { return readRecent(m.recentPath()) }

func readRecent(p string) []recentEntry {
	if p == "" {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var out []recentEntry
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At > out[j].At })
	return out
}

// remember 把 root 记到最近列表最前面（同一目录去重）；写失败不影响启动。
func (m *RuntimeManager) remember(root string) {
	p := m.recentPath()
	if p == "" {
		return
	}
	key := NormPath(root)
	list := []recentEntry{{Path: root, At: time.Now().UnixMilli()}}
	for _, r := range m.recent() {
		if NormPath(r.Path) != key {
			list = append(list, r)
		}
	}
	if len(list) > MaxRecentWorkspaces {
		list = list[:MaxRecentWorkspaces]
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
	}
}

// ErrNoRuntime 没有当前运行时（管理器已关闭，或重建失败且回不去）。
var ErrNoRuntime = errors.New("no runtime is running")
