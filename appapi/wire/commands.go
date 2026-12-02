package wire

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
)

// 错误码（10.7）：按客户端要做的决定划分。
const (
	CodeBadRequest    = "bad_request"
	CodeInvalid       = "invalid"
	CodeNotFound      = "not_found"
	CodeClosed        = "closed"
	CodeNotIdle       = "not_idle"
	CodeBusy          = "busy"
	CodeConflict      = "conflict"
	CodeDenied        = "denied"
	CodeNeedConfirm   = "need_confirm"
	CodeCursorExpired = "cursor_expired"
	CodeUnauthorized  = "unauthorized"
	CodeForbidden     = "forbidden"
	CodeUnsupported   = "unsupported"
	CodeInternal      = "internal"
)

// conflict 的 details.reason。
const (
	ConflictExists   = "exists"
	ConflictAnswered = "answered"
	ConflictStale    = "stale"
	ConflictLeased   = "leased"
)

// —— 命令参数与结果（10.4）——

// ProtocolRange 客户端支持的协议版本区间。
type ProtocolRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// HelloArgs hello：客户端自报名字与协议区间。
type HelloArgs struct {
	Client   string        `json:"client"`
	Protocol ProtocolRange `json:"protocol"`
}

// HelloResult hello 的结果：协商出的协议版本、服务端身份、能力清单与运行环境。
type HelloResult struct {
	Protocol     int       `json:"protocol"`
	Server       string    `json:"server"`
	Principal    Principal `json:"principal"`
	Capabilities []string  `json:"capabilities"`
	Model        string    `json:"model"`
	Workdir      string    `json:"workdir"`
	MaxOutput    int       `json:"max_output"` // tool_result 线上截断阈值（字节）
	// Extensions 装配的产品扩展（docs/61 3.2）；没有扩展时不给，旧客户端忽略。
	Extensions []ExtensionInfo `json:"extensions,omitempty"`
}

// ExtensionInfo hello.extensions 的一项：产品扩展的命名空间与版本。
type ExtensionInfo struct {
	Namespace string `json:"namespace"`
	Version   string `json:"version,omitempty"`
}

// SessionArgs 只带一个会话 id 的命令参数（session.get / stats / delete 等）。
type SessionArgs struct {
	Session string `json:"session"`
}

// ListArgs sessions.list 的分页与过滤条件。
type ListArgs struct {
	Cursor int64 `json:"cursor,omitempty"`
	Limit  int   `json:"limit,omitempty"`
	All    bool  `json:"all,omitempty"`
	// Pinned 只列置顶的会话（不分页，最多 limit 条；含子会话与否同 all）。
	Pinned bool `json:"pinned,omitempty"`
	// Workdir 非空：只列工作目录与它相同（规范化后比较，Windows 不分大小写）的会话。
	// 缺省列全部目录的会话（Mortise docs/89 K2）；viewer 与扩展命令里的进程内调用只能看当前工作区（docs/63 W-3），
	// 缺省就按当前工作区列，给别的目录返回 forbidden。
	Workdir string `json:"workdir,omitempty"`
	// 以下三项要服务端报能力 sessions.query（客户端改进 M7）；不支持的服务端返回 unsupported（旧服务端会静默忽略，
	// 所以先查能力再用）。
	//
	// Query 非空：只列标题或任一条用户消息（前 200 字）包含它的会话，不区分 ASCII 大小写，% _ \ 按字面匹配。
	// 工作区、all、archived 照常生效；不能和 pinned 同用。
	Query string `json:"query,omitempty"`
	// Archived 已归档的会话：""（缺省）= 排除，"only" = 只要已归档的，"include" = 都要。
	// 缺省列表、置顶列表都排除已归档的。
	Archived string `json:"archived,omitempty"`
	// Agent 非空：只列绑定这个定义名的会话（要能力 sessions.query）。工作区、all、archived 照常生效。
	Agent string `json:"agent,omitempty"`
	// WorkspaceID 非空：只列属于这个工作区（WorkspaceID(workspace) 等于它）的会话，优先于 all_workspaces。
	// 不是当前工作区时等同跨工作区读，只给 operator（Mortise docs/74 W4a）。找不到对应工作区时返回空列表。
	WorkspaceID string `json:"workspace_id,omitempty"`
	// Meta 非空：只列业务键里每个点分路径（如 "collab.parent"）的值都等于给定值的会话（要能力 sessions.query）。
	// 内核不认识任何键（Mortise docs/89 §会话关系）：父子等关系由产品写进业务键，按它过滤。
	Meta map[string]string `json:"meta,omitempty"`
	// ExcludeMeta 非空：不列业务键里任一路径有非空值的会话（如左栏排除子会话 collab.parent、复盘会话）。
	// 置顶列表同样生效；要能力 sessions.query，不支持的服务端返回 unsupported。
	ExcludeMeta []string `json:"exclude_meta,omitempty"`
}

