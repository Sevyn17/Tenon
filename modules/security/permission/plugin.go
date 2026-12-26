package permission

// 插件登记：用户级 permissions.toml（经 component.KeyUserConfig 取，不自己读文件）→ 插件配置覆盖（命令行）→ 会话 Ext 持久状态。
// 内置档位缺省用内核自带的一份（builtin/*.toml）；产品经 ServiceBuiltins 交自己的一份时整套替换（Mortise docs/89 §3.6）。
// 自定义档位目录（<home>/modes）由 ModeDirs 读。
// 提供 service:permission（*Sessions，同时满足 toolhub.SandboxPolicy），登记授权判定。

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"

	"github.com/Sevyn17/tenon/runtime/appid"
	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/ext"
	"github.com/Sevyn17/tenon/runtime/host"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// Service 本插件提供的服务键。
const Service = ext.ServicePermission

// ServiceBuiltins 可选注入：产品的内置档位文件（fs.FS，根目录下 <档位名>.toml，格式同自定义档位，
// 必须含 read-only / ask / workspace / full）。没给就用内核自带的（BuiltinFS）。
const ServiceBuiltins = "service:permission.builtins"

// UseConfig 定义里的 [use.permission]（03 3.2、08 8.3）：这个智能体的权限上限。
// 只收窄、不放宽——每次调用按会话当前档位与这里的每一层上限各判一次，取更严的结论。
//
//	[use.permission]
//	mode = "read-only"
//	caps = ["no-shell"]        # 追加的上限档位（MN-53）
type UseConfig struct {
	Mode string `toml:"mode" tenant:"true" description:"本智能体的权限上限档位（read-only / ask / workspace / full 或自定义档位名）；租户/用户可覆盖，与会话档位取更严"`
	// Caps 追加的上限档位（MN-53，Mortise docs/49）：互不可比的自定义档位压不成一个档位串，
	// 每一项各判一层、取最严；不存在的档位名按 read-only。不带 tenant:"true"——租户 / 用户层不能覆盖上限。
	Caps []string `toml:"caps" description:"本智能体追加的权限上限档位（每项各判一次，取最严）；租户/用户不可覆盖"`
	// Default 新会话的缺省档位（Mortise docs/75 P1）：会话头没有档位时代替用户全局缺省；
	// 必须是已知档位且不宽于任何一层上限；项目钉住或强制档位时不生效。只作缺省，仍受全部上限约束。
	Default string `toml:"default" description:"本智能体新会话的缺省档位；不宽于 mode 与 caps 的任何一层上限"`
}

// badCapName 不是字符串的 caps 项 / 不是列表的 caps 值按这个档位名处理：含 <>，checkID 不允许，
// 不会撞上真实档位，lookup 落 read-only（fail closed，不因笔误放开）。
const badCapName = "<caps 不是档位名>"

// capNamesOf 把定义里 [use.permission] caps 的取值取成档位名列表：[]string 与 []any（TOML 解出来）都认；
// 没写返回 nil；不是字符串的项、不是列表的值按 badCapName（不存在的档位）。
func capNamesOf(v any) []string {
	switch x := v.(type) {
	case nil:
		return nil
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			} else {
				out = append(out, badCapName)
			}
		}
		return out
	}
	return []string{badCapName}
}

// capOf 从一份 [use.permission] 原始值（会话行冻结的那份，或定义当前的那份）取上限档位名：
// 键名大小写不敏感匹配，mode 与 caps 走同一套解析，类型写错一律 fail closed（MN-53 复审 I1）。
//   - mode：是字符串就照用；缺失或空串不加层；存在但不是字符串按 badCapName（→ read-only）。
//   - caps：capNamesOf（[]string / []any 都认，其余按 badCapName）。
//
// 整份值不是对象时也按 badCapName。不走 sc.Ctx.Config 的 JSON 解码：那份解码遇类型不符只返回错误、
// 已填的字段照样留下，错的 caps 会被静默丢掉（上层一放宽就是越权）。
func capOf(raw any) (mode string, caps []string) {
	m, ok := raw.(map[string]any)
	if !ok {
		return badCapName, nil
	}
	for k, v := range m {
		switch {
		case strings.EqualFold(k, "mode"):
			if s, ok := v.(string); ok {
				mode = s
			} else {
				mode = badCapName
			}
		case strings.EqualFold(k, "caps"):
			caps = capNamesOf(v)
		}
	}
	return mode, caps
}

// capLayerNames 本会话的全部上限档位名：会话算好的（冻结）mode 与 caps、定义当前的 mode 与 caps。
// 去重、去空，保持先后次序；capDefs 按这个顺序把每一层串进 Policy 链，各判一次、取最严。
func capLayerNames(u UseConfig, defMode string, defCaps []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(m string) {
		if m == "" || seen[m] {
			return
		}
		seen[m] = true
		out = append(out, m)
	}
	add(u.Mode)
	for _, c := range u.Caps {
		add(c)
	}
	add(defMode)
	for _, c := range defCaps {
		add(c)
	}
	return out
}

