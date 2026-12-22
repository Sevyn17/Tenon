package host

import (
	"context"

	"github.com/Sevyn17/tenon/runtime/session"
)

type inputKey struct {
	sessionID string
	itemID    string
}

type trackedInput struct {
	ctx    context.Context
	cancel context.CancelFunc
	ended  bool
	err    error
}

func (h *Host) TrackInput(ctx context.Context, sessionID, itemID string) func(error) error {
	key := inputKey{sessionID, itemID}
	input := &trackedInput{ctx: ctx}
	h.mu.Lock()
	if h.inputs == nil {
		h.inputs = make(map[inputKey]*trackedInput)
	}
	h.inputs[key] = input
	h.mu.Unlock()
	return func(fallback error) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.inputs[key] == input {
			delete(h.inputs, key)
		}
		if input.ended {
			return input.err
		}
		return fallback
	}
}

func (a *actor) prepareTurn(ctx context.Context) context.Context {
	turnCtx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	a.cancel = cancel
	a.mu.Unlock()
	return turnCtx
}

func (a *actor) clearTurn() {
	a.mu.Lock()
	a.cancel()
	a.cancel, a.inTurn, a.ending = nil, false, false
	a.mu.Unlock()
}

func (a *actor) cancelInput(itemID string) bool {
	a.h.mu.Lock()
	input := a.h.inputs[inputKey{a.id, itemID}]
	if input == nil || input.ended || input.cancel == nil {
		a.h.mu.Unlock()
		return false
	}
	cancel := input.cancel
	a.h.mu.Unlock()
	cancel()
	return true
}

func (a *actor) cancelledInputs(ids []string) []string {
	a.h.mu.Lock()
	defer a.h.mu.Unlock()
	var cancelled []string
	for _, id := range ids {
		if input := a.h.inputs[inputKey{a.id, id}]; input != nil && input.ctx.Err() != nil {
			cancelled = append(cancelled, id)
		}
	}
	return cancelled
}

func (a *actor) finishPendingInputs(ids []string, err error) {
	a.h.mu.Lock()
	defer a.h.mu.Unlock()
	for _, id := range ids {
		if input := a.h.inputs[inputKey{a.id, id}]; input != nil && !input.ended && input.cancel == nil {
			input.ended, input.err = true, err
		}
	}
}

func (a *actor) bindInputs(ids []string) {
	var cancelled bool
	a.h.mu.Lock()
	for _, id := range ids {
		if input := a.h.inputs[inputKey{a.id, id}]; input != nil {
			input.cancel = a.cancel
			a.tracked = append(a.tracked, input)
			if input.ctx.Err() != nil {
				cancelled = true
			}
		}
	}
	a.h.mu.Unlock()
	if cancelled {
		a.cancel()
	}
}

func (a *actor) finishInputs(end session.EndReason, err error) {
	if len(a.tracked) == 0 {
		return
	}
	if err == nil {
		if end.Kind == session.EndCancelled {
			err = context.Canceled
		} else {
			err = turnErr(end)
		}
	}
	a.h.mu.Lock()
	defer a.h.mu.Unlock()
	for _, input := range a.tracked {
		input.ended, input.err, input.cancel = end.Kind != 0 || err != nil, err, nil
	}
	a.tracked = nil
}
