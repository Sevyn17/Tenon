package permission

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"sync"

	"github.com/BurntSushi/toml"

	"github.com/Sevyn17/tenon/runtime/appid"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// Config 权限配置文件（用户级 <home>/permissions.toml）。
//
//	mode  = "workspace"                    # 新会话缺省档位
//	ask   = ["shell(git push:*)"]
//	deny  = ["shell(rm -rf:*)", "write_file(.env)"]
type Config struct {
	Mode string `toml:"mode"`
	// Allow 恒为空：公共规则只认 deny / ask（§9.7「只能加严」），写了会在 LoadConfig 报错。
	// 字段保留是为了 LoadConfig 能检测并给用户清晰提示（allow 应写进自定义档位的 [items]）。
	// Parsed / Merge 不再处理它（2026-11-12 H2：原来那两个分支是死代码）。
	Allow []string `toml:"allow"`
	Ask   []string `toml:"ask"`
	Deny  []string `toml:"deny"`
}

// LoadConfig 读配置；文件不存在返回空配置。
func LoadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := toml.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("permission: %s: %w", path, err)
	}
	return c, checkConfig(c, path)
}

// checkConfig 公共规则只能加严（§9.7）：写 allow 报错，档位名与规则字符串必须合法。
// 文件和配置层共用这一套检查；where 是报错时指给用户看的位置。
func checkConfig(c Config, where string) error {
	if c.Mode != "" {
		if err := checkID(c.Mode); err != nil {
			return fmt.Errorf("permission: %s: %w", where, err)
		}
	}
	if len(c.Allow) > 0 {
		return fmt.Errorf("permission: %s：公共规则只认 deny / ask，allow 请写进自定义档位的 [items]（%s <基础档位> <新名>）", where, appid.Command("mode copy"))
	}
	if _, err := c.Parsed(); err != nil {
		return fmt.Errorf("permission: %s: %w", where, err)
	}
	return nil
}

// Parsed 把 allow/ask/deny 字符串转成规则。
func (c Config) Parsed() ([]Rule, error) {
	var rs []Rule
	for _, g := range []struct {
		list []string
		a    Action
	}{{c.Deny, Deny}, {c.Ask, AskUser}} {
		for _, s := range g.list {
			r, err := ParseRule(s, g.a)
			if err != nil {
				return nil, err
			}
			rs = append(rs, r)
		}
	}
	return rs, nil
}

// Ext 键：会话档位与“本次会话内都允许”的规则存进会话 Ext，重启后仍生效。
const (
	ExtMode  = "permission.mode"
	ExtRules = "permission.allow"
)

// Sessions 进程内各会话的权限状态（档位 + 会话规则）。子会话（id 含 /）跟随顶层会话。
type Sessions struct {
	Root    string
	Rules   []Rule    // 公共规则（permissions.toml）
	Default Mode      // 未设置档位的会话用它
	Reg     *Registry // 档位注册表（nil = 只有内置档位）
	// Fixed 固定沙箱（-sandbox，或平台无沙箱实现时为 danger-full-access）；空 = 按档位。
	Fixed toolhub.SandboxMode
	// Load 首次用到某会话时读取其持久状态（可空）。
	Load func(sessionID string) (Mode, []string)
	// UserHome 用户级目录（<home>/modes、<home>/permissions.toml 所在）；空 = 产品不能写用户级档位（档位编辑在产品层，Mortise docs/89 K8）。
	UserHome string
	// Protected 受保护目录（Setup 恒填应用 home，Mortise docs/63 W-6）：触及即 deny，不可覆盖。
	Protected []string
	// Pinned 非空时新会话缺省档位被固定（启动参数强制），
	// mode.setDefault 只写文件、不改当前进程的缺省档位；值是给人看的原因。
	Pinned string

	persistent bool // 插件装配使用持久头，工具执行前不信任缓存
	force      Mode // 启动参数固定的档位；与普通默认分开
	mu         sync.Mutex
	state      map[string]*sessState
	tick       uint64         // 最近使用计数（state 超过 MaxCached 时按它淘汰）
	gen        map[Mode]int   // 档位定义变化次数（Notice 用）
	items      []toolhub.Item // 权限项注册表（首个会话装配时登记，mode show / 档位标注用）
	lookup     func(tool string) []toolhub.Item
	// itemTools 权限项 → 管的工具名（首个会话装配时登记，mode.show 用）
	itemTools map[string][]string
	// defDefault 顶层会话定义的 [use.permission] default（Mortise docs/75 P1）：会话装配时登记，
	// 会话头没有档位时用它代替用户全局缺省。不随 state 淘汰（会话仍打开时不会重新装配）。
	defDefault map[string]Mode
}

