// ids.go 会话头族 ID 的解析与生成（issue #35 后台聚合）。
//
// 官方 CodeBuddy CLI 出站头族（X-Conversation-ID / X-Conversation-Request-ID /
// X-Request-ID / X-B3-*），后台按 X-Conversation-Request-ID（对话轮）聚合请求；
// 本文件提供 conversationId 提取、消息级 32 hex messageID、以及"同一会话键
// 稳定复用"的 conversationRequestID 惰性缓存，供 handler 轮转循环外生成、循环内
// 复用（换号/重试/降级全部同 ID → 后台不再碎片化）。
package session

import (
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/jsonraw"
)

// ResolveConversationID 从请求体提取会话头族的 conversationId（snake/camel 双形态，
// 复用 ExtractKey 的识别顺序：metadata 优先、snake 优先于 camel）。
// 与 ExtractKey 的差异：**只认 conversationId，绝不回落 user_id**——X-Conversation-ID
// 语义是"对话 ID"，user_id 回落会污染后台按对话聚合的判据。
// 缺失返回 ""（不伪造：透传客户端原值优先，客户端没给就不发）。
func ResolveConversationID(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	obj, err := jsonraw.SplitObject(body)
	if err != nil {
		return ""
	}
	return ResolveConversationIDObject(obj)
}

// ResolveConversationIDObject 从已按 jsonraw 切分的顶层对象提取 conversationId（零拷贝）。
func ResolveConversationIDObject(obj map[string]json.RawMessage) string {
	if len(obj) == 0 {
		return ""
	}
	if metaRaw, ok := obj["metadata"]; ok && jsonraw.FirstByte(metaRaw) == '{' {
		if meta, err := jsonraw.SplitObjectTrusted(metaRaw); err == nil {
			if v, ok := jsonraw.UnmarshalString(meta["conversation_id"]); ok && v != "" {
				return v
			}
			if v, ok := jsonraw.UnmarshalString(meta["conversationId"]); ok && v != "" {
				return v
			}
		}
	}
	if v, ok := jsonraw.UnmarshalString(obj["conversation_id"]); ok && v != "" {
		return v
	}
	if v, ok := jsonraw.UnmarshalString(obj["conversationId"]); ok && v != "" {
		return v
	}
	return ""
}

// NewMessageID 生成消息级 ID：32 位 hex（UUID v4 去横线的长度形态），对齐官方
// X-Request-ID / X-Conversation-Message-ID。crypto/rand 失败（理论上不可能）时回落
// math/rand/v2 双 uint64 拼 32 hex——恒 32 hex、恒合法，可安全用作 B3 TraceId。
func NewMessageID() string {
	b := make([]byte, 16)
	if _, err := cryptorand.Read(b); err == nil {
		return hex.EncodeToString(b)
	}
	// 熵源故障的极端兜底：仍保证 32 hex（fallbackID 不 panic、不空串）。
	return fmt.Sprintf("%016x%016x", uint64(rand.Uint64())|1, rand.Uint64())
}

// NewTimeOrderedID 生成会话级 ID：带连字符的 UUIDv7（RFC 9562），36 字符。
//
// 为什么必须是 v7 而不是 32 hex：真机 5.9.3 的 X-Conversation-ID 恒为
// `01a1815d-dacf-75f1-…` 这种时间有序 UUID 形态（前 48 位是毫秒时间戳）。
// 旧实现发 32 位无连字符串，与客户端的会话 id 形态对不上——那是可判别的
// 网关痕迹（同源分叉与本项目各自的抓包结论一致）。
//
// 用途：X-Conversation-ID（客户端未声明会话时）、acp-connection-id。
// 注意**不要**拿它当消息级 ID：消息级仍是 32 hex（见 NewMessageID），
// 真机这两族形态本来就不同。
func NewTimeOrderedID() string {
	b := make([]byte, 16)
	// 前 6 字节：毫秒时间戳（大端）。
	ms := uint64(time.Now().UnixMilli())
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	// 后 10 字节：随机。熵源故障时用 math/rand 兜底（形态仍合法）。
	if _, err := cryptorand.Read(b[6:]); err != nil {
		v1, v2 := rand.Uint64(), rand.Uint64()
		for i := 0; i < 8; i++ {
			b[6+i] = byte(v1 >> (8 * i))
		}
		b[14] = byte(v2)
		b[15] = byte(v2 >> 8)
	}
	b[6] = (b[6] & 0x0f) | 0x70 // 版本位 = 7
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 变体位
	return formatUUID(b)
}

