package host

// fork / 旁支（session-core D3，M4.5）：存储层复制完整前缀 [0, upto)，新会话自身完整、不依赖来源存活；
// 条目 id 与调用 id 统一重新分配（data-contract §6），保持全局唯一。分叉点必须是回合起点（或日志末尾），
// 来源会话须为 Idle。origin = fork（分支）/ side（旁支，多轮追问、用完即弃）。
// ForkAs 同上，但新会话的配置按另一个智能体定义重建（历史与工作目录仍来自来源）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
)

// ErrForkOpen 表示分叉数据已经持久化，但目标会话打开失败。
// 目标会话会被保留；修复底层原因后可用 Host.OpenExisting 重试。
var ErrForkOpen = errors.New("host: 分叉目标已创建但打开失败")

type forkSource struct {
	loaded *store.Loaded
	core   *session.Core
	origin string
}

// prepareFork 对 ForkIf 和 ForkAs 共用来源、游标和分叉边界校验。
func (h *Host) prepareFork(ctx context.Context, src, dst string, upto int, origin string, ifCursor *int64) (forkSource, error) {
	if origin == "" {
		origin = "fork"
	}
	if origin != "fork" && origin != "side" {
		return forkSource{}, fmt.Errorf("host: fork 的 origin 只能是 fork / side，得到 %q", origin)
	}
	if ok, err := h.DB.Exists(ctx, dst); err != nil || ok {
		if err == nil {
			err = fmt.Errorf("%w: host: 会话 %s 已存在", store.ErrConflict, dst)
		}
		return forkSource{}, err
	}
	zero := 0
	l, err := h.DB.Load(ctx, src, &zero)
	if err != nil {
		return forkSource{}, err
	}
	if ifCursor != nil && l.Cursor != *ifCursor {
		return forkSource{}, fmt.Errorf("%w: 期望 %d，当前 %d", ErrStale, *ifCursor, l.Cursor)
	}
	core, err := session.Restore(l.Snapshot)
	if err != nil {
		return forkSource{}, err
	}
	if core.Status() != session.StatusIdle {
		return forkSource{}, fmt.Errorf("%w: 来源会话 %s 有进行中的回合，不能分叉", session.ErrNotIdle, src)
	}
	logLen := l.Snapshot.Header.LogLen
	if upto > logLen {
		return forkSource{}, fmt.Errorf("%w: 分叉点 %d 超过日志长度 %d", session.ErrBadRewind, upto, logLen)
	}
	if upto >= 0 && upto < logLen {
		if err := core.Rewind(upto); err != nil {
			return forkSource{}, fmt.Errorf("host: 分叉点 %d 不是回合起点: %w", upto, err)
		}
	}
	return forkSource{loaded: l, core: core, origin: origin}, nil
}

// Fork 从 src 的 [0, upto) 分出新会话 dst；upto < 0 表示整段日志。返回新会话句柄。
func (h *Host) Fork(ctx context.Context, src, dst string, upto int, origin string) (Handle, error) {
	return h.ForkIf(ctx, src, dst, upto, origin, nil)
}

// ForkIf 同 Fork；ifCursor 非空时来源会话的当前事件游标必须等于它，否则返回 ErrStale（protocol 2 if_cursor）。
// 目标已存在返回 store.ErrConflict。
func (h *Host) ForkIf(ctx context.Context, src, dst string, upto int, origin string, ifCursor *int64) (Handle, error) {
	srcState, err := h.prepareFork(ctx, src, dst, upto, origin, ifCursor)
	if err != nil {
		return Handle{}, err
	}
	l, core, origin := srcState.loaded, srcState.core, srcState.origin
	snap := core.Snapshot()
	src0 := snap.Entries
	hdr := snap.Header
	entries, last, err := remap(src0)
	if err != nil {
		return Handle{}, err
	}
	hdr.LastEntryID = last
	hdr.PendingModelRequestID = ""
	// 来源写进业务键 fork {from, upto, kind}（docs/89 §会话关系）：内核不认关系，分叉出的会话与别的会话一样平铺。
	// 工作目录显式复制来源会话的（create 不继承）。
	bm, err := store.MergeMeta(l.Meta.Meta, map[string]any{store.MetaFork: store.ForkInfo{From: src, Upto: hdr.LogLen, Kind: origin}})
	if err != nil {
		return Handle{}, err
	}
	m := store.SessionMeta{ID: dst, AgentID: l.Meta.AgentID, Workdir: l.Meta.Workdir,
		ConfigRef: l.Meta.ConfigRef, Creator: l.Meta.Creator, Title: l.Meta.Title,
		Meta: bm, UseConfig: l.Meta.UseConfig} // 会话键不复制：分叉是新会话，键唯一
	if err := h.DB.CreateSession(ctx, m, hdr, entries); err != nil {
		return Handle{}, err
	}
	if err := h.created(ctx, dst, Origin{Kind: origin, From: src, ForkUpto: hdr.LogLen}); err != nil {
		return Handle{}, err
	}
	hd, err := h.open(ctx, dst, l.Meta.AgentID, h.New, nil)
	if err != nil {
		return Handle{}, fmt.Errorf("%w: 会话 %s 已保留，可用 OpenExisting(%q) 重试: %w", ErrForkOpen, dst, dst, err)
	}
	// session.forked 已由 CreateSession 在建会话的同一事务里写成持久事件（06 10.5 表一）。
	return hd, nil
}

