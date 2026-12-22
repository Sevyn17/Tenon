// Package store 定义内核存储接口与共享类型（框架设计 05 §5.5，T1a）。
//
// core/ 只应依赖本包；具体实现（runtime/store/memstore，以及产品提供的持久化实现）在装配处选定。
// 两个实现共用 runtime/store/storetest 一致性测试，语义以 sqlite 为准。
// SQL() / Migrate / Blobs 等实现专有能力不在接口上（插件声明 SQL 需求时直接拿 *sqlite.DB）。
// 集合是可选能力，见 collection.go。
package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Sevyn17/tenon/runtime/bus"
	"github.com/Sevyn17/tenon/runtime/session"
)

// Tenant 当前租户（单机固定）。
const Tenant = "local"

// ErrConflict：头部条件写失败（log_len 不符）——会话已被其他写者推进，本写者应转只读（session-host D4）。
var ErrConflict = errors.New("store: 头部条件写冲突")

// ErrNotFound：会话不存在。
var ErrNotFound = errors.New("store: 会话不存在")

// ErrStateMismatch：条件更新时记录不在期望状态。
var ErrStateMismatch = errors.New("store: 工具记录状态不符")

// ErrLeaseLost：本写者不再持有会话写租约（纪元不符）——旧节点的迟到写入被拒（02 2.2 fencing）。
var ErrLeaseLost = errors.New("store: 会话写租约已失效")

// ErrCursorExpired：订阅游标对应的事件已按保留期清理（06 10.2、10.12 Q3），调用方应重新取快照再订阅。
var ErrCursorExpired = errors.New("store: 事件游标已过期")

// 会话生命周期状态（02 2.2）。deleted 由 DeleteSession 置墓碑。
const (
	StatusActive    = "active"
	StatusSleeping  = "sleeping"
	StatusSuspended = "suspended" // 预算挂起：停在检查点、不再开新回合，信箱保留
)

// Store 内核必需的存储能力（2026-11-04 审查 P1-53：去掉 9 个没有调用方的子存储访问器；
// 清理 PruneStore、定义 DefinitionStore 改为可选，实现了就用、没有就跳过）。第三方实现只需满足这里的方法。
type Store interface {
	SessionStore
	LeaseStore
	SleepStore
	InboxStore
	CorrStore
	InteractionStore
	OutboxStore
	TraceStore
	ToolResultStore
	// OnCommit 设置提交成功后的持久事件回调；回调在提交的 goroutine 里同步执行，须很快返回。
	OnCommit(f func(bus.Envelope))
	Close() error

	// Tx 在一个存储事务里执行 fn：fn 拿到的视图上的写入与最外层一起提交，出错整体回滚。
	// 已在事务里时直接加入外层（一致性套件约束回滚与嵌套，见 storetest）。
	Tx(ctx context.Context, fn func(Store) error) error
}

// SessionStore 会话头部、日志、外壳、请求记录、观测与删除。
type SessionStore interface {
	// CreateSession 新建会话（头部 + 外壳 + 可选初始条目）。同 id 或同会话键已存在返回错误。
	// 工作目录可以为空；子会话没给时跟随父会话（父会话不存在就留空）。
	CreateSession(ctx context.Context, m SessionMeta, hdr session.Header, entries []*session.Entry) error
	// Commit 执行一次 checkpoint。条件写失败返回 ErrConflict，整体不生效。
	Commit(ctx context.Context, cp Checkpoint) error
	// Load 读头部 + 外壳，并从 base（默认 compaction_base）起读条目。
	Load(ctx context.Context, id string, base *int) (*Loaded, error)
	// Entries 按完整日志下标读 [from, to)；to < 0 表示到末尾。
	Entries(ctx context.Context, id string, from, to int) ([]*session.Entry, error)
	// Exists 报告会话是否存在（未删除）。
	Exists(ctx context.Context, id string) (bool, error)
	// GetRequest 读请求记录；不存在返回 (nil, nil)。
	GetRequest(ctx context.Context, sessionID, requestID string) (*RequestRecord, error)
	// Shell 按哈希读外壳（Config）。
	Shell(ctx context.Context, hash string) (*session.Config, error)
	// ShellBody 按哈希读外壳原文。不存在返回错误。
	ShellBody(ctx context.Context, hash string) ([]byte, error)
	// DeleteSession 置墓碑 → 依次调用 cleaners → 清理全部数据。回调失败墓碑保留、可重试。
	DeleteSession(ctx context.Context, id string, cleaners []Cleaner) error
	// ListSessions 按更新时间倒序列出未删除会话。
	ListSessions(ctx context.Context, before int64, limit int) ([]SessionInfo, error)
	// ListSessionsIn 同 ListSessions，只列工作目录与 workdir 相同（按 WorkdirKey 比较）的会话；workdir 为空 = 不过滤（等于 ListSessions）。
	ListSessionsIn(ctx context.Context, workdir string, before int64, limit int) ([]SessionInfo, error)
	// FindSessionByKey 按会话键（定义、创建者、key）查会话 id（13 13.3 B19）。
	// 唯一约束不看状态：墓碑占着键也会返回；调用方自行判断已关闭。不存在返回 ErrNotFound。
	FindSessionByKey(ctx context.Context, agentID, creator, key string) (string, error)
	// SessionStats 汇总会话用量与最近一次请求组成。
	SessionStats(ctx context.Context, sessionID string) (Stats, error)
	// Replay 实现 bus.Source：seq > after 的持久事件（升序）及水位。
	Replay(ctx context.Context, session string, after int64) ([]bus.Envelope, int64, error)
	// Export 把会话全部数据写成 JSONL。
	Export(ctx context.Context, sessionID string, w io.Writer) error
}

