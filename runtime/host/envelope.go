package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/mail"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
)

// ErrSessionNotFound 会话地址只投不建（13 13.3：查不到就拒绝，不自动新建）。
var ErrSessionNotFound = errors.New("host: 会话不存在")

// ErrTooManyHops 信封跳数超过上限（08 D4：跳数超限截断回错）。
var ErrTooManyHops = errors.New("host: 信封跳数超过上限")

// ErrNotAllowed 发送方不在目标会话的联系名单里（08 D4）。
var ErrNotAllowed = errors.New("host: 发送方不在联系名单里")

// MaxHop 单封信封允许的最大跳数（08 8.4 缺省；租户可调小，见 Host.MaxHop）。
const MaxHop = 8

// maxHop 本宿主生效的跳数上限：Host.MaxHop > 0 时用它，否则用内核缺省。
func (h *Host) maxHop() int {
	if h.MaxHop > 0 {
		return h.MaxHop
	}
	return MaxHop
}

// Deliver 投递一封来自入口（人 / 应用 / 组件）的信封（13 13.3）：session: 只查不建；
// human: 发布给界面；其余地址类型交给登记的地址解析方（AddressResolver）。
//
// 内核字段一律由内核写（09 9.6 D2，调用方传入的值忽略）：hop 从 0 起算，trace 新分配，
// origin 只能降不能升（组件发来的最高是 agent）。
// 会话之间的转发（发件箱）保留链上已有的内核字段，见 deliverQueued。
//
// 返回前信封已落 inbox（幂等：同 id 只算一次）；回合中到达的 wake 会在下一次调模型前合并插入。
func (h *Host) Deliver(ctx context.Context, env mail.Envelope) error {
	env.Hop, env.Trace = 0, ""
	if env.From.Kind == mail.AddrComponent && env.Origin != mail.OriginExternal {
		env.Origin = mail.OriginAgent // 组件不能自称 human
	}
	return h.deliver(ctx, env)
}

// DeliverRemote 入站远端信封的投递入口（T6a，08 8.3 / 8.5）。
//
// 与 Deliver（本机入口）的区别：跨机器来的信封是触发链上的一环，hop 必须**沿链保留**
// （Deliver 会把它清成 0，远端就能借此绕过跳数上限）。这里只做安全归一：
//   - from 不能是 human（远端不能冒充本地已鉴权用户）；
//   - origin 强制 external（跨机器内容一律不可信，不能被对端声明成可信）；
//   - from=component 降级：远端不能声称自己是本地组件（否则 guardContact 对 component 无条件放行），
//     把对端声称的身份记进 Via，From 归一成 component:remote；
//   - hop 保留并加一（由 deliver 统一加）。
func (h *Host) DeliverRemote(ctx context.Context, env mail.Envelope) error {
	if env.From.Kind == mail.AddrHuman {
		return fmt.Errorf("%w: 远端不能用 human 身份投递", ErrNotAllowed)
	}
	env.Origin = mail.OriginExternal
	if env.From.Kind == mail.AddrComponent {
		// 对端声称的组件身份只作转发方记录，不当作本机组件（联系名单不认）。
		if env.Via == "" {
			env.Via = env.From.ID
		}
		env.From = mail.Address{Kind: mail.AddrComponent, ID: "remote"}
	}
	if env.Trace == "" {
		env.Trace = mail.NewID()
	}
	return h.deliver(ctx, env)
}

// deliverQueued 派发会话发件箱里的信封：内核字段是发送会话的回合在提交时写好的，
// 沿链保留，只在这里继续加跳数。
//
// 内核字段的写入点是 agent.Agent.Outbound（runtime/agent/hostapi.go）：它按本回合的
// TurnOrigin 盖 hop，按当前 TraceID 盖 trace，然后入发件箱。
// 这里只补负跳数归零，不重算——重算会把发送方的跳数与 trace 抹掉。
func (h *Host) deliverQueued(ctx context.Context, env mail.Envelope) error {
	if env.Hop < 0 {
		env.Hop = 0
	}
	return h.deliver(ctx, env)
}

func (h *Host) deliver(ctx context.Context, env mail.Envelope) error {
	if !h.enter() {
		return ErrClosed
	}
	defer h.workers.Done()
	if err := env.Normalize(); err != nil {
		return err
	}
	// 投递中间件链（04 4.3 Deliver 点位）：中间件在最外层，可改写信封或短路。
	// 守卫仍在最内层（deliverSession 里），中间件改写后的信封照样过守卫（08）。
	if h.DeliverChain != nil {
		req := component.DeliverReq{Envelope: &env, SessionID: env.To.ID, FromRemote: isRemoteOrigin(env)}
		resp, err := h.DeliverChain(ctx, req)
		if err != nil {
			return err
		}
		if !resp.Delivered {
			if h.tracksEnvelope(env) {
				return fmt.Errorf("%w: 投递中间件未接受本次输入", ErrNotAllowed)
			}
			return nil // 被中间件拦下：不算错误
		}
		return nil // 内核投递已由链的最内层（deliverCore）完成
	}
	// 没有中间件：直接走内核投递（跳数、地址分派、守卫都在 deliverCore 里）。
	return h.deliverCore(ctx, env)
}