// SetDefinitionDefault 登记顶层会话定义给的缺省档位（会话装配时调用，先于第一次 get）。
// 空值清除。子会话跟随顶层会话，不单独登记。
func (s *Sessions) SetDefinitionDefault(id string, m Mode) {
	id = Top(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if m == "" {
		delete(s.defDefault, id)
		return
	}
	if s.defDefault == nil {
		s.defDefault = map[string]Mode{}
	}
	s.defDefault[id] = m
}

// sessionDefault 新会话（会话头没有档位）的缺省档位：启动参数强制时用全局缺省；
// 否则定义给了 default 且仍可用就用它；再否则用户全局缺省（docs/69 回落顺序）。调用方不持锁。
func (s *Sessions) sessionDefault(id string) Mode {
	s.mu.Lock()
	m, pinned := s.defDefault[Top(id)], s.Pinned != ""
	s.mu.Unlock()
	if m == "" || pinned {
		return s.defaultMode()
	}
	if _, ok := s.reg().Get(m); !ok {
		return s.defaultMode()
	}
	return m
}

// 不可能是合法模板名；区别于无持久化装配时的空值。
const unselected Mode = "<unselected>"

type sessState struct {
	saved      Mode
	savedRules []string
	mode       Mode
	gen        int
	rules      []Rule
	raw        []string
	used       uint64
}

// MaxCached 内存里最多缓存多少个会话的权限状态。状态是会话头 Ext 的缓存（档位、会话规则都已持久化，
// Load 能读回），超过上限按最近使用淘汰最旧的四分之一（2026-11-04 审查 P2：原先只增不减）。
// 没有 Load 时状态只在内存里，不淘汰。
var MaxCached = 4096

// evict 超过上限时淘汰最近最少使用的会话。调用方持锁。
func (s *Sessions) evict() {
	if s.Load == nil || len(s.state) <= MaxCached {
		return
	}
	ids := make([]string, 0, len(s.state))
	for id := range s.state {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return s.state[ids[i]].used < s.state[ids[j]].used })
	for _, id := range ids[:len(ids)-MaxCached*3/4] {
		delete(s.state, id)
	}
}

// Top 顶层会话 id（子智能体 / 工作组成员 id 为 parent/...）。
func Top(id string) string {
	for i := 0; i < len(id); i++ {
		if id[i] == '/' {
			return id[:i]
		}
	}
	return id
}

func (s *Sessions) reg() *Registry {
	if s.Reg != nil {
		return s.Reg
	}
	return builtinReg()
}

func (s *Sessions) get(id string) *sessState { return s.lookupState(id, false) }

// 核对顶层持久头，不复用预检或上次租约的授权。读取期间缓存已换代则重读，
// 不能用迟到的查询覆盖新状态。可见集遍历仍复用缓存，不按工具数量查库。
func (s *Sessions) lookupState(id string, verify bool) *sessState {
	id = Top(id)
	for {
		s.mu.Lock()
		old := s.state[id]
		if old != nil && !(verify && s.persistent) {
			s.tick++
			old.used = s.tick
			s.mu.Unlock()
			return old
		}
		s.mu.Unlock()
		var saved Mode
		var raw []string
		if s.Load != nil {
			saved, raw = s.Load(id)
		}
		mode := saved
		if mode == "" {
			mode = s.sessionDefault(id)
		}
		s.mu.Lock()
		if s.state[id] != old {
			s.mu.Unlock()
			continue
		}
		st := old
		if st == nil || st.saved != saved || !slices.Equal(st.savedRules, raw) {
			// 只提交了会话规则，不代表待提交的切档已被取消。
			if st != nil && st.saved == saved {
				mode = st.mode
			}
			st = &sessState{mode: mode, saved: saved, savedRules: slices.Clone(raw), gen: s.gen[mode]}
			for _, r := range raw {
				if rule, err := ParseRule(r, Allow); err == nil {
					st.rules = append(st.rules, rule)
					st.raw = append(st.raw, r)
				}
			}
			if s.state == nil {
				s.state = map[string]*sessState{}
			}
			s.state[id] = st
		}
		s.tick++
		st.used = s.tick
		s.evict()
		s.mu.Unlock()
		return st
	}
}

// defaultMode 新会话的缺省档位：用户 permissions.toml 的 mode，没写用内置缺省。调用方不持锁。
func (s *Sessions) defaultMode() Mode {
	s.mu.Lock()
	m := s.Default
	s.mu.Unlock()
	if m == "" {
		return Default
	}
	return m
}

