package wire

// 事件（10.5）：命名统一为「领域.动作」，动作用过去式。持久事件带 cursor、写进事件表；易失事件不带。

// Envelope 事件信封。Data 是下面某个载荷类型。
type Envelope struct {
	V       int    `json:"v"`
	Session string `json:"session"`
	Kind    string `json:"kind"`
	At      int64  `json:"at"`
	Cursor  int64  `json:"cursor,omitempty"`
	Turn    uint32 `json:"turn,omitempty"`
	Data    any    `json:"data"`
}

// 持久事件（表一）。
const (
	EvEntryAppended   = "entry.appended"
	EvLogRewound      = "log.rewound"
	EvLogCompacted    = "log.compacted"
	EvStateChanged    = "session.state_changed"
	EvModeChanged     = "session.mode_changed"
	EvSettingsChanged = "session.settings_changed"
	EvInteractionOpen = "interaction.opened"
	EvInteractionDone = "interaction.resolved"
	EvSessionClosed   = "session.closed"
	EvSessionForked   = "session.forked"
	EvSessionUpdated  = "session.updated"
)

// 易失事件（表二）。
const (
	EvTurnStarted      = "turn.started"
	EvTurnEnded        = "turn.ended"
	EvTurnRejected     = "turn.rejected"
	EvMessageStarted   = "message.started"
	EvMessageDelta     = "message.delta"
	EvMessageEnded     = "message.ended"
	EvMessageDiscarded = "message.discarded"
	EvToolStarted      = "tool.started"
	EvToolArgsDelta    = "tool.args_delta"
	EvToolRunning      = "tool.running"
	EvToolProgress     = "tool.progress"
	EvToolEnded        = "tool.ended"
	EvNotice           = "notice"
	EvSynced           = "session.synced"
	EvLagged           = "session.lagged"
	EvSessionsChanged  = "sessions.changed"
	EvModelRetrying    = "model.retrying" // 能力 model_retrying（客户端改进 M8）
	EvQueueChanged     = "queue.changed"  // 能力 send.queue（客户端改进 M12）
)

// Durable 事件是否持久（带 cursor、写事件表）。
func Durable(kind string) bool {
	switch kind {
	case EvEntryAppended, EvLogRewound, EvLogCompacted, EvStateChanged, EvModeChanged, EvSettingsChanged,
		EvInteractionOpen, EvInteractionDone, EvSessionClosed, EvSessionForked, EvSessionUpdated:
		return true
	}
	return false
}

// Public 事件是否公开推给客户端（不在两张表里的一律不推，10.5 事件过滤）。
func Public(kind string) bool {
	if Durable(kind) {
		return true
	}
	switch kind {
	case EvTurnStarted, EvTurnEnded, EvTurnRejected, EvMessageStarted, EvMessageDelta, EvMessageEnded,
		EvMessageDiscarded, EvToolStarted, EvToolArgsDelta, EvToolRunning, EvToolProgress, EvToolEnded,
		EvNotice, EvSynced, EvLagged, EvSessionsChanged, EvModelRetrying, EvQueueChanged:
		return true
	}
	return false
}

// —— 持久事件载荷 ——

// EntryAppended 会话日志追加了一条条目。
type EntryAppended struct {
	Entry Entry `json:"entry"`
}

// LogRewound 日志被回退（rewind）到某个位置。
type LogRewound struct {
	To                 int      `json:"to"`
	VoidedInteractions []string `json:"voided_interactions"`
}

// LogCompacted 日志被压缩：upto 之前的条目由摘要替代。
type LogCompacted struct {
	Upto     int `json:"upto"`
	EntryIdx int `json:"entry_idx"`
}

// StateChanged 会话运行状态变化（idle / running）。
type StateChanged struct {
	RunState string `json:"run_state"`
	// LastEnd 本次变化记下的回合结束原因（hello 能力 last_end）：只在回合结束、run_state 为 idle 时给；
	// 没给 = 结束原因没变（变为 running、恢复挂起等），客户端保留原值。
	LastEnd *TurnEnded `json:"last_end,omitempty"`
}

