package apphost

import (
	"context"
	"encoding/json"
	"testing"
)

// apiCall 在当前工作区的协议层上调一条命令，结果按 T 取出。
func apiCall[T any](t *testing.T, wm *WorkspaceManager, cmd, args string) T {
	t.Helper()
	res, err := wm.Current().Built.API.Call(context.Background(), cmd, json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s：%v", cmd, err)
	}
	out, ok := res.(T)
	if !ok {
		t.Fatalf("%s 结果类型 %T", cmd, res)
	}
	return out
}