// DeliverKernel 投递链的最内层（04 4.3）：真正的内核投递——跳数、地址分派、守卫都在这里。
// 装配层用它组链：chain := asm.DeliverChain(h.DeliverKernel())。
func (h *Host) DeliverKernel() func(context.Context, component.DeliverReq) (component.DeliverResp, error) {
	return func(ctx context.Context, req component.DeliverReq) (component.DeliverResp, error) {
		if err := h.deliverCore(ctx, *req.Envelope); err != nil {
			return component.DeliverResp{}, err
		}
		return component.DeliverResp{Delivered: true}, nil
	}
}

// SetDeliverChain 装投递中间件链（04 4.3）。chain 由装配层用 asm.DeliverChain(h.DeliverKernel()) 组。
func (h *Host) SetDeliverChain(chain func(context.Context, component.DeliverReq) (component.DeliverResp, error)) {
	h.DeliverChain = chain
}

// deliverCore 内核投递：跳数、地址分派、守卫。中间件链的最内层调它。
func (h *Host) deliverCore(ctx context.Context, env mail.Envelope) error {
	if env.Trace == "" {
		env.Trace = mail.NewID()
	}
	env.Hop++
	if limit := h.maxHop(); env.Hop > limit {
		h.guardDenied(env, env.To.ID, "hop")
		return fmt.Errorf("%w: %d > %d", ErrTooManyHops, env.Hop, limit)
	}
	switch env.To.Kind {
	case mail.AddrSession:
		return h.deliverSession(ctx, env)
	case mail.AddrHuman:
		return h.deliverHuman(ctx, env)
	case mail.AddrComponent:
		return fmt.Errorf("%w：%s", ErrUnsupportedAddr, env.To.String())
	default:
		return h.deliverResolved(ctx, env)
	}
}

// AddressResolver 地址解析钩子（Mortise docs/89 §1.5、§3.2）：内核只认 session:、human:、component:，
// 其余地址类型交给产品登记的解析方。返回值有三种：
//   - sessionID 非空、newDef 为空：投到这个已有会话（不存在报 ErrSessionNotFound）；
//   - newDef 非空：会话 sessionID（空 = 内核生成 ag-<随机>）不存在时按定义 newDef 新建（配置经 sessioncfg.Resolver），
//     再投进去。新会话的创建者是发信的 human（其余来源为空），会话键是 env.Key；
//   - 都为空且没有错误：解析方已自行处理（如转发到别的机器），内核不再投递。
//
// 新建时遇到 store.ErrConflict（另一路同时建了同一个会话）内核会再调一次解析方，让它查回那个会话。
// 跳数在调用解析方之前已经检查过；解析方要新建特别的会话（如固定创建者）时自己调 Host.CreateWith，再返回会话 id。
type AddressResolver func(ctx context.Context, addr mail.Address, env mail.Envelope) (sessionID string, newDef string, err error)

