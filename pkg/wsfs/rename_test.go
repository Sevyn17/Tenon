package wsfs

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

// K12：Windows 上 rename 遇到瞬时共享冲突（别的句柄短暂打开）要重试，WriteAtomic 不失败、不留临时文件。
func TestWriteAtomicRetriesTransientRename(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("只在 Windows 上重试")
	}
	fails := 3
	osRename = func(a, b string) error {
		if fails > 0 {
			fails--
			return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.Errno(32)}
		}
		return os.Rename(a, b)
	}
	t.Cleanup(func() { osRename = os.Rename })
	dir := t.TempDir()
	p := filepath.Join(dir, "a.txt")
	if err := WriteAtomic(p, []byte("x")); err != nil {
		t.Fatalf("瞬时冲突应重试成功：%v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "x" {
		t.Fatalf("内容 %q", b)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, ".tenon-edit-*")); len(m) != 0 {
		t.Fatalf("留下临时文件：%v", m)
	}

	// 非瞬时错误不重试。
	calls := 0
	osRename = func(a, b string) error {
		calls++
		return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.Errno(2)}
	}
	if err := WriteAtomic(p, []byte("y")); err == nil || calls != 1 || !errors.Is(err, syscall.Errno(2)) {
		t.Fatalf("非瞬时错误应直接返回：calls=%d err=%v", calls, err)
	}
}
