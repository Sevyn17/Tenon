package pkgs

// 插件包带定义（T4d，04 4.8）：agents 字段指向一个目录，布局 platform/<名字>/agent.toml。
// 内核不解析定义（docs/89 K4：定义格式在产品的 client/agentdef，配置只经 sessioncfg.Resolver）；
// 这里只列出名字给 explain 与包管理看，要不要把包里的定义接进 Resolver 由产品决定。

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/Sevyn17/tenon/runtime/component"
)

// AgentNames 包定义目录下的定义名（platform/<名字>/agent.toml 存在的），按名字排序；目录不存在返回空。
func AgentNames(dir string) ([]string, error) {
	ents, err := os.ReadDir(filepath.Join(dir, "platform"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if st, err := os.Stat(filepath.Join(dir, "platform", e.Name(), "agent.toml")); err == nil && st.Mode().IsRegular() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// Infos 包的摘要（explain 用）；列不出（目录读失败）时定义一栏记成说明。
func Infos(_ context.Context, ps []*Package) []component.PackageInfo {
	out := make([]component.PackageInfo, 0, len(ps))
	for _, p := range ps {
		if p == nil {
			continue
		}
		info := component.PackageInfo{Name: p.Name, Scope: p.Scope, File: p.File, Contents: p.Contents()}
		if p.AgentsDir != "" {
			names, err := AgentNames(p.AgentsDir)
			if err != nil {
				info.Agents = []string{"（读定义目录失败：" + err.Error() + "）"}
			}
			for _, n := range names {
				info.Agents = append(info.Agents, "platform:"+n)
			}
		}
		out = append(out, info)
	}
	return out
}
