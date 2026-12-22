package apphost

// 旧库并入的断言打在登记为 service:db 的句柄上，不打在 DB() 的返回值上
// （2026-11-13：v0.3.0 打在返回值上，产品的 Import 写在句柄上，断言静默失败，并入从不发生）。
// 这个测试不依赖任何存储实现，断言打错位置就会失败。

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/runtime/appid"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

type legacyFakeHandle struct {
	store.Store // DB() 的返回值不实现 LegacyImporter
	path        string
	got         string
	sessions    int
	blobs       toolhub.Artifacts
	imported    map[string]int
}

func (h *legacyFakeHandle) DB() store.Store          { return h.Store }
func (h *legacyFakeHandle) Blobs() toolhub.Artifacts { return h.blobs }
func (h *legacyFakeHandle) Path() string             { return h.path }
func (h *legacyFakeHandle) Import(_ context.Context, path, workspace string) (LegacyImportResult, error) {
	h.got = path
	if h.imported != nil {
		if h.imported[workspace] > 0 {
			return LegacyImportResult{Skipped: []string{"first"}}, nil
		}
		h.imported[workspace] += h.sessions
	}
	return LegacyImportResult{Sessions: h.sessions}, nil
}

type legacyFakeBlobs struct {
	toolhub.Artifacts
	files map[string]bool
	fail  bool
}

func (blobs *legacyFakeBlobs) ImportDir(src string) (int, error) {
	entries, err := os.ReadDir(src)
	if err != nil {
		return 0, err
	}
	added := 0
	for _, entry := range entries {
		if blobs.files[entry.Name()] {
			continue
		}
		blobs.files[entry.Name()] = true
		added++
		if blobs.fail {
			return added, errors.New("copy interrupted")
		}
	}
	return added, nil
}

func legacyProject(test *testing.T, files ...string) (string, string) {
	test.Helper()
	root := test.TempDir()
	for _, name := range append(files, "state.db") {
		file := filepath.Join(appid.Project(root), name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			test.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(name), 0o600); err != nil {
			test.Fatal(err)
		}
	}
	return root, filepath.Join(appid.Project(root), "state.db")
}

func TestImportLegacyRetriesPartialBlobs(test *testing.T) {
	root, old := legacyProject(test, "blobs/one", "blobs/two", "state.db-wal", "state.db-shm")
	sessions := map[string]int{}
	files := map[string]bool{}
	start := func(fail bool) string {
		handle := &legacyFakeHandle{sessions: 1, imported: sessions, blobs: &legacyFakeBlobs{files: files, fail: fail}}
		host := &Runtime{Root: root, Rt: &Assembled{Store: handle}}
		return strings.Join(host.importLegacy(test.Context()), " ")
	}
	note := start(true)
	if len(files) != 1 || sessions[WorkspaceKey(root)] != 1 || !strings.Contains(note, "copy interrupted") || !strings.Contains(note, "再试") || strings.Contains(note, "改名为") {
		test.Fatalf("首次附件复制失败：会话 %v，附件 %v，提示 %q", sessions, files, note)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(old + suffix); err != nil {
			test.Fatal(err)
		}
	}
	note = start(false)
	if len(files) != 2 || len(sessions) != 1 || sessions[WorkspaceKey(root)] != 1 || !strings.Contains(note, "1 个会话 id 已存在") || !strings.Contains(note, "改名为") {
		test.Fatalf("重启应补齐附件、跳过已有会话：会话 %v，附件 %v，提示 %q", sessions, files, note)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(old + suffix + LegacyImportedSuffix); err != nil {
			test.Fatal(err)
		}
	}
	if note := start(false); note != "" {
		test.Fatalf("已完成的项目不应再并入：%q", note)
	}
}