// DefaultMode 新会话的缺省档位（mode.list 的 default，客户端改进 M10）：同 defaultMode，调用方不持锁。
func (s *Sessions) DefaultMode() Mode { return s.defaultMode() }

// rank 内置档位从严到宽的次序；未知（没有内置根）按最严。
func rank(m Mode) int {
	for i, b := range Builtins {
		if b == m {
			return i
		}
	}
	return -1
}

// Registry 档位注册表。
func (s *Sessions) Registry() *Registry { return s.reg() }

// Mode 会话当前档位。
func (s *Sessions) Mode(id string) Mode { return s.Policy(id).Mode }

// Def 构造工具可见集使用缓存；实际权限判定经 Policy 重读会话头。
func (s *Sessions) Def(id string) *ModeDef { return s.policy(s.get(id)).Def }

// SetMode 切换档位（调用方负责持久化 ExtMode）。档位不存在时报错。
func (s *Sessions) SetMode(id string, m Mode) error {
	if s.force != "" && m != s.force {
		return fmt.Errorf("permission: 启动参数强制了档位 %q", s.force)
	}
	if _, ok := s.reg().Get(m); !ok {
		return fmt.Errorf("没有档位 %q", m)
	}
	st := s.lookupState(id, true)
	s.mu.Lock()
	st.mode, st.gen = m, s.gen[m]
	s.mu.Unlock()
	return nil
}

// 档位变化提示的稳定键（ModeNotice.Key，供产品翻译；Text 是英文兜底）。
const (
	NoticeModeReadFailed = "permission.mode_read_failed" // 参数 error
	NoticeModeGone       = "permission.mode_gone"        // 参数 mode
	NoticeModeUpdated    = "permission.mode_updated"     // 参数 mode
)

// ModeNotice 一条档位变化提示：Key 稳定键（空 = 无提示），Args 键的参数，Text 英文短句。
type ModeNotice struct {
	Key  string
	Args map[string]string
	Text string
}

// Notice 每回合开始调用：自定义档位文件有变化时重读，若本会话档位受影响返回一条提示（否则空）。
func (s *Sessions) Notice(id string) string { return s.NoticeOf(id).Text }

// NoticeOf 同 Notice，另带稳定键与参数。
func (s *Sessions) NoticeOf(id string) ModeNotice {
	err := s.Reload()
	st := s.get(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		return ModeNotice{Key: NoticeModeReadFailed, Args: map[string]string{"error": err.Error()},
			Text: fmt.Sprintf("[permission] failed to read mode files, keeping previous config: %v", err)}
	}
	if st.gen == s.gen[st.mode] {
		return ModeNotice{}
	}
	st.gen = s.gen[st.mode]
	args := map[string]string{"mode": string(st.mode)}
	if _, ok := s.reg().Get(st.mode); !ok {
		return ModeNotice{Key: NoticeModeGone, Args: args,
			Text: fmt.Sprintf("[permission] mode %s no longer exists; using ask from this turn", st.mode)}
	}
	return ModeNotice{Key: NoticeModeUpdated, Args: args,
		Text: fmt.Sprintf("[permission] mode %s was updated; applies from this turn", st.mode)}
}

// AllowForSession 追加一条会话规则，返回全部会话规则的字符串（供持久化 ExtRules）。
func (s *Sessions) AllowForSession(id string, r Rule) []string {
	st := s.get(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	r.Action = Allow
	for _, x := range st.raw {
		if x == r.String() {
			return append([]string(nil), st.raw...)
		}
	}
	st.rules = append(st.rules, r)
	st.raw = append(st.raw, r.String())
	return append([]string(nil), st.raw...)
}

// SessionRules 会话规则（展示用）。
func (s *Sessions) SessionRules(id string) []string {
	st := s.get(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), st.raw...)
}

// SandboxMode 实现 toolhub.SandboxPolicy：会话 shell 的沙箱模式。
func (s *Sessions) SandboxMode(id string) toolhub.SandboxMode { return s.SandboxFor(id, "shell") }

// SandboxFor 会话里某工具（shell、mcp__srv__*、hooks 等）的沙箱模式。
func (s *Sessions) SandboxFor(id, tool string) toolhub.SandboxMode {
	return s.Policy(id).SandboxOf(tool)
}

// Policy 会话策略：公共规则 + 会话规则 + 档位定义（deny/ask 规则仍优先于会话 allow）。
func (s *Sessions) Policy(id string) Policy { return s.policy(s.lookupState(id, true)) }

