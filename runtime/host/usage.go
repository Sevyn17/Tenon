package host

// 回合用量事件（Mortise docs/89 §2.3、§11.2）：内核不记预算账，每回合结束发一条 usage 事件
// （会话 id、回合号、本回合 token 用量）。记账、上限与超限后的处理（调 cancel、挂起）都由产品订阅事件自己做。

// EventUsage 回合用量事件类型。Data 是 Usage。
const EventUsage = "usage"

// Usage 一个回合的 token 用量（usage 事件的数据）。
type Usage struct {
	Session    string `json:"session"`
	Turn       uint32 `json:"turn"`
	Input      uint64 `json:"input"`
	Output     uint64 `json:"output"`
	CacheRead  uint64 `json:"cache_read"`
	CacheWrite uint64 `json:"cache_write"`
}

// Total 四项之和。
func (u Usage) Total() uint64 { return u.Input + u.Output + u.CacheRead + u.CacheWrite }

// turnUsage 指定回合的 token 用量：从已提交历史里把该回合的 assistant 条目累加。
// turn == 0 时取最后一条 assistant 条目所属的回合。
func (a *actor) turnUsage(turn uint32) Usage {
	u := Usage{Session: a.id}
	if a.ag == nil {
		return u
	}
	entries := a.ag.Committed().Entries
	if turn == 0 {
		for i := len(entries) - 1; i >= 0; i-- {
			if entries[i].Item.Assistant != nil {
				turn = entries[i].Turn
				break
			}
		}
	}
	u.Turn = turn
	for _, e := range entries {
		if e.Turn != turn || e.Item.Assistant == nil {
			continue
		}
		au := e.Item.Assistant.Usage
		u.Input += au.Input
		u.Output += au.Output
		u.CacheRead += au.CacheRead
		u.CacheWrite += au.CacheWrite
	}
	return u
}

// EventCancelled 会话收到取消命令（Command Cancel）后发的事件：内核只取消本会话，连带取消由产品订阅后自己做。
const EventCancelled = "session.cancelled"

// EventRewound 会话回退（Command Rewind）提交后发的事件，data 带 to（截到的下标）与 corr_voided。
// 内核只截本会话的对话；回退连带的处理（如取消回退点之后派出的会话）由产品订阅后自己做。
const EventRewound = "session.rewound"