// TurnRangeStore 可选：按回合号定位条目区间（客户端改进 M8 协议T15，session.entries {turn} 与 session.fork {upto_turn}）。
// 与 SessionQueryStore 一样不加进 Store：没实现的存储由 appapi 扫 Entries 兜底，结果相同，只是慢。
type TurnRangeStore interface {
	// TurnRange 回合 turn 的条目在完整日志里的下标区间 [from, to)。日志里没有这个回合（或会话不存在）时 ok = false。
	// 回合的条目是连续的（内核按回合追加，回退截掉的是尾部），所以区间里只有这个回合的条目。
	TurnRange(ctx context.Context, id string, turn uint32) (from, to int, ok bool, err error)
}

// TurnLister 可选：列出日志里还在的回合号（Mortise docs/98 5.9：改动记录只需要回合号的集合）。
// 与 TurnRangeStore 一样不加进 Store：没实现的存储由宿主扫 Entries 兜底，结果相同，只是慢。
type TurnLister interface {
	// TurnNumbers 当前日志里还在的回合号（升序、去重），不解码条目正文。空日志与会话不存在返回空。
	TurnNumbers(ctx context.Context, id string) ([]uint32, error)
}

// EntryLocator 可选：按条目 id 找它所在的回合（Mortise docs/72 B2，session.locate）。与 TurnRangeStore 一样不加进 Store：
// 没实现的存储由 appapi 扫 Entries 兜底，只是查不到已回退的条目。
type EntryLocator interface {
	// EntryTurn 条目 entryID 所在回合。条目在当前日志里：rewound = false；已被回退移进归档：rewound = true。
	// 会话或条目都不存在时 ok = false。
	EntryTurn(ctx context.Context, id, entryID string) (turn uint32, rewound, ok bool, err error)
}

// EntrySearcher 可选：在一个会话的当前日志里按关键词找条目（Mortise docs/76 §16，session_turns {query}）。
// 与 TurnRangeStore 一样不加进 Store：没实现的存储由调用方扫 Entries 兜底，结果相同，只是慢。
type EntrySearcher interface {
	// SearchEntries 当前日志里 kind 属于 kinds（空 = user、assistant、tool_result 三类）、文本含 query 的条目，
	// 按下标倒序，最多 limit 条。匹配可以偏宽（如命中 JSON 键名），调用方用 EntryText 再核一次。会话不存在返回空。
	SearchEntries(ctx context.Context, id, query string, kinds []string, limit int) ([]EntryHit, error)
}

// EntryHit 搜索命中：完整日志下标与条目。
type EntryHit struct {
	Idx   int
	Entry *session.Entry
}

// ArchiveReader 可选：读一个会话被回退移进归档的条目（Mortise docs/76 §16，session_turns {include_rewound}、读已回退条目）。
type ArchiveReader interface {
	// ArchivedEntries 归档条目，按 (rewind_seq, idx) 升序。会话不存在返回空。
	ArchivedEntries(ctx context.Context, id string) ([]ArchivedEntry, error)
}

// ArchivedEntry 一条归档条目：原下标、第几次回退归档的、条目本身。
type ArchivedEntry struct {
	Idx       int
	RewindSeq int
	Entry     *session.Entry
}

// SearchKinds 可搜索的条目种类（EntrySearcher 的 kinds 为空时用它）。
var SearchKinds = []string{session.KindUser, session.KindAssistant, session.KindToolResult}

// EntryText 条目里可读的文本：用户与助手正文、助手的工具调用（名字与参数）、工具结果输出。
// 搜索核对与回顾工具共用这一份口径；其余种类返回空。
func EntryText(e *session.Entry) string {
	if e == nil {
		return ""
	}
	it := e.Item
	var b strings.Builder
	text := func(c session.Content) {
		for _, p := range c {
			if p.Kind == "text" {
				b.WriteString(p.Text)
			}
		}
	}
	switch it.Kind {
	case session.KindUser:
		if it.User != nil {
			text(it.User.Content)
		}
	case session.KindAssistant:
		if it.Assistant != nil {
			text(it.Assistant.Content)
			for _, c := range it.Assistant.ToolCalls {
				b.WriteString("\n⚙" + c.Name + " " + string(c.Args))
			}
		}
	case session.KindToolResult:
		if it.ToolResult != nil {
			text(it.ToolResult.Output)
		}
	}
	return b.String()
}

// InboxStore 会话输入队列（session-host D2 / D6）。
type InboxStore interface {
	// Admit 准入；true = 新写入，false = 同 id 已存在（含已消费）。
	Admit(ctx context.Context, sessionID string, it InboxItem) (bool, error)
	// Inbox 按准入顺序列出未消费项。
	Inbox(ctx context.Context, sessionID string) ([]InboxItem, error)
	// InInbox 报告某项是否仍待处理。
	InInbox(ctx context.Context, sessionID, itemID string) (bool, error)
}

// QueueStore 可选：取消排队的输入（客户端改进 M12 协议T20，session.unqueue）。不加进 Store：
// 没实现的存储不报 send.queue 能力，session.send 的 queue 被忽略（退回原行为），session.unqueue 返回 unsupported。
type QueueStore interface {
	// Unqueue 把一条未消费、kind 为 queued 的信箱项标记为已消费（行保留，同 id 重放仍被拒）。
	// 返回 true = 取消成功；false = 没有这条、已被消费或不是排队项。
	Unqueue(ctx context.Context, sessionID, itemID string) (bool, error)
}

