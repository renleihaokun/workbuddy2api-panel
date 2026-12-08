package apikeys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreCreateVerifyListUpdateDeleteAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-keys.json")
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	s := NewStore(path)
	if s.HasAny() {
		t.Fatal("empty store should have HasAny()=false")
	}

	v1, secret1, err := s.Create("Codex CLI", "主力开发机", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret1, "wb-") || len(secret1) < 40 {
		t.Fatalf("unexpected generated secret=%q", secret1)
	}
	if v1.ID == "" || v1.Prefix == "" || strings.Contains(v1.Prefix, secret1) {
		t.Fatalf("bad masked view: %+v", v1)
	}

	v2, secret2, err := s.Create("DSH", "", "custom-secret-key-123456", now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if secret2 != "custom-secret-key-123456" {
		t.Fatalf("custom secret mismatch: %q", secret2)
	}

	// 重复密钥拒绝。
	if _, _, err := s.Create("Dup", "", secret2, now); err == nil {
		t.Fatal("duplicate secret should fail")
	}
	// 短自定义密钥拒绝。
	if _, _, err := s.Create("TooShort", "", "short", now); err == nil {
		t.Fatal("too-short secret should fail")
	}

	// 磁盘上不能存在明文密钥。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret1) || strings.Contains(string(raw), secret2) {
		t.Fatal("api-keys.json must never store plaintext secrets")
	}

	// 验证验签与计数。
	vk, ok := s.VerifySecret(secret1, now.Add(2*time.Minute))
	if !ok || vk.ID != v1.ID || vk.Name != "Codex CLI" {
		t.Fatalf("verify secret1 got %+v ok=%v", vk, ok)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}

	// 禁用 v1 后不能通过，但 HasAny() 仍为 true。
	disabled := false
	newName := "Codex-Renamed"
	if _, err := s.Update(v1.ID, UpdatePatch{Name: &newName, Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.VerifySecret(secret1, now.Add(3*time.Minute)); ok {
		t.Fatal("disabled key must not verify")
	}
	if !s.HasAny() {
		t.Fatal("HasAny must remain true even when all keys disabled")
	}
	if tot, en := s.Counts(); tot != 2 || en != 1 {
		t.Fatalf("counts=(%d,%d) want (2,1)", tot, en)
	}

	// 重启后恢复。
	s2 := NewStore(path)
	list := s2.List()
	if len(list) != 2 {
		t.Fatalf("reloaded len=%d want 2", len(list))
	}
	if list[0].ID != v1.ID || list[0].Name != "Codex-Renamed" || list[0].Enabled || list[0].RequestCount != 1 {
		t.Fatalf("reloaded item0=%+v", list[0])
	}
	if _, ok := s2.VerifySecret(secret2, now.Add(4*time.Minute)); !ok {
		t.Fatal("reloaded active key should verify")
	}

	// 删除 v2。
	if err := s2.Delete(v2.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s2.VerifySecret(secret2, now.Add(5*time.Minute)); ok {
		t.Fatal("deleted key must not verify")
	}
	// 全部停用且删除一个后仍 HasAny() == true（只剩禁用的 v1）。
	if !s2.HasAny() {
		t.Fatal("remaining disabled key must still enforce fail-closed")
	}
}

func TestCorruptOrInvalidStoreBlocksWritesAndFailsClosed(t *testing.T) {
	// 1) JSON 损坏
	badJSON := filepath.Join(t.TempDir(), "api-keys.json")
	if err := os.WriteFile(badJSON, []byte(`{bad json`), 0o600); err != nil {
		t.Fatal(err)
	}
	sBad := NewStore(badJSON)
	if !sBad.PersistBlocked() || !sBad.HasAny() {
		t.Fatalf("corrupt store must set PersistBlocked=true and HasAny=true (fail-closed): blocked=%v hasAny=%v", sBad.PersistBlocked(), sBad.HasAny())
	}
	if _, _, err := sBad.Create("x", "", "", time.Now()); err == nil {
		t.Fatal("corrupt store must refuse writes to prevent overwriting original file")
	}

	// 2) keys 非空但全部哈希/ID 无效
	invalidRec := filepath.Join(t.TempDir(), "api-keys.json")
	if err := os.WriteFile(invalidRec, []byte(`{"version":1,"keys":[{"id":"","hash":"bad"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sInv := NewStore(invalidRec)
	if !sInv.PersistBlocked() || !sInv.HasAny() {
		t.Fatalf("all-invalid keys must fail-closed: blocked=%v hasAny=%v", sInv.PersistBlocked(), sInv.HasAny())
	}
}
