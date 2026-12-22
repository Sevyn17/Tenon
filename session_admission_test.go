package tenon_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Sevyn17/tenon"
	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/host"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
	"github.com/Sevyn17/tenon/tenontest"
)

func TestSendPropagatesCreationConflict(test *testing.T) {
	ctx := test.Context()
	app := tenontest.New(test, tenontest.Model(tenontest.Reply("accepted")))
	runtime := app.Internals()
	runtime.Host.Hooks.OnCreate = func(string, host.Origin) error { return store.ErrConflict }
	conversation, err := app.NewSession(ctx, "", nil)
	if err != nil {
		test.Fatal(err)
	}
	if reply, err := conversation.Send(ctx, "reject"); !errors.Is(err, tenon.ErrConflict) || reply != nil {
		test.Fatalf("creation error: %+v, %v", reply, err)
	}
	if exists, err := runtime.DB.Exists(ctx, conversation.ID()); err != nil || exists {
		test.Fatalf("failed creation left a session: %t, %v", exists, err)
	}
	runtime.Host.Hooks.OnCreate = nil
	if reply, err := conversation.Send(ctx, "retry"); err != nil || reply.Text != "accepted" {
		test.Fatalf("retry: %+v, %v", reply, err)
	}
}

type suspendAtAdmission struct {
	store.Store
	before func() error
}

func (database *suspendAtAdmission) Admit(ctx context.Context, id string, item store.InboxItem) (bool, error) {
	if database.before != nil {
		if err := database.before(); err != nil {
			return false, err
		}
	}
	return database.Store.Admit(ctx, id, item)
}

func TestSendRejectsSuspendedInput(test *testing.T) {
	for _, phase := range []string{"before", "during"} {
		test.Run(phase, func(test *testing.T) {
			ctx := test.Context()
			database := &suspendAtAdmission{Store: memstore.New()}
			app := tenontest.NewOn(test, database, tenontest.Model(tenontest.Reply("first"), tenontest.Reply("second")))
			conversation, err := app.NewSession(ctx, "", nil)
			if err != nil {
				test.Fatal(err)
			}
			if _, err := conversation.Send(ctx, "seed"); err != nil {
				test.Fatal(err)
			}
			runtime := app.Internals().Host
			id := conversation.ID()
			suspend := func() error { return runtime.Suspend(ctx, id, "budget") }
			if phase == "during" {
				database.before = suspend
			} else if err := suspend(); err != nil {
				test.Fatal(err)
			}
			if reply, err := conversation.Send(ctx, "discard"); !errors.Is(err, tenon.ErrDenied) || reply != nil {
				test.Fatalf("suspended send: %+v, %v", reply, err)
			}
			database.before = nil
			if items, err := database.Inbox(ctx, id); err != nil || len(items) != 0 {
				test.Fatalf("pending after rejection: %+v, %v", items, err)
			}
			if err := runtime.Resume(ctx, id); err != nil {
				test.Fatal(err)
			}
			if reply, err := conversation.Send(ctx, "keep"); err != nil || reply.Text != "second" {
				test.Fatalf("after resume: %+v, %v", reply, err)
			}
			if history, err := conversation.History(ctx); err != nil || len(history) != 4 {
				test.Fatalf("after resume: %d entries, %v", len(history), err)
			}
		})
	}
}

func TestSendReportsUndeliveredInput(test *testing.T) {
	ctx := test.Context()
	app := tenontest.New(test)
	app.Internals().Host.DeliverChain = func(context.Context, component.DeliverReq) (component.DeliverResp, error) {
		return component.DeliverResp{}, nil
	}
	if reply, err := app.Ask(ctx, "", "blocked", nil); !errors.Is(err, tenon.ErrDenied) || reply != nil {
		test.Fatalf("delivery blocked: %+v, %v", reply, err)
	}
}