// LeaseStore 会话写租约（02 2.2：租约带纪元）。
//
// 语义：host 打开会话时抢租约，租约纪元加一；这一轮的所有写入（Commit、检查点、
// 工具结果、信箱确认）都必须带这个纪元，存储只接受与当前纪元相符的写入。
//
// 抢占是"后打开者胜 + 纪元 fencing"：AcquireLease 不看现有持有者、没有到期时间，旧持有者在下一次
// 带纪元的写入时才得到 ErrLeaseLost。fencing 保证正确，但两个进程同时打开同一会话会互相抢、
// 白跑模型调用。v1 只支持单进程独占一个库（docs/01 - 设计文档/03 约束清单）；多节点前要加到期时间，
// 让 Acquire 只抢已释放或已过期的租约、RenewLease 续期（2026-11-04 审查 P1-18）。
type LeaseStore interface {
	// AcquireLease 抢租约：holder 成为持有者并返回新纪元（从 1 起）。会话不存在返回 ErrNotFound。
	AcquireLease(ctx context.Context, sessionID, holder string) (epoch int64, err error)
	// RenewLease 续租：holder 与 epoch 都匹配才成功，否则 ErrLeaseLost。
	RenewLease(ctx context.Context, sessionID, holder string, epoch int64) error
	// ReleaseLease 释放租约：holder/epoch 匹配才清空持有者；不匹配忽略（幂等释放）。
	ReleaseLease(ctx context.Context, sessionID, holder string, epoch int64) error
}

// SleepStore 会话休眠状态（02 2.2）：空闲会话释放进程内对象与租约，只剩存储里的几行；
// 新信封到达时任一节点抢到租约即可唤醒（从检查点恢复）。
type SleepStore interface {
	// SessionStatus 读会话生命周期状态（active / sleeping / deleted）。
	SessionStatus(ctx context.Context, sessionID string) (string, error)
	// SetSessionStatus 条件迁移：当前状态必须等于 from 才改为 to；epoch 非零时还要求持有
	// 该纪元的租约（休眠必须在自己持租约时写，唤醒在抢到租约后写）。不满足返回 ErrStateMismatch。
	SetSessionStatus(ctx context.Context, sessionID, from, to string, epoch int64) error
	// SessionsWithStatus 列出某状态的会话 id（按 id 升序，limit<=0 表示不限）。
	SessionsWithStatus(ctx context.Context, status string, limit int) ([]string, error)
}

// SleepScanner 可选：一次查出有可唤醒信件（input / notice）的休眠会话（审查 P1-37：原先按 id 取前 64 个
// 休眠会话再逐个查信箱，前 64 个没信时后面有信的永远扫不到，还是 N+1 查询）。未实现时宿主退回逐个查。
type SleepScanner interface {
	SleepingWithMail(ctx context.Context, kinds []string, limit int) ([]string, error)
}

// MailScanner 可选：有可唤醒信件（kind 属于 kinds）、状态不是 deleted 的会话 id，不看 active / sleeping（Mortise docs/76 C2 启动扫描：
// 上次进程退出时状态停在 active 的会话、子会话的未消费信件也要被打开处理）。按 id 升序，limit<=0 不限。
// 未实现时宿主退回 SessionsWithStatus(active / sleeping) 逐个查信箱。
type MailScanner interface {
	SessionsWithMail(ctx context.Context, kinds []string, limit int) ([]string, error)
}

// ErrCorrRejected：回信核对失败（不存在、已过期、已用过、发送者不是预期回复方）。
var ErrCorrRejected = errors.New("store: corr 回信核对失败")

// Pending 待回复登记（11 11.2 待回复表 / 13 13.3 D3）：请求时内核签发 corr 并登记，
// 回信带上它回到请求会话；只收第一条。
type Pending struct {
	Corr      string
	SessionID string // 发出请求的会话：回信回到这里
	ReplyTo   string // 预期回复方地址
	Trace     string
	IssuedIdx int   // 签发时该会话的日志长度：Rewind 到更早位置后作废（11 11.2）
	Deadline  int64 // Unix 毫秒，0 = 无期限（超时视为无回复）
	Used      bool
	CreatedAt int64 // Unix 毫秒，登记时由实现写（Prune 按它判断保留期）

	// 交互（protocol 2，06 10.6）：InteractionID 非空的登记同时是一次"等人回答"，打开与结束都写持久事件。
	// 交互 id 是公开的，corr 不是（corr 是回信凭据，不推给订阅者）。
	InteractionID string
	Kind          string          // approval / question
	Payload       json.RawMessage // interaction_opened 事件的载荷（线上 Interaction 的 JSON，由宿主生成）
	Root          string          // 子会话发起的交互：顶层会话 id（事件同时写进它的序列）；顶层会话为空
	Outcome       string          // approved / denied / answered / expired / voided；空 = 未结束
	ResolvedAt    int64
	By            string // 回答者（principal id）
	ClientID      string // 回答请求的 client_id（同一 client_id 重发返回第一次的结果）
	Answer        string // question 的回答文本
}

// Resolution 一次交互的结束。
type Resolution struct {
	Outcome, By, ClientID, Answer string
}

