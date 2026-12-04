package mcp

// 凭据占位（Mortise 连接器市场）：用户级定义的 env / headers 值里可以写 ${secret:<ref>}，由产品经
// ServiceSecretResolver 提供的解析器在建立传输时换成真实值。
//
// 规则：
//   - 只在建 stdio 子进程（env）与发 HTTP 请求（headers）时解析；结果只进这一个子进程的环境或这一次请求的头，
//     不写回 Server、不进本进程环境、不进日志、不进 mcp.list（ServerStatus 只有键名）、不进错误信息。
//   - 占位不走 os.ExpandEnv：值里其余部分照旧展开环境变量，解析出来的凭据原样拼接（凭据里的 $ 不会再被展开）。
//   - 插件包来源（第三方，noExpand）不解析：包里写 ${secret:...} 原样传出，免得第三方定义读走用户凭据。
//   - 没有解析器或解析失败：连接失败，原因「缺少凭据 <ref>」（不带解析器的错误文本，那里可能有值）。
//   - command / args / url / cwd 里的占位不解析（这些字段会出现在 mcp.list 里）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// ServiceSecretResolver 产品提供的凭据解析器（可选，值为 SecretResolver）。
const ServiceSecretResolver = "service:mcp.secret_resolver"

// SecretResolver 把 ${secret:<ref>} 里的 ref 换成凭据值。返回的值只用于一个子进程或一次请求。
type SecretResolver interface {
	Resolve(ctx context.Context, ref string) (string, error)
}

// SecretRevisioner 可选：凭据的版本号（换了值就变）。实现了它时，凭据变化会让服务的实例指纹变化，
// 重建运行时后用新凭据重新连接；没实现时只有定义变了才重连。版本号不能由凭据值直接推出（例如不要用值的哈希）。
type SecretRevisioner interface {
	SecretRevision(ref string) string
}

// secretRef ${secret:<ref>}；ref 只允许字母、数字与 . _ / -。
var secretRef = regexp.MustCompile(`\$\{secret:([A-Za-z0-9._/-]+)\}`)

// SecretPlaceholder ref 对应的占位写法 ${secret:<ref>}。
func SecretPlaceholder(ref string) string { return "${secret:" + ref + "}" }

// SecretRefs 值里引用的全部 ref（按出现顺序，去重）。
func SecretRefs(v string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range secretRef.FindAllStringSubmatch(v, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// errMissingSecret 缺少凭据：只带 ref。
type errMissingSecret struct{ server, ref string }

func (e *errMissingSecret) Error() string {
	return fmt.Sprintf("mcp: %s 缺少凭据 %s", e.server, e.ref)
}

// value 解析一个 env / header 值：占位换成凭据，其余部分按来源展开环境变量（同 expand）。
// 插件包来源不解析占位（整段按 expand，即原样）。
func (s Server) value(ctx context.Context, v string) (string, error) {
	if s.noExpand || !strings.Contains(v, "${secret:") {
		return s.expand(v), nil
	}
	ms := secretRef.FindAllStringSubmatchIndex(v, -1)
	if len(ms) == 0 {
		return s.expand(v), nil
	}
	var b strings.Builder
	last := 0
	for _, m := range ms {
		b.WriteString(s.expand(v[last:m[0]]))
		ref := v[m[2]:m[3]]
		if s.secrets == nil {
			return "", &errMissingSecret{s.Name, ref}
		}
		val, err := s.secrets.Resolve(ctx, ref)
		if err != nil {
			return "", &errMissingSecret{s.Name, ref}
		}
		b.WriteString(val)
		last = m[1]
	}
	b.WriteString(s.expand(v[last:]))
	return b.String(), nil
}

// values 解析一组值（新 map，不改 s）。
func (s Server) values(ctx context.Context, m map[string]string) (map[string]string, error) {
	if len(m) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(m))
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks) // 错误信息稳定：先报排在前面的键
	for _, k := range ks {
		v, err := s.value(ctx, m[k])
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

// secretRevision 定义引用的凭据的版本摘要（指纹用）；没有引用或解析器没实现 SecretRevisioner 时为空。
func (s Server) secretRevision() string {
	rv, ok := s.secrets.(SecretRevisioner)
	if s.noExpand || s.secrets == nil || !ok {
		return ""
	}
	var refs []string
	for _, m := range []map[string]string{s.Env, s.Headers} {
		for _, v := range m {
			refs = append(refs, SecretRefs(v)...)
		}
	}
	if len(refs) == 0 {
		return ""
	}
	sort.Strings(refs)
	h := sha256.New()
	for _, r := range refs {
		h.Write([]byte(r + "\x00" + rv.SecretRevision(r) + "\n"))
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}
