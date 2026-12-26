package apphost

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/host"
	"github.com/Sevyn17/tenon/runtime/session"
)

func TestT46ModeRefresh(t *testing.T) {
	for _, layer := range []string{"active", "base"} {
		for _, clock := range []string{"same", "advanced"} {
			t.Run(layer+"/"+clock, func(t *testing.T) {
				checkModeRefresh(t, layer, clock)
			})
		}
	}
}

func checkModeRefresh(t *testing.T, layer, clock string) {
	rt, b := bindingApp(t, "")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dir := filepath.Join(os.Getenv("TENON_HOME"), "modes")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if layer == "base" {
		if err := os.WriteFile(filepath.Join(dir, "active.toml"), []byte(`base = "base"`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, layer+".toml")
	const allow = "[items]\n\"fs.write\" = { default = \"allow\" }"
	const deny = "[items]\n\"fs.write\" = { default = \"deny\"  }"
	if err := os.WriteFile(path, []byte(allow), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Perms.Reload(); err != nil {
		t.Fatal(err)
	}
	b.Perms.SetDefault("active")
	model := &bindingModel{ready: make(chan struct{}, 1), release: make(chan struct{})}
	b.Builder.Inits = append(b.Builder.Inits, func(sc *assemble.SessionCx) error { sc.Agent.Model = model; return nil })
	root := t.TempDir()
	if _, err := b.API.Create(ctx, wire.CreateArgs{Session: "sample", Workdir: root}); err != nil {
		t.Fatal(err)
	}
	hd, err := rt.Host.OpenExisting(ctx, "sample")
	if err != nil {
		t.Fatal(err)
	}
	turn := func(name string, change func(), allowed bool) {
		t.Helper()
		start := len(hd.Agent().Committed().Entries)
		if err := hd.Do(host.Command{Kind: host.Send, ItemID: name, Text: name}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-model.ready:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if change != nil {
			change() // 不调 Reload 或 mode.get，必须由工具授权自己识别变化。
		}
		model.release <- struct{}{}
		if err := hd.Wait(); err != nil {
			t.Fatal(err)
		}
		var results []session.ToolStatus
		for _, e := range hd.Agent().Committed().Entries[start:] {
			if res := e.Item.ToolResult; res != nil {
				results = append(results, res.Status)
			}
		}
		data, err := os.ReadFile(filepath.Join(root, name))
		if allowed {
			if len(results) != 1 || results[0] != session.ToolOK || err != nil || string(data) != "saved" {
				t.Fatalf("%s: control write failed: %+v %q %v", name, results, data, err)
			}
		} else if len(results) != 1 || results[0] != session.ToolError || !os.IsNotExist(err) {
			t.Errorf("%s: expected rejected write, got %+v, file=%q err=%v", name, results, data, err)
		}
	}
	turn("before.txt", nil, true)
	turn("during.txt", func() {
		stamp := before.ModTime()
		if clock == "advanced" {
			stamp = stamp.Add(3 * time.Second)
		}
		if err := os.WriteFile(path, []byte(deny), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Stat(path); err != nil || !fi.ModTime().Equal(stamp) || fi.Size() != before.Size() {
			t.Fatal("unexpected fixture size or mtime", err)
		}
	}, false)
	turn("after.txt", nil, false)
	checkBinding(t, b, "sample", "active", true)
}
