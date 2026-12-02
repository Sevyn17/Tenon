package apphost

// M11 验收（docs/50 5.1，配置T14）：MCP 经统一资源管理器分配实例，走真实的 OpenWorkspaceManager。
// 假 stdio MCP 服务就是本测试二进制自己（TestMain 见 FAKE_MCP=1 时当服务跑），每次启动往 FAKE_PID_FILE 追加一行 pid。

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/modules/tools/mcp"
	"github.com/Sevyn17/tenon/runtime/assemble"
)

func TestMain(m *testing.M) {
	if os.Getenv("FAKE_MCP") == "1" {
		fakeMCPServe()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeMCPServe 最小的 stdio MCP 服务：initialize、tools/list（一个工具，名字取 FAKE_TOOL）。
func fakeMCPServe() {
	if p := os.Getenv("FAKE_PID_FILE"); p != "" {
		f, _ := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		fmt.Fprintf(f, "%d\n", os.Getpid())
		f.Close()
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var m struct {
			ID     *json.RawMessage `json:"id"`
			Method string           `json:"method"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil || m.ID == nil {
			continue
		}
		var res any
		switch m.Method {
		case "initialize":
			res = map[string]any{"protocolVersion": mcp.ProtocolVersion, "serverInfo": map[string]any{"name": "fake"}, "capabilities": map[string]any{}}
		case "tools/list":
			res = map[string]any{"tools": []any{map[string]any{"name": os.Getenv("FAKE_TOOL"), "description": "假工具", "inputSchema": map[string]any{"type": "object"}}}}
		default:
			res = map[string]any{}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": res})
		os.Stdout.Write(append(b, '\n'))
	}
}

// fakeServerTOML 一个 [[server]] 段：命令是本测试二进制，env 让它当假服务跑。
func fakeServerTOML(t *testing.T, name, scope, pidFile string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := fmt.Sprintf("[[server]]\nname = %q\ncommand = '%s'\ntimeout = 10\n", name, exe)
	if scope != "" {
		s += fmt.Sprintf("scope = %q\n", scope)
	}
	return s + fmt.Sprintf("env = { FAKE_MCP = \"1\", FAKE_TOOL = \"%s_tool\", FAKE_PID_FILE = '%s' }\n\n", name, pidFile)
}

func starts(t *testing.T, pidFile string) int {
	t.Helper()
	b, err := os.ReadFile(pidFile)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

// mcpTools 当前工作区会话能看到的 MCP 工具名。
func mcpTools(t *testing.T, wm *WorkspaceManager) []string {
	t.Helper()
	c, err := assemble.Collect(wm.Current().Runtime.App.Internals().Assembly)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ts := range c.Tools {
		for _, tl := range ts.Tools() {
			if strings.HasPrefix(tl.Spec.Name, "mcp__") {
				out = append(out, tl.Spec.Name)
			}
		}
	}
	slices.Sort(out)
	return out
}

func mcpService(t *testing.T, wm *WorkspaceManager) *mcp.ServiceAPI {
	t.Helper()
	v, ok := wm.Current().Runtime.App.Internals().Assembly.Value(mcp.Service)
	if !ok {
		t.Fatal("没有 service:mcp")
	}
	return v.(*mcp.ServiceAPI)
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	dl := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(dl) {
			t.Fatalf("等不到：%s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type mcpEnv struct {
	home, a, b, pids string
	profile          string
}

// newMCPEnv 用户级目录（TENON_HOME）+ 两个工作区目录 + 打开 mcp 插件的 profile；userTOML 写进 <home>/mcp.toml。
func newMCPEnv(t *testing.T, userTOML string) *mcpEnv {
	t.Helper()
	e := &mcpEnv{home: t.TempDir(), a: t.TempDir(), b: t.TempDir()}
	t.Setenv("TENON_HOME", e.home)
	t.Setenv("TENON_BASE_URL", "")
	t.Setenv("TENON_MODEL", "")
	e.pids = filepath.Join(t.TempDir(), "pids")
	e.profile = filepath.Join(t.TempDir(), "mcp-profile.toml")
	if err := os.WriteFile(e.profile, []byte("[[plugin]]\nname = \"mcp\"\nenabled = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if userTOML != "" {
		if err := os.WriteFile(filepath.Join(e.home, "mcp.toml"), []byte(userTOML), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e *mcpEnv) open(t *testing.T, idle time.Duration) *WorkspaceManager {
	t.Helper()
	wm, err := OpenWorkspaceManager(WorkspaceOptions{Flags: Flags{Workdir: e.a, Profile: e.profile, Yes: true, MaxSteps: -1},
		RecentPath: filepath.Join(e.home, "recent.json"), ResourceIdle: idle})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(wm.Close)
	return wm
}

func instancesOf(wm *WorkspaceManager, id string) (n, refs int) {
	for _, in := range wm.Resources().List() {
		if in.Key.Kind == mcp.ResourceKind && in.Name == id {
			n++
			refs += in.Refs
		}
	}
	return
}

// MCP 实例只有全局一种（Mortise docs/89 §1.6）：切换工作区、重建运行时，服务进程都不重启（启动次数不变、同一个实例）。
// 旧配置里的 scope = "workspace" 按全局处理。
func TestMCPGlobalSurvivesSwitch(t *testing.T) {
	pidsG := filepath.Join(t.TempDir(), "g")
	pidsW := filepath.Join(t.TempDir(), "w")
	e := newMCPEnv(t, "")
	if err := os.WriteFile(filepath.Join(e.home, "mcp.toml"),
		[]byte(fakeServerTOML(t, "g", "global", pidsG)+fakeServerTOML(t, "w", "workspace", pidsW)), 0o644); err != nil {
		t.Fatal(err)
	}
	wm := e.open(t, time.Hour)
	if got := mcpTools(t, wm); !slices.Equal(got, []string{"mcp__g__g_tool", "mcp__w__w_tool"}) {
		t.Fatalf("A 的工具：%v", got)
	}
	keys := map[string]any{}
	for _, s := range mcpService(t, wm).Servers() {
		keys[s.Name] = s.Instance
	}
	if _, err := wm.Open(context.Background(), e.b); err != nil {
		t.Fatal(err)
	}
	if _, err := wm.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g, w := starts(t, pidsG), starts(t, pidsW); g != 1 || w != 1 {
		t.Fatalf("切换 + 重建后：g 启动 %d 次、w 启动 %d 次（都应 1：只有全局实例）", g, w)
	}
	if got := mcpTools(t, wm); !slices.Equal(got, []string{"mcp__g__g_tool", "mcp__w__w_tool"}) {
		t.Fatalf("B 的工具：%v", got)
	}
	for _, s := range mcpService(t, wm).Servers() {
		if s.Instance != keys[s.Name] || s.Scope != mcp.ScopeGlobal || s.State != mcp.StateConnected || s.Source != mcp.SourceUser {
			t.Fatalf("%s 应是同一个全局实例：%+v vs %+v", s.Name, s, keys[s.Name])
		}
	}
	for _, n := range []string{"g", "w"} {
		if c, refs := instancesOf(wm, n); c != 1 || refs != 1 {
			t.Fatalf("%s 实例 %d 份、引用 %d（应 1、1）", n, c, refs)
		}
	}
	wm.Close()
	if got := wm.Resources().List(); len(got) != 0 {
		t.Fatalf("关闭后不应还有实例：%+v", got)
	}
}

// 启用记录只有全局：停用后任何工作区都没有它的工具，状态里标停用（disabled_scope = global）。
func TestMCPEnabledGlobal(t *testing.T) {
	pids := filepath.Join(t.TempDir(), "g")
	e := newMCPEnv(t, "")
	if err := os.WriteFile(filepath.Join(e.home, "mcp.toml"), []byte(fakeServerTOML(t, "g", "global", pids)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (&mcp.Enabled{}).Set("g", false, mcp.EnableGlobal); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.home, mcp.EnabledFile)); err != nil {
		t.Fatalf("启用记录应写在用户级目录：%v", err)
	}
	wm := e.open(t, time.Hour)
	for i, dir := range []string{e.a, e.b} {
		if i > 0 {
			if _, err := wm.Open(context.Background(), dir); err != nil {
				t.Fatal(err)
			}
		}
		if got := mcpTools(t, wm); len(got) != 0 {
			t.Fatalf("%s：g 已停用，不应有它的工具：%v", dir, got)
		}
		st := mcpService(t, wm).Servers()
		if len(st) != 1 || st[0].Enabled || st[0].DisabledScope != mcp.EnableGlobal || st[0].State != mcp.StateDisabled {
			t.Fatalf("%s：g 应列出且标停用：%+v", dir, st)
		}
	}
	if n := starts(t, pids); n != 0 {
		t.Fatalf("停用的服务不应启动，启动了 %d 次", n)
	}
}

// 切换的空档里全局实例不被回收（空闲时长很短也一样）；停用后没人引用，按空闲时长回收。
func TestMCPIdleReclaim(t *testing.T) {
	pidsG := filepath.Join(t.TempDir(), "g")
	e := newMCPEnv(t, "")
	if err := os.WriteFile(filepath.Join(e.home, "mcp.toml"), []byte(fakeServerTOML(t, "g", "global", pidsG)), 0o644); err != nil {
		t.Fatal(err)
	}
	wm := e.open(t, 150*time.Millisecond)
	if _, err := wm.Open(context.Background(), e.b); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if g := starts(t, pidsG); g != 1 {
		t.Fatalf("全局服务启动了 %d 次，切换的空档里不应被回收", g)
	}
	if n, refs := instancesOf(wm, "g"); n != 1 || refs != 1 {
		t.Fatalf("g 实例 %d 份、引用 %d（应 1、1）", n, refs)
	}
	if err := (&mcp.Enabled{}).Set("g", false, mcp.EnableGlobal); err != nil {
		t.Fatal(err)
	}
	if _, err := wm.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "全局实例没有引用后回收", func() bool { n, _ := instancesOf(wm, "g"); return n == 0 })
}

// 工作目录里的 <数据目录>/mcp.toml 在任何工作区都不加载（不起进程、不列出，docs/89 K1）。
func TestMCPProjectFileNeverLoaded(t *testing.T) {
	pids := filepath.Join(t.TempDir(), "p")
	e := newMCPEnv(t, "")
	for _, dir := range []string{e.a, e.b} {
		pd := filepath.Join(dir, ".tenon")
		if err := os.MkdirAll(pd, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pd, "mcp.toml"), []byte(fakeServerTOML(t, "p", "global", pids)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wm := e.open(t, time.Hour)
	for i, dir := range []string{e.a, e.b} {
		if i > 0 {
			if _, err := wm.Open(context.Background(), dir); err != nil {
				t.Fatal(err)
			}
		}
		if got := mcpTools(t, wm); len(got) != 0 {
			t.Fatalf("%s：项目 mcp.toml 不应加载：%v", dir, got)
		}
		if st := mcpService(t, wm).Servers(); len(st) != 0 {
			t.Fatalf("%s：项目服务不应列出：%+v", dir, st)
		}
	}
	if n := starts(t, pids); n != 0 {
		t.Fatalf("项目服务不应启动，启动了 %d 次", n)
	}
}