// RegisterAddress 登记一种地址类型的解析方（装配期调用）。session / human / component 是内核地址，不能登记。
func (h *Host) RegisterAddress(kind string, r AddressResolver) error {
	switch kind {
	case "", mail.AddrSession, mail.AddrHuman, mail.AddrComponent:
		return fmt.Errorf("host: %q 是内核地址，不能登记解析方", kind)
	}
	if r == nil {
		return errors.New("host: 地址解析方为空")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.addrs == nil {
		h.addrs = map[string]AddressResolver{}
	}
	if _, dup := h.addrs[kind]; dup {
		return fmt.Errorf("host: 地址类型 %q 已登记", kind)
	}
	h.addrs[kind] = r
	return nil
}

func (h *Host) addressResolver(kind string) AddressResolver {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.addrs[kind]
}

// deliverResolved 投给产品登记的地址类型：问解析方要会话，要求新建时按定义建好再投。
func (h *Host) deliverResolved(ctx context.Context, env mail.Envelope) error {
	r := h.addressResolver(env.To.Kind)
	if r == nil {
		return fmt.Errorf("%w：%s", ErrUnsupportedAddr, env.To.String())
	}
	for attempt := 0; ; attempt++ {
		id, def, err := r(ctx, env.To, env)
		if err != nil {
			return err
		}
		if id == "" && def == "" {
			return nil // 解析方已自行处理
		}
		if def == "" {
			env.To = mail.Address{Kind: mail.AddrSession, ID: id}
			return h.deliverSession(ctx, env)
		}
		if id == "" {
			id = "ag-" + NewItemID()
		}
		// 确定 id 的会话已建好（发件箱至少一次投递的重投）：直接投，inbox 按信封 id 幂等。
		if l, err := h.deliveryHead(ctx, id); err == nil {
			if l.Meta.AgentID != def {
				return fmt.Errorf("host: 会话 %s 已存在且不是 %s 的会话", id, def)
			}
			env.To = mail.Address{Kind: mail.AddrSession, ID: id}
			return h.deliverSession(ctx, env)
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		creator := ""
		if env.From.Kind == mail.AddrHuman {
			creator = env.From.ID
		}
		probe := env
		_, err = h.CreateWith(ctx, CreateOptions{ID: id, Def: def, Creator: creator, Key: env.Key, Envelope: &probe})
		if errors.Is(err, store.ErrConflict) && attempt == 0 {
			continue // 并发同建：再解析一次，查回另一路建好的会话
		}
		if err != nil {
			return err
		}
		env.To = mail.Address{Kind: mail.AddrSession, ID: id}
		return h.deliverSession(ctx, env)
	}
}

// CreateOptions 按定义新建一个会话（CreateWith）。
type CreateOptions struct {
	ID      string // 必填
	Def     string // 定义名（配置经 sessioncfg.Resolver）；空 = 无定义会话
	Creator string // 创建者（人）；空 = 不限本机 human 投递
	Key     string // 会话键；空 = 不带
	BizMeta json.RawMessage
	// Workdir 新会话的工作目录（docs/89 §3.3，create 不继承：调用方显式给）；空 = 无目录会话。
	Workdir string
	// Envelope 非空时，建会话前按这封信（收件人改成新会话）过会话打开守卫、投递守卫与联系检查，被拒不留下空会话。
	Envelope *mail.Envelope
}

// CreateWith 按 o 新建会话并打开（不投信）。会话已存在返回 store.ErrConflict。
func (h *Host) CreateWith(ctx context.Context, o CreateOptions) (Handle, error) {
	if o.ID == "" {
		return Handle{}, errors.New("host: CreateWith 缺会话 id")
	}
	if !h.enter() {
		return Handle{}, ErrClosed
	}
	defer h.workers.Done()
	if err := h.checkDestination(ctx, o.ID); err != nil {
		return Handle{}, err
	}
	meta := store.SessionMeta{ID: o.ID, AgentID: o.Def, Creator: o.Creator, SessionKey: o.Key,
		Meta: o.BizMeta, Workdir: o.Workdir}

	if o.Envelope != nil {
		env := *o.Envelope
		if v, why := h.evalGuard(ctx, component.GuardRequest{Point: component.GuardSessionOpen, Envelope: &env, Agent: o.Def}); v == component.Deny {
			h.guardDenied(env, "", why, "agent", o.Def)
			return Handle{}, fmt.Errorf("%w: %s", ErrNotAllowed, why)
		}
		env.To = mail.Address{Kind: mail.AddrSession, ID: o.ID}
		verdict, reason := h.evalGuard(ctx, component.GuardRequest{Point: component.GuardDeliver, Envelope: &env})
		if verdict == component.Deny {
			h.guardDenied(env, "", reason)
			return Handle{}, fmt.Errorf("%w: %s", ErrNotAllowed, reason)
		}
		if err := guardContact(env, meta, verdict == component.Allow); err != nil {
			h.guardDenied(env, "", err.Error())
			return Handle{}, err
		}
	}
	return h.openSession(ctx, openRequest{meta: meta, mode: createOnly, factory: h.New})
}

// DeliverText 以本机用户身份给会话投一条文本。
func (h *Host) DeliverText(ctx context.Context, sessionID, from, text string) error {
	return h.Deliver(ctx, mail.Envelope{
		From:   mail.Address{Kind: mail.AddrHuman, ID: from},
		To:     mail.Address{Kind: mail.AddrSession, ID: sessionID},
		Kind:   mail.KindRequest,
		Origin: mail.OriginHuman,
		Body:   text,
	})
}

func (h *Host) deliveryHead(ctx context.Context, id string) (*store.Loaded, error) {
	_, release, err := h.reserveOpen(ctx, id)
	if err != nil {
		return nil, err
	}
	if release != nil {
		defer release()
	}
	return h.head(ctx, id)
}

func (h *Host) tracksEnvelope(env mail.Envelope) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.inputs[inputKey{env.To.ID, env.ID}] != nil
}

var errInputSuspended = fmt.Errorf("%w: 会话挂起，恢复后再发送", ErrNotAllowed)

func (a *actor) rejectSuspendedInputs(ctx context.Context) error {
	a.h.mu.Lock()
	var ids []string
	for key, input := range a.h.inputs {
		if key.sessionID == a.id && !input.ended {
			ids = append(ids, key.itemID)
		}
	}
	a.h.mu.Unlock()
	pending := ids[:0]
	for _, id := range ids {
		queued, err := a.h.DB.InInbox(ctx, a.id, id)
		if err != nil {
			return err
		}
		if queued {
			pending = append(pending, id)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	if err := a.ag.CommitRun(ctx, store.StatusSuspended, pending...); err != nil {
		return err
	}
	a.finishPendingInputs(pending, errInputSuspended)
	return nil
}

func (h *Host) deliverSession(ctx context.Context, env mail.Envelope) error {
	id := env.To.ID
	// 只读会话行一次（审查 P1-34：原先 Exists + SessionStatus + 整份日志 Load 共 3 次往返，投递成本随日志长度增长；
	// 已删除的会话 Load 本来就查不到，原先的 "deleted" 分支走不到）。
	l, err := h.deliveryHead(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: %s", ErrSessionNotFound, id)
	}
	if err != nil {
		return err
	}
	// 联系名单（08 D4）：默认只放开创建者本人、登记组件、以及带 corr 的回信；
	// 组件登记的 Allow 规则只能放开这条「往 session: 投递」的缺省限制（D4）。
	verdict, reason := h.evalGuard(ctx, component.GuardRequest{Point: component.GuardDeliver, Envelope: &env})
	if verdict == component.Deny {
		h.guardDenied(env, id, reason)
		return fmt.Errorf("%w: %s", ErrNotAllowed, reason)
	}
	// 会话之间的关系（父子等）归产品：要放行会话间直投，由产品登记 Deliver 判定给 Allow（docs/89 §会话关系）。
	if err := guardContact(env, l.Meta, verdict == component.Allow); err != nil {
		h.guardDenied(env, id, err.Error())
		return err
	}
	if l.RunState == store.StatusSuspended && h.tracksEnvelope(env) {
		return errInputSuspended
	}
	// 回信核对（11 回信核对）：存在、未过期、未用过、发送者 = 预期回复方，只收第一条。
	if env.Kind == mail.KindReply {
		if _, err := h.DB.ClaimCorr(ctx, env.Corr, id, env.From.String()); err != nil {
			h.guardDenied(env, id, "corr", "corr", env.Corr)
			return fmt.Errorf("%w: corr %s", err, env.Corr)
		}
		// 人工确认的回答：交给挂起的工具确认，不当作普通消息入信箱（11 11.2）。
		if h.resolveHuman(env.Corr, env.Body) {
			h.publish(id, "human.answered", map[string]any{"corr": env.Corr, "from": env.From.String(),
				"approve": decisionFromBody(env.Body)})
			h.recordTrace(env.Trace, id, "envelope", "human -> session:"+id+"（回信）")
			return nil
		}
	}
	if env.Kind == mail.KindControl || env.Mode == mail.ModeControl {
		return h.control(ctx, id, env)
	}
	kind := store.InboxInput
	switch env.Mode {
	case mail.ModeContext:
		kind = store.InboxContext
	case mail.ModeNotice:
		kind = store.InboxNotice
	}
	body, _ := json.Marshal(session.Content{session.NewTextPart(env.Body)})
	eb, _ := json.Marshal(env)
	trust := "trusted"
	if !env.Origin.Trusted() {
		trust = "untrusted"
	}
	fresh, err := h.DB.Admit(ctx, id, store.InboxItem{ItemID: env.ID, Kind: kind,
		Input: string(body), Trust: trust, Envelope: string(eb)})
	if err != nil {
		return err
	}
	if !fresh {
		return nil // 幂等：同 id 只投一次
	}
	h.publish(id, "mail.delivered", map[string]any{"from": env.From.String(), "kind": string(env.Kind),
		"mode": string(env.Mode), "trace": env.Trace})
	h.recordTrace(env.Trace, id, "envelope", fmt.Sprintf("%s -> %s (%s/%s)", env.From, env.To, env.Kind, env.Mode))
	// 未打开的会话（休眠或从没在本节点开过）：Open 抢租约、恢复，drainInbox 会取信。
	// context 信件不开回合（13 13.3），不为它唤醒会话：留在信箱，等下一封 wake 一起进模型（审查 P1-16）。
	if _, open := h.Get(id); !open {
		if !wakeKind(kind) {
			return nil
		}
		if _, err := h.OpenExisting(ctx, id); err != nil {
			return err
		}
		return nil
	}
	if a, ok := h.getActor(id); ok {
		a.mailDirty.Store(true) // 回合中的步边界据此去读信箱（P1-36）
		select {
		case a.in <- Command{Kind: Deliver}:
		default: // 队列满：actor 处理完手上命令后会自己 drainInbox
		}
	}
	return nil
}

// control 处理 control 信封（中断 / 关闭）：不进模型。
func (h *Host) control(ctx context.Context, id string, env mail.Envelope) error {
	cmd := strings.TrimSpace(env.Body)
	l, err := h.head(ctx, id)
	if err != nil {
		return err
	}
	if env.Origin == mail.OriginExternal { // 外部来源不能发 control（08 联系名单：外部一律降权，不能控制会话）
		h.guardDenied(env, id, "control_external")
		return fmt.Errorf("host: 外部来源 %s 不能发送 control 信封", env.From)
	}
	if !controlAllowed(env.From, l.Meta) && !h.controlByTurnTrigger(id, env.From) {
		h.guardDenied(env, id, "control")
		return fmt.Errorf("host: %s 无权发送 control 信封", env.From)
	}
	hd, open := h.Get(id)
	if !open {
		if _, err := h.OpenExisting(ctx, id); err != nil {
			return err
		}
		hd, open = h.Get(id)
		if !open {
			return ErrClosed
		}
	}
	switch cmd {
	case "interrupt", "cancel":
		if err := hd.Do(Command{Kind: Cancel}); err != nil {
			return err
		}
	case "close":
		// 入队即算投递：回合中的 Close 要等回合结束，不能让发件箱派发同步等它（P0-6）。
		if err := hd.Post(Command{Kind: Close, Text: "control"}); err != nil {
			return err
		}
	default:
		return fmt.Errorf("host: 未知 control 指令 %q（支持 interrupt / close）", cmd)
	}
	h.publish(id, "mail.delivered", map[string]any{"from": env.From.String(), "kind": "control", "mode": "control"})
	return nil
}

// controlAllowed control 信封只允许会话创建者（人）与登记组件（08 8.2 / P7）；会话之间的停止由产品经组件或 Host 命令做。
func controlAllowed(from mail.Address, meta store.SessionMeta) bool {
	switch from.Kind {
	case mail.AddrHuman:
		return meta.Creator != "" && from.ID == meta.Creator
	case mail.AddrComponent:
		return true // 组件经 Mailer 登记名单校验（T3 分片二收紧）
	default:
		return false
	}
}

// controlByTurnTrigger 本轮触发者可以中断本轮（02 2.4，T4f）：多人会话里，非创建者的触发用户
// 也能中断自己发起的那一轮。只在「本会话正有一轮在跑」时成立，且触发者是 human 或 session。
func (h *Host) controlByTurnTrigger(id string, from mail.Address) bool {
	a, ok := h.getActor(id)
	if !ok || a.ag == nil {
		return false
	}
	trig := a.ag.CurrentTurnOrigin().From
	if trig == "" {
		return false
	}
	switch from.Kind {
	case mail.AddrHuman, mail.AddrSession:
		return from.String() == trig
	}
	return false
}

// getActor 取已注册的 actor（不加锁语义：调用方只做幂等投递）。
func (h *Host) getActor(id string) (*actor, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	a, ok := h.actors[id]
	return a, ok
}

// parseEnvelope 解析 inbox 项里的信封；空/损坏返回 false（按旧格式处理）。
func parseEnvelope(it store.InboxItem) (mail.Envelope, bool) {
	if it.Envelope == "" {
		return mail.Envelope{}, false
	}
	var e mail.Envelope
	if err := json.Unmarshal([]byte(it.Envelope), &e); err != nil {
		return mail.Envelope{}, false
	}
	return e, true
}

// itemSubject 信封的合并主体（发送方）；非信封项返回空。
func itemSubject(it store.InboxItem) string {
	if e, ok := parseEnvelope(it); ok {
		return e.Subject()
	}
	return ""
}

// wakeKind 这类信件是否需要会话醒着处理：input 开回合、notice 进状态更新；
// context（背景）与旧格式 note（补报）只跟随下一条 input，单独存在时不唤醒、不阻止休眠。
func wakeKind(kind string) bool {
	return kind == store.InboxInput || kind == store.InboxNotice || kind == store.InboxQueued
}

// wakeable 信箱里是否有需要会话醒着处理的信件（休眠、扫描唤醒、投递唤醒共用，审查 P1-16：
// 原先只要信箱非空就不睡，只有背景信件的会话永远常驻内存；背景信件还会唤醒休眠会话）。
func wakeable(items []store.InboxItem) bool {
	for _, it := range items {
		if wakeKind(it.Kind) {
			return true
		}
	}
	return false
}

// collectInboxBatch 从 inbox 里取一批要合并成一条消息的项（13 13.3 合并规则）：
// 找第一个待处理的 input，把它之前的同权限主体 context 与旧格式 note 一起带上。
// 没有 input（只有背景/通知）返回 nil，等下一次 wake。
func collectInboxBatch(items []store.InboxItem, skip map[string]bool) []store.InboxItem {
	idx := -1
	for i := range items {
		if skip[items[i].ItemID] {
			continue
		}
		if items[i].Kind == store.InboxInput {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	subj := itemSubject(items[idx])
	var out []store.InboxItem
	for i := 0; i <= idx; i++ {
		it := items[i]
		if skip[it.ItemID] {
			continue
		}
		switch it.Kind {
		case store.InboxInput, store.InboxNote:
			out = append(out, it)
		case store.InboxContext:
			if subj != "" && itemSubject(it) == subj {
				out = append(out, it)
			}
		}
	}
	// 13 13.3：同一权限主体的 wake 合并成一条用户消息；不同主体分轮。
	// 第一个 input 之后，继续并入同主体的 input / context，遇到不同主体的 input 即停
	// （不同主体按到达顺序分轮，不能越序）。旧格式（无信封）不合并，保持逐条处理。
	for i := idx + 1; subj != "" && i < len(items); i++ {
		it := items[i]
		if skip[it.ItemID] {
			continue
		}
		s := itemSubject(it)
		if s == subj && (it.Kind == store.InboxInput || it.Kind == store.InboxContext) {
			out = append(out, it)
			continue
		}
		if s != subj && it.Kind == store.InboxInput {
			break
		}
	}
	return out
}

// renderBatch 把一批 inbox 项变成一条用户消息内容（按 13 的 <msg> 格式），
// 并返回这批里第一封信封（用于 meta 的 from / origin）与是否不可信。
func renderBatch(items []store.InboxItem) (session.Content, mail.Envelope, bool) {
	content, env, untrusted, _ := renderBatchWithTrace(items)
	return content, env, untrusted
}

// renderBatchWithTrace 同 renderBatch，另外返回本批输入带的 trace：
// 信封路径取信封自己的 trace；非信封输入（Send / Note）取 inbox 项的 Trace（16 篇 L17）。
// 取第一个非空值——同一批里的输入属于同一条触发链，谁带的都一样。
func renderBatchWithTrace(items []store.InboxItem) (session.Content, mail.Envelope, bool, string) {
	var content session.Content
	var first mail.Envelope
	hasEnv, untrusted := false, false
	trace := ""
	for _, it := range items {
		if trace == "" {
			trace = it.Trace
		}
		if e, ok := parseEnvelope(it); ok {
			content = append(content, session.NewTextPart(mail.Render([]mail.Envelope{e})))
			if !hasEnv {
				first, hasEnv = e, true
			}
			if !e.Origin.Trusted() {
				untrusted = true
			}
			continue
		}
		var c session.Content
		if json.Unmarshal([]byte(it.Input), &c) != nil {
			continue
		}
		if it.Kind == store.InboxNote {
			c = append(session.Content{session.NewTextPart("[补报] ")}, c...)
		}
		content = append(content, c...)
		if it.Trust == "untrusted" {
			untrusted = true
		}
	}
	return content, first, untrusted, trace
}

// envelopeMeta 按信封填条目 meta（source / from / trust）。
func envelopeMeta(e mail.Envelope, untrusted bool) map[string]any {
	m := map[string]any{session.MetaSource: "user", session.MetaTrust: "trusted"}
	if e.From.Kind != "" {
		m[session.MetaFrom] = e.From.ID
		switch e.From.Kind {
		case mail.AddrHuman:
		case mail.AddrComponent:
			m[session.MetaSource] = "component"
		case mail.AddrSession: // session_send 投来的消息（docs/76 C3b）：前端按来源会话显示
			m[session.MetaSource] = "session"
		default: // 产品登记的地址类型发来的信
			m[session.MetaSource] = "agent"
		}
	}
	if untrusted {
		m[session.MetaTrust] = "untrusted"
	}
	return m
}

// applyBatchSource 非信封批次（Send）按信箱项的 Source 改写条目 meta.source（Command.Source 落信箱后保留到条目）。
// 只在批次里所有非信封、非补报项的 Source 相同且非空时才改；混合来源或空保持 envelopeMeta 的 user。
func applyBatchSource(m map[string]any, env mail.Envelope, batch []store.InboxItem) {
	if env.From.Kind != "" {
		return
	}
	src := ""
	for _, it := range batch {
		if it.Envelope != "" || it.Kind == store.InboxNote {
			continue
		}
		if it.Source == "" || (src != "" && src != it.Source) {
			return
		}
		src = it.Source
	}
	if src != "" {
		m[session.MetaSource] = src
	}
}

// MetaReplies status 条目 meta：本条状态更新里来自别的会话的项 [{from, entry?, send?}]（docs/76 C3c）。
const MetaReplies = "replies"

// applyNotices 把 notice 信封转成一条 status 条目写进历史（12：notice 进状态更新），
// 并在同一个检查点里确认消费。没有 notice 返回 false。
func (a *actor) applyNotices(ctx context.Context, items []store.InboxItem) (bool, error) {
	var parts []string
	var consume []string
	var replies []any
	untrusted := false
	for _, it := range items {
		if it.Kind != store.InboxNotice {
			continue
		}
		e, ok := parseEnvelope(it)
		if !ok {
			continue
		}
		parts = append(parts, fmt.Sprintf(`<item source=%q key=%q>%s</item>`,
			mail.EscapeAttr(e.From.ID), mail.EscapeAttr(e.ID), mail.EscapeText(e.Body)))
		consume = append(consume, it.ItemID)
		// 被派会话的回投（信封 id rp-<corr>）：meta 记来源会话与条目，前端据此识别，不解析正文（docs/76 C3c）。
		if e.From.Kind == mail.AddrSession && strings.HasPrefix(e.ID, "rp-") {
			replies = append(replies, map[string]any{"from": e.From.ID, "entry": replyHeaderEntry(e.Body)})
		} else if e.From.Kind == mail.AddrSession {
			replies = append(replies, map[string]any{"from": e.From.ID, "send": true})
		}
		// 别的会话发来的 notice（被派会话的回投，docs/76 §4.3）一律按不可信背景显示，不当作用户指令。
		if !e.Origin.Trusted() || e.From.Kind == mail.AddrSession {
			untrusted = true
		}
	}
	if len(consume) == 0 {
		return false, nil
	}
	text := "<status-update>" + strings.Join(parts, "") + "</status-update>"
	m := map[string]any{session.MetaSource: "notice", session.MetaTrust: "trusted", "notice": true}
	if untrusted {
		m[session.MetaTrust] = "untrusted"
	}
	if len(replies) > 0 {
		m[MetaReplies] = replies
	}
	a.processing = inboxSet(consume)
	if err := a.ag.Core.Inject(session.KindStatus, text, m); err != nil {
		a.processing = nil
		return false, err
	}
	if err := a.ag.Commit(ctx, consume...); err != nil {
		a.processing = nil
		return false, err
	}
	a.processing = nil
	return true, nil
}

// batchHop 一批信封里最大的跳数（本回合发出的信封从它继续计数，08 8.7）。
func batchHop(items []store.InboxItem) int {
	hop := 0
	for _, it := range items {
		if e, ok := parseEnvelope(it); ok && e.Hop > hop {
			hop = e.Hop
		}
	}
	return hop
}

// isRemoteOrigin 这封信封是否来自远端（跨机器）。DeliverRemote 把远端 from 归一成 component:remote。
func isRemoteOrigin(e mail.Envelope) bool {
	return e.From.Kind == mail.AddrComponent && e.From.ID == "remote"
}

// guardContact 实现 08 D4 的联系名单第一版：创建者本人、登记组件（经 Mailer，
// from=component:<名>）以及带 corr 的回信可以投递；agent/session 直投留待联系
// 名单配置（[use.agent] contact）再接。
//
// allow 为 true 表示组件登记的 Allow 规则放开了「往 session: 投递」这条缺省
// 限制（D4）；联系名单以外的硬约束（跳数、租户、预算）不受它影响。
func guardContact(env mail.Envelope, meta store.SessionMeta, allow bool) error {
	switch env.From.Kind {
	case mail.AddrHuman:
		if meta.Creator != "" && env.From.ID != meta.Creator {
			if allow {
				return nil
			}
			return fmt.Errorf("%w: %s 不是创建者 %s", ErrNotAllowed, env.From.ID, meta.Creator)
		}
	case mail.AddrComponent:
		return nil
	default:
		// 只有回信能凭 corr 进门，而且之后必须通过 ClaimCorr 核对；request / notify 带个 corr
		// 不算授权（否则随便填一个 corr 就绕过了联系名单）。
		if env.Kind != mail.KindReply && !allow {
			return fmt.Errorf("%w: %s 直投需要回信 corr", ErrNotAllowed, env.From.Kind)
		}
	}
	return nil
}

// kickFlush 在后台派发发件箱；已有派发在跑时只记一笔，由它跑完后再派一轮
// （本次提交的外发行可能在它读表之后才落库）。
func (h *Host) kickFlush() {
	h.flushMu.Lock()
	if h.closed {
		h.flushMu.Unlock()
		return
	}
	if h.flushing {
		h.flushAgain = true
		h.flushMu.Unlock()
		return
	}
	h.flushing = true
	h.flushWG.Add(1)
	h.flushMu.Unlock()
	go func() {
		defer h.flushWG.Done()
		for {
			if _, err := h.FlushOutbox(context.Background()); err != nil {
				h.publish("", "mail.failed", map[string]any{"error": err.Error()})
			}
			h.flushMu.Lock()
			if h.closed || !h.flushAgain {
				h.flushing = false
				h.flushMu.Unlock()
				return
			}
			h.flushAgain = false
			h.flushMu.Unlock()
		}
	}()
}

// FlushOutbox 派发待外发信封（08 9.6）：检查点提交后调用。派发成功才标记已发；
// 被永久拒绝的（会话不存在/已关闭/不在联系名单/跳数超限/corr 不符）也标记，
// 避免毒消息反复重试。临时错误留在表里等下次重试。
// 同一个 Host 内串行执行（并发调用排队），同一条外发不会被两个调用同时读到并重复投递。
// 不要在 actor 协程里调用：投递 control 会同步等目标 actor 受理命令。
func (h *Host) FlushOutbox(ctx context.Context) (int, error) {
	if !h.enter() {
		return 0, ErrClosed
	}
	defer h.workers.Done()
	h.flushRun.Lock()
	defer h.flushRun.Unlock()
	// 原子认领（C6 / A9）：同进程多个派发者、多个进程共用一个库都不会投同一条；
	// 认领带期限，派发者崩溃后到期由别人接手。
	items, err := h.DB.ClaimOutbox(ctx, h.leaseHolder(), OutboxClaimLease, OutboxBatch)
	if err != nil {
		return 0, err
	}
	sent := 0
	for index, it := range items {
		var env mail.Envelope
		if err := json.Unmarshal(it.Envelope, &env); err != nil {
			_ = h.DB.DeadOutbox(ctx, it.ID, "信封无法解析："+err.Error())
			continue
		}
		err := h.deliverQueued(ctx, env)
		if errors.Is(err, ErrClosed) {
			h.mu.Lock()
			stopping := h.stopping
			h.mu.Unlock()
			if stopping {
				for _, pending := range items[index:] {
					_ = h.DB.ReleaseOutbox(context.WithoutCancel(ctx), pending.ID, h.leaseHolder())
				}
				return sent, ErrClosed
			}
		}
		switch {
		case err == nil:
			sent++
			if merr := h.DB.MarkOutbox(ctx, it.ID); merr != nil {
				return sent, merr
			}
		case permanentDeliverErr(err):
			// 永久失败（会话不存在 / 已关闭 / 不在联系名单 / 跳数超限 / corr 不符 / 信封不合法 / 地址不支持）：
			// 记死信、不再重试，免得毒消息反复占着队头。
			_ = h.DB.DeadOutbox(ctx, it.ID, err.Error())
			h.publish(it.SessionID, "mail.dead", map[string]any{"id": it.ID, "error": err.Error()})
		case it.Attempts >= OutboxMaxAttempts:
			_ = h.DB.DeadOutbox(ctx, it.ID, fmt.Sprintf("重试 %d 次仍失败：%v", it.Attempts, err))
			h.publish(it.SessionID, "mail.dead", map[string]any{"id": it.ID, "error": err.Error()})
		default: // 临时失败（如队列满）：交还，下次派发再试
			_ = h.DB.ReleaseOutbox(ctx, it.ID, h.leaseHolder())
		}
	}
	return sent, nil
}

// 发件箱派发参数（约束清单「信封与守卫」）。
const (
	OutboxBatch       = 64               // 每次认领条数
	OutboxClaimLease  = 30 * time.Second // 认领期限：派发者崩溃后多久可被别人接手
	OutboxMaxAttempts = 10               // 临时失败的最多尝试次数，用尽记死信
)

// permanentDeliverErr 投递错误是否是永久的（重试也不会成功）。
func permanentDeliverErr(err error) bool {
	return errors.Is(err, ErrSessionNotFound) || errors.Is(err, ErrClosed) ||
		errors.Is(err, ErrNotAllowed) || errors.Is(err, ErrTooManyHops) || errors.Is(err, store.ErrCorrRejected) ||
		errors.Is(err, mail.ErrInvalid) || errors.Is(err, ErrUnsupportedAddr)
}

// ErrUnsupportedAddr 投递目标的地址类型还不支持（如 component:）。
var ErrUnsupportedAddr = errors.New("host: 不支持投递到该地址")

// evalGuard 跑完该点位的全部守卫规则并合并结论（04 4.2、08 D4）：任一条 Deny 即拒绝；全部 Abstain 走内核缺省；
// Allow 只放开「往 session: 投递」的缺省限制，放不开联系名单、预算、跳数和租户边界。
// h.Guards 由装配期从组件登记取来（component.Assembly.GuardRules），装配结束后只读。
// evalGuard 跑某个点位上的判定区（04 4.3.2）。没装判定时恒 Abstain。
//
// 2026-11-12：原来走 component.EvalGuards(h.Guards, ...)，而 h.Guards 恒空（cx.Guard 生产零登记）；
// 现在判定统一走 WrapGuard 登记的判定区，装配层按点位注入。
func (h *Host) evalGuard(ctx context.Context, req component.GuardRequest) (component.Verdict, string) {
	var fn func(context.Context, component.GuardRequest) (component.Verdict, string)
	switch req.Point {
	case component.GuardDeliver:
		fn = h.GuardDeliver
	case component.GuardSessionOpen:
		fn = h.GuardSessionOpen
	}
	if fn == nil {
		return component.Abstain, ""
	}
	return fn(ctx, req)
}

// recordTrace 记一条 trace 事件（08 8.7）：记录失败不影响投递本身。渲染在 appapi.RenderTrace。
func (h *Host) recordTrace(trace, session, kind, detail string) {
	if trace == "" || h.DB == nil {
		return
	}
	_ = h.DB.RecordTrace(context.Background(), store.TraceEvent{Trace: trace, Session: session, Kind: kind, Detail: detail})
}

// guardDenied 记一次守卫拒绝：trace 事件 + guard.denied 事件（2026-11-04 审查 P2：原先这两行在本文件里抄了 9 遍）。
// extra 是成对的附加键值（如 "corr", env.Corr）。
func (h *Host) guardDenied(env mail.Envelope, session, reason string, extra ...string) {
	h.recordTrace(env.Trace, session, "guard_denied", reason)
	data := map[string]any{"from": env.From.String(), "to": env.To.String(), "reason": reason}
	for i := 0; i+1 < len(extra); i += 2 {
		data[extra[i]] = extra[i+1]
	}
	h.publish(session, "guard.denied", data)
}