// formatUUID 把 16 字节格式化成 8-4-4-4-12 的带连字符形态。
func formatUUID(b []byte) string {
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// NewSpanID 生成 B3 SpanId：16 位 hex（8 字节随机）。
//
// 为什么不复用 messageID[:16]：真机 span（如 9795d0f16a68bd32）与 trace/request
// 完全无关，是独立随机的。拿 messageID 前缀充数会把 12 hex 的时间前缀一起带
// 出来，两个头之间出现可推导的关联——形态上就是网关自造。
func NewSpanID() string {
	b := make([]byte, 8)
	if _, err := cryptorand.Read(b); err != nil {
		v := rand.Uint64()
		for i := 0; i < 8; i++ {
			b[i] = byte(v >> (8 * i))
		}
	}
	return hex.EncodeToString(b)
}

// deriveSalt 进程启动随机盐：对所有稳定聚合 ID 的纯派生统一加盐，使派生值无法
// 按外部可控的键内容（会话键/轮级键）被预计算；重启换新（重启时旧对话轮/会话已
// 结束，不构成断档）。会话级（RequestIDForKey）与轮级（TurnRequestID）共用同一盐。
var deriveSalt = NewMessageID()

// RequestIDForKey 返回会话键的稳定 conversationRequestID：sha256(盐|键) 前 16 字节
// 的 hex，纯派生（无缓存、无 TTL、内存不随键数增长——此前 sync.Map 惰性缓存随
// 会话键数量无上限增长，纯派生天然有界）。
//   - 同 key：进程内恒派生同值（一次 user send/同会话多轮聚合）；
//   - 异 key：各自独立，互不相同；
//   - 空 key：每次生成新值（无会话则无"会话内稳定"语义——调用方应在请求级
//     捕获复用，handler 在轮转循环外取一次即天然共享）。
//
// 返回值恒为 32 hex（NewMessageID 形态），可直接用作 B3 TraceId（16/32 hex 合法）。
func RequestIDForKey(key string) string {
	if key == "" {
		return NewMessageID()
	}
	sum := sha256.Sum256([]byte(deriveSalt + "|" + key))
	return hex.EncodeToString(sum[:16])
}

// DerivedUUID 把任意入站字符串派生为稳定的 UUIDv7 形态标识。
//
// 用途：上游要求 X-Conversation-ID 是 UUID 形态，但入站值可能来自反代、代理
// trace 或客户端任意字段。直接把原值发给上游会泄露代理链/网关内部标识；这里
// 用进程盐做单向派生，保持“同一入站值 → 同一上游值”，但不泄露原文。
func DerivedUUID(key string) string {
	if key == "" {
		return NewTimeOrderedID()
	}
	sum := sha256.Sum256([]byte(deriveSalt + "|uuid|" + key))
	b := sum[:16]
	b[6] = (b[6] & 0x0f) | 0x70 // UUIDv7 形态（确定性、非真实时间戳）
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 变体位
	return formatUUID(b)
}

// TurnKey 派生「对话轮级」聚合键：body 里**最后一条** role=="user" 消息的
// 「序号 + 文本」。
//
// 为什么需要它：无会话键的客户端（OpenAI 兼容协议——dsh / Codex / Cherry Studio
// 等的请求体里既无 conversationId 也无 metadata 键）会让 ExtractKey 恒返回空串，
// 会话头族的聚合主键便只能逐请求新生成，agent 多轮在上游用量明细里仍是一条请求
// 一条记录。本函数给这类客户端一个**不依赖客户端配合**的轮级键：一次用户发送内的
// 所有上游调用（tool call 多轮 / 换号重试 / 降级重发）body 里最后一条 user 消息
// 恒定 → 同键；用户发下一条消息 → 换键。
//
// 为什么不取第一条 user 消息：首条在整个会话内不变，会把一次会话的所有轮并进
// 同一个聚合键（跨对话轮混并）。取最后一条才对齐官方 X-Conversation-Request-ID
// 的「对话轮」语义。序号一并入键：两次不同轮里内容相同的提问（"继续"）不会被并成
// 一轮。
//
// 无 body / 无 messages / 无 user 消息 / 该消息无文本 → ""（调用方回落请求级随机
// ID，不伪造聚合键）。
func TurnKey(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	obj, err := jsonraw.SplitObject(body)
	if err != nil {
		return ""
	}
	msgsRaw, ok := obj["messages"]
	if !ok || jsonraw.FirstByte(msgsRaw) != '[' {
		return ""
	}
	msgs, err := jsonraw.SplitArrayTrusted(msgsRaw)
	if err != nil {
		return ""
	}
	return TurnKeyMessages(msgs)
}

// TurnKeyMessages 从已按 jsonraw 切分的 messages 切片派生轮级聚合键（倒序仅检最后一条 user）。
func TurnKeyMessages(msgs []json.RawMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if jsonraw.FirstByte(msgs[i]) != '{' {
			continue
		}
		msg, err := jsonraw.SplitObjectTrusted(msgs[i])
		if err != nil {
			continue
		}
		role, ok := jsonraw.UnmarshalString(msg["role"])
		if !ok || role != "user" {
			continue
		}
		sig := contentSignature(msg["content"])
		if sig == "" {
			// 最后一条 user 消息没有可签名内容（空/null/空 parts）→ 本轮不建立聚合键。
			// 不继续往前找：整轮内该消息位置恒定，往前找反而会让键随 step 漂移。
			return ""
		}
		return fmt.Sprintf("u%d:%s", i, sig)
	}
	return ""
}