// InteractionStore 交互的登记与结束（06 10.6）。登记与结束各一个事务：状态行与持久事件同事务写入
// （10.2.1 规则 2），子会话的交互同时写进根会话的事件序列。
type InteractionStore interface {
	// OpenInteraction 登记一次交互（同时是一条待回复，corr 用于回信路径）。epoch 非零时校验发起会话的租约纪元。
	OpenInteraction(ctx context.Context, p Pending, epoch int64) error
	// ResolveInteraction 结束一次交互：只有第一次生效（won = true），之后返回已有的结束内容。
	// 生效时同一事务里把 corr 标记已用（之后的回信核对不过）。不存在返回 ErrNotFound。
	ResolveInteraction(ctx context.Context, id string, r Resolution) (p Pending, won bool, err error)
	// Interaction 读一次交互（不存在返回 ErrNotFound）。
	Interaction(ctx context.Context, id string) (Pending, error)
	// OpenInteractions 未结束的交互（按登记时间）：session 为空列全部；否则列 session 自己的与以它为根的子会话的。
	OpenInteractions(ctx context.Context, session string) ([]Pending, error)
}

// CorrStore 待回复表（session_pending）。corr 不可猜，由内核签发。
type CorrStore interface {
	// IssueCorr 登记一条待回复。
	IssueCorr(ctx context.Context, p Pending) error
	// ClaimCorr 核对并占用一条待回复：存在、未过期、未用过、发送者 = 预期回复方；
	// 成功时标记已用并返回登记内容，失败返回 ErrCorrRejected。
	ClaimCorr(ctx context.Context, corr, sessionID, from string) (Pending, error)
	// PendingCorr 读一条登记（不存在返回 ErrNotFound）。
	PendingCorr(ctx context.Context, corr string) (Pending, error)
	// VoidCorrAfter 作废某会话在日志位置 idx 及之后签发的未用 corr（Rewind）；
	// 返回作废条数。
	VoidCorrAfter(ctx context.Context, sessionID string, idx int) (int, error)
	// VoidCorr 作废一条 corr（等它的人已经不等了：确认已由别的路径应答、回合取消、截止）。
	// 已用过或不存在时什么也不做。
	VoidCorr(ctx context.Context, corr string) error
}

// ToolResultStore 工具幂等 / 挂起记录（tool-hub D4）。只留原子操作（审查 P1-54）：读视图、决定送达这类
// 组合放在 agent 的适配层（agent.ToolStore），不要求每个存储实现各写一遍。
type ToolResultStore interface {
	PutToolStarted(ctx context.Context, sessionID, callID, argsHash string) error
	PutToolPending(ctx context.Context, r ToolRecord) error
	Deliver(ctx context.Context, sessionID, callID, delivered, decision string) error
	FinishTool(ctx context.Context, sessionID, callID, from, output string) error
	GetTool(ctx context.Context, sessionID, callID string) (*ToolRecord, error)
	PendingTools(ctx context.Context, sessionID string) ([]ToolRecord, error)
	DeleteFinishedTools(ctx context.Context, sessionID string) error
	// StartTool 执行前写 started：无记录则插入；已批准（delivered）且参数哈希一致则推进为 started，否则 ErrStateMismatch。
	StartTool(ctx context.Context, sessionID, callID, argsHash string) error
	// PendConfirm 写等确认记录；已存在不报错，仍是 pending 时刷新参数哈希与截止（一条原子写）。
	PendConfirm(ctx context.Context, sessionID, callID, argsHash string, deadline time.Time) error
}

// DefinitionStore 可选：定义类数据（存储里的智能体定义，agentdef.StoreSource 用）：每次修改插入新版本，不原地更新。
type DefinitionStore interface {
	// PutDefinition 写入新版本，返回版本号（从 1 起）与内容哈希（body 的 sha256 十六进制）。
	//
	// body 是定义的规范字节串：智能体定义用 agentdef.Encode(files)，因此这里的哈希
	// 与 agentdef.Hash(files) 恒等，会话行记的 agent_hash 直接用它（09 9.3）。
	PutDefinition(ctx context.Context, kind, id, body string) (version int, hash string, err error)
	// GetDefinition 读指定版本；version <= 0 取最新。不存在返回 ErrNotFound。
	GetDefinition(ctx context.Context, kind, id string, version int) (string, int, error)
	// ListDefinitions 列出一个定义类出现过的定义 id（每个 id 一次，按 id 升序）。
	ListDefinitions(ctx context.Context, kind string) ([]string, error)
}

// DefinitionHashLookup 可选：按内容哈希找定义版本（审计还原、按版本回滚用）。
type DefinitionHashLookup interface {
	// DefinitionByHash 返回 kind 下哈希等于 hash 的最早一个版本的 id、body 与版本号；没有返回 ErrNotFound。
	// 同一内容可能出现在多个 id 或多个版本里，body 都相同，取最早的即可。
	DefinitionByHash(ctx context.Context, kind, hash string) (id, body string, version int, err error)
}

// SessionMetaStore 可选：改会话行的标题与业务键（protocol 2 session.update，会话重命名、置顶）。
// 不碰头部与日志，回合进行中也能改；变化同事务写一条 EventMeta 持久事件。
type SessionMetaStore interface {
	// UpdateSessionMeta 改标题（title 非 nil 时）并把 set 合并进业务键（值为 nil 表示删除该键）。
	// 不改 updated_at（列表顺序不变）。会话不存在返回 ErrNotFound。
	UpdateSessionMeta(ctx context.Context, id string, title *string, set map[string]any) error
	// SessionsWithMeta 业务键 key 为 true 的未删除会话（按更新时间倒序，最多 limit 条）。
	SessionsWithMeta(ctx context.Context, key string, limit int) ([]SessionInfo, error)
	// SetWorkdir 改会话的工作目录（Mortise docs/89 §3.3 session.set_workdir）：原样保存 workdir（空 = 清除）。
	// 不碰头部与日志，不改 updated_at；同事务写一条 EventMeta 持久事件（data 带 title、meta、workdir）。
	// 回合是否在跑由调用方判断。会话不存在返回 ErrNotFound。
	SetWorkdir(ctx context.Context, id, workdir string) error
}

