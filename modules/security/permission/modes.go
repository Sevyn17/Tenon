package permission

// 档位（Mortise docs/89 §3.6）：档位就是一份配置文件 —— 规则表（权限项 → allow / ask / deny）加一个缺省动作。
//
// 内置档位 read-only / ask / workspace / full 也是配置文件：随程序发布、写死（builtin/*.toml，go:embed）。
// 产品可经 service:permission.builtins 交一份自己的内置档位（fs.FS，同样的文件），整套替换内核这份。
// 自定义档位放在用户级 <home>/modes/，格式与内置档位相同，可写 base 继承一层（base 档位自身不能再有 base）。
//
// 文件格式：
//
//	name        = "显示名"
//	description = "说明"
//	base        = "workspace"   # 可空；只能继承一层
//	default     = "ask"         # 缺省动作：规则表里找不到的权限项取它；不写 = ask（base 有就沿用 base 的）
//
//	[items]
//	"shell.exec"    = { default = "allow", outside = "ask", allow = ["go test:*"], deny = ["rm -rf:*"] }
//	"mcp.*"         = { default = "ask" }            # 键可写通配，精确键优先，其次最长的通配键
//	"sandbox.level" = { level = "workspace-write" }
//
// outside 是"目录外"条件（§3.6 新条件）：本次调用读或写的路径在会话工作目录外、或会话没有工作目录时，
// 该项取 default 与 outside 里更严的那个。只对声明了路径参数的读写工具有意义；命令类不经它判读。

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"

	"github.com/Sevyn17/tenon/runtime/appid"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

//go:embed builtin/*.toml
var builtinFiles embed.FS

// BuiltinFS 内核自带的内置档位文件（根目录下 <档位名>.toml）。
func BuiltinFS() fs.FS {
	sub, err := fs.Sub(builtinFiles, "builtin")
	if err != nil {
		panic(err)
	}
	return sub
}

// ItemSandbox 沙箱级别权限项（level 型，由本插件登记）：会话里起子进程的工具（shell 等）用的沙箱。
const ItemSandbox = "sandbox.level"

// SandboxItem 沙箱级别权限项（本插件登记到注册表）。取值写在档位的 [items] "sandbox.level" 里。
func SandboxItem() toolhub.Item {
	return toolhub.Item{ID: ItemSandbox, Title: "Command sandbox level", Type: toolhub.ItemLevel, Class: toolhub.EffectExec,
		Levels: []string{string(toolhub.SandboxReadOnly), string(toolhub.SandboxWorkspaceWrite), string(toolhub.SandboxFull)},
		Owner:  "permission"}
}

// ModeFile 档位文件格式。只认 name / base / description / default / [items]，其余键报错。
type ModeFile struct {
	Name        string `toml:"name"` // 显示名
	Base        string `toml:"base"`
	Description string `toml:"description"`
	// Default 缺省动作：[items] 里找不到的权限项取它。
	Default string `toml:"default"`
	// Items 按权限项取值：键是注册表里的项 id，可写通配（"mcp.*"）。
	Items map[string]ItemFile `toml:"items"`
}

// ItemFile 档位文件 [items] 段里一项的写法。
type ItemFile struct {
	Default string   `toml:"default"` // 未命中任何模式时的取值（switch 型就是整项取值）
	Outside string   `toml:"outside"` // 目录外条件成立时的取值（与 Default 取更严）；空 = 不看目录
	Level   string   `toml:"level"`   // 仅 level 型
	Allow   []string `toml:"allow"`
	Ask     []string `toml:"ask"`
	Deny    []string `toml:"deny"`
}

// ItemSetting 一个权限项在某档位的取值（含 base 合并结果）。
type ItemSetting struct {
	Default toolhub.ItemAction
	Outside toolhub.ItemAction
	Level   string
	Allow   []string
	Ask     []string
	Deny    []string
}

func (s ItemSetting) clone() ItemSetting {
	c := s
	c.Allow = append([]string(nil), s.Allow...)
	c.Ask = append([]string(nil), s.Ask...)
	c.Deny = append([]string(nil), s.Deny...)
	return c
}

