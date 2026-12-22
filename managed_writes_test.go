package tenon_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Sevyn17/tenon"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
	"github.com/Sevyn17/tenon/tenontest"
)

func TestManagedWrites(test *testing.T) {
	for _, decision := range []string{"approve", "deny", "cancel"} {
		test.Run(decision, func(test *testing.T) {
			ctx, cancel := context.WithTimeout(test.Context(), 15*time.Second)
			defer cancel()
			path := filepath.Join(test.TempDir(), "calls")
			write := tenon.Func("write", "write", func(ctx context.Context, args struct{}) (any, error) {
				info, ok := tenon.CallInfoFrom(ctx)
				if !ok {
					return nil, errors.New("missing operation")
				}
				file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
				if err != nil {
					return nil, err
				}
				defer file.Close()
				_, err = file.WriteString(info.CallID + "\n")
				return "ok", err
			}).Writes()
			database := memstore.New()
			app := tenontest.NewOn(test, database, tenon.WithTools(write), tenon.WithConfig("permission", map[string]any{"force_mode": "ask"}),
				tenontest.Model(tenontest.Reply("").CallTool("write", `{}`), tenontest.Reply("complete")))
			dialog, err := app.NewSession(ctx, "", nil)
			if err != nil {
				test.Fatal(err)
			}
			var confirm tenon.Event
			for event := range dialog.Stream(ctx, "write") {
				if event.Kind == tenon.EventConfirm {
					confirm = event
					if decision == "cancel" {
						cancel()
					} else if err := event.Approve(decision == "approve"); err != nil {
						test.Fatal(err)
					}
				}
				if event.Kind == tenon.EventError && decision != "cancel" {
					test.Fatal(event.Err)
				}
			}
			if confirm.CallID == "" {
				test.Fatal("missing approval")
			}
			handle, err := app.API().Host().OpenExisting(test.Context(), dialog.ID())
			if err != nil {
				test.Fatal(err)
			}
			if err := handle.Wait(); err != nil && decision != "cancel" {
				test.Fatal(err)
			}
			if decision == "cancel" {
				_ = confirm.Approve(true)
			}
			record, err := database.GetTool(test.Context(), dialog.ID(), confirm.CallID)
			if err != nil || record == nil || decision != "cancel" && record.Status != "done" {
				test.Fatal(record, err)
			}
			data, err := os.ReadFile(path)
			if decision == "approve" {
				if err != nil || string(data) != confirm.CallID+"\n" {
					test.Fatal(string(data), err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				test.Fatal("unexpected write", string(data), err)
			}
		})
	}
}