// —— 共享类型 ——//

// SessionMeta 会话行的非头部字段。
type SessionMeta struct {
	ID        string
	AgentID   string
	ConfigRef string // 配置引用：Resolver 给的 ref 原样存（docs/89 §1.2），内核不解析；空 = 无配置会话
	Creator   string // 创建者（用户 id；空 = 本机）
	// 会话彼此独立、平铺（docs/89 §会话关系）：父子、分叉来源等关系由产品写进业务键 Meta，内核不认。
	Title      string
	SessionKey string // 会话键；空 = 不带 key（不参与唯一约束）
	// Workdir 会话的工作目录（Mortise docs/89 §3.3）：原样保存应用给的绝对路径（保留大小写），显示用它；
	// 可以为空（没有工作目录）。比较、过滤一律用 WorkdirKey 规范化后的键。create 不继承：调用方显式给。
	Workdir   string
	Meta      json.RawMessage // 应用写入的业务键（JSON 对象）；空 = {}
	UseConfig json.RawMessage // 创建时算好的使用配置（JSON 对象）；空 = {}
}

// RequestRecord 结构化请求记录（review-1 R1）。
type RequestRecord struct {
	RequestID      string
	ShellHash      string
	ShellBody      []byte // 可空：外壳 JSON；非空时随提交按内容寻址写入外壳表（R5）
	PrefixBase     int
	PrefixEnd      int
	CompactionView json.RawMessage // 可空：本次请求所用的压缩视图（BuildWithCompaction 的 summary/upto）
	FinalHash      string
	Composition    json.RawMessage // 可空：各类上下文 token 估算（G1）
}

// Span 观测记录（review-1 G2）。
type Span struct {
	ID, Parent, Kind, Name, Status string
	Start, End                     time.Time
	Attrs                          json.RawMessage
	// Turn 所属回合（Mortise docs/86 G12，按回合读 span）：由写入方填，0 = 不知道（旧数据由存储迁移时按父子关系回填）。
	// 同 id 再次提交时不改。
	Turn uint32
}

// SpanQuery 按会话读 span 的条件（SpanReader）。结果按 (Start 毫秒, ID) 升序。
type SpanQuery struct {
	Session string
	Turn    uint32   // 非零：只要这个回合的
	Kinds   []string // 非空：只要这些种类
	// After 翻页游标：只要排在 (AfterStart 毫秒, AfterID) 之后的。AfterID 为空 = 从头读。
	AfterStart int64
	AfterID    string
	Limit      int // <= 0 不限
}

// SpanReader 可选：按会话、按回合分页读 span（Mortise docs/86 G12，trace.list）。不加进 Store：
// 没实现的存储 trace.list 返回 unsupported。会话不存在返回空。
type SpanReader interface {
	Spans(ctx context.Context, q SpanQuery) ([]Span, error)
}

// SpanAfter 排序键 (start 毫秒, id) 是否在游标 (afterStart, afterID) 之后；afterID 为空 = 没有游标。两个实现共用。
func SpanAfter(start int64, id string, afterStart int64, afterID string) bool {
	if afterID == "" {
		return true
	}
	return start > afterStart || (start == afterStart && id > afterID)
}

// Checkpoint 一次停顿要原子提交的全部内容。
type Checkpoint struct {
	SessionID    string
	ExpectLogLen int              // 条件写：存储里当前的 log_len 必须等于它
	Epoch        int64            // 非零：这次写入必须持有该纪元的租约，否则 ErrLeaseLost（02 2.2 fencing）
	TruncateFrom *int             // 非空：把 idx >= 它的条目移入归档
	Append       []*session.Entry // 从 AppendFrom 开始的新条目
	AppendFrom   int
	Header       session.Header // 新头部（Config 单独按外壳存）
	RunState     string         // idle / running / suspended
	Request      *RequestRecord
	ConsumeInbox []string
	Spans        []Span
	Preview      string
	// Outbox 本轮运行中要外发的信封：与检查点同事务写入，提交后再派发（08 9.6）。
	Outbox []OutboxItem
	// Events 本次检查点附带的其他持久事件（档位、设置、运行状态变化等，06 10.2.1）：排在条目事件之后，各占一个游标。
	// 条目追加与回退的事件由存储自己生成，不用放在这里。
	Events []Event
	// LastEnd 非空：更新会话的「最近一个回合怎么结束的」，与 RunState 同一事务；空 = 不变。
	// 回退（TruncateFrom）截掉的条目里有回合号 <= 已存 LastEnd.Turn 的，存储先把它清空，
	// 再应用本字段——回退后快照不会还挂着已经截掉的回合的结束原因。
	LastEnd *LastEnd
}

// LastEnd 会话最近一个回合的结束原因（客户端改进 M2 / C-1）：进持久状态，晚到的订阅、刷新、重连都能补回失败原因。
// End.Message 由写入方截到 LastEndMessageMax 字节以内（agent.SetLastEnd 负责），存储原样保存。
type LastEnd struct {
	Turn uint32            `json:"turn"`
	End  session.EndReason `json:"end"`
	At   int64             `json:"at"` // 回合结束时间，毫秒
}