// ModeChanged 会话权限档位切换。
type ModeChanged = Mode

// SettingsChanged 会话设置（标题、置顶等）变化。
type SettingsChanged struct {
	Settings Settings `json:"settings"`
}

// InteractionResolved 一个待应答的交互被解决了。
type InteractionResolved struct {
	ID      string `json:"id"`
	Session string `json:"session"`
	Outcome string `json:"outcome"`
	By      string `json:"by,omitempty"`
}

// SessionClosed 会话被关闭或删除。
type SessionClosed struct {
	Reason string `json:"reason"`
}

// SessionForked 会话被分叉成新的子会话。
type SessionForked struct {
	From string `json:"from"`
	Upto int    `json:"upto"`
}

// SessionUpdated session.update 落库（标题、置顶、归档）。
type SessionUpdated struct {
	Title    string `json:"title"`
	Pinned   bool   `json:"pinned"`
	Archived bool   `json:"archived,omitempty"` // 客户端改进 M7
}

// —— 易失事件载荷 ——

// TurnStarted 一个回合开始。
type TurnStarted struct {
	Turn   uint32   `json:"turn"`
	Inputs []string `json:"inputs"`
}

// TurnEnded Kind: done / cancelled / max_steps / failed（G7：不再是拼好的字符串）。
// failed 时 Code 只放稳定错误码（如 MISSING_CREDENTIAL、TURN_FAILED），Message 放说明（N-5）；
// 旧服务端可能把两者拼在 Code 里（"CODE: 说明"），客户端两种都要认。
type TurnEnded struct {
	Turn    uint32 `json:"turn"`
	Kind    string `json:"kind"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
	// At 回合结束时间（毫秒）；旧服务端不给。
	At int64 `json:"at,omitempty"`
}

// TurnRejected 一个回合在开始前被拒（守卫或预算）。
type TurnRejected struct {
	Inputs []string `json:"inputs"`
	Reason string   `json:"reason"`
}

// QueueChanged 会话的排队列表变化（能力 send.queue，客户端改进 M12 协议T20）：排队、取消、开始处理时各发一次，
// 载荷是变化后的完整列表（空数组 = 没有排队）。易失事件：重连后以 session.get 的 queued 为准。
type QueueChanged struct {
	Queued []QueuedInput `json:"queued"`
}

// MessageStarted 一条助手消息开始（后续是 MessageDelta）。
type MessageStarted struct {
	StreamID string `json:"stream_id"`
	EntryID  string `json:"entry_id"`
	Part     string `json:"part"`
	Attempt  int    `json:"attempt"`
}

// ModelRetrying 模型调用失败、调度器即将等待后重试（能力 model_retrying，客户端改进 M8）。每次等待之前发一个。
// Attempt 是即将进行的第几次尝试（从 2 起；换到降级模型后从 2 重新算），Max 是该模型最多尝试次数，
// WaitMs 是重试前的等待（毫秒），Reason 是上一次失败的简短说明（「错误码: 说明」，最多 200 字）。
// 流到一半失败时，重试开始后照旧有 message.discarded 与 attempt 加一的 message.started。
type ModelRetrying struct {
	Attempt int    `json:"attempt"`
	Max     int    `json:"max"`
	WaitMs  int64  `json:"wait_ms"`
	Reason  string `json:"reason"`
}

// MessageDelta 助手消息的正文增量。
type MessageDelta struct {
	StreamID string `json:"stream_id"`
	Text     string `json:"text"`
}

// StreamRef 流式片段的引用（stream_id + 序号）。
type StreamRef struct {
	StreamID string `json:"stream_id"`
}

// ToolStarted 一次工具调用开始（参数还在流式到达）。
type ToolStarted struct {
	CallID  string `json:"call_id"`
	Name    string `json:"name"`
	EntryID string `json:"entry_id"`
}

// ToolArgsDelta 工具参数的流式增量。
type ToolArgsDelta struct {
	CallID string `json:"call_id"`
	Text   string `json:"text"`
}

// ToolRunning 工具参数已齐、开始执行。
type ToolRunning struct {
	CallID string `json:"call_id"`
	Args   any    `json:"args"`
}

// ToolProgress 工具执行进度（易失，可丢）。
type ToolProgress struct {
	CallID string `json:"call_id"`
	Text   string `json:"text,omitempty"`
	Data   any    `json:"data,omitempty"`
}

// ToolEnded 一次工具调用结束（带结果或错误）。
type ToolEnded struct {
	CallID    string `json:"call_id"`
	Status    string `json:"status"`
	Preview   string `json:"preview"`
	OutputRef string `json:"output_ref,omitempty"`
}

// Notice 一条提示（易失）。
//
// 服务端报能力 notices 时（客户端改进 M10 T19）：notice 走连接级推送，不用订阅会话就能收到；envelope 的 session
// 是相关会话（空 = 全局提示，如启动错误、插件告警）。hello 之后补发这条连接建立之前的最近 NoticeKeep 条，
// 补发的带 replay=true、at 是原来的时间（可能先于 hello 的响应到达）。同一连接只在第一次 hello 后补发。
type Notice struct {
	Level  string `json:"level"`            // NoticeInfo / NoticeWarn / NoticeError
	Source string `json:"source,omitempty"` // 来源：插件名或 permission、settings、ready、startup、workspace；空 = 没写
	Text   string `json:"text"`
	// Key 稳定的提示键（如 permission.mode_updated），供产品翻译；空 = 没有键，界面原样显示 Text。
	// Text 是英文短句兜底。Args 是键的参数（如 mode、error），值都是字符串。
	Key  string            `json:"key,omitempty"`
	Args map[string]string `json:"args,omitempty"`
	// Replay 这条是 hello 之后补发的旧提示（不是刚发生的）。
	Replay bool `json:"replay,omitempty"`
}

// 提示级别（Notice.Level）。
const (
	NoticeInfo  = "info"
	NoticeWarn  = "warn"
	NoticeError = "error"
)

// NoticeKeep 服务端保留、hello 后补发的最近提示条数。
const NoticeKeep = 20

// CursorRef 一个游标位置。
type CursorRef struct {
	Cursor int64 `json:"cursor"`
}

// SessionsChanged 列表里一行的变化。deleted 为真时这一行已删除，其余字段无意义。
// updated_at 为 0（改标题、置顶、归档）时客户端保留原值。
//
// 下面几项是客户端改进 M7 加的：服务端报能力 sessions.changed.full 时每条非 deleted 的变化都带齐当前值，
// 缺省就是空 / false / 没有（last_end 不给 = 没有记录或已被回退清掉），客户端据此插入列表里还没有的会话；
// 没有这项能力的旧服务端不带，客户端不能把「没给」当成空。
type SessionsChanged struct {
	ID             string     `json:"id"`
	RunState       string     `json:"run_state"`
	Title          string     `json:"title"`
	UpdatedAt      int64      `json:"updated_at"`
	Pinned         bool       `json:"pinned"`
	Deleted        bool       `json:"deleted,omitempty"`
	Preview        string     `json:"preview,omitempty"`
	Parent         string     `json:"parent,omitempty"`
	Origin         string     `json:"origin,omitempty"`
	Workdir        string     `json:"workdir,omitempty"`         // 同 SessionInfo.workdir（原始路径）
	Agent          string     `json:"agent,omitempty"`           // 同 SessionInfo.agent
	CreatorSession string     `json:"creator_session,omitempty"` // 同 SessionInfo.creator_session
	ChainDepth     int        `json:"chain_depth,omitempty"`     // 同 SessionInfo.chain_depth
	Archived       bool       `json:"archived,omitempty"`
	LastEnd        *TurnEnded `json:"last_end,omitempty"` // 同 SessionInfo.last_end：运行中也给（上一回合的）
}
