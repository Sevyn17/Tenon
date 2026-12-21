package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/component"
)

// mapSecrets 测试用解析器：ref → 值；没有的 ref 报错（错误里故意带一个「值」，验证不会透出）。
type mapSecrets struct {
	mu   sync.Mutex
	m    map[string]string
	rev  map[string]string
	refs []string
}

func (s *mapSecrets) Resolve(_ context.Context, ref string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refs = append(s.refs, ref)
	v, ok := s.m[ref]
	if !ok {
		return "", errors.New("vault says: leaked-value-in-error")
	}
	return v, nil
}

func (s *mapSecrets) SecretRevision(ref string) string { return s.rev[ref] }

const secretVal = "sk-conn-secret-42"

func TestSecretValueResolution(t *testing.T) {
	t.Setenv("TENON_TEST_HOSTVAR", "host")
	r := &mapSecrets{m: map[string]string{"conn/a/token": secretVal + "$HOME"}}
	s := Server{Name: "a", secrets: r}
	got, err := s.value(context.Background(), "Bearer ${secret:conn/a/token} ${TENON_TEST_HOSTVAR}")
	if err != nil || got != "Bearer "+secretVal+"$HOME host" {
		t.Fatalf("解析结果 %q %v（凭据里的 $ 不应再展开，其余部分照常展开）", got, err)
	}
	// 没有占位：行为与 expand 相同
	if got, _ := s.value(context.Background(), "${TENON_TEST_HOSTVAR}"); got != "host" {
		t.Fatalf("ExpandEnv 行为变了：%q", got)
	}
	// 插件包来源：不解析，也不展开
	pkg := Server{Name: "p", secrets: r, noExpand: true}
	if got, _ := pkg.value(context.Background(), "${secret:conn/a/token}"); got != "${secret:conn/a/token}" {
		t.Fatalf("插件包来源不应解析凭据：%q", got)
	}
	// 解析失败：只带 ref，不带解析器的错误文本
	_, err = s.value(context.Background(), "${secret:conn/a/missing}")
	if err == nil || !strings.Contains(err.Error(), "缺少凭据 conn/a/missing") || strings.Contains(err.Error(), "leaked") {
		t.Fatalf("解析失败的错误不对：%v", err)
	}
	// 没有解析器
	_, err = Server{Name: "b"}.value(context.Background(), "${secret:x}")
	if err == nil || !strings.Contains(err.Error(), "缺少凭据 x") {
		t.Fatalf("没有解析器应报缺少凭据：%v", err)
	}
	if refs := SecretRefs("${secret:a} ${secret:b/c} ${secret:a}"); strings.Join(refs, ",") != "a,b/c" {
		t.Fatalf("SecretRefs = %v", refs)
	}
	if SecretPlaceholder("conn/x/y") != "${secret:conn/x/y}" {
		t.Fatal("SecretPlaceholder")
	}
}

// 组装 mcp 插件（可带解析器），返回 ServiceAPI 与插件。
func assembleWithSecrets(t *testing.T, r SecretResolver, servers ...map[string]any) (*plug, *startable) {
	t.Helper()
	t.Setenv("TENON_HOME", t.TempDir())
	p := &plug{}
	inject := map[string]any{assemble.ServiceUI: testUI{}, component.KeyUserConfig.Name(): mcpFiles(servers...)}
	if r != nil {
		inject[ServiceSecretResolver] = r
	}
	a, err := component.Assemble(component.Spec{
		Plugins:   []component.Entry{{Name: "mcp"}},
		Inject:    inject,
		Instances: map[string]component.Component{"mcp": p},
	})
	if err != nil {
		t.Fatal(err)
	}
	return p, &startable{a: a, root: component.NewRoot("test")}
}

type startable struct {
	a    *component.Assembly
	root *component.Scope
}

func (s *startable) Start(context.Context) error { return s.a.Start(s.root) }
func (s *startable) Close(ctx context.Context)   { _ = s.root.Close(ctx) }

// HTTP：凭据只进该服务的请求头；别的服务、mcp.list、日志、错误里都没有值。
func TestSecretHTTPHeaderScopedToServer(t *testing.T) {
	var mu sync.Mutex
	auth := map[string][]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m message
		_ = json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		auth[r.URL.Path] = append(auth[r.URL.Path], r.Header.Get("Authorization"))
		mu.Unlock()
		b := reply(m)
		if b == nil {
			w.WriteHeader(202)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	}))
	defer srv.Close()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)

	r := &mapSecrets{m: map[string]string{"conn/a/token": secretVal}}
	a := server("a", srv.URL+"/a")
	a["headers"] = map[string]any{"Authorization": "Bearer ${secret:conn/a/token}"}
	b := server("b", srv.URL+"/b")
	b["headers"] = map[string]any{"Authorization": "Bearer plain"}
	p, asm := assembleWithSecrets(t, r, a, b)
	if err := asm.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer asm.Close(context.Background())

	mu.Lock()
	for _, h := range auth["/a"] {
		if h != "Bearer "+secretVal {
			t.Fatalf("服务 a 的请求头不对：%q", h)
		}
	}
	for _, h := range auth["/b"] {
		if strings.Contains(h, secretVal) {
			t.Fatalf("凭据进了服务 b 的请求：%q", h)
		}
	}
	mu.Unlock()
	if len(auth["/a"]) == 0 {
		t.Fatal("服务 a 没有收到请求")
	}
	api := &ServiceAPI{p: p}
	raw, _ := json.Marshal(api.Servers())
	if strings.Contains(string(raw), secretVal) {
		t.Fatalf("mcp.list 里出现了凭据：%s", raw)
	}
	for _, st := range api.Servers() {
		if st.State != StateConnected {
			t.Fatalf("%s 应已连接：%+v", st.Name, st)
		}
	}
	// 定义没被改写：Server 里仍是占位
	if !strings.Contains(p.cfg.Server[0].Headers["Authorization"], "${secret:") {
		t.Fatalf("定义被改写：%v", p.cfg.Server[0].Headers)
	}
	if strings.Contains(logs.String(), secretVal) || os.Getenv("Authorization") != "" {
		t.Fatal("凭据进了日志或本进程环境")
	}
}

