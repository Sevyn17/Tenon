package tenon_test

// 边界守卫（Mortise docs/61 T7、docs/62 §1、§5）：
//  1. 根包 tenon 不引入标准模块、具体存储、应用宿主、传输或客户端；
//  2. web/src（@tenon/client）只放协议客户端 TypeScript，不含界面文案或运行时依赖；
//  3. tenon 非测试 Go 代码不得出现产品词（mortise、byok、gateway-adapter、store-sqlite），
//     字符串里不得出现产品命令根 platform.（appapi/ext.go 的冻结历史根除外）。
//     注释白名单见 productCommentAllow：只允许「引用 Mortise 设计文档」这一种写法。

import (
	"encoding/json"
	"go/scanner"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const tenonModule = "github.com/Sevyn17/tenon"

// TestRootNoModules 只检查 SDK 的生产依赖闭包；组件预设由应用显式引入 tenon/std。
func TestRootNoModules(t *testing.T) {
	command := exec.Command("go", "list", "-deps", tenonModule)
	command.Stderr = os.Stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("go list -deps 失败：%v", err)
	}
	packages := strings.Fields(string(out))
	if !slices.Contains(packages, tenonModule) {
		t.Fatalf("go list 未列出根包 %s", tenonModule)
	}
	for _, dependency := range packages {
		if !allowedRootDependency(dependency) {
			t.Errorf("根包不应依赖 %s，具体实现由应用装配", dependency)
		}
	}
}

func allowedRootDependency(dependency string) bool {
	name, local := strings.CutPrefix(dependency, tenonModule+"/")
	if !local {
		root, _, _ := strings.Cut(dependency, "/")
		return root != "client" && root != "mortise.local"
	}
	return name == "adapters" || name == "appapi" || strings.HasPrefix(name, "appapi/") ||
		strings.HasPrefix(name, "pkg/") || strings.HasPrefix(name, "runtime/") && !strings.HasPrefix(name, "runtime/store/")
}

func TestRootRejectsConcreteDependencies(t *testing.T) {
	for _, name := range []string{
		"modules/tools/fs", "std", "runtime/store/memstore", "runtime/store/storetest",
		"adapters/profile", "apphost", "transport/web", "web", "tenontest",
	} {
		if allowedRootDependency(tenonModule + "/" + name) {
			t.Errorf("不应放行 %s", name)
		}
	}
}

// TestWebClientBoundary 检查协议客户端的目录和依赖声明，源码语义由 web/boundary.test.mjs 检查。
func TestWebClientBoundary(t *testing.T) {
	checked := 0
	err := filepath.WalkDir(filepath.Join("web", "src"), func(file string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(file, ".ts") {
			t.Errorf("%s：协议客户端只放 TypeScript 源码，界面与资源由应用提供", file)
		} else if !strings.HasSuffix(file, ".test.ts") {
			checked++
		}
		return nil
	})
	if err != nil || checked == 0 {
		t.Fatalf("检查 web/src 失败（已检查 %d 个非测试文件）：%v", checked, err)
	}
	var pkg struct {
		Dependencies         map[string]string `json:"dependencies"`
		PeerDependencies     map[string]string `json:"peerDependencies"`
		OptionalDependencies map[string]string `json:"optionalDependencies"`
	}
	b, err := os.ReadFile(filepath.Join("web", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &pkg); err != nil {
		t.Fatal(err)
	}
	for name := range pkg.Dependencies {
		t.Errorf("web/package.json 有运行时依赖 %s", name)
	}
	for name := range pkg.PeerDependencies {
		t.Errorf("web/package.json 有 peer 依赖 %s", name)
	}
	for name := range pkg.OptionalDependencies {
		t.Errorf("web/package.json 有可选运行时依赖 %s", name)
	}
}

// productWords 产品词（不分大小写）。
var productWords = regexp.MustCompile(`(?i)mortise|byok|gateway-adapter|store-sqlite`)

// productCommentAllow 注释白名单：引用 Mortise 设计文档的出处（「Mortise docs/62 K2」「Mortise 客户端改进 M11」）。
// 只认这一种写法；注释里其余的产品词一律算违规。
var productCommentAllow = regexp.MustCompile(`Mortise (docs/|客户端改进)`)

// legacyRootFile 允许出现 "platform." 字符串的文件（冻结的历史产品根表）。
var legacyRootFile = filepath.Join("appapi", "ext.go")

// TestNoProductWords tenon 非测试 Go 代码不出现产品词。
func TestNoProductWords(t *testing.T) {
	// .agents：本地 agent worktree 目录（.gitignore 里的 /.agents/），里面是整个仓库的副本，
	// 副本里的 appapi/ext.go 相对路径不是 appapi/ext.go，会被当成违规（2026-12-11）。
	skip := map[string]bool{".git": true, "node_modules": true, "docs": true, "testdata": true, ".tenon": true, ".agents": true}
	err := filepath.WalkDir(".", func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skip[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fs := token.NewFileSet()
		f := fs.AddFile(p, -1, len(src))
		var sc scanner.Scanner
		sc.Init(f, src, nil, scanner.ScanComments)
		for {
			pos, tok, lit := sc.Scan()
			if tok == token.EOF {
				break
			}
			at := fs.Position(pos)
			text := lit
			if tok == token.COMMENT {
				text = productCommentAllow.ReplaceAllString(text, "")
			}
			if w := productWords.FindString(text); w != "" {
				t.Errorf("%s:%d：出现产品词 %q（%s）", p, at.Line, w, strings.TrimSpace(firstLine(lit)))
			}
			if tok == token.STRING && p != legacyRootFile && strings.Contains(lit, `"platform.`) {
				t.Errorf("%s:%d：出现产品命令根 platform.（%s）", p, at.Line, lit)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