// sessions.list 的 archived 取值。
const (
	ArchivedOnly    = "only"
	ArchivedInclude = "include"
)

// FollowupsArgs session.followups：某回合（缺省最后一个结束的回合）之后的建议追问。
type FollowupsArgs struct {
	Session string `json:"session"`
	Turn    uint32 `json:"turn,omitempty"`
}

// FollowupsResult session.followups 的结果：某回合之后的建议追问。
type FollowupsResult struct {
	Turn  uint32   `json:"turn"`
	Items []string `json:"items"` // 最多 4 条，每条一句话
}

// FeedbackArgs feedback.set：给一条 assistant 条目打分（up / down），vote 为空串表示撤销；note 可选（≤ 2000 字节）。
type FeedbackArgs struct {
	Session string `json:"session"`
	Entry   string `json:"entry"` // 条目 id
	Vote    string `json:"vote"`  // up / down / ""
	Note    string `json:"note,omitempty"`
}

// Feedback 一条反馈。
type Feedback struct {
	Entry string `json:"entry"`
	Vote  string `json:"vote"`
	Note  string `json:"note,omitempty"`
	By    string `json:"by"`
	At    int64  `json:"at"`
}

// FeedbackListResult feedback.list 的结果。
type FeedbackListResult struct {
	Items []Feedback `json:"items"`
}

// UpdateArgs session.update：只改给了的字段。title 为空串表示清掉标题（界面回退显示 id）。
type UpdateArgs struct {
	Session string  `json:"session"`
	Title   *string `json:"title,omitempty"`
	Pinned  *bool   `json:"pinned,omitempty"`
	// Archived 归档（true）或恢复（false），要能力 sessions.query（客户端改进 M7）。归档同时取消置顶；
	// archived:true 与 pinned:true 同给返回 invalid；给已归档的会话置顶返回 conflict（reason archived），
	// 同一次请求带 archived:false 先恢复则可以。往已归档的会话 session.send 会自动恢复。
	Archived *bool `json:"archived,omitempty"`
	// Meta 改界面业务键（docs/89 §1.4 set_meta）：键是 "ui.<名字>"（名字 1–64 个字母、数字、_、-），存进 bizMeta 的 ui 对象；
	// 值为 null 删除该键。其他键（pinned、archived、collab、fork…）返回 invalid；单个值序列化后不超过 4 KiB，
	// 一次最多 16 个键，ui 对象合计不超过 16 KiB。
	Meta map[string]any `json:"meta,omitempty"`
}

// ListResult sessions.list 的结果：一页会话与下一页游标。
type ListResult struct {
	Items []SessionInfo `json:"items"`
	Next  int64         `json:"next"`
}

// CreateArgs session.create：会话 id、定义名、client_id（同 id 重发返回已建会话）。
type CreateArgs struct {
	Session    string `json:"session,omitempty"`
	Definition string `json:"definition,omitempty"`
	ClientID   string `json:"client_id,omitempty"`
	// Source / Ref 会话来源与来源内的引用（如 automation 与任务 id，docs/57 4.2 钩子 3）：记在会话元数据里，
	// 快照与列表行带回。各不超过 128 字节、不含控制字符。
	Source string `json:"source,omitempty"`
	Ref    string `json:"ref,omitempty"`
	// Title 初始标题（同 session.update 的规则）；给了就不再用第一条消息兜底起标题。
	Title string `json:"title,omitempty"`
	// Workdir 新会话的工作目录（绝对路径，原样保存；空 = 无目录会话，Mortise docs/89 §3.3）。
	Workdir string `json:"workdir,omitempty"`
}

