package appapi

// trace.list（Mortise docs/86 G12）：按会话、按回合分页列 span，供轨迹视图画时间轴与调用列表。
// 只读；span 经 store.SpanReader 读，存储没实现时返回 unsupported（hello 不报能力 trace.list）。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
)

func init() {
	registerCommands(map[string]handler{
		"trace.list": bind((*App).TraceList),
	})
}

// CapTraceList hello 能力：存储实现了 store.SpanReader，trace.list 可用。
const CapTraceList = "trace.list"

// trace.list 每页条数：缺省与上限。单轮可能上千个 span，前端按页取完。
var (
	traceListDefault = 500
	traceListMax     = 2000 // 变量：测试里调小
)

// traceListOK 存储支持按会话读 span。
func (v *App) traceListOK() bool {
	_, ok := v.o.DB.(store.SpanReader)
	return ok
}

// TraceList 列会话（可选某回合）的 span，按 (start, id) 升序分页。tool span 带对应的条目 id（见 wire.TraceSpan）。
func (v *App) TraceList(ctx context.Context, in wire.TraceListArgs) (wire.TraceListResult, error) {
	if err := v.exists(ctx, in.Session); err != nil {
		return wire.TraceListResult{}, err
	}
	sr, ok := v.o.DB.(store.SpanReader)
	if !ok {
		return wire.TraceListResult{}, Errorf(wire.CodeUnsupported, "store does not support trace.list")
	}
	limit := in.Limit
	switch {
	case limit < 0:
		return wire.TraceListResult{}, invalid("limit must be >= 0")
	case limit == 0:
		limit = traceListDefault
	case limit > traceListMax:
		limit = traceListMax
	}
	q := store.SpanQuery{Session: in.Session, Kinds: in.Kinds, Limit: limit + 1}
	if in.Turn != nil {
		if *in.Turn == 0 {
			return wire.TraceListResult{}, invalid("turn starts at 1")
		}
		q.Turn = *in.Turn
	}
	if in.Cursor != "" {
		start, id, ok := decodeSpanCursor(in.Cursor)
		if !ok {
			return wire.TraceListResult{}, invalid("bad cursor")
		}
		q.AfterStart, q.AfterID = start, id
	}
	spans, err := sr.Spans(ctx, q)
	if err != nil {
		return wire.TraceListResult{}, err
	}
	out := wire.TraceListResult{Spans: make([]wire.TraceSpan, 0, min(len(spans), limit))}
	if len(spans) > limit {
		spans = spans[:limit]
		last := spans[limit-1]
		out.Cursor = encodeSpanCursor(last.Start.UnixMilli(), last.ID)
	}
	calls, err := v.callEntries(ctx, in.Session, spans)
	if err != nil {
		return wire.TraceListResult{}, err
	}
	for _, sp := range spans {
		w := wire.TraceSpan{ID: sp.ID, Parent: sp.Parent, Kind: sp.Kind, Name: sp.Name, Status: sp.Status,
			Start: sp.Start.UnixMilli(), Turn: sp.Turn}
		if !sp.End.IsZero() {
			w.End = sp.End.UnixMilli()
		}
		if len(sp.Attrs) > 0 {
			w.Attrs = sp.Attrs
		}
		if sp.Kind == "tool" {
			if c, ok := calls[spanCallID(sp)]; ok {
				w.Entry, w.CallEntry = c.result, c.call
			}
		}
		out.Spans = append(out.Spans, w)
	}
	return out, nil
}

// callRef 一次工具调用在日志里的两条条目：发出调用的 assistant 条目与 tool_result 条目。
type callRef struct{ call, result string }

// callEntries 本页 tool span 的 call_id → 条目 id。只读涉及到的回合（按回合定位，长会话不扫全部日志）。
func (v *App) callEntries(ctx context.Context, sid string, spans []store.Span) (map[string]callRef, error) {
	turns := map[uint32]bool{}
	want := map[string]bool{}
	for _, sp := range spans {
		if sp.Kind != "tool" {
			continue
		}
		if id := spanCallID(sp); id != "" {
			want[id] = true
			turns[sp.Turn] = true
		}
	}
	out := map[string]callRef{}
	if len(want) == 0 {
		return out, nil
	}
	scan := func(es []*session.Entry) {
		for _, e := range es {
			switch e.Item.Kind {
			case session.KindAssistant:
				if e.Item.Assistant == nil {
					continue
				}
				for _, c := range e.Item.Assistant.ToolCalls {
					if want[c.ID] {
						r := out[c.ID]
						r.call = e.ID
						out[c.ID] = r
					}
				}
			case session.KindToolResult:
				if tr := e.Item.ToolResult; tr != nil && want[tr.CallID] {
					r := out[tr.CallID]
					r.result = e.ID
					out[tr.CallID] = r
				}
			}
		}
	}
	if turns[0] { // 回合不明（旧数据没回填上）：退回扫整个日志
		es, err := v.o.DB.Entries(ctx, sid, 0, -1)
		if err != nil {
			return nil, err
		}
		scan(es)
		return out, nil
	}
	for turn := range turns {
		from, to, ok, err := v.turnRange(ctx, sid, turn)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue // 回合已被回退：span 还在，条目没了
		}
		es, err := v.o.DB.Entries(ctx, sid, from, to)
		if err != nil {
			return nil, err
		}
		scan(es)
	}
	return out, nil
}

// spanCallID tool span 的 attrs.call_id；没有时从 span id（"tool-<call_id>"）取。
func spanCallID(sp store.Span) string {
	if id := attrString(sp.Attrs, "call_id"); id != "" {
		return id
	}
	return strings.TrimPrefix(sp.ID, "tool-")
}

func encodeSpanCursor(start int64, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(start, 10) + "." + id))
}

func decodeSpanCursor(c string) (int64, string, bool) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return 0, "", false
	}
	ms, id, ok := strings.Cut(string(b), ".")
	if !ok || id == "" {
		return 0, "", false
	}
	n, err := strconv.ParseInt(ms, 10, 64)
	if err != nil {
		return 0, "", false
	}
	return n, id, true
}

// attrString span 属性里的一个字符串值；没有或不是字符串返回空。
func attrString(attrs json.RawMessage, key string) string {
	var m map[string]any
	if json.Unmarshal(attrs, &m) != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}