// ModeDef 解析完（含 base）的档位。
type ModeDef struct {
	ID          Mode   // 文件名（不含 .toml），会话里存的就是它
	Title       string // 显示名
	Description string
	Source      string // builtin:<文件名> / 文件路径
	// Builtin 是否内置档位（对外协议字段 appapi.ModeInfo.Builtin，界面标「内置」）。
	Builtin bool
	// Base 继承的档位（空 = 没有）。
	Base Mode
	// Default 缺省动作：规则表里找不到的权限项取它。
	Default toolhub.ItemAction
	// Items 规则表：键是项 id 或通配键。
	Items map[string]ItemSetting
	File  ModeFile // 本文件原文（未合并 base）

	base *ModeDef
}

// ItemOf 档位规则表里某权限项的取值：精确键优先，其次最长的通配键。ok=false = 规则表里没有（取缺省动作）。
// key 是命中的键。
func (d *ModeDef) ItemOf(id string) (s ItemSetting, key string, ok bool) {
	if s, ok := d.Items[id]; ok {
		return s, id, true
	}
	best := ""
	for k := range d.Items {
		if strings.Contains(k, "*") && Glob(k, id) && (len(k) > len(best) || (len(k) == len(best) && k < best)) {
			best = k
		}
	}
	if best == "" {
		return ItemSetting{}, "", false
	}
	return d.Items[best], best, true
}

// SandboxLevel 本档的命令沙箱级别：[items] "sandbox.level"，没写为 workspace-write。
func (d *ModeDef) SandboxLevel() toolhub.SandboxMode {
	if s, ok := d.Items[ItemSandbox]; ok && s.Level != "" {
		return toolhub.SandboxMode(s.Level)
	}
	return toolhub.SandboxWorkspaceWrite
}

// root 档位所属的内置档位：内置档位是自己，base 是内置档位时是 base，否则为空。
func (d *ModeDef) root() Mode {
	if d.Builtin {
		return d.ID
	}
	if d.base != nil && d.base.Builtin {
		return d.base.ID
	}
	return ""
}

// Registry 全部档位：内置档位（Builtin，空 = 内核自带）+ Dirs 下的自定义档位（用户级，见 ModeDirs）。
type Registry struct {
	Builtin fs.FS
	Dirs    []string

	refreshMu  sync.Mutex // 串行扫描与发布，旧扫描不能覆盖刚生效的删除
	generation uint64     // 发布新定义或核实失败，均使进行中的授权失效
	mu         sync.Mutex
	defs       map[Mode]*ModeDef
	sources    []modeSource // 最近一次成功解析的自定义档位原文，受 refreshMu 保护
}

type modeSource struct {
	id         Mode
	path, body string
}

// 按目录优先级和文件名顺序读取，比较和解析使用同一份字节，不能用 mtime 或大小代替。
func (r *Registry) readSources() ([]modeSource, error) {
	var sources []modeSource
	for _, dir := range r.Dirs {
		if dir == "" {
			continue
		}
		// Windows 对普通文件调用 ReadDir 也可能报路径不存在。只有目录确实未建时才跳过。
		info, err := os.Stat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("permission: %s 不是档位目录", dir)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".toml") {
				continue
			}
			p := filepath.Join(dir, e.Name())
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, err
			}
			sources = append(sources, modeSource{Mode(strings.TrimSuffix(e.Name(), ".toml")), p, string(b)})
		}
	}
	return sources, nil
}

// NewRegistry 读内核自带的内置档位与 dirs 下的自定义档位。
func NewRegistry(dirs ...string) (*Registry, error) { return NewRegistryFS(nil, dirs...) }

// NewRegistryFS 同 NewRegistry，内置档位取 builtin（nil = 内核自带）。builtin 里必须有 Builtins 列的四个档位。
func NewRegistryFS(builtin fs.FS, dirs ...string) (*Registry, error) {
	r := &Registry{Builtin: builtin, Dirs: dirs}
	if _, err := r.Refresh(); err != nil {
		return nil, err
	}
	return r, nil
}

