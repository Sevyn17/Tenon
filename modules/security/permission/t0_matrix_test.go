package permission_test

// T0 测试网（Mortise docs/89 T0）：内置档位判定表。
//
// 用真实插件的工具与权限项（fs、shell、mcp）经 Policy.Decide 判定，只看结论 allow / ask / deny。
// 每行是「档位 × 工具 × 期望」。K10 把内置档位改成配置文件时逐行对照本表；
// 有意改动某格时在表里改并在该行注明原因。
//
// 不覆盖：项目档位、信任（已定删除）。

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/Sevyn17/tenon/modules/security/permission"
	"github.com/Sevyn17/tenon/modules/tools/fs"
	"github.com/Sevyn17/tenon/modules/tools/mcp"
	"github.com/Sevyn17/tenon/modules/tools/shell"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

type matrixRig struct {
	root, outside string
	items         map[string]toolhub.Item
	tools         map[string]*toolhub.Tool
}

func newMatrixRig(t *testing.T) *matrixRig {
	t.Helper()
	r := &matrixRig{root: t.TempDir(), outside: t.TempDir(), items: map[string]toolhub.Item{}, tools: map[string]*toolhub.Tool{}}
	var its []toolhub.Item
	its = append(its, fs.Items(r.root)...)
	its = append(its, shell.Items()...)
	cfg := mcp.Config{Server: []mcp.Server{{Name: "srv"}}} // trust 缺省 ask
	its = append(its, mcp.Items(cfg)...)
	for _, it := range its {
		r.items[it.ID] = it
	}
	add := func(t *toolhub.Tool) { r.tools[t.Spec.Name] = t }
	add(fs.ReadFile(r.root).WithItems(fs.ItemRead))
	add(fs.WriteFile(r.root).WithItems(fs.ItemWrite))
	for _, st := range shell.NewShell(r.root).Tools() {
		add(st)
	}
	c := &mcp.Client{Server: cfg.Server[0]}
	for _, mt := range c.Tools([]mcp.RemoteTool{{Name: "query"}}) {
		add(mt)
	}
	return r
}

func (r *matrixRig) decide(t *testing.T, p permission.Policy, tool string, args any) permission.Decision {
	t.Helper()
	tl, ok := r.tools[tool]
	if !ok {
		t.Fatalf("没有工具 %s", tool)
	}
	var its []toolhub.Item
	for _, id := range tl.Items {
		its = append(its, r.items[id])
	}
	raw, _ := json.Marshal(args)
	cx := &toolhub.Cx{SessionID: "s", CallID: "c1", Tool: tl, Items: its, Args: raw}
	if p.Root == "" {
		p.Root = r.root
	}
	return p.Decide(cx, raw)
}

const (
	allow = permission.Allow
	ask   = permission.AskUser
	deny  = permission.Deny
)

