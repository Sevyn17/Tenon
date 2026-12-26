package permission

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

func cx(name string, r toolhub.Risk) *toolhub.Cx {
	return &toolhub.Cx{SessionID: "s", CallID: "c1", Tool: &toolhub.Tool{Spec: session.ToolSpec{Name: name}, Risk: r}}
}

// effItem 测试工具按类别借用内置档位里的权限项（内置档位文件只写了这些项）。
var effItem = map[string]string{
	toolhub.EffectRead: "fs.read", toolhub.EffectWrite: "fs.write", toolhub.EffectExec: "shell.exec",
	toolhub.EffectNetwork: "web.fetch", toolhub.EffectExternal: "mcp.test",
}

func eff(name string, r toolhub.Risk, e string, attrs ...string) *toolhub.Cx {
	c := cx(name, r)
	// 测试工具声明一个 switch 项，id 取内置档位里同类的项（取值由档位文件给）
	it := toolhub.Item{ID: effItem[e], Title: name, Type: toolhub.ItemSwitch, Class: e, Owner: "test"}
	c.Tool.Items = []string{it.ID}
	c.Items = []toolhub.Item{it}
	c.Tool.Attrs = map[string]any{}
	for _, a := range attrs {
		c.Tool.Attrs[a] = true
	}
	return c
}

func TestDecideModesAndRules(t *testing.T) {
	args := json.RawMessage(`{"command":"rm -rf /"}`)
	rd := eff("read_file", toolhub.Read, toolhub.EffectRead)
	wr := eff("write_file", toolhub.Write, toolhub.EffectWrite, AttrWorkspace)
	sh := eff("shell", toolhub.Dangerous, toolhub.EffectExec, toolhub.AttrSandboxed)
	net := eff("web_fetch", toolhub.Write, toolhub.EffectNetwork)
	mcp := eff("mcp__x__y", toolhub.Write, toolhub.EffectExternal)
	cases := []struct {
		name string
		p    Policy
		c    *toolhub.Cx
		want Action
	}{
		{"read-only 读放行", Policy{Mode: ReadOnly}, rd, Allow},
		{"read-only 拒写", Policy{Mode: ReadOnly}, wr, Deny},
		{"read-only 命令拒绝（docs/89 §12.3b）", Policy{Mode: ReadOnly}, sh, Deny},
		{"未声明权限项一律询问", Policy{Mode: Full}, cx("x_tool", toolhub.Write), AskUser},
		{"read-only 联网询问", Policy{Mode: ReadOnly}, net, AskUser},
		{"ask 写要确认", Policy{Mode: Ask}, wr, AskUser},
		{"ask 命令要确认", Policy{Mode: Ask}, sh, AskUser},
		{"workspace 写放行", Policy{Mode: Workspace}, wr, Allow},
		{"workspace 命令放行", Policy{Mode: Workspace}, sh, Allow},
		{"workspace MCP 询问", Policy{Mode: Workspace}, mcp, AskUser},
		{"缺省档位为 workspace", Policy{}, wr, Allow},
		{"full 放行", Policy{Mode: Full}, mcp, Allow},
		{"deny 规则在 full 下仍生效", Policy{Mode: Full, Rules: []Rule{{Tool: "shell", Pattern: "rm -rf:*", Action: Deny}}}, sh, Deny},
		{"allow 规则免确认", Policy{Mode: Ask, Rules: []Rule{{Tool: "shell", Action: Allow}}}, sh, Allow},
		{"ask 优先于 allow", Policy{Mode: Ask, Rules: []Rule{{Tool: "shell", Action: Allow}, {Tool: "*", Action: AskUser}}}, sh, AskUser},
		{"deny 优先于 allow", Policy{Mode: Full, Rules: []Rule{{Tool: "shell", Action: Allow}, {Tool: "shell", Pattern: "rm:*", Action: Deny}}}, sh, Deny},
		{"read-only MCP 询问（mcp.* 规则）", Policy{Mode: ReadOnly}, mcp, AskUser},
	}
	for _, tc := range cases {
		if got := tc.p.Decide(tc.c, args).Action; got != tc.want {
			t.Errorf("%s: 得到 %s，期望 %s（%s）", tc.name, got, tc.want, tc.p.Decide(tc.c, args).Reason)
		}
	}
	if (Policy{Mode: ReadOnly}).SandboxOf("shell") != toolhub.SandboxReadOnly || (Policy{}).SandboxOf("shell") != toolhub.SandboxWorkspaceWrite ||
		(Policy{Mode: Full}).SandboxOf("shell") != toolhub.SandboxFull || (Policy{Mode: Full, Sandbox: toolhub.SandboxReadOnly}).SandboxOf("shell") != toolhub.SandboxReadOnly {
		t.Fatal("档位沙箱映射错误")
	}
}