// LastEndMessageMax LastEnd.End.Message 的上限（字节）：错误信息可能带厂商返回的整段正文，进会话行前截断。
const LastEndMessageMax = 500

// RewindClears 回退时是否清空已存的 last：截掉的条目里最小回合号是 minTurn（found=false = 没截到任何条目）。
// 截到了 last 所在回合或更早的回合就清空；只截了更晚回合的条目（last 所在回合还完整）则保留。
// 两个存储实现共用这条规则。
func RewindClears(last *LastEnd, minTurn uint32, found bool) bool {
	return last != nil && found && minTurn <= last.Turn
}

// Loaded 读取结果。
type Loaded struct {
	Meta     SessionMeta
	RunState string
	Snapshot session.Snapshot
	// Cursor 读取时会话事件序列的最新游标（与头部同一次读取，protocol 2 快照的 cursor，06 10.2.2 规则 4）。
	Cursor int64
	// LastEnd 最近一个回合的结束原因；nil = 没有记录（旧会话、还没跑完过回合、或已被回退清掉）。
	LastEnd *LastEnd
	// Preview 会话行的预览（同 SessionInfo.Preview，客户端改进 M7）：sessions.changed 用它带上预览。
	Preview string
}

// Cleaner 插件清理回调（OnSessionDelete 点位的实现）。
type Cleaner func(ctx context.Context, sessionID string) error

// Inbox 种类。
const (
	InboxInput   = "input"   // 开回合的输入（wake 信封）
	InboxNote    = "note"    // 补报：拼在下次输入前，不单独开回合
	InboxContext = "context" // 背景：不开回合，等下一次 wake 一起进模型（13 13.3）
	InboxNotice  = "notice"  // 通知：进下一次状态更新（12）
	// InboxQueued 排队的用户输入（客户端改进 M12 协议T20）：回合中不插入，当前回合结束后单独开一个回合，
	// 多条按准入顺序逐条处理。与 input 一样持久在信箱里，重启后照常处理。
	InboxQueued = "queued"
)

// InboxItem 一条待处理输入。Input 为内容 JSON（session.Content）。
type InboxItem struct {
	ItemID string
	Kind   string
	Input  string
	Trust  string
	// Envelope 信封的 JSON（runtime/mail.Envelope）；空 = 旧格式（T1b/T2 的纯文本补报/输入）。
	Envelope string
	// Trace 本次输入所属的 trace（2026-11-13，16 篇 L17）。Send 不是信封，没有信封可带 trace；
	// 由「延续某个任务」的调用方（子智能体、工作组成员）显式传入，回合开始时据此设置 trace，
	// 让子会话的事件与父会话记在同一条链上。空 = 独立任务，回合 trace 置空（原行为）。
	Trace string
	// Source 非信封输入（Send）的来源标记（host.Command.Source，如 goal、tasks）。开回合时写进条目
	// meta.source；空 = 用户输入（原行为）。信封项的来源看信封 from，不用它。
	Source string
	At     time.Time
}

// OutboxItem 是一条待外发的信封（08 9.6：外发与检查点同事务、提交后派发）。
type OutboxItem struct {
	ID        string          `json:"id"`
	SessionID string          `json:"session_id"`
	Envelope  json.RawMessage `json:"envelope"`
	CreatedAt int64           `json:"created_at"`
	// Attempts 已尝试派发的次数（ClaimOutbox 每认领一次加一）。
	Attempts int `json:"attempts,omitempty"`
}

// OutboxStore 是会话发件箱。Commit 把 OutboxItem 与检查点写在同一事务里；
// 派发成功后由 MarkOutbox 标记已发，崩溃后未发的仍会被重试。
type OutboxStore interface {
	// Outbox 返回待外发的信封（按创建顺序，limit<=0 不限）。
	Outbox(ctx context.Context, limit int) ([]OutboxItem, error)
	// MarkOutbox 标记一条外发信封已派发。
	MarkOutbox(ctx context.Context, id string) error
	// ClaimOutbox 原子认领最多 limit 条待派发信封（多个派发者 / 多个进程同时派发也不会拿到同一条）：
	// 未认领、或认领已过期（上一个派发者崩溃）的行，记为 holder 认领到 now+lease，尝试次数加一，
	// 按创建顺序返回。派发完调 MarkOutbox；临时失败调 ReleaseOutbox 交还。
	ClaimOutbox(ctx context.Context, holder string, lease time.Duration, limit int) ([]OutboxItem, error)
	// ReleaseOutbox 交还一条认领（临时失败，留给下次重试）；只有认领者本人能交还。
	ReleaseOutbox(ctx context.Context, id, holder string) error
	// DeadOutbox 把一条信封标为死信（永久失败或重试次数用尽）：不再派发，reason 留作排查。
	DeadOutbox(ctx context.Context, id, reason string) error
}

// 工具记录状态。
const (
	ToolStarted   = "started"
	ToolPending   = "pending"
	ToolDelivered = "delivered"
	ToolDone      = "done"
)

// ToolRecord 一条幂等 / 挂起记录。
type ToolRecord struct {
	SessionID string
	CallID    string
	Status    string
	Kind      string // 挂起种类。当前只有 "confirm"（人工确认）；"result" / "question" 未使用
	// （2026-11-12 M7：原注释承诺三种但生产只写 confirm）
	ArgsHash  string // 批准时锁定的参数哈希
	Decision  string
	Delivered string // 挂起结果已送达、未交内核
	Output    string // 已完成结果（JSON）
	Deadline  time.Time
	TokenHash string
}

