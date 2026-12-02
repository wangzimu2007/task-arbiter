package core

// 审计事件哈希链（T51）：算法与字段定义集中在这里，存储层（internal/store）、
// 校验端点（internal/api/admin）与离线命令行（arbiter audit verify）共用同一份实现，
// 不允许各写一遍 —— 否则一处「JSON 规范化」差异就会让整条链验不过。
//
// 算法（写进 docs/AUDIT-LOG.md，改字段名/顺序 = 换链，必须同步升版本）：
//
//	eventHash = SHA-256( canonicalJSON{ id, at, kind, actor, detail, prevHash } )
//
//   - 字段顺序固定为上面这六个（结构体声明顺序），编码用 encoding/json 的紧凑输出
//     （无空格），UTF-8；字符串按 JSON 标准转义（<、>、& 由 encoding/json 转成 \u003c 等，
//     同样确定，不依赖调用方）。
//   - prevHash = 上一条事件的 eventHash；链首（创世事件）的 prevHash 是空串。
//   - 返回值是小写十六进制（64 个字符）。
//   - **eventHash 本身不进哈希**；id 进哈希，所以改写 id / 删中间事件都会破坏后继链接。
//
// 边界：能直接改数据库的管理员可以把整条链按新内容重算（哈希链不是签名）。
// 防管理员级篡改需要外部锚（定期把最新 eventHash 导出到库外）——见 docs/AUDIT-LOG.md。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// AuditGenesisPrevHash 是链首事件的 prevHash。
//
// 用空串而不是 64 个 0：库里新增列的默认值就是空串，老库补列后天然是创世值，
// 也避免「全 0 哈希」这种在密码学上不可能出现、但肉眼容易误读成占位符的值。
const AuditGenesisPrevHash = ""

// auditHashPayload 是参与哈希的规范化 JSON 形状。
//
// 字段顺序即 JSON 输出顺序（encoding/json 按结构体声明顺序编码），**不要重排**：
// 重排会让所有历史事件验不过（等价于破坏性格式变更）。
type auditHashPayload struct {
	ID       int64  `json:"id"`
	At       string `json:"at"`
	Kind     string `json:"kind"`
	Actor    string `json:"actor"`
	Detail   string `json:"detail"`
	PrevHash string `json:"prevHash"`
}

// AuditCanonicalPayload 返回参与哈希的规范化 JSON 字节。
//
// 导出这个函数是为了让文档/外部工具能按同样规则复算（测试也用它断言字节形状）。
func AuditCanonicalPayload(id int64, at, kind, actor, detail, prevHash string) []byte {
	b, err := json.Marshal(auditHashPayload{
		ID:       id,
		At:       at,
		Kind:     kind,
		Actor:    actor,
		Detail:   detail,
		PrevHash: prevHash,
	})
	if err != nil {
		// 六个基础类型字段不可能序列化失败；真失败说明运行时不正常，不能静默写成空哈希
		// （那会让整条链失去校验意义）。
		panic("core: 审计哈希载荷序列化失败：" + err.Error())
	}
	return b
}

// AuditEventHash 计算一条审计事件的哈希（SHA-256，小写 hex）。
//
// 参数是事件的**语义字段**：actor/detail 来自 data 列 JSON 解码后的字符串，
// 不是原始 data 字节 —— 这样两段字段相同、字节不同的 JSON 也会得到同一个哈希
// （规范化 JSON 的确定性来自这里）。
func AuditEventHash(id int64, at, kind, actor, detail, prevHash string) string {
	sum := sha256.Sum256(AuditCanonicalPayload(id, at, kind, actor, detail, prevHash))
	return hex.EncodeToString(sum[:])
}
