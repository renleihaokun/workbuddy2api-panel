package upstream

import (
	"encoding/json"
	"strings"
	"testing"
)

// extractCacheKey 从改写后的 body 里取出 prompt_cache_key 字段值。
func extractCacheKey(t *testing.T, body []byte) string {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	v, _ := obj["prompt_cache_key"].(string)
	return v
}

func injectCacheKey(t *testing.T, body []byte, uid, conversation string) []byte {
	t.Helper()
	out, err := InjectPromptCacheKey(body, uid, conversation)
	if err != nil {
		t.Fatalf("inject cache key: %v", err)
	}
	return out
}

// TestInjectPromptCacheKey_DerivesExisting 入站 body 的 prompt_cache_key 只能
// 作为本地哈希源，不能原值出站。
func TestInjectPromptCacheKey_DerivesExisting(t *testing.T) {
	// Arrange
	uid := "user-abc-123"
	conv := "conv-xyz"
	in := `{"model":"glm-5.2","messages":[],"prompt_cache_key":"client-set-key"}`

	// Act
	out := injectCacheKey(t, []byte(in), uid, conv)

	got := extractCacheKey(t, out)
	if got == "client-set-key" || strings.Contains(string(out), "client-set-key") {
		t.Fatalf("existing prompt_cache_key leaked: %s", out)
	}
	if got == "" || !strings.HasPrefix(got, "wb2a-") {
		t.Fatalf("derived key invalid: got=%q", got)
	}
}

// TestInjectPromptCacheKey_UsesConversationID 覆盖任务用例 2：
// body 无 prompt_cache_key 但有 conversation_id → 用它做会话哈希源。
// 格式 wb2a-<uid8>-<conversationHash>：conversation_id 不逐字出现，而是驱动哈希段
// （同 id 同 key、不同 id 不同 key）。同时仍带 uid8 隔离前缀。
func TestInjectPromptCacheKey_UsesConversationID(t *testing.T) {
	uid := "user-abc-123"
	in := `{"model":"glm-5.2","messages":[],"conversation_id":"conv-42"}`

	out := injectCacheKey(t, []byte(in), uid, "")
	got := extractCacheKey(t, out)
	if !strings.HasPrefix(got, "wb2a-") {
		t.Fatalf("expected wb2a- prefix, got=%q", got)
	}
	if !strings.Contains(got, "user-abc") {
		t.Fatalf("expected uid8 isolation prefix, got=%q", got)
	}
	// 同 conversation_id 两次出站 → 同 key（稳定）。
	out2 := injectCacheKey(t, []byte(in), uid, "")
	if got2 := extractCacheKey(t, out2); got2 != got {
		t.Fatalf("non-deterministic key for same conversation_id: %q vs %q", got, got2)
	}
	// 不同 conversation_id → 不同 key（哈希段区分）。
	inB := `{"model":"glm-5.2","messages":[],"conversation_id":"conv-99"}`
	gotB := extractCacheKey(t, injectCacheKey(t, []byte(inB), uid, ""))
	if gotB == got {
		t.Fatalf("different conversation_id produced same key: %q", got)
	}
}

// TestInjectPromptCacheKey_GeneratesStableKey 覆盖任务用例 3：
// body 两者都无 → 网关生成稳定键，两次同输入同账号得到同 key。
func TestInjectPromptCacheKey_GeneratesStableKey(t *testing.T) {
	uid := "user-abc-123"
	conv := "conv-stable"
	in := `{"model":"glm-5.2","messages":[]}`

	a := injectCacheKey(t, []byte(in), uid, conv)
	b := injectCacheKey(t, []byte(in), uid, conv)
	ka, kb := extractCacheKey(t, a), extractCacheKey(t, b)
	if ka != kb {
		t.Fatalf("non-deterministic key for same input+uid: a=%q b=%q", ka, kb)
	}
}

// TestInjectPromptCacheKey_AccountIsolation 覆盖任务用例 4：
// 不同账号 → key 不同（隔离验证）。
func TestInjectPromptCacheKey_AccountIsolation(t *testing.T) {
	conv := "conv-shared"
	in := `{"model":"glm-5.2","messages":[]}`

	ka := extractCacheKey(t, injectCacheKey(t, []byte(in), "user-aaa-111", conv))
	kb := extractCacheKey(t, injectCacheKey(t, []byte(in), "user-bbb-222", conv))
	if ka == kb {
		t.Fatalf("cross-account key collision: both=%q", ka)
	}
	if !strings.HasPrefix(ka, "wb2a-") || !strings.HasPrefix(kb, "wb2a-") {
		t.Fatalf("keys must carry wb2a- prefix: a=%q b=%q", ka, kb)
	}
}