func TestT0BuiltinModeMatrix(t *testing.T) {
	r := newMatrixRig(t)
	readIn := map[string]string{"path": "a.txt"}
	writeIn := map[string]string{"path": "src/a.txt", "content": "x"}
	writeOut := map[string]string{"path": filepath.Join(r.outside, "b.txt"), "content": "x"}
	sh := map[string]string{"command": "go test ./..."}
	mcpTool := mcp.PublicName("srv", "query")
	cases := []struct {
		mode permission.Mode
		tool string
		what string
		args any
		want permission.Action
	}{
		// read-only
		{permission.ReadOnly, "read_file", "读文件", readIn, allow},
		{permission.ReadOnly, "write_file", "写工作目录内", writeIn, deny},
		{permission.ReadOnly, "write_file", "写工作目录外", writeOut, deny},
		// K10 有意改动（Mortise docs/89 §12.3b 第 1 条）：read-only 档位写明 shell.exec = deny（原为 ask：
		// 来自封顶表与 shell 建议值，写操作靠 read-only 沙箱挡；没有沙箱的平台批准后可写）。
		{permission.ReadOnly, "shell", "shell", sh, deny},
		{permission.ReadOnly, mcpTool, "MCP（trust 缺省）", map[string]any{}, ask},
		// ask
		{permission.Ask, "read_file", "读文件", readIn, allow},
		{permission.Ask, "write_file", "写工作目录内", writeIn, ask},
		{permission.Ask, "write_file", "写工作目录外", writeOut, ask},
		{permission.Ask, "shell", "shell", sh, ask},
		{permission.Ask, mcpTool, "MCP（trust 缺省）", map[string]any{}, ask},
		// workspace
		{permission.Workspace, "read_file", "读文件", readIn, allow},
		{permission.Workspace, "write_file", "写工作目录内", writeIn, allow},
		// K9 有意改动（Mortise docs/89 §12.3 第 1 条）：fs 不再拒绝目录外路径，交给权限判定；
		// workspace 档位只对「路径在会话工作目录内」自动通过，目录外写改为询问（原为 allow，越界靠 wsfs.Resolve 拒绝）。
		{permission.Workspace, "write_file", "写工作目录外", writeOut, ask},
		{permission.Workspace, "shell", "shell", sh, allow},
		{permission.Workspace, mcpTool, "MCP（trust 缺省）", map[string]any{}, ask},
		// full
		{permission.Full, "read_file", "读文件", readIn, allow},
		{permission.Full, "write_file", "写工作目录内", writeIn, allow},
		{permission.Full, "write_file", "写工作目录外", writeOut, allow},
		{permission.Full, "shell", "shell", sh, allow},
		{permission.Full, mcpTool, "MCP（trust 缺省）", map[string]any{}, allow},
	}
	for _, c := range cases {
		d := r.decide(t, permission.Policy{Mode: c.mode}, c.tool, c.args)
		if d.Action != c.want {
			t.Errorf("%s × %s（%s）：得到 %s，期望 %s（%s）", c.mode, c.tool, c.what, d.Action, c.want, d.Reason)
		}
	}
}

// 应用 home 恒受保护：每个档位下读写、命令触及 home 都拒绝。
func TestT0ProtectedHomeAllModes(t *testing.T) {
	r := newMatrixRig(t)
	home := filepath.Join(t.TempDir(), ".mortise")
	for _, m := range permission.Builtins {
		p := permission.Policy{Mode: m, Protected: []string{home}}
		for _, c := range []struct {
			tool string
			args any
		}{
			{"read_file", map[string]string{"path": filepath.Join(home, "sessions.db")}},
			{"write_file", map[string]string{"path": filepath.Join(home, "config.toml"), "content": "x"}},
			{"shell", map[string]string{"command": "cat " + filepath.Join(home, "keys")}},
		} {
			if d := r.decide(t, p, c.tool, c.args); d.Action != deny {
				t.Errorf("%s × %s 触及 home：得到 %s，期望 deny（%s）", m, c.tool, d.Action, d.Reason)
			}
		}
	}
}

// 用户层 permissions.toml 的 deny / ask 规则在各档位生效（full 也挡得住）；不命中时按档位。
func TestT0UserRulesApply(t *testing.T) {
	r := newMatrixRig(t)
	cfg := permission.Config{Deny: []string{"shell(rm -rf:*)", "write_file(.env)"}, Ask: []string{"shell(git push:*)"}}
	rules, err := cfg.Parsed()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range permission.Builtins {
		p := permission.Policy{Mode: m, Rules: rules}
		if d := r.decide(t, p, "shell", map[string]string{"command": "rm -rf build"}); d.Action != deny {
			t.Errorf("%s：deny 规则 shell(rm -rf:*) 得到 %s", m, d.Action)
		}
		if d := r.decide(t, p, "write_file", map[string]string{"path": ".env", "content": "x"}); d.Action != deny {
			t.Errorf("%s：deny 规则 write_file(.env) 得到 %s", m, d.Action)
		}
		want := ask // ask 规则：放行的档位也改为询问；read-only 下 shell 本来就是询问
		if d := r.decide(t, p, "shell", map[string]string{"command": "git push origin main"}); d.Action != want {
			t.Errorf("%s：ask 规则 shell(git push:*) 得到 %s", m, d.Action)
		}
	}
	// 不命中规则：按档位（workspace 下 shell 放行）。
	if d := r.decide(t, permission.Policy{Mode: permission.Workspace, Rules: rules}, "shell", map[string]string{"command": "go vet ./..."}); d.Action != allow {
		t.Errorf("未命中规则应按档位放行：%s（%s）", d.Action, d.Reason)
	}
}
