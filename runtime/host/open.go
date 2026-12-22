package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
)

var ErrSessionExists = fmt.Errorf("%w: host: 会话已存在", store.ErrConflict)

func (h *Host) checkDestination(ctx context.Context, id string) error {
	exists, err := h.DB.Exists(ctx, id)
	if err != nil || !exists {
		return err
	}
	if _, err := h.deliveryHead(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	return fmt.Errorf("%w: %s", ErrSessionExists, id)
}

type openMode uint8

const (
	openOrCreate openMode = iota
	createOnly
	restoreOnly
)

type openRequest struct {
	meta    store.SessionMeta
	mode    openMode
	factory Factory
	pre     func(*agent.Agent, *session.Config) error
	origin  Origin
	fork    func(store.SessionMeta) error
}

func (h *Host) openSession(ctx context.Context, request openRequest) (Handle, error) {
	id := request.meta.ID
	current, release, err := h.reserveOpen(ctx, id)
	if err != nil {
		return Handle{}, err
	}
	if current != nil {
		if request.mode == createOnly {
			return Handle{}, fmt.Errorf("%w: %s", ErrSessionExists, id)
		}
		return Handle{current}, nil
	}
	defer release()
	return h.initialize(ctx, request)
}

func (h *Host) reserveOpen(ctx context.Context, id string) (*actor, func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		h.mu.Lock()
		if h.stopping {
			h.mu.Unlock()
			return nil, nil, ErrClosed
		}
		if current := h.actors[id]; current != nil {
			h.mu.Unlock()
			return current, nil, nil
		}
		if ready := h.opening[id]; ready != nil {
			h.mu.Unlock()
			select {
			case <-ready:
				continue
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		}
		if h.opening == nil {
			h.opening = make(map[string]chan struct{})
		}
		ready := make(chan struct{})
		h.opening[id] = ready
		h.workers.Add(1)
		h.mu.Unlock()
		return nil, func() {
			h.mu.Lock()
			delete(h.opening, id)
			close(ready)
			h.mu.Unlock()
			h.workers.Done()
		}, nil
	}
}

func (h *Host) prepareCreate(ctx context.Context, meta *store.SessionMeta, origin string) error {
	chain := h.SessionOpenChain
	if h.SessionOpenMiddleware != nil {
		chain = h.SessionOpenMiddleware(func(_ context.Context, req component.SessionOpenReq) (component.SessionOpenResp, error) {
			meta.Meta = bytes.Clone(req.Meta)
			return component.SessionOpenResp{}, nil
		})
	}
	if chain == nil {
		return nil
	}
	response, err := chain(ctx, component.SessionOpenReq{
		SessionID: meta.ID, Agent: meta.AgentID, Origin: origin, Meta: bytes.Clone(meta.Meta),
	})
	if err != nil {
		return err
	}
	if response.Denied {
		reason := response.Reason
		if reason == "" {
			reason = "被中间件拒绝"
		}
		return fmt.Errorf("%w: %s", ErrNotAllowed, reason)
	}
	return nil
}

func (h *Host) initialize(ctx context.Context, request openRequest) (handle Handle, err error) {
	meta := request.meta
	id := meta.ID
	exists, err := h.DB.Exists(ctx, id)
	if err != nil {
		return Handle{}, err
	}
	if exists && request.mode == createOnly {
		return Handle{}, fmt.Errorf("%w: %s", ErrSessionExists, id)
	}
	if !exists && request.mode == restoreOnly {
		return Handle{}, fmt.Errorf("%w: %s", ErrSessionNotFound, id)
	}
	if !exists && request.mode == openOrCreate && request.pre == nil && meta.AgentID == "" {
		meta.AgentID = h.DefaultDef()
	}
	created := false
	current := &actor{h: h, id: id}
	defer func() {
		if handle.a != nil {
			return
		}
		cleanup := context.WithoutCancel(ctx)
		if created {
			if rollbackErr := h.rollbackCreate(cleanup, current); rollbackErr != nil && !errors.Is(rollbackErr, store.ErrNotFound) {
				err = errors.Join(err, fmt.Errorf("host: 新建会话 %s 清理失败: %w", id, rollbackErr))
			}
		}
		if current.epoch != 0 {
			if releaseErr := h.DB.ReleaseLease(cleanup, id, current.holder, current.epoch); releaseErr != nil {
				err = errors.Join(err, releaseErr)
			}
		}
	}()
	if request.fork != nil {
		if err := h.prepareCreate(ctx, &meta, request.origin.Kind); err != nil {
			return Handle{}, err
		}
		if err := request.fork(meta); err != nil {
			return Handle{}, err
		}
		created = true
		if err := h.created(id, request.origin); err != nil {
			return Handle{}, err
		}
	}
	runtime, config, err := request.factory(id, meta.AgentID)
	if err != nil {
		return Handle{}, err
	}
	current.ag = runtime
	current.in = make(chan Command, h.queue())
	current.exit, current.stop = make(chan struct{}), make(chan struct{})
	current.waiters = map[string]chan bool{}
	current.mailDirty.Store(true)
	runtime.Between = current.between
	runtime.OnTurnDone = current.turnDone
	if runtime.Hub != nil {
		current.wireConfirm()
	}
	switch {
	case request.pre != nil && request.fork == nil:
		if err := request.pre(runtime, config); err != nil {
			return Handle{}, err
		}
	case !exists && request.fork == nil:
		if runtime.Cfg != nil {
			meta.AgentID, meta.ConfigRef = runtime.Cfg.Name, runtime.CfgRef
		}
		if err := h.prepareCreate(ctx, &meta, "new"); err != nil {
			return Handle{}, err
		}
		exists, err = runtime.OpenAs(ctx, config, meta)
		if err != nil {
			return Handle{}, err
		}
		if exists && request.mode == createOnly {
			return Handle{}, fmt.Errorf("%w: %s", ErrSessionExists, id)
		}
		if !exists {
			created = true
			if err := h.created(id, Origin{Kind: "new"}); err != nil {
				return Handle{}, err
			}
		}
	}
	if exists && h.Hooks.OnRestore != nil {
		if err := h.Hooks.OnRestore(id); err != nil {
			return Handle{}, fmt.Errorf("restore 钩子拒绝: %w", err)
		}
	}
	holder := h.leaseHolder()
	epoch, err := h.DB.AcquireLease(ctx, id, holder)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return Handle{}, fmt.Errorf("%w: %s", ErrSessionNotFound, id)
		}
		return Handle{}, err
	}
	current.epoch, current.holder, runtime.Epoch = epoch, holder, epoch
	if exists || request.fork != nil || epoch > 1 {
		if err := runtime.OpenExisting(ctx); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return Handle{}, fmt.Errorf("%w: %s", ErrSessionNotFound, id)
			}
			return Handle{}, err
		}
	}
	if err := h.prepareActivation(ctx, current); err != nil {
		return Handle{}, err
	}
	if request.fork != nil && request.pre != nil {
		if err := request.pre(runtime, config); err != nil {
			return Handle{}, err
		}
	}
	return h.activate(ctx, current)
}

