package appapi_test

// 入口无关约束：同一协议命令不应按客户端名字或进程参数改变语义。
// appapi 及其子包的装配层依赖统一由 runtime/assemble 的 TestDependencyRule 检查。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func checkAppAPISources(t *testing.T, check func(file, source string)) {
	t.Helper()
	checked := 0
	err := filepath.WalkDir(".", func(file string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "testdata" {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		checked++
		check(file, string(source))
		return nil
	})
	if err != nil || checked == 0 {
		t.Fatalf("检查 appapi 源文件失败（已检查 %d 个文件）：%v", checked, err)
	}
}

func TestAppAPINoEntryNames(t *testing.T) {
	checkAppAPISources(t, func(file, source string) {
		for _, name := range []string{"cli", "desktop", "webhost", "tui", "gui"} {
			for _, quote := range []string{`"`, "`"} {
				literal := quote + name + quote
				if strings.Contains(source, literal) {
					t.Errorf("%s 出现入口名字面量 %s：核心不得按入口分支", file, literal)
				}
			}
		}
	})
}

func TestAppAPINoOSArgs(t *testing.T) {
	checkAppAPISources(t, func(file, source string) {
		if strings.Contains(source, "os.Args") {
			t.Errorf("%s 读 os.Args：命令行参数属于入口，核心只接命令参数", file)
		}
	})
}
