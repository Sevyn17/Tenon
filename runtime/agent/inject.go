package agent

// 上下文注入（框架设计 12，T2b）：调模型前收集状态提交，按 key 只发变化，
// 渲染成 status 条目追加在本次请求末尾；压缩后另写一条 L2 快照条目并重置哈希。
// 写什么由 inject.Plan 算（纯函数，审查 P1-59），这里只收集和写入。

import (
	"github.com/Sevyn17/tenon/runtime/inject"
	"github.com/Sevyn17/tenon/runtime/reqlog"
)

func (a *Agent) injectStatuses(view *reqlog.CompactionView) error {
	if a.Core == nil {
		return nil
	}
	items := inject.Collect(a.Ctx, a.Statuses)
	if len(items) == 0 && len(a.Statuses) == 0 {
		return nil
	}
	history := a.Core.Context()
	ws := inject.Plan(items, history.Items, view != nil)
	for _, w := range ws {
		if view != nil {
			retained := history.Items[view.Upto-history.Base:]
			duplicate := false
			for index := len(retained) - 1; index >= 0; index-- {
				entry := retained[index].Item
				if entry.Kind == w.Kind {
					duplicate = entry.Injection.Text == w.Text
					break
				}
			}
			if duplicate {
				continue
			}
		}
		if err := a.Core.Inject(w.Kind, w.Text, w.Meta); err != nil {
			return err
		}
	}
	return nil
}
