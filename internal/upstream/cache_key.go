// cache_key.go 注入上游 prompt_cache_key 字段（P0 费用优化）。
//
// 逆向实测（buddy-adapter.ts:706-714）：上游服务端支持 prompt_cache_key，
// 同一段 8k token 前缀：
//   - 不带 → prompt_cache_hit_tokens=0, credit≈0.34
//   - 带   → prompt_cache_hit_tokens=7808, credit≈0.02（费用降 ~17×）
//
// 网关在此为每个出站 chat 请求注入一个稳定、按账号隔离的 cache key，
// 让同一客户端对同一账号的连续请求复用上游前缀缓存。
package upstream

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// InjectPromptCacheKey 先清掉客户端身份字段，再注入派生后的 prompt_cache_key。
//
// 安全优先级高于“保留客户端原值”：body 里的 conversation_id / trace_id /
// metadata / prompt_cache_key 都可能来自前置反代或客户端内部标识，原样出站
// 会绕过请求头的派生清洗。这里只用它们作为本地哈希源，不把原文写回上游。
//
// 安全约束——按账号隔离：
//   - 生成键格式 `wb2a-<uid8>-<convHex>`
//   - uid8 是账号 UID 前 8 字符，跨账号绝不相同 → 跨账号缓存键绝不碰撞
//   - 跨账号复用同一 cache key 会让上游命中错账号的前缀缓存、泄露对方对话，故 uid 是硬隔离因子
//
// 入参 uid 为账号 UID（空则用 "-"，但仍会注入键；调用方应保证传真实 UID）。
// 入参 conversationID 为网关解析出的会话标识（body 里没有 conversation_id 时用它做哈希源）。
// 两源都空时 convHex 为定值（每次新会话不复用前缀，但仍保留账号隔离段）。
// body 不可解析时返回错误，由调用方在发上游前拒绝。
func InjectPromptCacheKey(body []byte, uid, conversationID string) ([]byte, error) {
	if len(body) == 0 {
		return body, nil
	}
	body, source, err := SanitizeOutboundIdentityBody(body, conversationID)
	if err != nil {
		return nil, err
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, err
	}
	key := buildCacheKey(uid, source)
	obj["prompt_cache_key"] = key
	// 与 prepareBody 同一条序列化口径（不转义 < > &）：否则 system→user 搬移后的
	// <instructions> 会在这里被重新转义成 \u003c。
	out, err := marshalBodyJSON(obj)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// SanitizeOutboundIdentityBody 删除 chat body 中的客户端/反代会话与来源字段，
// 并返回可用于本地 prompt cache 派生的会话源。该函数不改 messages 内容，只处理
// 顶层身份字段和顶层 metadata；上游业务字段（model/messages/tools/...）保持不动。
func SanitizeOutboundIdentityBody(body []byte, conversationID string) ([]byte, string, error) {
	if len(body) == 0 {
		return body, strings.TrimSpace(conversationID), nil
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, "", err
	}
	if obj == nil {
		return nil, "", fmt.Errorf("chat body is not a JSON object")
	}

	source := strings.TrimSpace(conversationID)
	if meta, ok := obj["metadata"].(map[string]any); ok {
		if v := strField(meta, "conversation_id"); v != "" {
			source = v
		} else if v := strField(meta, "conversationId"); v != "" {
			source = v
		}
	}
	if v := strField(obj, "conversation_id"); v != "" {
		source = v
	} else if v := strField(obj, "conversationId"); v != "" {
		source = v
	} else if v := strField(obj, "prompt_cache_key"); v != "" {
		source = v
	}

	for _, k := range []string{
		"conversation_id", "conversationId", "prompt_cache_key",
		"user", "user_id", "userId", "session_id", "sessionId",
		"trace_id", "traceId", "request_id", "requestId",
		"client_ip", "clientIp", "remote_addr", "remoteAddr",
		"forwarded_for", "x_forwarded_for",
		"headers", "http_headers", "request_headers",
	} {
		delete(obj, k)
	}
	// OpenAI metadata 不是上游业务必需字段；整段删除可避免未知客户端键继续夹带
	// 反代 host、trace 或用户标识。需要透传的业务字段都属于顶层协议字段。
	delete(obj, "metadata")

	out, err := marshalBodyJSON(obj)
	if err != nil {
		return nil, "", err
	}
	return out, source, nil
}

// buildCacheKey 生成 `wb2a-<uid8>-<convHex>` 格式的稳定 cache key。
//
// uid8 提供账号隔离段；convHex = sha256(uid + conversationID)[:16] 的 hex 提供会话段
// （同账号同会话稳定、不同会话不同）。会话源为空时 convHex 仍由 uid 单独哈希，
// 保证跨账号绝不碰撞但同一空会话不复用（空会话 = 新会话语义）。
func buildCacheKey(uid, conversation string) string {
	uid8 := uid
	if len(uid8) > 8 {
		uid8 = uid8[:8]
	}
	if uid8 == "" {
		uid8 = "-"
	}
	sum := sha256.Sum256([]byte(uid + "|" + conversation))
	convHex := hex.EncodeToString(sum[:16])
	return "wb2a-" + uid8 + "-" + convHex
}

// strField 从 map 取 string 字段，非 string 或空串返回 ""。
func strField(obj map[string]any, key string) string {
	v, ok := obj[key].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(v)
}
