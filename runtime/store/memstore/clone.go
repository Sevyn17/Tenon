package memstore

// Tx 回滚用的状态快照（2026-11-04 审查 P1-55：原先 Tx 只是执行 fn，失败不回滚，一致性套件约束不了事务语义）。

import (
	"maps"
	"slices"

	"github.com/Sevyn17/tenon/runtime/store"
)

type snapshot struct {
	clock     int64
	sessions  map[string]*sess
	shells    map[string][]byte
	defs      map[string][]def
	inbox     map[string]*mailbox
	tools     map[string]map[string]*toolRow
	pending   map[string]store.Pending
	outbox    []outboxRow
	traces    []store.TraceEvent
	collSpecs map[string]store.CollectionSpec
	collDocs  map[string]map[string]*collDoc
	collVers  map[string]int
}

// snap 复制当前状态；调用方持 s.mu。
func (s *Store) snap() snapshot {
	sn := snapshot{clock: s.clock,
		sessions:  maps.Clone(s.sessions),
		shells:    maps.Clone(s.shells),
		defs:      make(map[string][]def, len(s.defs)),
		inbox:     make(map[string]*mailbox, len(s.inbox)),
		tools:     make(map[string]map[string]*toolRow, len(s.tools)),
		pending:   maps.Clone(s.pending),
		outbox:    append([]outboxRow(nil), s.outbox...),
		traces:    append([]store.TraceEvent(nil), s.traces...),
		collSpecs: maps.Clone(s.collSpecs),
		collDocs:  make(map[string]map[string]*collDoc, len(s.collDocs)),
		collVers:  maps.Clone(s.collVers),
	}
	for k, v := range s.defs {
		sn.defs[k] = append([]def(nil), v...)
	}
	for id, queue := range s.inbox {
		sn.inbox[id] = &mailbox{seen: maps.Clone(queue.seen), pending: slices.Clone(queue.pending)}
	}
	for k, m := range s.tools {
		cm := make(map[string]*toolRow, len(m))
		for id, r := range m {
			cr := *r
			cm[id] = &cr
		}
		sn.tools[k] = cm
	}
	for k, m := range s.collDocs {
		cm := make(map[string]*collDoc, len(m))
		for id, d := range m {
			cd := *d
			cm[id] = &cd
		}
		sn.collDocs[k] = cm
	}
	return sn
}

func (s *Store) writable(id string) *sess {
	current := s.sessions[id]
	if current == nil || current != s.sharedSessions[id] {
		return current
	}
	own := *current
	own.usage = maps.Clone(current.usage)
	own.entries = maps.Clone(current.entries)
	own.archive = slices.Clone(current.archive)
	own.requests = maps.Clone(current.requests)
	own.reqOrder = slices.Clone(current.reqOrder)
	own.spans = slices.Clone(current.spans)
	own.spanByID = maps.Clone(current.spanByID)
	own.events = slices.Clone(current.events)
	s.sessions[id] = &own
	return &own
}

func (s *Store) writableLive(id string) *sess {
	if s.live(id) == nil {
		return nil
	}
	return s.writable(id)
}

func (view *Store) finish() snapshot {
	view.mu.Lock()
	defer view.mu.Unlock()
	view.closed = true
	view.sharedSessions = nil
	return snapshot{
		clock: view.clock, sessions: view.sessions, shells: view.shells, defs: view.defs,
		inbox: view.inbox, tools: view.tools, pending: view.pending, outbox: view.outbox, traces: view.traces,
		collSpecs: view.collSpecs, collDocs: view.collDocs, collVers: view.collVers,
	}
}

// restore 恢复快照；调用方持 s.mu。
func (s *Store) restore(sn snapshot) {
	s.clock, s.sessions, s.shells, s.defs = sn.clock, sn.sessions, sn.shells, sn.defs
	s.inbox, s.tools, s.pending, s.outbox, s.traces = sn.inbox, sn.tools, sn.pending, sn.outbox, sn.traces
	s.collSpecs, s.collDocs, s.collVers = sn.collSpecs, sn.collDocs, sn.collVers
}