// SubscribeArgs session.subscribe：订阅某会话的事件（可含子会话）。
type SubscribeArgs struct {
	Session  string `json:"session"`
	After    *int64 `json:"after,omitempty"`
	Children bool   `json:"children,omitempty"`
}

// EntriesArgs session.entries：按区间或尾部条数取会话条目。
type EntriesArgs struct {
	Session string `json:"session"`
	From    *int   `json:"from,omitempty"`
	To      *int   `json:"to,omitempty"`
	Tail    int    `json:"tail,omitempty"`
	// Turn 只取这个回合的全部条目（要能力 entries.turn，客户端改进 M8）；与 from / to / tail 互斥。
	// 回合不存在返回 invalid。
	Turn *uint32 `json:"turn,omitempty"`
}

// EntriesResult session.entries 的结果：条目数组与它们在完整日志里的位置。
type EntriesResult struct {
	Entries []Entry `json:"entries"`
	Base    int     `json:"base"`
	Len     int     `json:"len"`
}

// SendArgs Content 与 Text 二选一。
type SendArgs struct {
	Session  string `json:"session"`
	Content  []Part `json:"content,omitempty"`
	Text     string `json:"text,omitempty"`
	ClientID string `json:"client_id"`
	// Queue 排队（hello 能力 send.queue，客户端改进 M12 协议T20）：回合进行中不插进当前回合，
	// 回合结束后单独开回合；空闲时与普通发送相同。旧服务端忽略这个字段（按插入处理）。
	Queue bool `json:"queue,omitempty"`
}

// SendResult session.send 的结果：受理的回合与条目。
type SendResult struct {
	ClientID string `json:"client_id"`
	Queued   bool   `json:"queued"`
}

// SteerArgs session.steer：回合进行中插话或改向。
type SteerArgs struct {
	Session  string `json:"session"`
	Text     string `json:"text"`
	ClientID string `json:"client_id"`
}

// UnqueueArgs session.unqueue：取消一条排队的输入（能力 send.queue）。ID 是发送时的 client_id。
type UnqueueArgs struct {
	Session string `json:"session"`
	ID      string `json:"id"`
}

// UnqueueResult session.unqueue 的结果：removed=false 表示没有这条、已开始处理或已取消。
type UnqueueResult struct {
	Removed bool `json:"removed"`
}

// RewindArgs session.rewind：把日志截断到某回合首条用户输入。
type RewindArgs struct {
	Session  string `json:"session"`
	ToTurn   uint32 `json:"to_turn"`
	IfCursor *int64 `json:"if_cursor,omitempty"`
}

// RewindResult session.rewind 的结果：截断后的日志长度与游标。
type RewindResult struct {
	To int `json:"to"`
}

// CompactArgs session.compact：手动触发一次上下文压缩。
type CompactArgs struct {
	Session  string `json:"session"`
	Upto     *int   `json:"upto,omitempty"`
	IfCursor *int64 `json:"if_cursor,omitempty"`
}

// CompactResult session.compact 的结果：压缩后的日志长度与摘要条目。
type CompactResult struct {
	Summary      string `json:"summary"`
	Upto         int    `json:"upto"`
	TokensBefore int    `json:"tokens_before,omitempty"`
	TokensAfter  int    `json:"tokens_after,omitempty"`
}

// ForkArgs session.fork：把当前会话分叉成新的子会话。
type ForkArgs struct {
	Session string `json:"session"`
	To      string `json:"to,omitempty"`
	Upto    *int   `json:"upto,omitempty"`
	// UptoTurn 分叉到第 N 回合起点（不含第 N 回合），等价于 upto = 第 N 回合首条条目的下标；
	// N = 最后一回合 + 1 时分叉整个会话。要能力 entries.turn（客户端改进 M8）；与 upto 互斥；
	// N < 1 或 N > 最后一回合 + 1 返回 invalid。
	UptoTurn *uint32 `json:"upto_turn,omitempty"`
	Origin   string  `json:"origin,omitempty"` // fork / side
	IfCursor *int64  `json:"if_cursor,omitempty"`
	ClientID string  `json:"client_id,omitempty"`
}

// SetWorkdirArgs session.set_workdir（Mortise docs/89 §3.3）：改会话的工作目录。workdir 是绝对路径，原样保存（保留大小写）。
// 回合进行中返回 not_idle；空闲时立即生效，并往会话写一条系统条目。workdir 为空（清除目录）暂时返回 invalid：
// 组件仍按装配时的目录执行，清空要等 K9 按会话取目录后再放开。
type SetWorkdirArgs struct {
	Session string `json:"session"`
	Workdir string `json:"workdir"`
}

