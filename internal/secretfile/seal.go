package secretfile

// T67：秘密值/秘密文件的静态加密封装（DPAPI 机器范围；非 Windows 用 AES-GCM 兜底）。
//
// 背景：T36/T37/T60 只做了「脱敏 + ACL 收紧」——ACL 能挡住普通交互用户，但挡不住
// 以同一身份运行的进程（管理员、备份工具、被注入的桌面进程），也挡不住整盘拷贝。
// 本文件给落盘的凭据加一层**与机器/用户身份绑定**的加密：拿到文件字节也解不出明文。
//
// 包裹格式（单值，可直接作为 JSON 字符串字段的值）：
//
//	arbiter-secret:v1:<alg>:<base64url(payload)>
//
//	arbiter-secret —— magic：一眼能认出「这是封装值」，也便于日志/审计里识别
//	v1             —— 版本：算法或编码变化时递增（旧值仍按旧版本解析，不静默丢）
//	<alg>          —— 算法标识，见下面两个常量；解封时按它分派/明确拒绝
//	payload        —— 算法自己的二进制，base64url 无填充（可安全放进 JSON/URL/文件名）
//
// 平台差异（必须如实写进文档，也决定了「换机/换用户能不能恢复」）：
//
//   - Windows：DPAPI，`CryptProtectData` + CRYPTPROTECT_LOCAL_MACHINE（**机器作用域**）
//     + 固定应用熵。同一台机器上任何身份（SYSTEM 服务 / 交互用户 / 管理员）都能解，
//     换个用户照样能解；**换机器或重装系统就解不开**（DPAPI 主密钥在系统里）。
//   - 非 Windows：AES-256-GCM，主密钥放在本机 keyfile（默认在用户缓存目录，0600）。
//     它挡的是「把数据目录拷走/误提交到仓库」这类旁路读取，**不提供** DPAPI 级别的
//     系统绑定；同机同用户读得到 keyfile 的进程都能解。仅在开发/CI 形态使用。
//
// 为什么不整文件封装：notify-channels.json 要保留可读的非秘密字段（id/type/name/
// enabled/…）方便排障与逐字段迁移；整文件封装会让任何一次字段变更都变成不可读大块，
// 也让「旧明文一次性迁移」没法按字段幂等做。

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

const (
	// EnvelopePrefix 是封装值的 magic 前缀。
	EnvelopePrefix = "arbiter-secret:"
	// EnvelopeVersion 是当前封装格式版本。
	EnvelopeVersion = "v1"
	// AlgorithmDPAPIMachine 是 Windows DPAPI 机器作用域算法标识。
	AlgorithmDPAPIMachine = "dpapim"
	// AlgorithmAESGCM 是非 Windows 兜底算法标识（AES-256-GCM + 本机 keyfile）。
	AlgorithmAESGCM = "aesgcm"
)

// 封装/解封错误。错误文本**不含明文**（含明文的话日志/终端就把秘密又漏一遍）。
var (
	// ErrEnvelopeCorrupt 表示字符串有封装前缀但结构不合法（版本/算法/base64）。
	ErrEnvelopeCorrupt = errors.New("秘密包裹格式不合法")
	// ErrUnsupportedAlgorithm 表示包裹算法在当前平台/当前实现里不可用
	// （例如把 Windows DPAPI 密文拿到 Linux 上解，或反之）。
	ErrUnsupportedAlgorithm = errors.New("当前平台不支持该秘密包裹算法")
	// ErrSealFailed 是所有「封装失败」的公共前缀（便于调用方判断是不是平台问题）。
	ErrSealFailed = errors.New("秘密封装失败")
	// ErrOpenFailed 是所有「解封失败」的公共前缀（密文被换机器/被篡改时出现）。
	ErrOpenFailed = errors.New("秘密解封失败")
)

// IsSealed 判断一个值是不是封装值（只做前缀判断，不校验内容）。
//
// 用途：迁移时区分「旧明文」与「已封装」；调用方不能拿它当「一定能解封」的证据，
// 真正解封失败由 Open 返回错误。
func IsSealed(value string) bool {
	return strings.HasPrefix(strings.TrimSpace(value), EnvelopePrefix)
}

// Algorithm 返回封装值里的算法标识；不是封装值或结构不合法时返回 ("", false)。
func Algorithm(value string) (string, bool) {
	_, alg, _, err := parseEnvelope(value)
	if err != nil {
		return "", false
	}
	return alg, true
}

// sealedFrameMarker 是封装前的内层帧标记：`<marker> || 明文`。
//
// 为什么加一层帧：DPAPI 不接受空输入（CryptProtectData 对 0 字节 DATA_BLOB 报
// ERROR_INVALID_PARAMETER），而「封装空值」在通用 API 上不该是个特例；加一个固定
// 标记字节后空明文也能封装，解封时顺便校验「这确实是我们封的帧」，把「算法对但
// 内容是别的东西」挡掉。
const sealedFrameMarker byte = 0x01