// checkDefault 校验 [use.permission] default：档位存在，且不宽于任何一层上限（mode 与 caps 的每一项）。
//
// 宽窄只看内置 base（rank(d.root())）：自定义档位之间互不可比，看 items 也比不出次序，
// 所以这一条对「自定义上限档位」不构成构建期约束——运行时仍逐层判、取最严（capDefs）。
// 不改这个口径：mode 一直如此，改了会破坏现有自定义档位的定义（MN-53 复审 I2）。
func checkDefault(reg *Registry, def string, caps []string) error {
	if def == "" {
		return nil
	}
	d, ok := reg.Get(Mode(def))
	if !ok {
		return fmt.Errorf("permission: [use.permission] default 档位 %q 不存在", def)
	}
	for _, cap := range caps {
		if cap == "" {
			continue
		}
		c, ok := reg.Get(Mode(cap))
		if !ok {
			c = builtinDef(ReadOnly)
		}
		if rank(d.root()) > rank(c.root()) {
			return fmt.Errorf("permission: [use.permission] default %q 宽于上限 %q", def, cap)
		}
	}
	return nil
}

// PluginConfig permission 插件配置（命令行 -mode / -yes / -sandbox 经插件配置覆盖传入）。
type PluginConfig struct {
	ForceMode string `cfg:"force_mode" title:"强制档位" description:"覆盖配置文件与会话记录：read-only / ask / workspace / full 或自定义档位名"`
	Sandbox   string `cfg:"sandbox" title:"固定沙箱" description:"固定 shell 沙箱：read-only / workspace-write / danger-full-access（缺省随档位）"`
}

type plug struct{}

func init() { component.Register("permission", func() component.Component { return &plug{} }) }

func (*plug) Meta() component.Meta {
	return component.Meta{Name: "permission", Version: "0.1.0", Description: "Permission modes: allow, ask or deny tool calls by mode and rules", Default: true, Config: &PluginConfig{},
		Requires: []string{assemble.ServiceDB, component.KeyUserConfig.Maybe(), "?" + ServiceBuiltins}, Provides: []string{Service}}
}