// contentText 取消息 content 的文本：字符串形态直接返回；数组形态（多模态 parts）
// 拼接各 part 的 text 字段。无文本（纯图片 / null / 未知形态）返回 ""。
func contentText(raw json.RawMessage) string {
	fb := jsonraw.FirstByte(raw)
	if fb == 0 || jsonraw.IsNull(raw) {
		return ""
	}
	switch fb {
	case '"':
		str, ok := jsonraw.UnmarshalString(raw)
		if !ok {
			return ""
		}
		return str
	case '[':
		parts, err := jsonraw.SplitArrayTrusted(raw)
		if err != nil {
			return ""
		}
		var b strings.Builder
		for _, pr := range parts {
			if jsonraw.FirstByte(pr) != '{' {
				continue
			}
			pf, err := jsonraw.SplitObjectTrusted(pr)
			if err != nil {
				continue
			}
			if t, ok := jsonraw.UnmarshalString(pf["text"]); ok {
				b.WriteString(t)
			}
		}
		return b.String()
	}
	return ""
}

// contentSignature 取消息 content 的确定性签名（G1 修复——纯图片轮不再碎片化）：
//   - string 形态：返回文本，与 contentText 结果**完全一致**——纯文本路径键值
//     不变，存量会话的轮键/粘性键零漂移（向后兼容契约）；
//   - 数组形态（多模态 parts）：文本 part（type 为 "" 或 "text"，与 contentText
//     的拼接口径一致）按原文无缝拼接；非文本 part 追加 "[type:摘要]"——摘要取该
//     part 原始字节的 sha256 前 8 hex。data: base64 内联图可能超长，原文入键会
//     放大派生哈希压力（见 TurnKey 头注），只入短摘要；type + 原文摘要天然区分
//     不同内容/数量的非文本 part 集合，无需额外计数占位。
//
// 无可签名内容（空 / null / 空数组 / 纯文本 part 全为空串）返回 ""（不伪造——
// 调用方回落原有的空键语义）。TurnKey 与 firstUserText（粘性兜底）共用本函数，
// 两条链路的图片盲区一并修复。
func contentSignature(raw json.RawMessage) string {
	fb := jsonraw.FirstByte(raw)
	if fb == 0 || jsonraw.IsNull(raw) {
		return ""
	}
	// 字符串形态：纯文本路径签名 == contentText 结果（键值零漂移）。
	if fb == '"' {
		str, ok := jsonraw.UnmarshalString(raw)
		if !ok {
			return ""
		}
		return str
	}
	if fb != '[' {
		return ""
	}
	parts, err := jsonraw.SplitArrayTrusted(raw)
	if err != nil {
		return ""
	}
	var b strings.Builder
	hasNonText := false
	for _, pr := range parts {
		pType, pText, ok := parsePartTypeText(pr)
		if !ok {
			return ""
		}
		if pType == "" || pType == "text" {
			// 文本 part：无缝拼接（与 contentText 完全同口径——全文本 part 的数组
			// 签名 == contentText 结果，存量键零漂移）。
			b.WriteString(pText)
			continue
		}
		// 非文本 part：type + 原文 sha256 前 8 hex（超长 data: URL 只入短摘要）。
		hasNonText = true
		sum := sha256.Sum256(pr)
		fmt.Fprintf(&b, "\n[%s:%s]\n", pType, hex.EncodeToString(sum[:4]))
	}
	out := b.String()
	if !hasNonText {
		return out
	}
	return strings.TrimSpace(out)
}

