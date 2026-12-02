package web

import (
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"testing"

	"github.com/Sevyn17/tenon/appapi"
	"github.com/Sevyn17/tenon/appapi/wire"
)

type panicWebExt struct{}

func (panicWebExt) Namespace() string      { return "px" }
func (panicWebExt) Capabilities() []string { return nil }
func (panicWebExt) Commands() map[string]appapi.ExtCommand {
	return map[string]appapi.ExtCommand{"px.boom": {Handler: func(context.Context, appapi.ExtCall, json.RawMessage) (any, error) {
		panic("测试：WebSocket命令异常")
	}}}
}

func TestWSCommandPanicReturnsInternal(t *testing.T) {
	app := newTestApp(t, func(o *appapi.Options) { o.Extensions = []appapi.Extension{panicWebExt{}} })
	ts := httptest.NewUnstartedServer(nil)
	port := ts.Listener.Addr().(*net.TCPAddr).Port
	ts.Config.Handler = New(Config{API: app, Token: testToken, Hosts: LoopbackHosts(port)})
	ts.Start()
	t.Cleanup(ts.Close)
	c := dial(t, ts.URL)
	m := c.call(1, "px.boom", nil)
	var e wire.Error
	if err := json.Unmarshal(m["error"], &e); err != nil || e.Code != wire.CodeInternal {
		t.Fatalf("命令 panic应返回 internal：%v err=%v", m, err)
	}
	m = c.call(2, "hello", map[string]any{"client": "test", "protocol": map[string]int{"min": 2, "max": 2}})
	if string(m["ok"]) != "true" {
		t.Fatalf("命令 panic不应断开连接：%v", m)
	}
}
