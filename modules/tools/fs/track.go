package fs

// 读后写（2026-11-04 审查 P1-43）：覆盖或编辑一个已存在的文件之前，本会话必须读过它，且读过之后
// 文件没被别人改过。否则模型可能覆盖它从没看过的内容，或在用户改过之后用旧内容写回。
// 新建文件不受限制。按会话记录每个文件最后一次读 / 写时的修改时间与大小；
// 文本且不大的文件另留一份内容副本，冲突时用来指出首个不同的行（docs/98 6.3 第 15 条）。

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// TrackMaxFiles 每个会话记住的文件数上限；超出时整表清空重来（之后的写需要重新读一次）。
const TrackMaxFiles = 4096

const (
	// TrackBodyMaxBytes 单个文件留内容副本的大小上限；超过的只记大小与修改时间。
	TrackBodyMaxBytes = 256 << 10
	// TrackBodyBudget 每个会话留内容副本的总字节上限；用完后只记大小与修改时间。
	TrackBodyBudget = 16 << 20
	// TrackBodyGlobalBudget 全部会话留内容副本的总字节上限；用完后只记大小与修改时间。
	TrackBodyGlobalBudget = 64 << 20
	// trackDiffLineRunes 首个不同的行两边各显示的最多字符数。
	trackDiffLineRunes = 200
)

type stamp struct {
	mod     int64
	size    int64
	regular bool   // 普通文件；管道、设备等读起来会卡住的路径不留内容副本
	body    string // 读 / 写时的内容副本；kept 为 false 时没有
	kept    bool
}

// Tracker 记录各会话读过 / 写过的文件状态。零值可用；nil 表示不检查。
type Tracker struct {
	mu    sync.Mutex
	seen  map[string]map[string]stamp // 会话 → 绝对路径 → 状态
	kept  map[string]int64            // 会话 → 已留内容副本的字节数
	total int64                       // 全部会话已留内容副本的字节数
}

func stampOf(p string) (stamp, bool) {
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return stamp{}, false
	}
	return stamp{mod: st.ModTime().UnixNano(), size: st.Size(), regular: st.Mode().IsRegular()}, true
}

// withBody 补一份内容副本：普通文本文件、不超过上限、且读到的字节数与 stat 一致时才留。
func (s stamp) withBody(p string) stamp {
	if !s.regular || s.size > TrackBodyMaxBytes {
		return s
	}
	b, err := os.ReadFile(p)
	if err != nil || int64(len(b)) != s.size || isBinary(b) {
		return s
	}
	s.body, s.kept = string(b), true
	return s
}

func (s stamp) describe() string {
	// 精确到毫秒：冲突常常只差几十毫秒，秒级时间戳会显示成同一个时间。
	return fmt.Sprintf("大小 %d 字节，修改时间 %s", s.size, time.Unix(0, s.mod).Format("2006-01-02T15:04:05.000Z07:00"))
}

// Note 记下本会话看到的文件当前状态（读完、写完后调用）。
func (t *Tracker) Note(cx *toolhub.Cx, p string) {
	if t == nil {
		return
	}
	s, ok := stampOf(p)
	if !ok {
		return
	}
	t.record(sessionOf(cx), p, s.withBody(p))
}

// record 记账（Note 的后半段）：存下状态，并按单会话与全局两个上限决定这份内容副本留不留。
// 旧副本被新记录取代、整表清空时，额度一并回收；任一上限用完，新记录只留大小与修改时间。
func (t *Tracker) record(sid, p string, s stamp) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.seen == nil {
		t.seen = map[string]map[string]stamp{}
		t.kept = map[string]int64{}
	}
	m := t.seen[sid]
	if m == nil || len(m) >= TrackMaxFiles {
		m = map[string]stamp{}
		t.seen[sid] = m
		t.total -= t.kept[sid] // 整表清空：该会话的副本全部释放
		t.kept[sid] = 0
	}
	prev := m[p]
	freed := int64(0)
	if prev.kept {
		freed = int64(len(prev.body)) // 旧副本被新记录取代
	}
	n, g := t.kept[sid]-freed, t.total-freed
	if s.kept && (n+int64(len(s.body)) > TrackBodyBudget || g+int64(len(s.body)) > TrackBodyGlobalBudget) {
		s.body, s.kept = "", false // 任一上限用完：只记大小与修改时间
	}
	if s.kept {
		n += int64(len(s.body))
		g += int64(len(s.body))
	}
	t.kept[sid], t.total = n, g
	m[p] = s
}

// Check 写一个文件之前校验：文件不存在（新建）通过；存在时必须本会话读过且之后没被改过。
// 冲突时（docs/98 6.3 第 15 条）报错带上记录值与当前值的大小、修改时间，
// 留有内容副本时再给首个不同的行的行号与两边内容。
func (t *Tracker) Check(cx *toolhub.Cx, p, display string) error {
	if t == nil {
		return nil
	}
	cur, exists := stampOf(p)
	if !exists {
		return nil
	}
	t.mu.Lock()
	prev, ok := t.seen[sessionOf(cx)][p]
	t.mu.Unlock()
	if !ok {
		return fmt.Errorf("%s 已存在但本会话还没读过：先用 read_file 读一遍再改（避免覆盖没看过的内容）", display)
	}
	if prev.mod != cur.mod || prev.size != cur.size {
		return fmt.Errorf("%s 在上次读取之后被改过（可能是用户或别的程序）：先用 read_file 重新读，再在最新内容上修改\n  记录值：%s\n  当前值：%s%s",
			display, prev.describe(), cur.describe(), lineDiffHint(prev, cur, p))
	}
	return nil
}

// lineDiffHint 记录值与当前值首个不同的行；给不出（没留副本、读不到当前内容）时返回空串。
func lineDiffHint(prev, cur stamp, p string) string {
	if !prev.kept || !cur.regular || cur.size > TrackBodyMaxBytes {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil || int64(len(b)) != cur.size {
		return ""
	}
	n, a, c, ok := firstDiffLine(prev.body, string(b))
	if !ok {
		return "\n  两版内容逐行相同，只有修改时间变了"
	}
	return fmt.Sprintf("\n  首个不同的行：第 %d 行\n    记录：%s\n    当前：%s", n, clipLine(a), clipLine(c))
}

// firstDiffLine 两份内容首个不同的行（1 起）与两边内容；一边多出的行也算不同，另一边记「（无此行）」。
// 逐行相同返回 ok=false。
func firstDiffLine(old, cur string) (n int, a, c string, ok bool) {
	ol, cl := splitLines(old), splitLines(cur)
	for i := 0; i < len(ol) || i < len(cl); i++ {
		a, c = "（无此行）", "（无此行）"
		if i < len(ol) {
			a = ol[i]
		}
		if i < len(cl) {
			c = cl[i]
		}
		if a != c {
			return i + 1, a, c, true
		}
	}
	return 0, "", "", false
}

func splitLines(s string) []string {
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n"), "\n")
}

func clipLine(s string) string {
	if r := []rune(s); len(r) > trackDiffLineRunes {
		return string(r[:trackDiffLineRunes]) + "…"
	}
	return s
}

func sessionOf(cx *toolhub.Cx) string {
	if cx == nil {
		return ""
	}
	return cx.SessionID
}