// parsePartTypeText 从单个 content part 零拷贝提取 type 与 text 字符串字段。
// 与 encoding/json 解码 struct{Type, Text string} 同语义：null 视为空对象，非对象或
// 非字符串 type/text 返回 ok=false，但不拷贝 image_url 等其余巨型字段。
func parsePartTypeText(pr json.RawMessage) (pType, pText string, ok bool) {
	if jsonraw.IsNull(pr) {
		return "", "", true
	}
	if jsonraw.FirstByte(pr) != '{' {
		return "", "", false
	}
	pf, err := jsonraw.SplitObjectTrusted(pr)
	if err != nil {
		return "", "", false
	}
	if rawT, exists := pf["type"]; exists && !jsonraw.IsNull(rawT) {
		s, good := jsonraw.UnmarshalString(rawT)
		if !good {
			return "", "", false
		}
		pType = s
	}
	if rawX, exists := pf["text"]; exists && !jsonraw.IsNull(rawX) {
		s, good := jsonraw.UnmarshalString(rawX)
		if !good {
			return "", "", false
		}
		pText = s
	}
	return pType, pText, true
}

// TurnRequestID 返回轮级键对应的聚合 ID：sha256(盐|键) 前 16 字节的 hex（32 位，
// 与 NewMessageID 同形态，可直接作 B3 TraceId）。
//
// 纯派生，无缓存、无 TTL、不随进程内请求数增长内存 —— 这点与会话级的
// RequestIDForKey 相反：会话键数量有限（与粘性会话同源）可以常驻缓存，而轮级键
// 每个对话轮新增一条，缓存必须有界，派生式天然有界。
// 空键返回新随机值（无轮可聚合时保持原有的「每请求独立」行为）。
func TurnRequestID(turnKey string) string {
	if turnKey == "" {
		return NewMessageID()
	}
	sum := sha256.Sum256([]byte(deriveSalt + "|" + turnKey))
	return hex.EncodeToString(sum[:16])
}