func decodeMode(where, body string) (ModeFile, error) {
	var f ModeFile
	md, err := toml.Decode(body, &f)
	if err != nil {
		return f, fmt.Errorf("permission: %s：%w", where, err)
	}
	if un := md.Undecoded(); len(un) > 0 {
		return f, fmt.Errorf("permission: %s：不认识的键 %s（档位文件只有 name / base / description / default / [items]）", where, un[0])
	}
	return f, nil
}

func (r *Registry) load(sources []modeSource) error {
	files := map[Mode]ModeFile{}
	src := map[Mode]string{}
	builtin := map[Mode]bool{}
	bfs := r.Builtin
	if bfs == nil {
		bfs = BuiltinFS()
	}
	ents, err := fs.ReadDir(bfs, ".")
	if err != nil {
		return fmt.Errorf("permission: 读内置档位：%w", err)
	}
	for _, e := range ents {
		if e.IsDir() || path.Ext(e.Name()) != ".toml" {
			continue
		}
		id := Mode(strings.TrimSuffix(e.Name(), ".toml"))
		if err := checkID(string(id)); err != nil {
			return fmt.Errorf("permission: 内置档位 %s：%w", e.Name(), err)
		}
		b, err := fs.ReadFile(bfs, e.Name())
		if err != nil {
			return err
		}
		f, err := decodeMode("内置档位 "+e.Name(), string(b))
		if err != nil {
			return err
		}
		files[id], src[id], builtin[id] = f, "builtin:"+e.Name(), true
	}
	for _, id := range Builtins {
		if !builtin[id] {
			return fmt.Errorf("permission: 内置档位缺 %s.toml", id)
		}
	}
	for _, source := range sources {
		id, p := source.id, source.path
		if builtin[id] {
			return fmt.Errorf("permission: %s：不能覆盖内置档位 %s，请改名", p, id)
		}
		if err := checkID(string(id)); err != nil {
			return fmt.Errorf("permission: %s：%w", p, err)
		}
		f, err := decodeMode(p, source.body)
		if err != nil {
			return err
		}
		files[id], src[id] = f, p
	}
	// 先解析没有 base 的档位，再解析带 base 的（base 只能指向没有 base 的档位）。
	defs := map[Mode]*ModeDef{}
	for id, f := range files {
		if f.Base != "" {
			continue
		}
		d, err := resolve(id, f, nil)
		if err != nil {
			return fmt.Errorf("permission: 档位 %s（%s）：%w", id, src[id], err)
		}
		defs[id] = d
	}
	for id, f := range files {
		if f.Base == "" {
			continue
		}
		bf, ok := files[Mode(f.Base)]
		if !ok {
			return fmt.Errorf("permission: 档位 %s（%s）：base 档位 %s 不存在", id, src[id], f.Base)
		}
		if bf.Base != "" {
			return fmt.Errorf("permission: 档位 %s（%s）：base 只能继承一层，%s 自己还有 base %s", id, src[id], f.Base, bf.Base)
		}
		d, err := resolve(id, f, defs[Mode(f.Base)])
		if err != nil {
			return fmt.Errorf("permission: 档位 %s（%s）：%w", id, src[id], err)
		}
		defs[id] = d
	}
	for id, d := range defs {
		d.Source, d.Builtin, d.File = src[id], builtin[id], files[id]
	}
	// 多文件没有共同的文件系统事务。解析期间主档、基档或目录发生变化时，不发布混合版本。
	current, err := r.readSources()
	if err != nil {
		return err
	}
	if !slices.Equal(current, sources) {
		return errors.New("permission: 解析期间档位文件发生变化")
	}
	r.mu.Lock()
	r.defs, r.sources = defs, sources
	r.mu.Unlock()
	return nil
}