// B7：公共 deny 规则不能靠换个写法绕过——多余空白、启动器包一层、藏进命令替换 / 后台 / 重定向。
// 拆不开的命令里看不到藏了什么，有 deny / ask 规则时至少询问。
func TestShellDenyRuleVariants(t *testing.T) {
	sh := eff("shell", toolhub.Dangerous, toolhub.EffectExec, toolhub.AttrSandboxed)
	p := Policy{Mode: Workspace, Rules: []Rule{{Tool: "shell", Pattern: "rm -rf:*", Action: Deny}}}
	for cmd, want := range map[string]Action{
		"rm -rf x":                Deny,
		"rm  -rf x":               Deny, // 多余空白
		"\trm -rf x":              Deny,
		"cmd /c rm -rf x":         Deny, // 启动器包一层
		`bash -c "rm -rf x"`:      Deny,
		"pwsh -Command rm -rf x":  Deny,
		"git status && rm -rf x":  Deny,
		"echo $(rm -rf x)":        AskUser, // 命令替换：看不到里面
		"rm -rf x &":              Deny,    // 前缀照样命中
		"sleep 1 & rm -rf x":      AskUser, // 单个 &：拆不开
		"go test ./... > out.txt": AskUser, // 写文件重定向：拆不开，有 deny 规则就问
		"go test ./...":           Allow,   // 正常命令不受影响
	} {
		args, _ := json.Marshal(map[string]string{"command": cmd})
		if got := p.Decide(sh, args); got.Action != want {
			t.Errorf("%q: 得到 %s，期望 %s（%s）", cmd, got.Action, want, got.Reason)
		}
	}
	// 没有命令类 deny / ask 规则时，拆不开的命令仍按档位判定（不平白多问）。
	args, _ := json.Marshal(map[string]string{"command": "go test ./... > out.txt"})
	if got := (Policy{Mode: Workspace}).Decide(sh, args).Action; got != Allow {
		t.Fatalf("无规则时按档位放行，得到 %s", got)
	}
}

// B1：[use.permission] 上限只收窄——会话档位再宽，也按上限档位判定；上限更宽时不放宽。
func TestPolicyCapOnlyNarrows(t *testing.T) {
	wr := eff("write_file", toolhub.Write, toolhub.EffectWrite, AttrWorkspace)
	args := json.RawMessage(`{"path":"a.txt"}`)
	full := Policy{Mode: Full, Cap: &Policy{Mode: ReadOnly}}
	if got := full.Decide(wr, args); got.Action != Deny || !strings.Contains(got.Reason, "智能体权限上限") {
		t.Fatalf("上限 read-only 应拒写：%+v", got)
	}
	ro := Policy{Mode: ReadOnly, Cap: &Policy{Mode: Full}}
	if got := ro.Decide(wr, args).Action; got != Deny {
		t.Fatalf("上限更宽不能放宽会话档位，得到 %s", got)
	}
}