// stdio：凭据只进这个子进程的环境，本进程环境没有；缺解析器 / 解析失败时服务 failed，原因只有 ref。
func TestSecretStdioEnvAndMissing(t *testing.T) {
	sv := stdioServer(t)
	env := map[string]any{"FAKE_MCP": "1", "FAKE_EXTRA": "${secret:conn/fake/extra}"}
	def := map[string]any{"name": "fake", "command": sv.Command, "env": env, "timeout": sv.Timeout}
	missing := map[string]any{"name": "nokey", "command": sv.Command, "timeout": sv.Timeout,
		"env": map[string]any{"FAKE_MCP": "1", "FAKE_EXTRA": "${secret:conn/nokey/extra}"}}
	r := &mapSecrets{m: map[string]string{"conn/fake/extra": secretVal}}
	p, asm := assembleWithSecrets(t, r, def, missing)
	if err := asm.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer asm.Close(context.Background())
	if os.Getenv("FAKE_EXTRA") != "" {
		t.Fatal("凭据进了本进程环境")
	}
	api := &ServiceAPI{p: p}
	var ok, failed *ServerStatus
	for _, st := range api.Servers() {
		st := st
		switch st.Name {
		case "fake":
			ok = &st
		case "nokey":
			failed = &st
		}
	}
	if ok == nil || ok.State != StateConnected {
		t.Fatalf("fake 应已连接：%+v", ok)
	}
	if failed == nil || failed.State != StateFailed || !strings.Contains(failed.Error, "缺少凭据 conn/nokey/extra") || strings.Contains(failed.Error, "leaked") {
		t.Fatalf("nokey 应 failed 且原因只有 ref：%+v", failed)
	}
	p.mu.Lock()
	tools := p.tools
	p.mu.Unlock()
	if got := text(callTool(t, tools, "mcp__fake__env", `{}`)); !strings.Contains(got, "extra="+secretVal) {
		t.Fatalf("子进程没拿到凭据：%q", got)
	}
	raw, _ := json.Marshal(api.Servers())
	if strings.Contains(string(raw), secretVal) {
		t.Fatalf("mcp.list 里出现了凭据：%s", raw)
	}
}

// 没装解析器：带占位的服务 failed，其他服务照常。
func TestSecretNoResolver(t *testing.T) {
	sv := stdioServer(t)
	def := map[string]any{"name": "fake", "command": sv.Command, "timeout": sv.Timeout,
		"env": map[string]any{"FAKE_MCP": "1", "FAKE_EXTRA": "${secret:conn/fake/extra}"}}
	p, asm := assembleWithSecrets(t, nil, def)
	if err := asm.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer asm.Close(context.Background())
	st := (&ServiceAPI{p: p}).Servers()[0]
	if st.State != StateFailed || !strings.Contains(st.Error, "缺少凭据 conn/fake/extra") {
		t.Fatalf("没有解析器应 failed：%+v", st)
	}
	// Test（mcp.test）同样报缺少凭据
	_, err := (&ServiceAPI{p: p}).Test(context.Background(), Server{Name: "x", URL: "http://127.0.0.1:1", Headers: map[string]string{"A": "${secret:r}"}})
	if err == nil || !strings.Contains(err.Error(), "缺少凭据 r") {
		t.Fatalf("Test 应报缺少凭据：%v", err)
	}
}

// 凭据版本变了，实例指纹跟着变（重建运行时后用新值重连）；值本身不进指纹。
func TestSecretFingerprint(t *testing.T) {
	r := &mapSecrets{m: map[string]string{"k": "v1"}, rev: map[string]string{"k": "1"}}
	p := &plug{}
	s := Server{Name: "a", URL: "http://x", Headers: map[string]string{"A": "${secret:k}"}, secrets: r}
	f1 := p.fingerprint(s)
	r.m["k"] = "v2"
	if p.fingerprint(s) != f1 {
		t.Fatal("值变了但版本没变：指纹不应变（指纹不读值）")
	}
	r.rev["k"] = "2"
	if p.fingerprint(s) == f1 {
		t.Fatal("凭据版本变了，指纹应变")
	}
}
