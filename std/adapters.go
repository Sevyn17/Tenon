package std

// 依赖具体标准模块的协议适配（Mortise docs/62 §3.2、K6）：权限档位。
// MCP 管理、档位编辑与 mode.show 由产品经扩展命令注册（Mortise docs/89 K8）；界面 @ 文件列表由产品按会话目录做（K13）。
// 原来写在 adapters.Fill 里，根包因此间接链接这些模块；现在在本包 init 里经 adapters.Register 登记，
// 只有导入 tenon/std 的应用才有这些能力。

import (
	"github.com/Sevyn17/tenon/adapters"
	"github.com/Sevyn17/tenon/appapi"
	"github.com/Sevyn17/tenon/modules/security/permission"
)

func init() { adapters.Register(Adapters) }

// Adapters 标准模块的协议适配（已在 init 里登记；导出给想自己组合登记表的应用看清楚做了什么）。
// o 里已经设了的字段不动。
func Adapters(o *appapi.Options, p adapters.Parts) error {
	if p.Asm == nil {
		return nil
	}
	var perms *permission.Sessions
	if v, ok := p.Asm.Value(permission.Service); ok {
		perms, _ = v.(*permission.Sessions)
	}
	if perms != nil && o.Modes == nil {
		o.Modes = PermModes{P: perms}
	}
	return nil
}
