package host

// 会话句柄查询、信箱启动扫描与发件箱周期重试。会话之间没有关系：内核只按会话 id 投递（Mortise docs/89 §1.2）。

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Sevyn17/tenon/runtime/store"
)

// Get 返回已打开会话的句柄。
func (h *Host) Get(id string) (Handle, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	a, ok := h.actors[id]
	if !ok {
		return Handle{}, false
	}
	return Handle{a}, true
}

// Untrusted 已打开会话的当前回合是否含不可信输入（未打开返回 false）。
func (h *Host) Untrusted(id string) bool {
	hd, ok := h.Get(id)
	return ok && hd.Agent().Ctx.Untrusted()
}

// TrustOf 可信度标记（Command.Trust）：true → "untrusted"，false → ""（缺省可信）。
func TrustOf(untrusted bool) string {
	if untrusted {
		return "untrusted"
	}
	return ""
}

// ReplyHeaderEntry 从回投正文头取条目 id（applyNotices 写 meta 用；回投方（产品 collab）按「[…；条目 <id>]」写正文头，信封 id 用 rp- 前缀）。
func replyHeaderEntry(body string) string {
	const mark = "；条目 "
	head, _, _ := strings.Cut(body, "\n")
	i := strings.LastIndex(head, mark)
	if i < 0 {
		return ""
	}
	return strings.TrimSuffix(head[i+len(mark):], "]")
}

// truncateBytes 按字节截断（不切断 UTF-8 字符），截断时末尾加"…"。
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "…"
}

// ScanMail 启动扫描（docs/76 §4.5）：打开信箱里有可唤醒信件（input / notice / queued）、未删除的会话，不论状态。
// 上次进程退出时停在 active 的会话、子会话的未消费信件，靠它在重启后得到处理。
func (h *Host) ScanMail(ctx context.Context) (int, error) {
	kinds := []string{store.InboxInput, store.InboxNotice, store.InboxQueued}
	var ids []string
	if sc, ok := h.DB.(store.MailScanner); ok {
		var err error
		if ids, err = sc.SessionsWithMail(ctx, kinds, ScanBatch); err != nil {
			return 0, err
		}
	} else {
		for _, st := range []string{store.StatusActive, store.StatusSleeping} {
			got, err := h.DB.SessionsWithStatus(ctx, st, ScanBatch)
			if err != nil {
				return 0, err
			}
			for _, id := range got {
				if items, err := h.DB.Inbox(ctx, id); err == nil && wakeable(items) {
					ids = append(ids, id)
				}
			}
		}
	}
	n := 0
	for _, id := range ids {
		if _, err := h.Open(ctx, id); err == nil {
			n++
		}
	}
	return n, nil
}

// OutboxRetryEvery 发件箱周期重试间隔（docs/76 §4.5）：临时失败交还的外发不必等下一次检查点或重启。
const OutboxRetryEvery = 30 * time.Second

// OutboxLoop 每 every 派发一次发件箱，直到 ctx 结束；宿主关闭后不再派发。
func (h *Host) OutboxLoop(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = OutboxRetryEvery
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.flushMu.Lock()
			closed := h.closed
			h.flushMu.Unlock()
			if closed {
				return
			}
			if _, err := h.FlushOutbox(ctx); err != nil && ctx.Err() == nil {
				h.publish("", "mail.failed", map[string]any{"error": err.Error()})
			}
		}
	}
}
