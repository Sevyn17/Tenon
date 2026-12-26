package permission

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// 当前档位没有自己的写规则，完全继承自定义基档。所有改写保持原时间和长度。
func refreshFixture(t *testing.T) (*Sessions, func(string)) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "active.toml"), []byte(`base = "base"`), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "base.toml")
	stamp := time.Unix(1700000000, 0)
	write := func(action string) {
		t.Helper()
		if len(action) != 7 {
			t.Fatal("test requires equal length values")
		}
		if err := os.WriteFile(path, []byte("default = "+action), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	write(`"allow"`)
	reg, err := NewRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &Sessions{Reg: reg, Default: "active"}, write
}

func approvedWrite(t *testing.T, s *Sessions) func(toolhub.DecisionAction) {
	t.Helper()
	guard := s.checkedAuthorizer(s.Policy)
	cx := eff("write_file", toolhub.Write, toolhub.EffectWrite)
	cx.Approved = true // 审批不能覆盖模板拒绝或核实失败。
	return func(want toolhub.DecisionAction) {
		t.Helper()
		d, err := guard.Authorize(t.Context(), cx, nil)
		if err != nil || d.Action != want {
			t.Fatalf("want %v, got %+v, %v", want, d, err)
		}
	}
}

func TestT46RefreshAndRepair(t *testing.T) {
	s, write := refreshFixture(t)
	check := approvedWrite(t, s)
	check(toolhub.DecisionAllow)
	write(`"broken`)
	check(toolhub.DecisionDeny)
	check(toolhub.DecisionDeny)
	write(`"deny" `)
	changed, err := s.Reg.Refresh()
	if err != nil || !slices.Equal(changed, []Mode{"active", "base"}) {
		t.Fatalf("base change: %v, %v", changed, err)
	}
	check(toolhub.DecisionDeny)
	write(`"allow"`)
	check(toolhub.DecisionAllow)
	if n := s.NoticeOf("s"); n.Key != NoticeModeUpdated {
		t.Fatalf("missing inherited update: %+v", n)
	}
	if n := s.NoticeOf("s"); n.Key != "" {
		t.Fatalf("duplicate update: %+v", n)
	}
}

func TestT46InvalidDirectory(t *testing.T) {
	s, _ := refreshFixture(t)
	path := filepath.Join(t.TempDir(), "modes")
	s.Reg.Dirs = append(s.Reg.Dirs, path)
	check := approvedWrite(t, s)
	check(toolhub.DecisionAllow) // 尚未创建目录是正常情况。
	if err := os.WriteFile(path, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	check(toolhub.DecisionDeny)
	check(toolhub.DecisionDeny)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(toolhub.DecisionAllow)
}

// 在解析内置档位时模拟另一个进程改写基档，避免依赖时间窗口。
type changingBuiltins struct {
	fs.FS
	change func()
}

func (f changingBuiltins) ReadDir(name string) ([]fs.DirEntry, error) {
	f.change()
	return fs.ReadDir(f.FS, name)
}

func TestT46UnstableSources(t *testing.T) {
	s, write := refreshFixture(t)
	write(`"ask"  `)
	s.Reg.Builtin = changingBuiltins{BuiltinFS(), func() { write(`"deny" `) }}
	check := approvedWrite(t, s)
	check(toolhub.DecisionDeny)
	if d, _ := s.Reg.Get("active"); d.Default != toolhub.ActionAllow {
		t.Fatalf("published an unstable snapshot: %+v", d)
	}
	s.Reg.Builtin = nil
	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Reg.Get("active"); d.Default != toolhub.ActionDeny {
		t.Fatalf("did not recover the stable denial: %+v", d)
	}
}

func TestT46ConcurrentRefresh(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		reload       bool
		want         toolhub.DecisionAction
	}{
		{"directEdit", `"deny" `, false, toolhub.DecisionDeny},
		{"changedAndRestored", `"deny" `, true, toolhub.DecisionDeny},
		{"failedAndRestored", `"broken`, true, toolhub.DecisionDeny},
		{"unchanged", `"allow"`, true, toolhub.DecisionAllow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, write := refreshFixture(t)
			ready, resume := make(chan struct{}), make(chan struct{})
			guard := s.checkedAuthorizer(func(id string) Policy {
				p := s.Policy(id)
				close(ready)
				<-resume
				return p
			})
			result := make(chan toolhub.Decision, 1)
			go func() {
				d, _ := guard.Authorize(t.Context(), eff("write_file", toolhub.Write, toolhub.EffectWrite), nil)
				result <- d
			}()
			select {
			case <-ready:
			case d := <-result:
				t.Fatalf("initial policy not evaluated: %+v", d)
			}
			write(tc.change)
			if tc.reload {
				if err := s.Reload(); (err != nil) != (tc.change == `"broken`) {
					t.Errorf("unexpected reload result: %v", err)
				}
				// 恢复与判定前相同的内容，不能抹掉中途换代或核实失败的事实。
				write(`"allow"`)
				if err := s.Reload(); err != nil {
					t.Error(err)
				}
			}
			close(resume)
			if d := <-result; d.Action != tc.want {
				t.Fatalf("want %v, got %+v", tc.want, d)
			}
		})
	}
}