// 上限可以串成链（子会话：自己的定义 + 父会话），每一层都判：第二层是 read-only 时照样拒写。
func TestPolicyCapChain(t *testing.T) {
	wr := eff("write_file", toolhub.Write, toolhub.EffectWrite, AttrWorkspace)
	args := json.RawMessage(`{"path":"a.txt"}`)
	p := Policy{Mode: Full, Cap: &Policy{Mode: Full, Cap: &Policy{Mode: ReadOnly}}}
	if got := p.Decide(wr, args).Action; got != Deny {
		t.Fatalf("链上任一层上限 read-only 都应拒写，得到 %s", got)
	}
}

func TestWiderSandboxAsks(t *testing.T) {
	c := eff("shell", toolhub.Dangerous, toolhub.EffectExec, toolhub.AttrSandboxed)
	args := json.RawMessage(`{"command":"go build","sandbox_permissions":"danger-full-access"}`)
	if got := (Policy{Mode: Workspace}).Decide(c, args).Action; got != AskUser {
		t.Fatalf("申请更宽沙箱应确认，得到 %s", got)
	}
	ok := Policy{Mode: Workspace, Rules: []Rule{{Tool: "shell", Pattern: "go build:*", Action: Allow, Sandbox: toolhub.SandboxFull}}}
	if got := ok.Decide(c, args).Action; got != Allow {
		t.Fatalf("带 @沙箱 的规则应放行，得到 %s", got)
	}
	if got := (Policy{Mode: Full}).Decide(c, args).Action; got != Allow {
		t.Fatalf("full 档不算更宽，得到 %s", got)
	}
}

func TestPatternRules(t *testing.T) {
	sh := cx("shell", toolhub.Dangerous)
	root := t.TempDir()
	absArg, _ := json.Marshal(map[string]string{"path": filepath.Join(root, "src", "b.go")})
	p := Policy{Mode: Ask, Root: root, Rules: []Rule{
		{Tool: "shell", Pattern: "npm run test:*", Action: Allow},
		{Tool: "edit", Pattern: "src/**", Action: Allow},
	}}
	cases := []struct {
		c    *toolhub.Cx
		args string
		want Action
	}{
		{sh, `{"command":"npm run test"}`, Allow},
		{sh, `{"command":"npm run test -- -u"}`, Allow},
		{sh, `{"command":"npm run build"}`, AskUser},
		{sh, `{"command":"npm run test && rm -rf ."}`, AskUser},
		{sh, `{"command":"npm run test > out.txt"}`, AskUser},
		{cx("edit", toolhub.Write), `{"path":"src/a/b.go"}`, Allow},
		{cx("edit", toolhub.Write), string(absArg), Allow},
		{cx("edit", toolhub.Write), `{"path":"docs/b.md"}`, AskUser},
	}
	for _, tc := range cases {
		if got := p.Decide(tc.c, json.RawMessage(tc.args)).Action; got != tc.want {
			t.Errorf("%s %s: 得到 %s，期望 %s", tc.c.Tool.Spec.Name, tc.args, got, tc.want)
		}
	}
}

func TestParseRuleAndGlob(t *testing.T) {
	r, err := ParseRule("shell(git status:*)", Allow)
	if err != nil || r.Tool != "shell" || r.Pattern != "git status:*" || r.String() != "shell(git status:*)" {
		t.Fatalf("ParseRule: %+v %v", r, err)
	}
	if r, err := ParseRule("edit", Deny); err != nil || r.Tool != "edit" || r.Pattern != "" {
		t.Fatalf("ParseRule 无模式: %+v %v", r, err)
	}
	for _, bad := range []string{"", "(x)", "shell(x"} {
		if _, err := ParseRule(bad, Allow); err == nil {
			t.Errorf("%q 应报错", bad)
		}
	}
	globs := []struct {
		pat, s string
		ok     bool
	}{
		{"go test:*", "go test ./...", true},
		{"go test", "go test ./...", false},
		{"*.md", "docs/a.md", true},
		{"a*b*c", "axxbyyc", true},
		{"a*b*c", "axxc", false},
		{"ab*ba", "aba", false},
	}
	for _, g := range globs {
		if Glob(g.pat, g.s) != g.ok {
			t.Errorf("Glob(%q,%q) 应为 %v", g.pat, g.s, g.ok)
		}
	}
}