// 持久事件类型（会话事件表，06 10.2.1）。entry / rewind 由存储随检查点生成，回放时 data 分别为 {idx, entry}、{to}；
// 其余种类由调用方经 Checkpoint.Events 写入，data 原样回放（json.RawMessage）。
const (
	EventEntry  = "entry"  // data: {idx, entry}
	EventRewind = "rewind" // data: {to}
	// 以下由 agent 在检查点里比较新旧头部生成（06 10.2.2 规则 2：会话状态的每个变化都是持久事件）。
	EventRunState = "run_state" // data: {run_state}：idle / running / suspended
	EventSettings = "settings"  // data: {max_steps, model, reasoning}
	EventExt      = "ext"       // data: {key, value}：会话头 Ext 的一项变化（value = null 表示删除）
	// 以下由 InteractionStore 写（06 10.6）。
	EventInteractionOpened   = "interaction_opened"   // data: Pending.Payload
	EventInteractionResolved = "interaction_resolved" // data: {id, session, outcome, by}
	// 会话生命周期（06 10.5 表一：由易失改为持久）。forked 由 CreateSession 在建分叉会话的同一事务里写；
	// closed 由宿主在关闭会话的检查点里写。
	EventForked = "forked" // data: {from, upto, kind}（同 ForkInfo）
	EventClosed = "closed" // data: {reason}
	// meta 由 SessionMetaStore.UpdateSessionMeta 写：改后的标题与完整业务键。
	EventMeta = "meta" // data: {title, meta}
)

func RewindTarget(data any) (int, bool) {
	var value any
	switch fields := data.(type) {
	case map[string]any:
		value = fields["to"]
	case json.RawMessage:
		decoder := json.NewDecoder(bytes.NewReader(fields))
		start, err := decoder.Token()
		if err != nil || start != json.Delim('{') {
			return 0, false
		}
		for decoder.More() {
			key, err := decoder.Token()
			var raw json.RawMessage
			if err != nil || decoder.Decode(&raw) != nil {
				return 0, false
			}
			if key == "to" {
				if value != nil {
					return 0, false
				}
				value = json.Number(raw)
			}
		}
		if end, err := decoder.Token(); err != nil || end != json.Delim('}') || len(bytes.TrimSpace(fields[decoder.InputOffset():])) != 0 {
			return 0, false
		}
	}
	var index int64
	switch number := value.(type) {
	case int:
		index = int64(number)
	case int64:
		index = number
	case uint32:
		index = int64(number)
	case float64:
		if number < 0 || number >= 1<<53 || number != math.Trunc(number) {
			return 0, false
		}
		index = int64(number)
	case json.Number:
		parsed, err := number.Int64()
		if err != nil || strconv.FormatInt(parsed, 10) != number.String() {
			return 0, false
		}
		index = parsed
	default:
		return 0, false
	}
	if index < 0 || index > math.MaxInt {
		return 0, false
	}
	return int(index), true
}

// Event 一条要写进事件表的持久事件。
type Event struct {
	Kind string
	Data json.RawMessage
}

// SessionInfo 会话列表的一行。
type SessionInfo struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Preview  string `json:"preview"`
	RunState string `json:"run_state"`
	Workdir  string `json:"workdir,omitempty"` // 原始路径（SessionMeta.Workdir）
	// AgentID 会话绑定的定义名（SessionMeta.AgentID）；空 = 未绑定定义。
	AgentID   string `json:"agent,omitempty"`
	UpdatedAt int64  `json:"updated_at"`
	// Meta 应用写入的业务键（JSON 对象）。
	Meta json.RawMessage `json:"meta,omitempty"`
	// LastEnd 最近一个回合的结束原因（同 Loaded.LastEnd）；nil = 没有记录。
	LastEnd *LastEnd `json:"last_end,omitempty"`
}

// MetaFork 分叉出的会话业务键：来源（ForkInfo）。内核不认关系，分叉来源只记在业务键里（docs/89 §会话关系）。
const MetaFork = "fork"

// ForkInfo 分叉来源：来源会话、分叉点（条目下标）、种类（fork / side）。
type ForkInfo struct {
	From string `json:"from"`
	Upto int    `json:"upto"`
	Kind string `json:"kind"`
}

// ForkOf 从业务键读分叉来源；不是分叉出的会话返回 false。
func ForkOf(meta json.RawMessage) (ForkInfo, bool) {
	var m struct {
		Fork *ForkInfo `json:"fork"`
	}
	if json.Unmarshal(meta, &m) != nil || m.Fork == nil || m.Fork.From == "" {
		return ForkInfo{}, false
	}
	return *m.Fork, true
}

