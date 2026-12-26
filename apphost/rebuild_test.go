package apphost

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/appapi"
	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/transport/bind"
)

type invalidNamespace struct{ appapi.Extension }

func (invalidNamespace) Namespace() string { return "session" }

// 用真实管理器和桌面事件泵，捕获关旧库到 SwapAPI 之间发出的事件。
func TestT12ManagerBinding(t *testing.T) {
	for _, scenario := range []string{"success", "reverted", "failed", "noCallback"} {
		t.Run(scenario, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("TENON_HOME", home)
			t.Setenv("TENON_BASE_URL", "")
			t.Setenv("TENON_MODEL", "")
			var service *bind.Service
			o := ManagerOptions{Flags: Flags{Workdir: t.TempDir(), MaxSteps: -1}, RecentPath: filepath.Join(home, "recent.json")}
			if scenario != "noCallback" {
				o.OnRebuild = func(a *appapi.App) { service.SwapAPI(a) }
			}
			m, err := OpenRuntimeManager(o)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			old := m.Current().Built.API
			events := make(chan string, 64)
			service = bind.NewService(old, func(name string, data any) {
				if name == bind.ReconnectedEvent {
					events <- name
					return
				}
				e := data.(wire.Envelope)
				if n, ok := e.Data.(wire.Notice); ok && n.Source == "runtime" {
					if n.Level == wire.NoticeError && n.Text != "" {
						events <- "unavailable"
					}
					if n.Key == appapi.NoticeKeyReloadReverted {
						events <- "reverted"
					}
				}
				if e.Kind == wire.EvSynced || e.Kind == wire.EvLagged {
					events <- e.Kind
				}
			})
			service.StartEvents()
			defer service.StopEvents()
			want := func(expected string) {
				t.Helper()
				select {
				case got := <-events:
					if got != expected {
						t.Fatalf("want %s, got %s", expected, got)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("missing %s", expected)
				}
			}
			for _, cmd := range []string{"session.create", "session.subscribe"} {
				if _, err := service.Call(cmd, `{"session":"s"}`); err != nil {
					t.Fatal(err)
				}
			}
			want(wire.EvSynced)
			switch scenario {
			case "reverted":
				m.o.Contrib = func() (Contrib, error) { return Contrib{}, errors.New("bad config") }
			case "failed":
				m.o.Extensions = []appapi.Extension{invalidNamespace{}}
			}
			_, err = service.Call("runtime.reload", `{}`)
			if (err != nil) != (scenario == "failed" || scenario == "reverted") {
				t.Fatal("unexpected reload result", err)
			}
			if scenario == "failed" || scenario == "noCallback" {
				want("unavailable")
				if (m.Current() == nil) != (scenario == "failed") {
					t.Fatal("wrong runtime state")
				}
				return
			}
			want(bind.ReconnectedEvent)
			if service.API() == old || service.API() != m.Current().Built.API {
				t.Fatal("stale binding")
			}
			if _, err := service.Call("hello", `{}`); err != nil {
				t.Fatal(err)
			}
			if scenario == "reverted" {
				want("reverted")
			}
		})
	}
}
