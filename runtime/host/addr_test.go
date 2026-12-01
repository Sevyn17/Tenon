package host

// 测试用的地址解析方：内核不再认 agent:（docs/89 §3.2，产品在 Mortise 里实现），
// 这里登记一个最小的 agent: 解析方，供已有的投递、发件箱、守卫测试继续覆盖"按定义新建再投递"这条内核路径。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/Sevyn17/tenon/runtime/mail"
	"github.com/Sevyn17/tenon/runtime/store"
)

// testAgentResolver agent:<定义>：带 key 按（定义, 创建者, key）查，查不到要求内核新建；
// 不带 key 时会话 id 由（定义, 创建者, 信封 id）确定，重投落到同一会话。
func testAgentResolver(h *Host) AddressResolver {
	return func(ctx context.Context, addr mail.Address, env mail.Envelope) (string, string, error) {
		creator := ""
		if env.From.Kind == mail.AddrHuman {
			creator = env.From.ID
		}
		if env.Key != "" {
			id, err := h.DB.FindSessionByKey(ctx, addr.ID, creator, env.Key)
			if err == nil {
				return id, "", nil
			}
			if !errors.Is(err, store.ErrNotFound) {
				return "", "", err
			}
			return "", addr.ID, nil
		}
		sum := sha256.Sum256([]byte(addr.ID + "\x00" + creator + "\x00" + env.ID))
		return "ag-" + hex.EncodeToString(sum[:16]), addr.ID, nil
	}
}

func withAgentAddr(t *testing.T, h *Host) *Host {
	t.Helper()
	if err := h.RegisterAddress("agent", testAgentResolver(h)); err != nil {
		t.Fatal(err)
	}
	return h
}