func (s *Sessions) policy(st *sessState) Policy {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.policyLocked(st)
}

func (s *Sessions) policyLocked(st *sessState) Policy {
	p := s.selected(st.mode, st.rules)
	// 内存刚切档时可以立即收紧，不能在落库成功前扩大授权。
	if s.persistent && st.saved != st.mode {
		previous := s.selected(st.saved, nil)
		if toolhub.SandboxWider(p.SandboxOf("shell"), previous.SandboxOf("shell")) {
			p.Sandbox = previous.SandboxOf("shell")
		}
		cap := &p.Cap
		for *cap != nil {
			cap = &(*cap).Cap
		}
		*cap = &previous
	}
	return p
}

// ModeView 只供协议展示，不作为执行授权。id 为空时只看快照；否则叠加同一持久值上的待提交切档。
// 不再查库，避免用两次读取之间发生的切档拼出错误的 committed。
func (s *Sessions) ModeView(id, saved string) Policy {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := Mode(saved)
	if m == "" {
		m = unselected
	}
	if id != "" {
		if st := s.state[Top(id)]; st != nil && st.saved == m && st.mode != m {
			return s.policyLocked(st)
		}
	}
	return s.selected(m, nil)
}

// selected 的调用方持锁。缺失或失效时保留公共限制，禁止复用会话 allow。
// 不依赖可替换的内置模板；受控操作至少逐次询问，沙箱固定只读。
func (s *Sessions) selected(m Mode, rules []Rule) Policy {
	def, valid := s.reg().Get(m)
	p := Policy{Mode: m, Def: def, Rules: slices.Clone(s.Rules), Root: s.Root, Sandbox: s.Fixed, Protected: s.Protected}
	if s.force != "" {
		forced, ok := s.reg().Get(s.force)
		if valid && ok {
			p.Mode, p.Def = s.force, forced
			// 已有会话的允许规则不能覆盖启动时强制的限制。
			rules = nil
		} else {
			valid = false
			if ok {
				p.Cap = &Policy{Mode: s.force, Def: forced, Root: s.Root}
			}
		}
	}
	if !valid && s.persistent {
		if m == unselected {
			p.Mode = Ask
		}
		p.Sandbox = toolhub.SandboxReadOnly
		p.Def = &ModeDef{ID: p.Mode, Title: "档位不可用，逐次确认", Default: toolhub.ActionAsk,
			Items: map[string]ItemSetting{ItemSandbox: {Level: string(toolhub.SandboxReadOnly)}}}
		return p
	}
	if !valid {
		p.Def = builtinDef(Ask)
	}
	p.Rules = append(p.Rules, rules...)
	return p
}

// AllowsSandbox 实现 toolhub.SandboxApprover：没有 deny / ask 规则命中，且某条带沙箱模式的 allow 规则覆盖本次申请。
func (s *Sessions) AllowsSandbox(id, tool string, args json.RawMessage, req toolhub.SandboxMode) bool {
	p := s.Policy(id)
	for _, r := range p.Rules {
		if (r.Action == Deny || r.Action == AskUser) && p.hit(r, tool, args) {
			return false
		}
	}
	return p.AllowsSandbox(tool, args, req)
}

// DefaultSandboxFor 新会话缺省档位下某工具的沙箱（进程级子进程用，如 MCP stdio 服务）。
func (s *Sessions) DefaultSandboxFor(tool string) toolhub.SandboxMode {
	if s.Fixed != "" {
		return s.Fixed
	}
	d, ok := s.reg().Get(s.defaultMode())
	if !ok {
		d = builtinDef(Ask)
	}
	_ = tool
	return d.SandboxLevel()
}

// Reload 自定义档位文件改过之后立即重读（产品的档位编辑命令写完文件后调），变化的档位标记为已更新：
// 用着它们的会话下一回合收到"配置已更新"。重读失败保留旧定义并返回错误。
func (s *Sessions) Reload() error {
	_, err := s.reload()
	return err
}

func (s *Sessions) reload() (uint64, error) {
	changed, generation, err := s.reg().refresh()
	if err != nil || len(changed) == 0 {
		return generation, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen == nil {
		s.gen = map[Mode]int{}
	}
	for _, m := range changed {
		s.gen[m]++
	}
	return generation, nil
}

// SetDefault 改当前进程里新会话的缺省档位（产品写完用户级 permissions.toml 后调）。启动参数固定了档位（Pinned）时
// 不改，返回固定原因。
func (s *Sessions) SetDefault(m Mode) (pinned string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Pinned != "" {
		return s.Pinned
	}
	s.Default = m
	return ""
}
