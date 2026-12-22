package memstore

import (
	"context"

	"github.com/Sevyn17/tenon/runtime/bus"
	"github.com/Sevyn17/tenon/runtime/store"
)

func (s *Store) Tx(ctx context.Context, fn func(store.Store) error) error {
	events, err := s.transact(ctx, fn)
	if err == nil && len(events) > 0 {
		s.notify(events)
	}
	return err
}

func (s *Store) transact(ctx context.Context, fn func(store.Store) error) ([]bus.Envelope, error) {
	if err := s.lock(); err != nil {
		return nil, err
	}
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	view := &Store{sharedSessions: s.sessions}
	defer view.Close()
	view.restore(s.snap())
	if err := fn(txView{view}); err != nil {
		return nil, err
	}
	state := view.finish()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.restore(state)
	return view.txEvents, nil
}

type txView struct{ *Store }

func (view txView) Tx(ctx context.Context, fn func(store.Store) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := view.lock(); err != nil {
		return err
	}
	view.mu.Unlock()
	return fn(view)
}

func (view txView) OnCommit(func(bus.Envelope)) {}