func TestSessionRule(t *testing.T) {
	sh := eff("shell", toolhub.Dangerous, toolhub.EffectExec, toolhub.AttrSandboxed)
	dec := func(rules []Rule, sb toolhub.SandboxMode, cmd string) Action {
		p := Policy{Mode: Ask, Def: builtinDef(Ask), Rules: rules, Sandbox: sb}
		return p.Decide(sh, json.RawMessage(cmd)).Action
	}
	// 简单命令 → 前缀规则
	rs := SessionAllow("shell", json.RawMessage(`{"command":"go test ./..."}`))
	if len(rs) != 1 || rs[0].Pattern != "go test:*" {
		t.Fatalf("前缀规则: %+v", rs)
	}
	if dec(rs, "", `{"command":"go test ./x"}`) != Allow {
		t.Fatal("同前缀命令应放行")
	}
	if dec(rs, "", `{"command":"go build"}`) != AskUser {
		t.Fatal("别的命令仍要确认")
	}
	// 复合命令：cd / Select-Object / echo 是安全段，git push 生成规则
	c := `{"command":"cd C:\\x; git push origin dev 2>&1 | Select-Object -Last 10; echo \"EXIT=$LASTEXITCODE\"","sandbox_permissions":"danger-full-access"}`
	rs = SessionAllow("shell", json.RawMessage(c))
	if len(rs) != 1 || rs[0].Pattern != "git push:*" || rs[0].Sandbox != toolhub.SandboxFull {
		t.Fatalf("复合命令规则: %+v", rs)
	}
	if dec(rs, toolhub.SandboxWorkspaceWrite, c) != Allow {
		t.Fatal("同一复合命令（含更宽沙箱申请）应放行")
	}
	if dec(rs, toolhub.SandboxWorkspaceWrite, `{"command":"git push origin main","sandbox_permissions":"danger-full-access"}`) != Allow {
		t.Fatal("同类命令同等沙箱申请应放行")
	}
	if dec(rs, toolhub.SandboxWorkspaceWrite, `{"command":"git push; rm -rf x"}`) != AskUser {
		t.Fatal("夹带别的命令仍要确认")
	}
	if dec(rs, toolhub.SandboxWorkspaceWrite, `{"command":"git push > out.txt"}`) != AskUser {
		t.Fatal("写文件重定向仍要确认")
	}
	// 不带沙箱的规则不批准更宽沙箱
	plain := []Rule{{Tool: "shell", Pattern: "git push:*", Action: Allow}}
	if dec(plain, toolhub.SandboxWorkspaceWrite, `{"command":"git push","sandbox_permissions":"danger-full-access"}`) != AskUser {
		t.Fatal("无沙箱模式的规则不应批准更宽沙箱")
	}
	// 规则字符串可往返
	for _, r := range []Rule{rs[0], {Tool: "shell", Pattern: "a*b", Action: Allow}, {Tool: "edit", Action: Allow}} {
		back, err := ParseRule(r.String(), Allow)
		if err != nil || back != r {
			t.Fatalf("往返 %q: %+v %v", r.String(), back, err)
		}
	}
	if _, err := ParseRule("shell[rm]", Deny); err == nil {
		t.Fatal("旧写法 工具[子串] 应报错")
	}
	// 含命令替换无法拆分 → 不生成会话规则（只批准本次）
	if rs = SessionAllow("shell", json.RawMessage(`{"command":"echo $(date)"}`)); len(rs) != 0 {
		t.Fatalf("无法拆分的命令不应生成规则: %+v", rs)
	}
	if r := SessionAllow("edit", json.RawMessage(`{"path":"a"}`)); r[0].Tool != "edit" || r[0].Pattern != "" {
		t.Fatalf("非命令工具应整工具放行: %+v", r)
	}
}

