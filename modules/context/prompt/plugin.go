// Package prompt 提供基础系统提示词：内核不写死任何提示词，
// 全部由本组件按配置（text / file / workdir）给出。
package prompt

// 插件登记（plugin-switch-plan §2.1）：基础系统提示词。内核不写死任何提示词，
// 文本来自配置 text / file，缺省为下面的 Default，并在末尾附工作目录。
// 产品经 ServiceExtraBlocks 交来的附加提示块各成一个系统块，排在基础提示词之后、AGENTS.md 之前。

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/session"
)

// ServiceExtraBlocks 可选注入（[]session.SystemBlock）：产品装配时交来的附加系统提示块，
// 已读好正文、写好 Source。没注入 = 没有附加块。
const ServiceExtraBlocks = "service:prompt.extra_blocks"

const Default = `根据用户的请求和已有信息作答。需要使用工具时，以本次提供的工具及其说明为准。`

const Coding = `你是一个在用户本机工作目录中工作的编程助手。
先定位并阅读相关代码，再动手。修改已有文件时优先精确替换，大文件分段阅读。仅使用本次提供的工具，遵循各工具的说明。
回答简洁，完成后用一两句话说明做了什么。`

// Config 插件配置。
type Config struct {
	Text    string `cfg:"text" description:"系统提示词全文；空 = 缺省文本"`
	File    string `cfg:"file" description:"从文件读系统提示词（相对工作目录）；优先于 text"`
	Workdir bool   `cfg:"workdir" default:"true" description:"末尾附“工作目录：<路径>”"`
}

type plug struct{}

func init() { component.Register("prompt", func() component.Component { return &plug{} }) }

func (*plug) Meta() component.Meta {
	return component.Meta{Name: "prompt", Version: "0.1.0", Description: "Base system prompt: the model's role and working style", Default: true, Effects: []string{component.EffectSystemPrompt},
		Requires: []string{"?" + ServiceExtraBlocks}, Config: &Config{}}
}

// WorkdirLine 提示词末尾的工作目录行（docs/89 §3.3：无目录会话的相对路径起点是用户目录）。
func WorkdirLine(root string) string {
	if root == "" {
		return "\n工作目录：（无，相对路径以用户目录为起点）"
	}
	return "\n工作目录：" + root
}

// baseText 不含工作目录行的提示词正文（装配期读一次）。
func baseText(c Config, root string) (string, error) {
	text := c.Text
	if c.File != "" {
		p := c.File
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return "", fmt.Errorf("prompt: 读 %s: %w", c.File, err)
		}
		text = string(b)
	}
	if text == "" {
		text = Default
	}
	return text, nil
}

func (*plug) Setup(cx *component.Registrar) error {
	c, _ := cx.Config().(*Config)
	if c == nil {
		c = &Config{Workdir: true}
	}
	// 装配期没有工作目录：file 的相对路径按进程当前目录解析；工作目录行按会话目录逐会话拼（docs/89 §3.3）。
	cwd, _ := os.Getwd()
	text, err := baseText(*c, cwd)
	if err != nil {
		return err
	}
	withDir := c.Workdir
	component.RegisterAt(cx, assemble.SystemBlock, "prompt", assemble.BlockEntry{Order: 0,
		Func: func(sc *assemble.SessionCx) (*session.SystemBlock, error) {
			t := text
			if withDir {
				dir := ""
				if sc != nil {
					dir = sc.Ctx.Workdir()
				}
				t += WorkdirLine(dir)
			}
			return &session.SystemBlock{Text: t, Source: "agent"}, nil
		}})
	extra, _, err := component.UseOptional[[]session.SystemBlock](cx, ServiceExtraBlocks)
	if err != nil {
		return err
	}
	for i, b := range extra {
		if b.Text == "" {
			continue
		}
		b := b
		component.RegisterAt(cx, assemble.SystemBlock, fmt.Sprintf("prompt-extra-%d", i), assemble.BlockEntry{Order: 5,
			Func: func(*assemble.SessionCx) (*session.SystemBlock, error) { return &b, nil }})
	}
	return nil
}

func (*plug) Start(*component.Scope) error { return nil }
