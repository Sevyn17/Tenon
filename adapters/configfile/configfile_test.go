package configfile

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sevyn17/tenon/runtime/component"
)

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// 只有用户层（docs/89 K1：不读工作目录里的项目配置）。
func TestUserLayerOnly(t *testing.T) {
	home := t.TempDir()
	write(t, home, "hooks.toml", "[[hook]]\nevent = \"stop\"\ncommand = \"u\"\n")

	files, err := New(home).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if files.Where != home {
		t.Fatalf("Where 应是用户目录：%+v", files)
	}
	if files.File("hooks") == nil || files.File("permissions") != nil {
		t.Fatal("用户层应只有 hooks")
	}
	// 往返解码应还原成组件认得的结构。
	var decoded struct {
		Hook []struct {
			Event   string `toml:"event"`
			Command string `toml:"command"`
		} `toml:"hook"`
	}
	if err := component.DecodeValue(files.File("hooks"), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Hook) != 1 || decoded.Hook[0].Command != "u" {
		t.Fatalf("解码结果不对：%+v", decoded.Hook)
	}
}

func TestMissingFilesAreAbsent(t *testing.T) {
	files, err := New(t.TempDir()).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(files.Values) != 0 {
		t.Fatalf("没有配置文件时不应有值，得 %v", files.Values)
	}
	if files, err := New("").Load(context.Background()); err != nil || len(files.Values) != 0 {
		t.Fatalf("没有用户目录时不应有值：%v %v", files, err)
	}
}

func TestBadFileReportsPath(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "mcp.toml", "[[server]\n")
	if _, err := New(dir).Load(context.Background()); err == nil {
		t.Fatal("语法错误应报错")
	}
}