func (*plug) Setup(cx *component.Registrar) error {
	cfg, _ := cx.Config().(*PluginConfig)
	if cfg == nil {
		cfg = &PluginConfig{}
	}
	root := "" // 「目录内」按每次调用的会话工作目录判定（Authorizer 从 callctx 取，docs/89 §3.6）
	store, err := component.Use[assemble.DBHandle](cx, assemble.ServiceDB)
	if err != nil {
		return err
	}
	ucfg, hasUser, err := configFromUser(cx)
	if err != nil {
		return err
	}
	builtins, _, err := component.UseOptional[fs.FS](cx, ServiceBuiltins)
	if err != nil {
		return err
	}
	s, err := open(root, ucfg, cfg.ForceMode, cfg.Sandbox, store.DB, builtins)
	if err != nil {
		return err
	}
	// 产品编辑档位（写 <home>/modes 与 permissions.toml）：只有注入了用户层配置来源时才可写——写进去的下次启动才会被读到。
	if hasUser {
		s.UserHome = userHome()
	}
	// 应用 home 恒受保护（会话库、密钥、配置、记忆），与是否可编辑档位无关（Mortise docs/63 W-6）。
	if h := userHome(); h != "" {
		s.Protected = []string{h}
	}
	if cfg.ForceMode != "" {
		s.Pinned = "启动参数强制了档位 " + cfg.ForceMode
	}
	if err := cx.AgentConfig(&UseConfig{}); err != nil {
		return err
	}
	component.RegisterAt(cx, assemble.PermItems, ItemSandbox, SandboxItem())
	component.RegisterAt(cx, assemble.SessionInit, "permission", assemble.InitEntry{Order: 10,
		Func: func(sc *assemble.SessionCx) error {
			// §9.5：与参数无关地必然 deny 的工具不进模型工具列表（每次构造工具列表时按当前档位求值）。
			hub, id := sc.Hub, sc.ID
			s.SetItems(hub.Items())
			s.SetItemTools(itemTools(hub))
			s.SetLookup(func(n string) []toolhub.Item {
				t, ok := hub.Get(n)
				if !ok {
					return nil
				}
				return hub.ItemsOf(t)
			})
			// 权限项的 Same 只许一跳（指向的项自己不能再有 Same）。
			if err := CheckItems(hub.Items()); err != nil {
				return err
			}
			// 只在新建顶层会话时应用缺省档位。捕获本次装配的选择，不从按 ID 缓存的状态推断。
			// 恢复旧会话不依赖定义里的缺省模板是否仍存在。
			var initial *ModeDef
			if id == Top(id) {
				selected := s.defaultMode()
				var dm string
				var caps []string
				if sc.Def != nil {
					dm, _ = sc.Def.Use["permission"]["default"].(string)
					cm, cc := capOf(sc.Def.Use["permission"])
					caps = append([]string{cm}, cc...)
					if dm != "" && s.Pinned == "" {
						selected = Mode(dm)
					}
				}
				if sc.Agent.Store == nil {
					return fmt.Errorf("permission: 缺少会话存储，无法核实档位")
				}
				exists, err := sc.Agent.Store.Exists(context.Background(), id)
				if err != nil {
					return err
				}
				if !exists {
					if err := checkDefault(s.reg(), dm, caps); err != nil {
						return err
					}
					// SpecsFor 在首写之前构造模型工具集。初始可见性用同一次选择，不作为执行凭证。
					initial, _ = s.reg().Get(selected)
				}
				previous := sc.Agent.InitHeader
				sc.Agent.InitHeader = func(core *session.Core) error {
					if previous != nil {
						if err := previous(core); err != nil {
							return err
						}
					}
					if err := checkDefault(s.reg(), dm, caps); err != nil {
						return err
					}
					if _, ok := s.reg().Get(selected); !ok {
						return fmt.Errorf("permission: 新会话档位 %q 不存在", selected)
					}
					return core.SetExt(ExtMode, string(selected))
				}
			}
			// [use.permission]（08 8.3）：定义给的权限上限档位，会话打开后由框架算好放进 Ctx。
			// 没写时不加限制；写了但档位不存在时按 read-only 处理（不因笔误放开）。
			// 会话打开后读算好的 use_config（含租户 / 用户层）；构造工具列表时会话还没打开，
			// 先按定义里写的值（同一来源的第一层）。
			lookup := func(mode string) *ModeDef {
				if mode == "" {
					return nil
				}
				d, ok := s.reg().Get(Mode(mode))
				if !ok {
					return builtinDef(ReadOnly) // 配置了却找不到：按最严处理，不放开
				}
				return d
			}
			// capDefs 本会话的全部上限档位：自己定义的 [use.permission]（会话之间不继承，子会话限制由产品给的配置表达）。
			// mode 与 caps 的每一项都是一层（MN-53）：互不可比的自定义档位压不成一个档位串，逐层判、取最严。
			capDefs := func() []*ModeDef {
				// 冻结层读原始值（capOf）：不走 JSON 解码，避免类型写错时 caps 被静默丢掉。
				var frozenMode string
				var frozenCaps []string
				if sc.Ctx != nil {
					if raw, ok := sc.Ctx.Use("permission"); ok { // 会话算好的（冻结）
						frozenMode, frozenCaps = capOf(raw)
					}
				}
				var defMode string
				var defCaps []string
				if sc.Def != nil {
					// 定义当前的 [use.permission] 也作为一层（Mortise docs/63 F1）：没装重解能力时上面只有冻结值，
					// 定义后来收紧了老会话也要跟着收紧；定义放宽时冻结值仍在，老会话不放宽。
					defMode, defCaps = capOf(sc.Def.Use["permission"])
				}
				var out []*ModeDef
				for _, name := range capLayerNames(UseConfig{Mode: frozenMode, Caps: frozenCaps}, defMode, defCaps) {
					if d := lookup(name); d != nil { // 不存在的档位按 read-only（lookup），不因笔误放开
						out = append(out, d)
					}
				}
				return out
			}
			if err := hub.SetVisible(func(n string) bool {
				t, ok := hub.Get(n)
				if !ok {
					return true
				}
				items := hub.ItemsOf(t)
				for _, d := range capDefs() {
					if !Visible(d, t, items) {
						return false
					}
				}
				if initial != nil && sc.Agent.Committed().Header.Version == 0 {
					return Visible(initial, t, items)
				}
				return Visible(s.Def(id), t, items)
			}); err != nil {
				return err
			}
			policy := func(sid string) Policy {
				p := s.Policy(sid)
				// 上限档位串成链：每一层都判一次，取最严（见 Policy.Decide）。
				caps := capDefs()
				for i := len(caps) - 1; i >= 0; i-- {
					d := caps[i]
					p.Cap = &Policy{Mode: d.ID, Def: d, Rules: p.Rules, Root: p.Root, Sandbox: p.Sandbox, Cap: p.Cap, Protected: p.Protected}
				}
				return p
			}
			// 04 4.3.1：判定从「Authorizes 层」改成 Hub 的 Authorizer（决策服务）。
			hub.AddAuthorizer(s.checkedAuthorizer(policy))
			return nil
		}})
	return cx.Provide("permission", s)
}

