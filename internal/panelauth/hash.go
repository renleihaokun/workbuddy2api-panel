// hash.go 控制台密码的 PBKDF2 编解码与常量时间校验。
//
// 为什么用标准库 PBKDF2 而不是 Argon2：项目约定“Go 标准库优先、无新增依赖”；
// Go 1.24+ 自带 crypto/pbkdf2。600k 次 HMAC-SHA256 在个人控制台登录频率下
// 足够慢，且不会给二进制引入 x/crypto。
package panelauth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
)

const (
	// HashAlgorithm 编码串的算法前缀。
	HashAlgorithm = "pbkdf2-sha256"
	// DefaultIterations OWASP 对 PBKDF2-HMAC-SHA256 的推荐量级。
	DefaultIterations = 600_000
	// MinIterations 配置校验下限：低于此值等于把密码强度交给 GPU。
	MinIterations = 100_000
	// MaxIterations 上限：防止手写配置把登录拖成分钟级。
	MaxIterations = 2_000_000
	// SaltLen 盐长度（字节）。
	SaltLen = 16
	// KeyLen 派生密钥长度（字节）。
	KeyLen = 32
	// MinPasswordLen / MaxPasswordLen 新密码长度边界（字符数，不是字节数）。
	MinPasswordLen = 12
	MaxPasswordLen = 256
)

// Hash 生成 `pbkdf2-sha256$<iter>$<salt>$<hash>` 形式的编码串。
func Hash(password string) (string, error) {
	return hashWithIterations(password, DefaultIterations)
}

// hashWithIterations 供测试用低迭代次数构造样本；生产只走 Hash。
func hashWithIterations(password string, iterations int) (string, error) {
	if iterations < 1 || iterations > MaxIterations {
		return "", fmt.Errorf("pbkdf2 iterations %d 超出范围 1-%d", iterations, MaxIterations)
	}
	salt := make([]byte, SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, KeyLen)
	if err != nil {
		return "", fmt.Errorf("derive key: %w", err)
	}
	return strings.Join([]string{
		HashAlgorithm,
		strconv.Itoa(iterations),
		base64.RawURLEncoding.EncodeToString(salt),
		base64.RawURLEncoding.EncodeToString(key),
	}, "$"), nil
}

// Verify 校验密码是否匹配编码串。格式错误、算法不支持、参数越界一律返回 false。
// 派生完成后用 subtle.ConstantTimeCompare 比较，避免逐字节提前返回。
func Verify(encoded, password string) bool {
	iterations, salt, want, err := parseHash(encoded)
	if err != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iterations, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// ValidateHash 只校验格式与参数范围，不做派生。
func ValidateHash(encoded string) error {
	_, _, _, err := parseHash(encoded)
	return err
}

// NeedsRehash 报告编码串的迭代次数是否低于当前推荐值；登录成功后可用于透明升级。
// 当前版本不在登录路径自动改写配置，先保留给后续使用。
func NeedsRehash(encoded string) bool {
	iterations, _, _, err := parseHash(encoded)
	return err == nil && iterations < DefaultIterations
}

func parseHash(encoded string) (iterations int, salt, key []byte, err error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 {
		return 0, nil, nil, fmt.Errorf("格式应为 %s$<iter>$<salt>$<hash>", HashAlgorithm)
	}
	if parts[0] != HashAlgorithm {
		return 0, nil, nil, fmt.Errorf("不支持的算法 %q", parts[0])
	}
	iterations, err = strconv.Atoi(parts[1])
	if err != nil {
		return 0, nil, nil, fmt.Errorf("迭代次数不是整数: %w", err)
	}
	if iterations < MinIterations || iterations > MaxIterations {
		return 0, nil, nil, fmt.Errorf("迭代次数 %d 超出 %d-%d", iterations, MinIterations, MaxIterations)
	}
	salt, err = base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return 0, nil, nil, fmt.Errorf("盐不是合法 base64url: %w", err)
	}
	if len(salt) != SaltLen {
		return 0, nil, nil, fmt.Errorf("盐长度 %d，期望 %d", len(salt), SaltLen)
	}
	key, err = base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil {
		return 0, nil, nil, fmt.Errorf("密钥不是合法 base64url: %w", err)
	}
	if len(key) != KeyLen {
		return 0, nil, nil, fmt.Errorf("密钥长度 %d，期望 %d", len(key), KeyLen)
	}
	return iterations, salt, key, nil
}