// ForkAs 从 src 的 [0, upto) 分出新会话 dst，并按另一个智能体定义 def 重建新会话的配置：
// 工具清单、模型、参数、权限档位用 def 的（来源会话记的会话级权限档位与允许规则不继承）；
// 历史条目、回合号、fork 元信息与工作目录仍来自 src。约束同 Fork：来源须 Idle、目标已存在返回
// store.ErrConflict；upto < 0 表示整段日志。origin = fork（分支）/ side（旁支）。
func (h *Host) ForkAs(ctx context.Context, src, dst, def string, upto int, origin string) (Handle, error) {
	if def == "" {
		return Handle{}, errors.New("host: ForkAs 缺智能体定义名")
	}
	if h.New == nil {
		return Handle{}, errors.New("host: 没有会话构造器，不能分叉")
	}
	srcState, err := h.prepareFork(ctx, src, dst, upto, origin, nil)
	if err != nil {
		return Handle{}, err
	}
	l, core, origin := srcState.loaded, srcState.core, srcState.origin
	snap := core.Snapshot()
	hdr := snap.Header
	entries, last, err := remap(snap.Entries)
	if err != nil {
		return Handle{}, err
	}
	hdr.LastEntryID = last
	hdr.PendingModelRequestID = ""
	// 配置按 def 重建：会话行还没落库，这里构造出来的配置只用来填新会话的头部。
	ag, cfg, err := h.New(dst, def)
	if err != nil {
		return Handle{}, err
	}
	hdr.Config = cfg
	delete(hdr.Ext, extModeKey)
	delete(hdr.Ext, extRulesKey)
	bm, err := store.MergeMeta(l.Meta.Meta, map[string]any{store.MetaFork: store.ForkInfo{From: src, Upto: hdr.LogLen, Kind: origin}})
	if err != nil {
		return Handle{}, err
	}
	m := store.SessionMeta{ID: dst, AgentID: def, Workdir: l.Meta.Workdir, // 会话键不复制：分叉是新会话，键唯一
		Creator: l.Meta.Creator, Title: l.Meta.Title, Meta: bm}
	if ag.Cfg != nil {
		m.AgentID, m.ConfigRef = ag.Cfg.Name, ag.CfgRef
		if len(ag.Cfg.Use) > 0 {
			raw, err := json.Marshal(ag.Cfg.Use)
			if err != nil {
				return Handle{}, err
			}
			m.UseConfig = raw
		}
	}
	if err := h.DB.CreateSession(ctx, m, hdr, entries); err != nil {
		return Handle{}, err
	}
	if err := h.created(ctx, dst, Origin{Kind: origin, From: src, ForkUpto: hdr.LogLen}); err != nil {
		return Handle{}, err
	}
	hd, err := h.open(ctx, dst, def, h.New, func(a *agent.Agent, c *session.Config) error {
		if _, err := a.OpenAs(ctx, c, store.SessionMeta{ID: dst, Workdir: m.Workdir}); err != nil {
			return err
		}
		if a.RefreshSystem == nil {
			return nil
		}
		// 系统块按新会话的工作目录重算（构造时 Ctx 还没绑定目录）；此时 actor 还没起，改内核是安全的。
		sys, err := a.RefreshSystem()
		if err != nil {
			return err
		}
		if _, err := a.Core.SetConfig(session.ConfigPatch{System: &sys}); err != nil {
			return err
		}
		return a.Commit(ctx)
	})
	if err != nil {
		return Handle{}, fmt.Errorf("%w: 会话 %s 已保留，可用 OpenExisting(%q) 重试: %w", ErrForkOpen, dst, dst, err)
	}
	return hd, nil
}

// 会话头 Ext 里会话级权限档位与允许规则的键（同 permission.ExtMode / ExtRules）：ForkAs 不继承来源的这两个键。
const (
	extModeKey  = "permission.mode"
	extRulesKey = "permission.allow"
)

// remap 深拷贝条目并重新分配条目 id 与调用 id（结果的 call_id 同步映射）。
func remap(in []*session.Entry) ([]*session.Entry, string, error) {
	calls := map[string]string{}
	newID := func() string { u, _ := uuid.NewV7(); return u.String() }
	out := make([]*session.Entry, 0, len(in))
	last := ""
	for _, e := range in {
		b, err := json.Marshal(e)
		if err != nil {
			return nil, "", err
		}
		var c session.Entry
		if err := json.Unmarshal(b, &c); err != nil {
			return nil, "", err
		}
		c.ID = newID()
		last = c.ID
		if a := c.Item.Assistant; a != nil {
			for i := range a.ToolCalls {
				nid := newID()
				calls[a.ToolCalls[i].ID] = nid
				a.ToolCalls[i].ID = nid // wire_id 保留：回传厂商用原值
			}
		}
		if r := c.Item.ToolResult; r != nil {
			if nid, ok := calls[r.CallID]; ok {
				r.CallID = nid
			}
		}
		out = append(out, &c)
	}
	return out, last, nil
}