func TestImportLegacyPreservesSource(test *testing.T) {
	for _, scenario := range []struct {
		name, reason string
		files        []string
	}{
		{"unsupported blobs", "不支持", []string{"blobs/one"}},
		{"invalid directory", "附件", []string{"blobs"}},
		{"existing backup", "改名失败", []string{"state.db.imported"}},
		{"existing sidecar backup", "改名失败", []string{"state.db-wal", "state.db-wal.imported"}},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			root, old := legacyProject(test, scenario.files...)
			host := &Runtime{Root: root, Rt: &Assembled{Store: &legacyFakeHandle{sessions: 1}}}
			note := strings.Join(host.importLegacy(test.Context()), " ")
			if !strings.Contains(note, scenario.reason) || strings.Contains(note, "改名为") {
				test.Fatalf("不应误报全部完成：%q", note)
			}
			for _, file := range append(scenario.files, "state.db") {
				data, err := os.ReadFile(filepath.Join(filepath.Dir(old), file))
				if err != nil || string(data) != file {
					test.Fatalf("源文件或已有备份 %s 发生变化：%q, %v", file, data, err)
				}
			}
		})
	}
}

func TestImportLegacyEmptyBlobs(test *testing.T) {
	root, old := legacyProject(test)
	if err := os.Mkdir(filepath.Join(filepath.Dir(old), "blobs"), 0o755); err != nil {
		test.Fatal(err)
	}
	host := &Runtime{Root: root, Rt: &Assembled{Store: &legacyFakeHandle{sessions: 1}}}
	if note := strings.Join(host.importLegacy(test.Context()), " "); !strings.Contains(note, "改名为") {
		test.Fatalf("没有附件时无需复制能力：%q", note)
	}
}

func TestImportLegacySidecarFailure(test *testing.T) {
	for _, scenario := range []string{"retry", "restored name occupied"} {
		test.Run(scenario, func(test *testing.T) {
			root, old := legacyProject(test, "state.db-wal", "state.db-shm")
			fault := errors.New("shm rename failed")
			var restored []string
			err := renameLegacy(old, func(from, to string) error {
				if from == old+"-shm" {
					if scenario == "restored name occupied" {
						if err := os.WriteFile(old, []byte("new"), 0o600); err != nil {
							test.Fatal(err)
						}
					}
					return fault
				}
				if strings.HasSuffix(from, LegacyImportedSuffix) {
					restored = append(restored, filepath.Base(to))
				}
				return os.Rename(from, to)
			})
			if !errors.Is(err, fault) {
				test.Fatalf("未保留侧车改名错误：%v", err)
			}
			if scenario == "restored name occupied" {
				current, readErr := os.ReadFile(old)
				backup, backupErr := os.ReadFile(old + LegacyImportedSuffix)
				if readErr != nil || backupErr != nil || string(current) != "new" || string(backup) != "state.db" || !strings.Contains(err.Error(), "人工核对") {
					test.Fatalf("不能覆盖已出现的同名文件：当前 %q，备份 %q，错误 %v", current, backup, err)
				}
				return
			}
			if strings.Join(restored, ",") != "state.db-wal,state.db" {
				test.Fatalf("应逆序还原已改名文件：%v", restored)
			}
			host := &Runtime{Root: root, Rt: &Assembled{Store: &legacyFakeHandle{sessions: 1}}}
			if note := strings.Join(host.importLegacy(test.Context()), " "); !strings.Contains(note, "改名为") {
				test.Fatalf("回滚后重启应可重试：%q", note)
			}
		})
	}
}

func TestImportLegacyAssertsOnHandle(t *testing.T) {
	root, old := legacyProject(t)
	unsupported := &Runtime{Root: root, Rt: &Assembled{Store: &memHandle{}}}
	if notes := unsupported.importLegacy(t.Context()); len(notes) != 0 {
		t.Fatalf("不支持并入的存储应静默跳过：%v", notes)
	}
	cur, err := os.CreateTemp(t.TempDir(), "cur-*.db")
	if err != nil {
		t.Fatal(err)
	}
	cur.Close()

	h := &legacyFakeHandle{path: cur.Name(), sessions: 3}
	r := &Runtime{Root: root, Rt: &Assembled{Store: h}}
	notes := r.importLegacy(context.Background())

	if h.got != old {
		t.Fatalf("并入没调用句柄的 Import（断言大概打回了 DB() 的返回值）：got %q", h.got)
	}
	if len(notes) != 1 || notes[0] == "" {
		t.Fatalf("应提示并入：%v", notes)
	}
	if _, err := os.Stat(old); err == nil {
		t.Fatal("旧库应已改名")
	}
	if _, err := os.Stat(old + LegacyImportedSuffix); err != nil {
		t.Fatalf("旧库应改名为 %s：%v", LegacyImportedSuffix, err)
	}
}
