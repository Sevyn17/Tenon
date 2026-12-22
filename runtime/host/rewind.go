package host

import (
	"context"
	"errors"
	"fmt"

	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
)

var ErrRewindUnknown = errors.New("host: 回退结果待核对")

type transactionStore interface {
	Tx(context.Context, func(store.Store) error) error
}

func (owner *actor) commitRewind(ctx context.Context, checkpoint store.Checkpoint, before session.Snapshot, ifCursor *int64) (int, error) {
	if checkpoint.TruncateFrom == nil || checkpoint.ExpectLogLen != before.Header.LogLen || checkpoint.ExpectLogLen <= 0 {
		return 0, store.ErrConflict
	}
	database, ok := owner.ag.Store.(transactionStore)
	if !ok {
		return 0, errors.New("host: 存储缺少原子回退所需的 Tx")
	}
	var cursor int64
	var voided int
	prepared := false
	err := database.Tx(ctx, func(view store.Store) error {
		last := checkpoint.ExpectLogLen - 1
		loaded, err := view.Load(ctx, owner.id, &last)
		if err != nil {
			return err
		}
		cursor = loaded.Cursor
		if ifCursor != nil && cursor != *ifCursor {
			return ErrStale
		}
		entries := loaded.Snapshot.Entries
		if len(entries) != 1 || len(before.Entries) == 0 || entries[0].ID != before.Entries[len(before.Entries)-1].ID {
			return store.ErrConflict
		}
		if err := view.Commit(ctx, checkpoint); err != nil {
			return err
		}
		voided, err = view.VoidCorrAfter(ctx, owner.id, *checkpoint.TruncateFrom)
		prepared = err == nil
		return err
	})
	if err == nil || !prepared {
		return voided, err
	}
	committed, known := owner.confirmRewind(ctx, cursor, checkpoint, before)
	if committed {
		return voided, nil
	}
	if !known {
		return 0, fmt.Errorf("%w: %w", ErrRewindUnknown, err)
	}
	return 0, err
}

func (owner *actor) confirmRewind(ctx context.Context, cursor int64, checkpoint store.Checkpoint, before session.Snapshot) (committed, known bool) {
	database := owner.h.DB
	events, watermark, err := database.Replay(ctx, owner.id, cursor)
	if err != nil || watermark != cursor+int64(len(events)) {
		return false, false
	}
	cut := checkpoint.ExpectLogLen
	if len(events) > 0 {
		first := events[0]
		target, ok := store.RewindTarget(first.Data)
		cut = *checkpoint.TruncateFrom
		if !ok || target != cut || first.Kind != store.EventRewind || len(events) != 1+len(checkpoint.Events) {
			return false, false
		}
		for offset, event := range events {
			if event.Session != owner.id || event.Seq != cursor+1+int64(offset) || offset > 0 && event.Kind != checkpoint.Events[offset-1].Kind {
				return false, false
			}
		}
	}
	base := max(0, cut-1)
	loaded, err := database.Load(ctx, owner.id, &base)
	if err != nil || loaded == nil || loaded.Cursor != watermark || loaded.Snapshot.Header.LogLen != cut {
		return false, false
	}
	lastID := ""
	if cut > 0 {
		retained := loaded.Snapshot.Entries
		if base < before.Base || base-before.Base >= len(before.Entries) || len(retained) != 1 || retained[0] == nil {
			return false, false
		}
		lastID = retained[0].ID
		expected := before.Entries[base-before.Base]
		if lastID == "" || expected == nil || lastID != expected.ID {
			return false, false
		}
	} else if len(loaded.Snapshot.Entries) != 0 {
		return false, false
	}
	if loaded.Snapshot.Header.LastEntryID != lastID || database.RenewLease(ctx, owner.id, owner.holder, owner.epoch) != nil {
		return false, false
	}
	return len(events) > 0, true
}