// Seal 把明文封装成 `arbiter-secret:v1:<alg>:<payload>` 字符串。
//
// 加密在平台层完成（Windows DPAPI 机器作用域 / 非 Windows AES-GCM）；本函数只负责
// 加 magic/版本/算法、内层帧并编码。**失败必须由调用方当作错误处理**，绝不能退回
// 明文落盘。
func Seal(plaintext []byte) (string, error) {
	framed := make([]byte, 0, len(plaintext)+1)
	framed = append(framed, sealedFrameMarker)
	framed = append(framed, plaintext...)
	blob, err := protect(framed)
	if err != nil {
		return "", fmt.Errorf("%w：%v", ErrSealFailed, err)
	}
	payload := base64.RawURLEncoding.EncodeToString(blob)
	return EnvelopePrefix + EnvelopeVersion + ":" + platformAlgorithm + ":" + payload, nil
}

// Open 解封一个封装值，返回明文。
//
// 平台/算法不匹配返回 ErrUnsupportedAlgorithm（换机器、换平台的典型症状）；
// 结构损坏/密文被篡改返回 ErrEnvelopeCorrupt / ErrOpenFailed。
func Open(envelope string) ([]byte, error) {
	_, alg, blob, err := parseEnvelope(envelope)
	if err != nil {
		return nil, err
	}
	if alg != platformAlgorithm {
		return nil, fmt.Errorf("%w：密文算法 %q，当前平台只能解封 %q（DPAPI 机器范围密文不能换机器/换平台）",
			ErrUnsupportedAlgorithm, alg, platformAlgorithm)
	}
	framed, err := unprotect(blob)
	if err != nil {
		return nil, fmt.Errorf("%w：%v", ErrOpenFailed, err)
	}
	if len(framed) == 0 || framed[0] != sealedFrameMarker {
		return nil, fmt.Errorf("%w：内层帧标记不匹配（不是本程序封的值）", ErrOpenFailed)
	}
	return framed[1:], nil
}

// SealString 是 Seal 的字符串便捷形式（空串原样返回空串，不封装）。
//
// 空值视为「未配置」：封装一个空串既没意义，也会让「空配置」在文件里变得不可读。
func SealString(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	sealed, err := Seal([]byte(plain))
	if err != nil {
		return "", err
	}
	return sealed, nil
}

// OpenString 是 Open 的字符串便捷形式（空串/非封装值原样返回，不报错）。
//
// 非封装值是**允许**的输入：旧明文文件要能被读出来再一次性迁移（迁移逻辑在
// 调用方），所以这里不做「必须是封装值」的强校验。
func OpenString(value string) (string, error) {
	if value == "" || !IsSealed(value) {
		return value, nil
	}
	plain, err := Open(value)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// Available 探测当前平台的封装能力（封装一个探针再解回来）。
//
// 迁移/写盘前可以用它区分「平台不支持」与「数据坏了」，给出更准确的错误/日志。
func Available() error {
	const probe = "arbiter-secret-probe"
	sealed, err := Seal([]byte(probe))
	if err != nil {
		return err
	}
	plain, err := Open(sealed)
	if err != nil {
		return err
	}
	if string(plain) != probe {
		return fmt.Errorf("%w：探针往返不一致", ErrSealFailed)
	}
	return nil
}

// parseEnvelope 拆封装值：返回 (版本, 算法, payload 原始字节)。
//
// 只认 `arbiter-secret:<version>:<alg>:<base64url>` 四段；版本不是 v1 时报
// ErrEnvelopeCorrupt 并带上版本号（便于排障，不含任何秘密内容）。
func parseEnvelope(value string) (version, algorithm string, payload []byte, err error) {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, EnvelopePrefix) {
		return "", "", nil, fmt.Errorf("%w：缺少 %q 前缀", ErrEnvelopeCorrupt, EnvelopePrefix)
	}
	rest := strings.TrimPrefix(trimmed, EnvelopePrefix)
	parts := strings.Split(rest, ":")
	if len(parts) != 3 {
		return "", "", nil, fmt.Errorf("%w：应为 <版本>:<算法>:<载荷> 三段", ErrEnvelopeCorrupt)
	}
	version, algorithm, encoded := parts[0], parts[1], parts[2]
	if version != EnvelopeVersion {
		return "", "", nil, fmt.Errorf("%w：不支持的包裹版本 %q", ErrEnvelopeCorrupt, version)
	}
	if algorithm == "" {
		return "", "", nil, fmt.Errorf("%w：算法标识为空", ErrEnvelopeCorrupt)
	}
	if encoded == "" {
		return "", "", nil, fmt.Errorf("%w：载荷为空", ErrEnvelopeCorrupt)
	}
	blob, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", "", nil, fmt.Errorf("%w：载荷不是合法 base64url", ErrEnvelopeCorrupt)
	}
	if len(blob) == 0 {
		return "", "", nil, fmt.Errorf("%w：载荷解码后为空", ErrEnvelopeCorrupt)
	}
	return version, algorithm, blob, nil
}