// SettingsArgs session.settings：读会话设置。
type SettingsArgs struct {
	Session  string  `json:"session"`
	MaxSteps *uint32 `json:"max_steps,omitempty"`
	// Model 换模型（models.list 里的 id）；回合中到步边界生效。
	Model *string `json:"model,omitempty"`
	// Reasoning 推理强度：ReasoningEfforts 之一，"" = 回到厂商缺省；回合中到步边界生效。
	Reasoning *string `json:"reasoning,omitempty"`
}

// WorkspaceInfo 一个工作区（项目目录）。workspace.reload 的结果、最近目录列表的一项。
type WorkspaceInfo struct {
	// ID 稳定 id（WorkspaceID：工作区键的 sha256 前 16 位十六进制）。地址栏、链接用它，不暴露路径；目录改名即新工作区。
	ID      string `json:"id"`
	Path    string `json:"path"` // 绝对路径
	Name    string `json:"name"` // 最后一级目录名
	Current bool   `json:"current,omitempty"`
	// OpenedAt 最近一次打开（毫秒）；0 = 没记录。
	OpenedAt int64 `json:"opened_at,omitempty"`
	// Missing 目录已经不存在（最近列表里的旧记录）。
	Missing bool `json:"missing,omitempty"`
}

// WorkspaceID 工作目录的稳定 id：先规范化（filepath.Clean，Windows 下转小写，同 store.WorkdirKey）再取 sha256 前 16 位十六进制。
// 同一目录大小写、斜杠不同得到同一个 id。空返回空。
func WorkspaceID(dir string) string {
	if dir == "" {
		return ""
	}
	key := filepath.Clean(dir)
	if filepath.Separator == '\\' {
		key = strings.ToLower(key)
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

// LocateArgs session.locate（Mortise docs/72 B2）：会话属于哪个工作区；给了 entry 时再报它所在的回合。
// 只给本机操作者（同 sessions.list {all_workspaces}）：会话不必属于当前工作区。
type LocateArgs struct {
	Session string `json:"session"`
	Entry   string `json:"entry,omitempty"`
}

// LocateResult session.locate 的结果。Workspace 是会话行的工作区键（空 = 不属于任何工作区），WorkspaceID 是它的稳定 id
// （WorkspaceInfo.id 同一算法）。给了 entry 才有 Turn / Rewound：Rewound = 条目已被回退移进归档；条目不存在返回 not_found。
type LocateResult struct {
	Workspace   string `json:"workspace"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	Turn        uint32 `json:"turn,omitempty"`
	Rewound     bool   `json:"rewound,omitempty"`
}

// WorkspaceReloadArgs workspace.reload：在当前目录上重建运行时（重读 profile、插件包、插件读的外部配置）。
// 有会话正在跑回合时缺省返回 not_idle（details.running = 会话数，details.sessions = 会话 id）；
// Force 时先取消这些回合再重建。成功后旧连接会被断开，客户端重连后重新 hello。
// 新配置起不来时回到原来的配置，返回 invalid（details.reverted = true，运行时照常可用）。hello 能力 reload。
type WorkspaceReloadArgs struct {
	Force bool `json:"force,omitempty"`
}

// WorkspaceReloadResult workspace.reload 的结果：重建后的工作区。
type WorkspaceReloadResult struct {
	Workspace WorkspaceInfo `json:"workspace"`
}

// ModelInfo models.list 的一项。
type ModelInfo struct {
	ID       string `json:"id"`
	Alias    bool   `json:"alias,omitempty"`
	Provider string `json:"provider"`
	Name     string `json:"name,omitempty"`
	// Label 界面显示名（如「DeepSeek 日常 · deepseek-chat」）；空 = 显示 id。
	Label         string `json:"label,omitempty"`
	ContextWindow int    `json:"context_window,omitempty"`
	Images        bool   `json:"images,omitempty"`
	Reasoning     bool   `json:"reasoning,omitempty"`
	// Efforts 能设的推理强度（session.settings {reasoning}），从低到高；空 = 这个模型不能调。
	Efforts []string `json:"efforts,omitempty"`
	// Available 提供方凭证可用；为假时 Reason 说明（如缺环境变量），选它会在调用时失败。
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// ModelsListResult models.list 的结果：可用模型清单。
type ModelsListResult struct {
	Models  []ModelInfo `json:"models"`
	Default string      `json:"default"` // 新会话的缺省模型
	// Effective 新会话的缺省模型实际落到哪、凭据从哪来、由哪项设置决定；旧服务端没有这个字段。
	Effective *EffectiveModel `json:"effective,omitempty"`
}

// EffectiveModel 当前生效的缺省模型（models.list 的 effective）。
type EffectiveModel struct {
	Model    string `json:"model"`              // 同 ModelsListResult.Default（别名或 provider/model）
	Provider string `json:"provider,omitempty"` // 计划第一项的提供方
	Protocol string `json:"protocol,omitempty"` // openai-chat / anthropic-messages / 产品自定协议 ……
	BaseURL  string `json:"base_url,omitempty"`
	Name     string `json:"name,omitempty"`  // 厂商模型名
	Label    string `json:"label,omitempty"` // 界面显示名（同 ModelInfo.Label）
	// CredKind 凭据来源：env（环境变量）、none（不需要凭据）、other，或产品自定的种类。
	CredKind string `json:"cred_kind"`
	// CredLabel 给人看的凭据来源，如「环境变量 DEEPSEEK_API_KEY」「我的模型：DeepSeek 日常」「平台账号」。
	CredLabel string `json:"cred_label,omitempty"`
	// Origin 由哪项设置决定：flag（命令行参数）、env（环境变量）、profile（某层 profile）、auto（自动选择）、
	// builtin（内置缺省）；config = 配置给的但宿主没细分；"" = 应用直接指定。
	Origin string `json:"origin,omitempty"`
	// OriginRef 补充：参数名（-model）、变量名（<APP>_MODEL）、文件路径，或自动选择的理由。
	OriginRef string `json:"origin_ref,omitempty"`
	// Available 凭据现在可用；为假时 Reason 说明。
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// Notice 回落提示：显式选的缺省模型解析不了、改用了这个时写明原因；空 = 没有回落。
	Notice string `json:"notice,omitempty"`
}

// SettingsResult session.settings 的结果。
type SettingsResult struct {
	Settings  Settings `json:"settings"`
	Committed bool     `json:"committed"`
}

// Response interaction.respond 的回答：approval 用 Approve / Scope，question 用 Text，带 schema 的用 Value。
type Response struct {
	Approve *bool           `json:"approve,omitempty"`
	Scope   string          `json:"scope,omitempty"` // once / session
	Text    *string         `json:"text,omitempty"`
	Value   json.RawMessage `json:"value,omitempty"`
}

// RespondArgs interaction.respond：回答一个待应答的交互。
type RespondArgs struct {
	Interaction string   `json:"interaction"`
	Response    Response `json:"response"`
	ClientID    string   `json:"client_id,omitempty"`
}

// RespondResult interaction.respond 的结果。
type RespondResult struct {
	Outcome string `json:"outcome"`
}

// InteractionsResult interactions 的结果：待应答的交互清单。
type InteractionsResult struct {
	Items []Interaction `json:"items"`
}

// ModeInfo 一个权限档位的摘要。
type ModeInfo struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Short   string   `json:"short,omitempty"` // 工具栏等窄处的简称；空 = 用 Label
	Builtin bool     `json:"builtin"`
	Widened []string `json:"widened,omitempty"`
	// Description 一句话说明（客户端改进 M10 T17）：内置档位是固定的中文说明，自定义档位取档位文件的 description；
	// 空 = 没写说明。
	Description string `json:"description,omitempty"`
}

// ModeListResult mode.list 的结果：可用档位清单。
type ModeListResult struct {
	Modes []ModeInfo `json:"modes"`
	// Default 新会话的缺省档位 id（客户端改进 M10）：permissions.toml 的 mode（或启动参数强制的档位）；
	// 它若是没确认过的放宽项目档位，这里给的是实际退回的内置档位。总是 modes 里的一项。
	// 空 = 服务端不知道（旧服务端，或档位实现没提供），客户端退回自己的假设。
	Default string `json:"default,omitempty"`
}

// ModeSetArgs mode.set：写一个档位的定义。
type ModeSetArgs struct {
	Session string `json:"session"`
	Mode    string `json:"mode"`
}

// ModeSetResult mode.set 的结果。
type ModeSetResult struct {
	State     Mode `json:"state"`
	Committed bool `json:"committed"`
}

// ArtifactGetArgs artifact.get：按 id 取一段工件内容。
type ArtifactGetArgs struct {
	Session string `json:"session"`
	Ref     string `json:"ref"`
	Offset  int    `json:"offset,omitempty"`
	Length  int    `json:"length,omitempty"`
}

// ArtifactGetResult artifact.get 的结果：base64 内容与元信息。
type ArtifactGetResult struct {
	MIME   string `json:"mime"`
	Size   int    `json:"size"`
	Text   string `json:"text,omitempty"`
	Base64 string `json:"base64,omitempty"`
}

// ArtifactPutArgs artifact.put：写一段工件内容。
type ArtifactPutArgs struct {
	Session string `json:"session"`
	MIME    string `json:"mime"`
	Base64  string `json:"base64"`
}

// ArtifactPutResult artifact.put 的结果：工件 id。
type ArtifactPutResult struct {
	Ref string `json:"ref"`
}

// TraceArgs trace.explain：按 trace id 取一条调用链的说明。
type TraceArgs struct {
	Trace string `json:"trace"`
}

// TraceResult trace.explain 的结果。
type TraceResult struct {
	Text string `json:"text"`
}

// TraceListArgs trace.list（Mortise docs/86 G12）：按会话、按回合分页列 span（要能力 trace.list）。
// Cursor 是上一页结果的 cursor（不透明）；Limit 缺省 500，最多 2000。Kinds 非空时只列这些种类（turn / step / attempt / tool / compact）。
type TraceListArgs struct {
	Session string   `json:"session"`
	Turn    *uint32  `json:"turn,omitempty"`
	Kinds   []string `json:"kinds,omitempty"`
	Cursor  string   `json:"cursor,omitempty"`
	Limit   int      `json:"limit,omitempty"`
}

// TraceSpan 一条 span：start / end 为 Unix 毫秒（end = 0 表示没有结束记录）。
// 父子：step 挂 turn，attempt / tool / compact 挂 step，run_code 的子调用（call_id 为 "<父>#<n>"）挂父调用。
// Entry 只对 tool span：attrs.call_id 对应的 tool_result 条目 id（找不到时省略，如子调用、回合被回退）；
// CallEntry 是发出这次调用的 assistant 条目 id（完整参数在它的 tool_calls 里）。
type TraceSpan struct {
	ID        string          `json:"id"`
	Parent    string          `json:"parent,omitempty"`
	Kind      string          `json:"kind"`
	Name      string          `json:"name,omitempty"`
	Status    string          `json:"status,omitempty"`
	Start     int64           `json:"start"`
	End       int64           `json:"end"`
	Turn      uint32          `json:"turn"`
	Attrs     json.RawMessage `json:"attrs,omitempty"`
	Entry     string          `json:"entry,omitempty"`
	CallEntry string          `json:"call_entry,omitempty"`
}

// TraceListResult trace.list 的结果：按 (start, id) 升序；cursor 非空表示还有下一页。
type TraceListResult struct {
	Spans  []TraceSpan `json:"spans"`
	Cursor string      `json:"cursor,omitempty"`
}

// Empty 没有结果内容的命令用它占位。
type Empty struct{}

// FilesArgs workspace.files：query 为空时给最近修改的文件，否则模糊匹配路径。
type FilesArgs struct {
	Query string `json:"query,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// FileInfo 工作区里的一个文件或目录。
type FileInfo struct {
	Path  string `json:"path"` // 相对工作目录，/ 分隔
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"` // Unix 毫秒
}

// FilesResult workspace.files 的结果：目录下的一页条目。
type FilesResult struct {
	Files     []FileInfo `json:"files"`
	Truncated bool       `json:"truncated"` // 工作区文件太多，只看了前一部分
}

// ConfigField 插件配置项的 Schema（plugins.list）。
type ConfigField struct {
	Key         string `json:"key"`
	Type        string `json:"type"`
	Default     string `json:"default,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Group       string `json:"group,omitempty"`
	Widget      string `json:"widget,omitempty"`
	// Elem slice / array / map 的元素 Kind（map 是值的 Kind），如 string、struct、map（客户端改进 M10 T18）；
	// 其余类型为空。客户端遇到 type=slice 且 elem 不是标量（struct、map、slice、interface），或 type=map 时，
	// 只读显示当前值、不要把它放进 plugins.set 的 config（表单还不会编辑这类值，写回会把它写坏）。
	Elem string `json:"elem,omitempty"`
}

// PluginInfo 一个已装配组件的状态与配置。
type PluginInfo struct {
	Name string `json:"name"`
	// Version 组件版本（component.Meta.Version，客户端改进 M10 T17）；空 = 组件没写。
	Version string `json:"version,omitempty"`
	// Description 一句话说明（component.Meta.Description）；空 = 组件没写（如外部进程插件、应用自带的组件）。
	Description string        `json:"description,omitempty"`
	On          bool          `json:"on"`
	Default     bool          `json:"default"`
	Source      string        `json:"source"`
	Effects     []string      `json:"effects"`
	Schema      []ConfigField `json:"schema"`
	// Config 当前进程生效的配置值（profile 合并后，未写的键不出现）。
	Config map[string]any `json:"config"`
	// Mandatory 强制插件：不能停用。
	Mandatory bool `json:"mandatory,omitempty"`
	// Pending 改过、要重启才生效（按 plugins.set 写入的文件重新合并的结果与当前进程不同）。
	Pending *PluginPending `json:"pending,omitempty"`
	// Risks 打开这个插件前要确认的风险（客户端改进 M11 T24），由 effects 推断：exec → exec，network → network，
	// system_prompt / rewrite_result → prompt；tools 不算。前端在打开带 exec 或 network 的插件时弹确认。
	Risks []string `json:"risks,omitempty"`
}

// PluginPending 重启后的开关与配置。
type PluginPending struct {
	On     bool           `json:"on"`
	Config map[string]any `json:"config"`
}

// ProfileScope 可写的一层 profile。
type ProfileScope struct {
	Scope    string `json:"scope"` // user / project
	Path     string `json:"path"`
	Revision string `json:"revision"` // 文件内容哈希；文件不存在为空串
	// Writable 为假时 plugins.set 不能写这一层（项目未受信），Reason 说明原因。
	Writable bool   `json:"writable"`
	Reason   string `json:"reason,omitempty"`
}

// PluginsListResult plugins.list 的结果。
type PluginsListResult struct {
	Plugins []PluginInfo `json:"plugins"`
	// Scopes 可写的 profile 层（没有时 plugins.set 返回 unsupported）。
	Scopes []ProfileScope `json:"scopes"`
	// Denied 项目层不能设的键（插件名 → 键），写项目层时会被拒绝。
	Denied map[string][]string `json:"denied,omitempty"`
}

// PluginsSetArgs 改一层 profile 里某插件的开关与配置：enabled 缺省不改；config 的键合并（值为 null 删除该键，
// 回到下层或缺省）。if_revision 是读到的那一层 revision，文件之后被改过返回 conflict（stale）。重启后生效。
type PluginsSetArgs struct {
	Name       string         `json:"name"`
	Enabled    *bool          `json:"enabled,omitempty"`
	Config     map[string]any `json:"config,omitempty"`
	Scope      string         `json:"scope"` // user / project
	IfRevision *string        `json:"if_revision,omitempty"`
}

// PluginsSetResult plugins.set 的结果：写入后的开关状态。
type PluginsSetResult struct {
	Revision string `json:"revision"`
	// Restart 恒为真：插件在进程启动时装配，改动重启后生效。
	Restart bool       `json:"restart"`
	Plugin  PluginInfo `json:"plugin"`
}

// 插件的风险项（PluginInfo.risks，plugins.list）；产品自己的风险提示可沿用同一组值。
const (
	RiskExec     = "exec"     // 会在本机执行命令
	RiskNetwork  = "network"  // 会连外部地址
	RiskWrite    = "write"    // 执行的命令不在只读沙箱里，可能改文件
	RiskConfig   = "config"   // 改内置插件的缺省配置
	RiskPrompt   = "prompt"   // 改模型看到的系统提示词或工具结果
	RiskCommands = "commands" // 界面按钮能调协议命令
)