// MergeMeta 把 set 合并进业务键 JSON 对象（值为 nil 删除该键），返回新对象。原对象不合法时按空对象处理。
func MergeMeta(old json.RawMessage, set map[string]any) (json.RawMessage, error) {
	m := map[string]any{}
	if len(old) > 0 {
		_ = json.Unmarshal(old, &m)
		if m == nil {
			m = map[string]any{}
		}
	}
	for k, v := range set {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	return json.Marshal(m)
}

// Stats 会话统计（投影：只读 span 与请求记录，不另存状态）。
type Stats struct {
	Attempts   int    // 模型调用尝试次数
	Reported   int    // 带厂商用量的尝试
	Missing    int    // 拿不到用量的尝试（不计入命中率）
	Errors     int    // 失败尝试
	Input      uint64 // 输入 token（含缓存命中部分）
	Output     uint64
	CacheRead  uint64
	CacheWrite uint64
	ToolCalls  int
	Compacts   int
	// 最近一次请求的上下文组成（估算）。
	Composition json.RawMessage
	LastRequest string
}

// HitRate 缓存命中率 = CacheRead / Input（只算 Reported 尝试）；无数据返回 -1。
func (s Stats) HitRate() float64 {
	if s.Input == 0 {
		return -1
	}
	return float64(s.CacheRead) / float64(s.Input)
}

// AddSpan 把一条 span 计入统计（kind 为 attempt / tool / compact，其余忽略）。两个实现共用，保证口径一致。
func (s *Stats) AddSpan(kind, status, attrs string) {
	switch kind {
	case "tool":
		s.ToolCalls++
		return
	case "compact":
		if status == "ok" {
			s.Compacts++
		}
		return
	case "attempt":
	default:
		return
	}
	s.Attempts++
	if status == "error" {
		s.Errors++
	}
	var in, out, cr, cw uint64
	var src string
	if attrs != "" {
		var m map[string]json.RawMessage
		if json.Unmarshal([]byte(attrs), &m) == nil {
			num := func(k string) uint64 {
				var v uint64
				_ = json.Unmarshal(m[k], &v)
				return v
			}
			in, out, cr, cw = num("input"), num("output"), num("cache_read"), num("cache_write")
			_ = json.Unmarshal(m["usage_source"], &src)
		}
	}
	if src != "Reported" {
		s.Missing++
		return
	}
	s.Reported++
	s.Input += in
	s.Output += out
	s.CacheRead += cr
	s.CacheWrite += cw
}

// —— 用量汇总（Mortise docs/74 W1b）——
//
// 按「会话 × 本地日期」累加 span 用量：检查点提交时，新写入的 attempt / turn span 计入它开始那天。
// 同一 span id 再次提交（覆盖更新）不重复计。会话删除时它的汇总行一起删掉，所以已删除会话不计。
// 智能体名在查询时取会话行（复盘会话的定义是 reviewer，计在 reviewer 名下）。

// UsageDay span 开始时间所在的本地日期（YYYY-MM-DD），汇总按它分天。
func UsageDay(t time.Time) string { return t.Local().Format("2006-01-02") }

// UsageDelta 一条 span 对汇总的贡献：turn span 计一个回合；attempt span 计一次尝试与厂商报告的 token（口径同 Stats.AddSpan）。
// 其余种类返回零值与 false。
func UsageDelta(sp Span) (d UsageRow, ok bool) {
	switch sp.Kind {
	case "turn":
		d.Turns = 1
		return d, true
	case "attempt":
		var st Stats
		st.AddSpan(sp.Kind, sp.Status, string(sp.Attrs))
		d.Attempts, d.Input, d.Output, d.CacheRead, d.CacheWrite = 1, st.Input, st.Output, st.CacheRead, st.CacheWrite
		return d, true
	}
	return d, false
}

// UsageRow 一个智能体的用量合计。Sessions 是窗口内有用量的不同会话数。
type UsageRow struct {
	Agent      string `json:"agent"`
	Sessions   int    `json:"sessions"`
	Turns      int    `json:"turns"`
	Attempts   int    `json:"attempts"`
	Input      uint64 `json:"input"`
	Output     uint64 `json:"output"`
	CacheRead  uint64 `json:"cache_read"`
	CacheWrite uint64 `json:"cache_write"`
}

// Add 把 d 的计数加进 r（不动 Agent / Sessions）。
func (r *UsageRow) Add(d UsageRow) {
	r.Turns += d.Turns
	r.Attempts += d.Attempts
	r.Input += d.Input
	r.Output += d.Output
	r.CacheRead += d.CacheRead
	r.CacheWrite += d.CacheWrite
}

// UsageSummarizer 可选：按智能体汇总用量（Mortise docs/74 W1b）。
type UsageSummarizer interface {
	// UsageSummary since（YYYY-MM-DD，含当天；空 = 全部）以来，按定义名合计。agents 非空时只要这些定义；
	// 未绑定定义的会话不计。结果按 Agent 排序。
	UsageSummary(ctx context.Context, since string, agents []string) ([]UsageRow, error)
}

// ShellHash 计算 Config 的外壳哈希（与存储一致：JSON 的 sha256 十六进制）。
func ShellHash(c *session.Config) (string, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return HashBytes(b), nil
}

// HashBytes 内容哈希（sha256 十六进制），外壳与定义共用。
func HashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// PruneStore 可选：过期数据清理（D 组）：只删早于 before、而且已经没用的观测与记账行——
// 已用或已过期的待回复、已派发或死信的外发、trace 事件。会话日志、未用的待回复、
// 未派发的外发一律不动。返回删除的行数。宿主启动时与定期调用（保留期见约束清单）。
type PruneStore interface {
	Prune(ctx context.Context, before time.Time) (int, error)
}

// TraceStore 是 trace 事件表（08 8.7）：一次任务的全部信封共享 trace id，
// explain 按 trace 列出经过的会话、信封、工具与拒绝原因。事件只用于观测，不参与恢复。
type TraceStore interface {
	// RecordTrace 追加一条 trace 事件（At 为零时由实现补当前时间）。
	RecordTrace(ctx context.Context, ev TraceEvent) error
	// TraceEvents 按发生顺序列出某个 trace 的全部事件。
	TraceEvents(ctx context.Context, trace string) ([]TraceEvent, error)
}

// TraceEvent 一条 trace 记录。Kind 约定：envelope / session / tool / guard_denied。
type TraceEvent struct {
	Trace   string
	Session string
	Kind    string
	Detail  string
	At      int64 // 毫秒
}
