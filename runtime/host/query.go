package host

// 只读查询（Mortise docs/89 §3.4）：产品层（如变更记录）按会话读工作目录、回合边界与工具调用，
// 不再直接引用宿主内部或自己拼日志。全部只读，不经 actor、不改任何状态。

import (
	"context"
	"fmt"

	"github.com/Sevyn17/tenon/runtime/session"
)

// TurnCalls 当前日志里的一个回合：回合号、首条条目下标与本回合的工具调用 id（按出现顺序）。
// rewind 截掉的回合不在结果里。
type TurnCalls struct {
	Turn  uint32
	Start int
	Calls []string
}

// SessionWorkdir 会话的工作目录（原样，可空）。会话不存在返回 ErrSessionNotFound。
func (h *Host) SessionWorkdir(ctx context.Context, id string) (string, error) {
	l, err := h.head(ctx, id)
	if err != nil {
		return "", h.notFound(ctx, id, err)
	}
	return l.Meta.Workdir, nil
}

// Turns 会话当前日志里的回合边界与工具调用（按回合号升序）。会话不存在返回 ErrSessionNotFound。
func (h *Host) Turns(ctx context.Context, id string) ([]TurnCalls, error) {
	ok, err := h.DB.Exists(ctx, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrSessionNotFound, id)
	}
	es, err := h.DB.Entries(ctx, id, 0, -1)
	if err != nil {
		return nil, err
	}
	var out []TurnCalls
	for i, e := range es {
		if e == nil {
			continue
		}
		if len(out) == 0 || out[len(out)-1].Turn != e.Turn {
			out = append(out, TurnCalls{Turn: e.Turn, Start: i})
		}
		if e.Item.Kind == session.KindAssistant && e.Item.Assistant != nil {
			t := &out[len(out)-1]
			for _, c := range e.Item.Assistant.ToolCalls {
				t.Calls = append(t.Calls, c.ID)
			}
		}
	}
	return out, nil
}

// InTurn 会话已打开且有回合在跑。没打开的会话返回 false。
func (h *Host) InTurn(id string) bool {
	hd, ok := h.Get(id)
	return ok && hd.InTurn()
}

func (h *Host) notFound(ctx context.Context, id string, err error) error {
	if ok, e := h.DB.Exists(ctx, id); e == nil && !ok {
		return fmt.Errorf("%w: %s", ErrSessionNotFound, id)
	}
	return err
}