// 排队、后台唤醒和已批准调用也经过这里。查会话头和判定期间不持刷新锁，
// 若期间发生换代或另一次核实失败，不能用跨版本的档位和上限放行。
func (s *Sessions) checkedAuthorizer(policy func(string) Policy) toolhub.Authorizer {
	guard := Authorizer(policy)
	return toolhub.AuthorizerFunc(func(ctx context.Context, cx *toolhub.Cx, args json.RawMessage) (toolhub.Decision, error) {
		generation, err := s.reload()
		if err != nil {
			return toolhub.Decision{Action: toolhub.DecisionDeny, Reason: "权限模板无法核实"}, nil
		}
		d, err := guard.Authorize(ctx, cx, args)
		if err != nil || d.Action != toolhub.DecisionAllow {
			return d, err // 需要确认的调用获批后会重新授权。
		}
		// 外部编辑不一定触发 Reload。放行前再核实原文，并排除期间变更后又恢复的情况。
		if current, err := s.reload(); err != nil || current != generation {
			return toolhub.Decision{Action: toolhub.DecisionDeny, Reason: "授权期间权限模板发生变化或无法核实"}, nil
		}
		return d, nil
	})
}

func (*plug) Start(*component.Scope) error { return nil }

// configFromUser 从用户层配置来源取 permissions.toml。没注入来源（嵌入场景的缺省）返回空配置与 false。
func configFromUser(cx *component.Registrar) (Config, bool, error) {
	src, ok, err := component.GetOptional(cx, component.KeyUserConfig)
	if err != nil || !ok {
		return Config{}, false, err
	}
	files, err := src.Load(context.Background())
	if err != nil {
		return Config{}, true, err
	}
	var c Config
	if err := component.DecodeValue(files.File("permissions"), &c); err != nil {
		return Config{}, true, fmt.Errorf("permission: %s: %w", files.Where, err)
	}
	if err := checkConfig(c, files.Where); err != nil {
		return Config{}, true, err
	}
	return c, true, nil
}

// userHome 用户全局目录：应用的用户级目录（appid.Home）；取不到返回空。
func userHome() string { return appid.Home() }

// ModeDirs 自定义档位目录：只有用户级 <home>/modes（宿主可经 appid.SetUserPaths 改位置）。
// 不读工作目录里的档位（docs/89 K1）。
func ModeDirs() []string {
	if d := appid.UserPathIn(userHome(), appid.DirModes); d != "" {
		return []string{d}
	}
	return nil
}

// open 用用户层配置建会话状态：读档位注册表，套用强制档位 / 固定沙箱，
// 会话首次用到时经 db 读取其 Ext 里的档位与会话规则（db 返回 nil 时不读）。
// 配置从哪来由调用方决定：Setup 从配置层取，测试直接读文件。
func open(root string, cfg Config, force, fixedSandbox string, db func() store.Store, builtins fs.FS) (*Sessions, error) {
	rules, err := cfg.Parsed()
	if err != nil {
		return nil, err
	}
	reg, err := NewRegistryFS(builtins, ModeDirs()...)
	if err != nil {
		return nil, err
	}
	def := Default
	if cfg.Mode != "" {
		def = Mode(cfg.Mode)
		if _, ok := reg.Get(def); !ok {
			return nil, fmt.Errorf("permission: permissions.toml 的 mode %q 不存在", cfg.Mode)
		}
	}
	if force != "" {
		def = Mode(force)
		if _, ok := reg.Get(def); !ok {
			return nil, fmt.Errorf("permission: 没有档位 %q", force)
		}
	}
	s := &Sessions{Root: root, Rules: rules, Default: def, Reg: reg, persistent: true, force: Mode(force)}
	if fixedSandbox != "" {
		if s.Fixed, err = toolhub.ParseSandboxMode(fixedSandbox); err != nil {
			return nil, err
		}
	} // 平台有没有沙箱由沙箱插件判断（PlatformSupported / Degrade），这里不写死（审查 P1-14）
	s.Load = func(id string) (Mode, []string) {
		d := db()
		if d == nil {
			return "", nil
		}
		l, err := host.LoadHead(context.Background(), d, id)
		if err != nil || l == nil {
			return unselected, nil
		}
		ext := l.Snapshot.Header.Ext
		v, _ := ext[ExtMode].(string)
		if v == "" {
			return unselected, nil
		}
		// 不把失效模板当作没选过；实际执行时再查注册表。
		m := Mode(v)
		var raw []string
		switch v := ext[ExtRules].(type) {
		case []any:
			for _, x := range v {
				if s, ok := x.(string); ok {
					raw = append(raw, s)
				}
			}
		case []string:
			raw = v
		}
		return m, raw
	}
	return s, nil
}