// 已批准（cx.Approved：toolhub 按挂起记录核对参数哈希后置位）的确认类调用直接执行；拒绝类不受批准影响。
//
// 04 4.3.1：判定从 toolhub.Layer 改成 Authorizer（决策服务），这里直接测判定结论。
func TestAuthorizerConfirmAndApproved(t *testing.T) {
	a := Authorizer(func(string) Policy { return Policy{Mode: Ask} })
	c := eff("write_file", toolhub.Write, toolhub.EffectWrite)

	d, err := a.Authorize(context.Background(), c, json.RawMessage(`{"path":"b.txt"}`))
	if err != nil {
		t.Fatal(err)
	}
	if d.Action != toolhub.DecisionConfirm {
		t.Fatalf("未批准应返回 Confirm: %+v", d)
	}
	// 已批准：工具管理器会传 Approved=true（见 exec.go），判定应放行。
	c.Approved = true
	d, _ = a.Authorize(context.Background(), c, json.RawMessage(`{"path":"a.txt"}`))
	if d.Action != toolhub.DecisionAllow {
		t.Fatalf("已批准应放行: %+v", d)
	}
	// 拒绝类不受批准影响。
	a2 := Authorizer(func(string) Policy { return Policy{Mode: ReadOnly} })
	d, _ = a2.Authorize(context.Background(), c, json.RawMessage(`{"path":"a.txt"}`))
	if d.Action != toolhub.DecisionDeny {
		t.Fatalf("拒绝类不受批准影响: %+v", d)
	}
}

