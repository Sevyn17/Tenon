package assemble

// 依赖规则（docs/01 - 设计文档/05 - 定位与命名方案.md 3.2）：运行时（runtime/）不得 import 标准模块（modules/）、
// 应用接口层（appapi/）、SDK 与应用；标准模块之间不互相 import，也不 import appapi、SDK 与应用。
// 上层包负责装配，根 SDK 的生产依赖闭包由 boundary_test.go 另行约束。

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

const module = "github.com/Sevyn17/tenon"

func isModule(p string) bool { return strings.HasPrefix(p, "modules/") }

func isRuntime(p string) bool { return strings.HasPrefix(p, "runtime/") }

func isAppAPI(p string) bool { return p == "appapi" || strings.HasPrefix(p, "appapi/") }

// public 公开的叶子工具包（Mortise docs/62 K4）：任何层都可以 import，它们自己不得 import 本仓库的任何包。
// 新增公开包要显式加在这里（pkg/wsfs：产品层的文件变更记录也用它，docs/89 K7）。
var public = map[string]bool{"pkg/proc": true, "pkg/cmdline": true, "pkg/wsfs": true}

// assembler 运行时、标准模块、应用接口层不得反过来 import 装配层。
func assembler(p string) bool {
	return p == "" || p == "apphost" || p == "std" ||
		p == "tenontest" || strings.HasPrefix(p, "tenontest/") ||
		p == "adapters" || strings.HasPrefix(p, "adapters/") ||
		strings.HasPrefix(p, "transport/") || strings.HasPrefix(p, "examples/")
}

// rel 本模块内的相对路径（模块根 = ""）；不是本模块的包返回 false。
func rel(imp string) (string, bool) {
	if imp == module {
		return "", true
	}
	return strings.CutPrefix(imp, module+"/")
}

func TestDependencyRule(t *testing.T) {
	command := exec.Command("go", "list", "-json", module+"/...")
	command.Stderr = os.Stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("go list 失败：%v", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(out)))
	checked := 0
	for dec.More() {
		var p struct {
			ImportPath  string
			Imports     []string
			TestImports []string
		}
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		from, local := rel(p.ImportPath)
		if !local {
			t.Fatalf("go list 返回了非本模块包 %q", p.ImportPath)
		}
		if assembler(from) {
			continue
		}
		if !isRuntime(from) && !isModule(from) && !isAppAPI(from) && !public[from] {
			t.Errorf("包 %s 不在 runtime/、modules/、appapi/ 之下，也不是登记的公开包", from)
			continue
		}
		checked++
		for _, imp := range append(p.Imports, p.TestImports...) {
			checkDep(t, from, imp)
		}
	}
	if checked == 0 {
		t.Fatal("go list 未列出任何需要检查的核心、模块、协议或公共包")
	}
}

// checkDep 生产文件与包内测试遵守同一依赖规则。
func checkDep(t *testing.T, from, imp string) {
	t.Helper()
	to, ok := rel(imp)
	if !ok || to == from {
		return
	}
	switch {
	case public[from]:
		t.Errorf("公开叶子包 %s 不得 import 本模块的 %s", from, to)
	case public[to]:
		// 公开叶子包：任何层都可以用
	case assembler(to):
		t.Errorf("%s 不得 import SDK / 测试套件 / 应用 %q", from, to)
	case strings.HasPrefix(to, "modules/internal/") && isModule(from):
		// modules/internal/*：标准模块共用的辅助包（工作区文件、SSE 等），不算模块之间互相 import（05 3.2）
	case isModule(to) && isModule(from):
		t.Errorf("标准模块 %s 不得 import 标准模块 %s", from, to)
	case isModule(to):
		t.Errorf("%s 不得 import 标准模块 %s", from, to)
	case isAppAPI(to) && !isAppAPI(from):
		t.Errorf("%s 不得 import 应用接口层 %s", from, to)
	}
}