func checkID(s string) error {
	if s == "" || strings.ContainsAny(s, `/\:*?"<>| `) {
		return fmt.Errorf("档位名 %q 不合法（不能含空格和 /\\:*?\"<>|）", s)
	}
	return nil
}

func parseAction(what, v string) (toolhub.ItemAction, error) {
	if v == "" {
		return "", nil
	}
	a, err := toolhub.ParseAction(v)
	if err != nil {
		return "", fmt.Errorf("%s：%w", what, err)
	}
	return a, nil
}

// resolve 合并 base（可空）与本文件。
func resolve(id Mode, f ModeFile, base *ModeDef) (*ModeDef, error) {
	d := &ModeDef{ID: id, Items: map[string]ItemSetting{}, Default: toolhub.ActionAsk, base: base}
	if base != nil {
		for k, v := range base.Items {
			d.Items[k] = v.clone()
		}
		d.Title, d.Description, d.Default, d.Base = base.Title, base.Description, base.Default, base.ID
	}
	if f.Name != "" || base != nil {
		d.Title = f.Name
	}
	if f.Description != "" {
		d.Description = f.Description
	}
	if d.Title == "" {
		d.Title = string(id)
	}
	a, err := parseAction("default", f.Default)
	if err != nil {
		return nil, err
	}
	if a != "" {
		d.Default = a
	}
	for k, v := range f.Items {
		if k == "" {
			return nil, fmt.Errorf("[items] 有空键")
		}
		s := d.Items[k] // base 的取值；没有就是零值
		if a, err := parseAction("[items] "+k+" default", v.Default); err != nil {
			return nil, err
		} else if a != "" {
			s.Default = a
		}
		if a, err := parseAction("[items] "+k+" outside", v.Outside); err != nil {
			return nil, err
		} else if a != "" {
			s.Outside = a
		}
		if v.Level != "" {
			s.Level = v.Level
		}
		// 模式清单是追加：base 收紧过的条目不会被子档位悄悄丢掉。
		s.Allow = append(s.Allow, v.Allow...)
		s.Ask = append(s.Ask, v.Ask...)
		s.Deny = append(s.Deny, v.Deny...)
		d.Items[k] = s
	}
	return d, nil
}

// Get 取档位。
func (r *Registry) Get(id Mode) (*ModeDef, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.defs[id]
	return d, ok
}

// List 全部档位：Builtins 按固定顺序在前，其余内置与自定义档位按名字排序。
func (r *Registry) List() []*ModeDef {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*ModeDef
	fixed := map[Mode]bool{}
	for _, id := range Builtins {
		if d := r.defs[id]; d != nil {
			out = append(out, d)
			fixed[id] = true
		}
	}
	var rest []*ModeDef
	for _, d := range r.defs {
		if !fixed[d.ID] {
			rest = append(rest, d)
		}
	}
	sort.Slice(rest, func(i, j int) bool {
		if rest[i].Builtin != rest[j].Builtin {
			return rest[i].Builtin
		}
		return rest[i].ID < rest[j].ID
	})
	return append(out, rest...)
}

// Refresh 自定义档位文件有增删改时重读，返回变化的档位名。重读失败保留旧定义并返回错误。
func (r *Registry) Refresh() ([]Mode, error) {
	changed, _, err := r.refresh()
	return changed, err
}

// 发布后 defs 不再原地修改。核实失败使并发判定失效，但不更新原文缓存。
func (r *Registry) refresh() ([]Mode, uint64, error) {
	r.refreshMu.Lock()
	defer r.refreshMu.Unlock()
	cur, err := r.readSources()
	if err == nil && r.defs != nil && slices.Equal(cur, r.sources) {
		return nil, r.generation, nil
	}
	r.generation++
	if err != nil {
		return nil, r.generation, err
	}
	old, previous := r.defs, r.sources
	if err := r.load(cur); err != nil {
		return nil, r.generation, err
	}
	// 多个目录有同名档位时，和 load 一样以最后一个为准。基档只允许继承一层。
	byID := func(sources []modeSource) map[Mode]modeSource {
		out := make(map[Mode]modeSource, len(sources))
		for _, src := range sources {
			out[src.id] = src
		}
		return out
	}
	before, after := byID(previous), byID(cur)
	var changed []Mode
	for id, d := range r.defs {
		if before[id] != after[id] || before[d.Base] != after[d.Base] {
			changed = append(changed, id)
		}
	}
	for id := range old {
		if r.defs[id] == nil {
			changed = append(changed, id)
		}
	}
	sort.Slice(changed, func(i, j int) bool { return changed[i] < changed[j] })
	return changed, r.generation, nil
}