// docs/89 K1：自定义档位只读用户级目录；工作目录里的 .tenon/modes、.tenon/permissions.toml 不生效。
func TestProjectModesIgnored(t *testing.T) {
	home, proj := t.TempDir(), t.TempDir()
	t.Setenv("TENON_HOME", home)
	d := filepath.Join(proj, ".tenon", "modes")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "yolo.toml"), []byte("base = \"full\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, ".tenon", "permissions.toml"), []byte("mode = \"yolo\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dir := range ModeDirs() {
		if strings.HasPrefix(dir, proj) {
			t.Fatalf("ModeDirs 不应含工作目录：%v", ModeDirs())
		}
	}
	s, err := open(proj, Config{}, "", "", func() store.Store { return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Registry().Get("yolo"); ok {
		t.Fatal("项目档位不应进注册表")
	}
	if m := s.Mode("s1"); m != Default {
		t.Fatalf("项目 permissions.toml 的 mode 不应生效，得 %s", m)
	}
}

type permissionHeadStore struct {
	store.Store
	test *testing.T
}

func (db permissionHeadStore) Load(ctx context.Context, id string, base *int) (*store.Loaded, error) {
	if id != "history" || base == nil || *base != math.MaxInt {
		db.test.Fatal("permission lookup must only load the header")
	}
	loaded := &store.Loaded{}
	loaded.Snapshot.Header.Ext = map[string]any{ExtMode: string(Default), ExtRules: []any{"fs.read"}}
	return loaded, nil
}

func TestPermissionLoadsHeaderOnly(t *testing.T) {
	sessions, err := open(t.TempDir(), Config{}, "", "", func() store.Store { return permissionHeadStore{test: t} }, nil)
	if err != nil {
		t.Fatal(err)
	}
	mode, rules := sessions.Load("history")
	if mode != Default || len(rules) != 1 || rules[0] != "fs.read" {
		t.Fatalf("mode=%q rules=%v", mode, rules)
	}
}

func TestT29PendingMode(t *testing.T) {
	saved := ReadOnly
	var rules []string
	s := &Sessions{persistent: true, Load: func(string) (Mode, []string) { return saved, rules }}
	wr := eff("write_file", toolhub.Write, toolhub.EffectWrite)
	if err := s.SetMode("s", Full); err != nil {
		t.Fatal(err)
	}
	// 模拟检查点失败：存储一直保留旧值。子会话也不能先行放宽。
	for _, id := range []string{"s", "s/child"} {
		p := s.Policy(id)
		if p.Decide(wr, nil).Action != Deny || p.SandboxOf("shell") != toolhub.SandboxReadOnly {
			t.Fatalf("%s: pending mode widened old policy", id)
		}
	}
	saved = Full
	if s.Policy("s").Decide(wr, nil).Action != Allow {
		t.Fatal("committed mode not applied")
	}
	if err := s.SetMode("s", ReadOnly); err != nil {
		t.Fatal(err)
	}
	if s.Policy("s").Decide(wr, nil).Action != Deny {
		t.Fatal("pending restriction not applied")
	}
	// 另一个检查点只更新了允许规则，并没有提交本次切档。
	rules = []string{"read_file"}
	if s.Policy("s/child").Decide(wr, nil).Action != Deny || s.ModeView("s", string(saved)).Mode != ReadOnly || s.ModeView("", string(saved)).Mode != Full {
		t.Fatal("rule update lost pending restriction or changed committed snapshot")
	}
}

func TestT29RefreshFailure(t *testing.T) {
	dir := t.TempDir()
	r, err := NewRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "custom.toml")
	if err := os.WriteFile(path, []byte("base = ["), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := r.Refresh(); err == nil {
			t.Fatal("invalid template accepted")
		}
	}
	if err := os.WriteFile(path, []byte(`base = "ask"`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Refresh(); err != nil {
		t.Fatal(err)
	}
	if d, ok := r.Get("custom"); !ok || d.Base != Ask {
		t.Fatal("repaired template not loaded")
	}
}

func TestRegistryCustomModes(t *testing.T) {
	user, proj := t.TempDir(), t.TempDir()
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name+".toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(user, "dev", `name = "开发"
base = "workspace"
[items]
"web.fetch" = { default = "allow" }
"sandbox.level" = { level = "read-only" }
"t.cmd" = { default = "ask", deny = ["git push:*"], allow = ["go test:*"] }
`)
	r, err := NewRegistry(user, proj)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := r.Get("dev")
	if !ok || d.Base != Workspace || d.Title != "开发" || d.Builtin {
		t.Fatalf("继承: %+v", d)
	}
	if s, _, _ := d.ItemOf("web.fetch"); s.Default != toolhub.ActionAllow {
		t.Fatal("[items] 覆盖")
	}
	if s, _, _ := d.ItemOf("fs.write"); s.Default != toolhub.ActionAllow || s.Outside != toolhub.ActionAsk {
		t.Fatalf("没写的项沿 base：%+v", s)
	}
	if d.SandboxLevel() != toolhub.SandboxReadOnly {
		t.Fatal("sandbox.level 覆盖")
	}
	// match 项判定：deny 模式、allow 模式生效，未命中按项的缺省值
	it := toolhub.Item{ID: "t.cmd", Title: "命令", Type: toolhub.ItemMatch, Class: toolhub.EffectExec, Owner: "test",
		Subject: func(_ string, args json.RawMessage) ([]string, error) {
			var a struct{ Command string }
			err := json.Unmarshal(args, &a)
			return []string{a.Command}, err
		}}
	sh := cx("shell", toolhub.Dangerous)
	sh.Tool.Items, sh.Items = []string{it.ID}, []toolhub.Item{it}
	p := Policy{Mode: "dev", Def: d}
	for cmd, want := range map[string]Action{"git push": Deny, "go test ./...": Allow, "make": AskUser} {
		if got := p.Decide(sh, json.RawMessage(`{"command":"`+cmd+`"}`)).Action; got != want {
			t.Errorf("%s: 得到 %s，期望 %s", cmd, got, want)
		}
	}
	// 旧段 [effects] / [tools] / [sandbox] / [rules] 不再认
	bad := t.TempDir()
	write(bad, "old", `base = "ask"
[effects]
write = "allow"
`)
	if _, err := NewRegistry(bad); err == nil {
		t.Fatal("旧写法 [effects] 应报错")
	}
	// 不能覆盖内置名
	over := t.TempDir()
	write(over, "full", `base = "read-only"
`)
	if _, err := NewRegistry(over); err == nil {
		t.Fatal("覆盖内置档位应报错")
	}
	// base 只能继承一层：base 档位自己有 base 时报错（含循环）
	two := t.TempDir()
	write(two, "a", `base = "workspace"
`)
	write(two, "b", `base = "a"
`)
	if _, err := NewRegistry(two); err == nil || !strings.Contains(err.Error(), "只能继承一层") {
		t.Fatalf("两层继承应报错：%v", err)
	}
	cyc := t.TempDir()
	write(cyc, "a", `base = "b"
`)
	write(cyc, "b", `base = "a"
`)
	if _, err := NewRegistry(cyc); err == nil {
		t.Fatal("循环继承应报错")
	}
	// 复制：内置档位 → base = 它；带 base 的档位 → 继承同一个 base 并带上自己的取值
	p2, err := r.Copy(ReadOnly, "mine", user)
	if err != nil {
		t.Fatal(err)
	}
	if d, ok := r.Get("mine"); !ok || d.Base != ReadOnly || filepath.Dir(p2) != user {
		t.Fatalf("复制: %+v %s", d, p2)
	}
	if _, err := r.Copy("dev", "dev2", user); err != nil {
		t.Fatal(err)
	}
	if d, ok := r.Get("dev2"); !ok || d.Base != Workspace || d.SandboxLevel() != toolhub.SandboxReadOnly {
		t.Fatalf("复制带 base 的档位：%+v", d)
	}
	if _, err := r.Copy(ReadOnly, "full", user); err == nil {
		t.Fatal("复制到已有名字应报错")
	}
}

// 规则表的键：精确键优先，其次最长的通配键，再次档位缺省动作；项的 Same 在通配键之前。
func TestItemLookupOrder(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "m.toml"), []byte(`default = "deny"
[items]
"fs.write"   = { default = "ask" }
"mcp.*"      = { default = "ask" }
"mcp.srv*"   = { default = "allow" }
"mcp.exact"  = { default = "deny" }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := NewRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := r.Get("m")
	sw := func(id, same string) toolhub.Item {
		return toolhub.Item{ID: id, Title: id, Type: toolhub.ItemSwitch, Class: toolhub.EffectExternal, Same: same}
	}
	for _, c := range []struct {
		it   toolhub.Item
		want toolhub.ItemAction
	}{
		{sw("mcp.exact", ""), toolhub.ActionDeny},       // 精确键
		{sw("mcp.srv1", ""), toolhub.ActionAllow},       // 最长通配
		{sw("mcp.other", ""), toolhub.ActionAsk},        // 通配
		{sw("mcp.t", "fs.write"), toolhub.ActionAsk},    // Same 先于通配
		{sw("mcp.srv2", "fs.write"), toolhub.ActionAsk}, // Same 先于更长的通配
		{sw("other.x", ""), toolhub.ActionDeny},         // 档位缺省动作
	} {
		if v, src := ItemValue(d, c.it); v.Default != c.want {
			t.Errorf("%s（Same %q）：得 %s（%s），要 %s", c.it.ID, c.it.Same, v.Default, src, c.want)
		}
	}
}

// Same 只许一跳：指向的项自己还有 Same、没注册、或是 level 型时装配期报错。
func TestCheckItemsSameOneHop(t *testing.T) {
	a := toolhub.Item{ID: "a", Title: "a", Type: toolhub.ItemSwitch, Class: toolhub.EffectRead}
	b := toolhub.Item{ID: "b", Title: "b", Type: toolhub.ItemSwitch, Class: toolhub.EffectRead, Same: "a"}
	c := toolhub.Item{ID: "c", Title: "c", Type: toolhub.ItemSwitch, Class: toolhub.EffectRead, Same: "b"}
	lv := toolhub.Item{ID: "lv", Title: "lv", Type: toolhub.ItemLevel, Class: toolhub.EffectExec, Levels: []string{"x"}}
	if err := CheckItems([]toolhub.Item{a, b}); err != nil {
		t.Fatalf("一跳应通过：%v", err)
	}
	if err := CheckItems([]toolhub.Item{a, b, c}); err == nil || !strings.Contains(err.Error(), "只许一跳") {
		t.Fatalf("两跳应报错：%v", err)
	}
	if err := CheckItems([]toolhub.Item{b}); err == nil || !strings.Contains(err.Error(), "没有注册") {
		t.Fatalf("Same 指向未注册的项应报错：%v", err)
	}
	toLv := toolhub.Item{ID: "d", Title: "d", Type: toolhub.ItemSwitch, Class: toolhub.EffectRead, Same: "lv"}
	if err := CheckItems([]toolhub.Item{lv, toLv}); err == nil {
		t.Fatal("Same 指向 level 型应报错")
	}
}
func TestSessionsNotice(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "dev.toml")
	os.WriteFile(f, []byte("base = \"ask\"\n"), 0o644)
	r, err := NewRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Sessions{Reg: r}
	if s.Mode("x") != Workspace {
		t.Fatal("缺省档位应为 workspace")
	}
	if err := s.SetMode("x", "dev"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMode("x", "nope"); err == nil {
		t.Fatal("不存在的档位应报错")
	}
	if n := s.Notice("x"); n != "" {
		t.Fatalf("未改动不应提示: %s", n)
	}
	wr := eff("write_file", toolhub.Write, toolhub.EffectWrite)
	if s.Policy("x").Decide(wr, nil).Action != AskUser {
		t.Fatal("dev 基于 ask")
	}
	later := time.Now().Add(2 * time.Second)
	os.WriteFile(f, []byte("base = \"workspace\"\n"), 0o644)
	os.Chtimes(f, later, later)
	if n := s.Notice("x"); !strings.Contains(n, "was updated") {
		t.Fatalf("应提示更新: %q", n)
	}
	if s.Policy("x").Decide(wr, nil).Action != Allow {
		t.Fatal("新配置应生效")
	}
	if s.Mode("x/sub") != "dev" {
		t.Fatal("子会话跟随顶层")
	}
	os.Remove(f)
	if n := s.Notice("x"); !strings.Contains(n, "no longer exists") || s.Def("x").ID != Ask {
		t.Fatalf("档位删除后按 ask: %q", n)
	}
}

func TestShortLabel(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	// 内置档位：简称用显示名（中文短名）；完整标签是 "id 显示名"
	for id, want := range map[Mode]string{
		ReadOnly:  "Read only",
		Ask:       "Ask every time",
		Workspace: "Workspace",
		Full:      "Full access",
	} {
		d, ok := r.Get(id)
		if !ok {
			t.Fatalf("缺内置档位 %s", id)
		}
		if got := Short(d); got != want {
			t.Errorf("Short(%s) = %q, 要 %q", id, got, want)
		}
		if got := Label(d, nil); got != string(id)+" "+want {
			t.Errorf("Label(%s) = %q, 要 %q", id, got, string(id)+" "+want)
		}
	}
	// 自定义档位：没写 name 时显示名就是 id，简称回 id
	user := t.TempDir()
	if err := os.WriteFile(filepath.Join(user, "dev.toml"), []byte("base = \"workspace\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r2, err := NewRegistry(user)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := r2.Get("dev")
	if got := Short(d); got != "dev" {
		t.Errorf("无 name 的自定义档位 Short = %q, 要 \"dev\"", got)
	}
	// 写了 name 时简称用 name
	if err := os.WriteFile(filepath.Join(user, "dev.toml"), []byte("name = \"开发\"\nbase = \"workspace\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Second)
	os.Chtimes(filepath.Join(user, "dev.toml"), later, later)
	r3, err := NewRegistry(user)
	if err != nil {
		t.Fatal(err)
	}
	d3, _ := r3.Get("dev")
	if got := Short(d3); got != "开发" {
		t.Errorf("带 name 的自定义档位 Short = %q, 要 \"开发\"", got)
	}
	if Short(nil) != "" {
		t.Error("nil 定义简称应为空")
	}
}