func (h *Host) rollbackCreate(ctx context.Context, current *actor) error {
	database, ok := h.DB.(transactionStore)
	if !ok && current.ag != nil {
		database, ok = current.ag.Store.(transactionStore)
	}
	if !ok {
		return errors.New("存储缺少安全清理新建会话所需的 Tx")
	}
	holder := h.leaseHolder()
	return database.Tx(ctx, func(view store.Store) error {
		switch current.epoch {
		case 0:
			epoch, err := view.AcquireLease(ctx, current.id, holder)
			if err != nil {
				return err
			}
			if epoch != 1 {
				return store.ErrLeaseLost
			}
		case 1:
			if err := view.RenewLease(ctx, current.id, current.holder, current.epoch); err != nil {
				return err
			}
		default:
			return store.ErrLeaseLost
		}
		return view.DeleteSession(ctx, current.id, nil)
	})
}

func (h *Host) prepareActivation(ctx context.Context, current *actor) error {
	id, epoch := current.id, current.epoch
	status, err := h.DB.SessionStatus(ctx, id)
	if err != nil {
		return err
	}
	switch status {
	case store.StatusSleeping:
		if err := h.DB.SetSessionStatus(ctx, id, store.StatusSleeping, store.StatusActive, epoch); err != nil {
			return err
		}
		h.publish(id, "session_wake", map[string]any{"epoch": epoch})
	case "deleted":
		return ErrClosed
	}
	if err := h.voidStale(ctx, id); err != nil {
		return err
	}
	return ctx.Err()
}

func (h *Host) activate(ctx context.Context, current *actor) (Handle, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopping {
		return Handle{}, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return Handle{}, err
	}
	if h.actors == nil {
		h.actors = make(map[string]*actor)
	}
	h.actors[current.id] = current
	h.workers.Go(current.run)
	return Handle{current}, nil
}
