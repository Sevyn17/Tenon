package pkgs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// agentTOML 一份最小定义。id 须与目录名相同。
func agentTOML(id string) string {
	return "format = \"tenon/v1\"\nid = \"" + id + "\"\ndescription = \"测试定义\"\n"
}

// TestPackageAgents 包的 agents 目录（platform/<名字>/agent.toml）：能列出定义名，explain 摘要带上它们。
// 定义内容由产品解析（docs/89 K4），内核不读。
func TestPackageAgents(t *testing.T) {
	root := t.TempDir()
	dir := mk(t, root, "demo", "name = \"demo\"\nagents = \"agents\"", "agents/")
	defDir := filepath.Join(dir, "agents", "platform", "helper")
	if err := os.MkdirAll(defDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defDir, "agent.toml"), []byte(agentTOML("helper")), 0o644); err != nil {
		t.Fatal(err)
	}

	p, err := Parse(dir, ScopeUser)
	if err != nil {
		t.Fatal(err)
	}
	if p.AgentsDir != filepath.Join(dir, "agents") {
		t.Fatalf("AgentsDir = %s", p.AgentsDir)
	}
	if !strings.Contains(p.Contents(), "定义") {
		t.Fatalf("Contents 应提到定义：%s", p.Contents())
	}

	ctx := context.Background()
	names, err := AgentNames(p.AgentsDir)
	if err != nil || len(names) != 1 || names[0] != "helper" {
		t.Fatalf("AgentNames = %v %v", names, err)
	}
	infos := Infos(ctx, []*Package{p})
	if len(infos) != 1 || len(infos[0].Agents) != 1 || infos[0].Agents[0] != "platform:helper" {
		t.Fatalf("摘要 = %+v", infos)
	}
}

// TestPackageAgentsRejectsBadDir agents 必须是包目录内存在的相对路径。
func TestPackageAgentsRejectsBadDir(t *testing.T) {
	cases := map[string]struct{ manifest, want string }{
		"escape":  {"name = \"escape\"\nagents = \"../x\"", "跳出了包目录"},
		"missing": {"name = \"missing\"\nagents = \"no-such\"", "不存在"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := mk(t, t.TempDir(), name, c.manifest)
			_, err := Parse(dir, ScopeUser)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err=%v，想要含 %q", err, c.want)
			}
		})
	}
}