// TestInjectPromptCacheKey_Format 覆盖任务用例 5：
// cache key 格式校验（含 uid8 前缀）。
func TestInjectPromptCacheKey_Format(t *testing.T) {
	uid := "1234567890abcdef"
	in := `{"model":"glm-5.2","messages":[]}`
	out := injectCacheKey(t, []byte(in), uid, "conv-fmt")
	got := extractCacheKey(t, out)
	if !strings.HasPrefix(got, "wb2a-") {
		t.Fatalf("expected wb2a- prefix, got=%q", got)
	}
	if !strings.Contains(got, "12345678") {
		t.Fatalf("expected uid8 (12345678) in key, got=%q", got)
	}
}

func TestOutboundBodyIdentityFieldsAreNotLeaked(t *testing.T) {
	in := []byte(`{
		"model":"glm-5.2",
		"messages":[{"role":"user","content":"hi"}],
		"conversation_id":"proxy-conv-secret",
		"conversationId":"camel-secret",
		"prompt_cache_key":"client-cache-secret",
		"user":"client-user-secret",
		"trace_id":"edge-trace-secret",
		"client_ip":"203.0.113.9",
		"metadata":{"conversation_id":"metadata-secret","user_id":"metadata-user","edge":"edge.example"}
	}`)
	out, err := InjectPromptCacheKey(in, "uid-a", "meta-conv")
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{
		"proxy-conv-secret", "camel-secret", "client-cache-secret",
		"client-user-secret", "edge-trace-secret", "203.0.113.9",
		"metadata-secret", "metadata-user", "edge.example",
	} {
		if strings.Contains(string(out), secret) {
			t.Fatalf("sensitive field %q leaked in body: %s", secret, out)
		}
	}
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatal(err)
	}
	if _, ok := obj["metadata"]; ok {
		t.Fatalf("metadata should be removed: %v", obj["metadata"])
	}
	if obj["model"] != "glm-5.2" || obj["messages"] == nil || obj["prompt_cache_key"] == "" {
		t.Fatalf("business fields/cache key missing: %v", obj)
	}
}

func TestOutboundDerivedIDsAreAccountIsolated(t *testing.T) {
	in := []byte(`{"model":"m","messages":[],"conversation_id":"same-client-conv"}`)
	a, err := InjectPromptCacheKey(in, "uid-a", "same-client-conv")
	if err != nil {
		t.Fatal(err)
	}
	b, err := InjectPromptCacheKey(in, "uid-b", "same-client-conv")
	if err != nil {
		t.Fatal(err)
	}
	if extractCacheKey(t, a) == extractCacheKey(t, b) {
		t.Fatalf("same client conversation must not produce cross-account cache key")
	}
}

// TestInjectPromptCacheKey_EmptyConversation 覆盖任务用例 3 边界：
// 无 conversation_id 且无会话标识 → 生成键含 uid8 但 conversationHash 段为定值（不复用前缀）。
// 不应报错、不应空串（key 非空）。
func TestInjectPromptCacheKey_EmptyConversation(t *testing.T) {
	uid := "user-abc-123"
	in := `{"model":"glm-5.2","messages":[]}`
	out := injectCacheKey(t, []byte(in), uid, "")
	got := extractCacheKey(t, out)
	if got == "" {
		t.Fatalf("expected non-empty key when no conversation, got empty")
	}
	if !strings.HasPrefix(got, "wb2a-") {
		t.Fatalf("expected wb2a- prefix, got=%q", got)
	}
	if !strings.Contains(got, "user-abc") {
		t.Fatalf("expected uid8 in key, got=%q", got)
	}
}

// TestPrepareBodyOptNoCacheKeyInjection 覆盖任务用例 6：
// PrepareBodyOpt（sanitize=false 的旧入口）行为不变——不注入 cache key。
// 向后兼容：仅传 body 不给 cacheKey 上下文时，不得引入新字段。
func TestPrepareBodyOptNoCacheKeyInjection(t *testing.T) {
	in := `{"model":"glm-5.2","messages":[]}`
	out := PrepareBodyOpt([]byte(in), false)
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, present := obj["prompt_cache_key"]; present {
		t.Fatalf("PrepareBodyOpt must NOT inject prompt_cache_key, but got: %v", obj["prompt_cache_key"])
	}
}