// Copy 把档位 src 复制成 dir 下的 <dst>.toml。src 没有 base 时新档位写 base = src；
// src 自己有 base 时（只能继承一层）新档位继承 src 的 base，并原样写入 src 自己的取值。返回文件路径。
func (r *Registry) Copy(src, dst Mode, dir string) (string, error) {
	d, ok := r.Get(src)
	if !ok {
		return "", fmt.Errorf("permission: 档位 %s 不存在", src)
	}
	if err := checkID(string(dst)); err != nil {
		return "", fmt.Errorf("permission: %w", err)
	}
	if _, ok := r.Get(dst); ok {
		return "", fmt.Errorf("permission: 档位 %s 已存在", dst)
	}
	if dir == "" {
		return "", fmt.Errorf("permission: 没有可写的档位目录")
	}
	base, own := src, map[string]ItemFile(nil)
	if d.Base != "" {
		base, own = d.Base, d.File.Items
	}
	var b strings.Builder
	fmt.Fprintf(&b, "name = %q\nbase = %q\ndescription = %q\n", string(dst), string(base), "复制自 "+d.Title)
	if d.Base != "" && d.File.Default != "" {
		fmt.Fprintf(&b, "default = %q\n", d.File.Default)
	}
	b.WriteString("\n# 只写要覆盖的权限项；没写的项沿 base 继承（" + appid.Command("mode list") + " 看全部档位）。\n[items]\n")
	ids := make([]string, 0, len(own))
	for id := range own {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		fmt.Fprintf(&b, "%q = %s\n", id, ItemLine(own[id]))
	}
	b.WriteString("# \"shell.exec\"    = { default = \"ask\", allow = [\"go test:*\"], deny = [\"rm -rf:*\"] }\n")
	b.WriteString("# \"fs.write\"      = { default = \"allow\", outside = \"ask\" }\n")
	b.WriteString("# \"sandbox.level\" = { level = \"workspace-write\" }\n")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, string(dst)+".toml")
	if _, err := os.Stat(p); err == nil {
		return "", fmt.Errorf("permission: %s 已存在", p)
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		return "", err
	}
	if _, err := r.Refresh(); err != nil {
		return p, err
	}
	return p, nil
}

// builtinReg 只含内核内置档位的注册表（Policy.Def 为空时兜底）。
var builtinReg = sync.OnceValue(func() *Registry {
	r, err := NewRegistry()
	if err != nil {
		panic("permission: 内置档位无效: " + err.Error())
	}
	return r
})

func builtinDef(id Mode) *ModeDef {
	d, _ := builtinReg().Get(id)
	return d
}

// ItemLine 一项取值的 TOML 内联表写法（档位文件里的一行）。
func ItemLine(v ItemFile) string {
	var parts []string
	for _, kv := range [][2]string{{"default", v.Default}, {"outside", v.Outside}, {"level", v.Level}} {
		if kv[1] != "" {
			parts = append(parts, fmt.Sprintf("%s = %q", kv[0], kv[1]))
		}
	}
	for _, g := range []struct {
		k string
		v []string
	}{{"allow", v.Allow}, {"ask", v.Ask}, {"deny", v.Deny}} {
		if len(g.v) > 0 {
			q := make([]string, len(g.v))
			for i, x := range g.v {
				q[i] = fmt.Sprintf("%q", x)
			}
			parts = append(parts, g.k+" = ["+strings.Join(q, ", ")+"]")
		}
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}
