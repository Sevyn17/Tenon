package apphost

// 进程内取当前运行时的 App（docs/57 4.2 钩子 1，docs/61 T0）：自动化调度器等进程内消费者用它直接调
// session.create / mode.set / session.send（App.Call），并用 App.Subscribe 等回合结束，不经协议连接。
// 重建运行时后返回的是新的 App，所以每次用时现取，不要缓存。

import "github.com/Sevyn17/tenon/appapi"

// CurrentApp 当前运行时的应用接口层；没有当前运行时（已关闭、重建失败且回不去）时为 nil。
func (m *RuntimeManager) CurrentApp() *appapi.App {
	ws := m.Current()
	if ws == nil || ws.Built == nil {
		return nil
	}
	return ws.Built.API
}
