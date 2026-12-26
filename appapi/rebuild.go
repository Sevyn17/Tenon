package appapi

import (
	"errors"
	"slices"
	"sync"

	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/runtime/bus"
)

// 先取 connSet.mu，再取 Conn.mu。换代期间新来的连接也属于旧 App。
type connSet struct {
	mu    sync.Mutex
	all   map[*Conn]struct{}
	state rebuildState
}

type rebuildState uint8

const (
	activeApp rebuildState = iota
	retiringApp
	unavailableApp
)

func (s *connSet) add(c *Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.all == nil {
		s.all = make(map[*Conn]struct{})
	}
	s.all[c] = struct{}{}
	if s.state != activeApp {
		c.retire(s.state)
	}
}

func (s *connSet) remove(c *Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.all, c)
}

func (s *connSet) advance(state rebuildState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if state <= s.state {
		return
	}
	s.state = state
	for c := range s.all {
		c.retire(state)
	}
}

// BeginRebuild 在关闭旧运行时前永久停用本 App 的连接订阅。宿主必须在换代结束时调用返回的函数，
// 仅在已通知传输换代（包括回落成功）时传 true；否则直接向旧连接发恢复提示，不能依赖已关闭的总线。
func (a *App) BeginRebuild() func(swapped bool) {
	a.connections.advance(retiringApp)
	return func(swapped bool) {
		if !swapped {
			a.connections.advance(unavailableApp)
		}
	}
}

const reconnectMessage = "runtime unavailable on this connection; reconnect or restart the application"

func (c *Conn) retire(state rebuildState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rebuild = state
	if c.closed {
		return
	}
	for id, pending := range c.pending {
		pending.cancel()
		delete(c.pending, id)
	}
	for id, sub := range c.subs {
		// 已经被总线判慢的订阅仍交还断点，不能因紧接着发生换代而吞掉。
		var slow *bus.ErrSlow
		if !slices.Contains(c.caps, CapReconnectEvent) || errors.As(sub.live.Err(), &slow) {
			c.lagSessionLocked(id)
			continue
		}
		sub.cancel()
		delete(c.subs, id)
		c.dropLocked(id, true)
	}
	if state == unavailableApp {
		n := wire.Notice{Level: wire.NoticeError, Source: "runtime", Text: reconnectMessage}
		c.queue = append(c.queue, c.envelope("", wire.EvNotice, 0, 0, n))
	}
	c.signalLocked()
}

// 只用于会话加载链。不改写有副作用的命令（尤其是回退）的回执。
func (c *Conn) readErrorLocked() error {
	if c.rebuild == activeApp {
		return nil
	}
	if c.rebuild == retiringApp && slices.Contains(c.caps, CapReconnectEvent) {
		return conflict(wire.ConflictRuntimeRebuilding, reconnectMessage)
	}
	return conflict(wire.ConflictRuntimeUnavailable, reconnectMessage)
}
