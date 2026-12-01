package store

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"
)

// Mortise docs/89 K2：工作目录原样保存，比较与 id 先规范化。大小写（Windows）、尾部分隔符不同的同一路径
// 算同一工作区，id 与改名前「对规范化键取 sha256 前 8 字节」一致。
func TestWorkdirKeyAndID(t *testing.T) {
	base := filepath.Join(string(filepath.Separator)+"Users", "Dev", "Proj")
	variants := []string{base, base + string(filepath.Separator)}
	if filepath.Separator == '\\' {
		variants = append(variants, strings.ToLower(base), strings.ToUpper(base), strings.ReplaceAll(base, `\`, `/`))
	}
	key := base
	if filepath.Separator == '\\' {
		key = strings.ToLower(base)
	}
	sum := sha256.Sum256([]byte(key))
	oldID := hex.EncodeToString(sum[:8])
	for _, v := range variants {
		if WorkdirKey(v) != key {
			t.Fatalf("WorkdirKey(%q) = %q，应为 %q", v, WorkdirKey(v), key)
		}
		if !SameWorkdir(v, base) {
			t.Fatalf("%q 与 %q 应算同一目录", v, base)
		}
		if WorkspaceID(v) != oldID {
			t.Fatalf("WorkspaceID(%q) = %q，应与改动前一致 %q", v, WorkspaceID(v), oldID)
		}
	}
	if WorkdirKey("") != "" || WorkspaceID("") != "" || SameWorkdir("a", "b") {
		t.Fatal("空路径的键与 id 应为空；不同路径不应相同")
	}
}
