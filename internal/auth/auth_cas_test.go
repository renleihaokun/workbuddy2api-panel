package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSaveAtomicRefusesStaleSnapshot(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "workbuddy-u1.json")
	seed := []byte(`{"auth":{"accessToken":"at0","refreshToken":"rt0"},"account":{"uid":"u1"},"proxy":"keep"}`)
	if err := os.WriteFile(fp, seed, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := Parse(seed)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Parse(seed)
	if err != nil {
		t.Fatal(err)
	}
	a.FilePath, b.FilePath = fp, fp

	a.AccessToken, a.RefreshToken = "at1", "rt1"
	if err := a.SaveAtomic(); err != nil {
		t.Fatalf("first save: %v", err)
	}

	b.AccessToken, b.RefreshToken = "at2", "rt2"
	if err := b.SaveAtomic(); !errors.Is(err, ErrAuthFileChanged) {
		t.Fatalf("stale save err=%v, want ErrAuthFileChanged", err)
	}
	raw, err := os.ReadFile(fp)
	if err != nil {
		t.Fatal(err)
	}
	disk, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if disk.RefreshToken != "rt1" {
		t.Fatalf("stale writer overwrote new RT: %q", disk.RefreshToken)
	}
}

func TestRecoverPendingAppliesMatchingJournal(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "workbuddy-u3.json")
	seed := []byte(`{"auth":{"accessToken":"old","refreshToken":"old-rt"},"account":{"uid":"u3"}}`)
	if err := os.WriteFile(fp, seed, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(seed)
	doc := map[string]any{"auth": map[string]any{"accessToken": "new", "refreshToken": "new-rt"}, "account": map[string]any{"uid": "u3"}}
	raw, _ := json.Marshal(authPending{BaseHash: hex.EncodeToString(sum[:]), Doc: doc})
	if err := os.WriteFile(fp+authPendingSuffix, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RecoverPending(fp); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(fp)
	if !strings.Contains(string(got), `"new-rt"`) {
		t.Fatalf("pending journal not applied: %s", got)
	}
	if _, err := os.Stat(fp + authPendingSuffix); !os.IsNotExist(err) {
		t.Fatalf("pending journal not removed: %v", err)
	}
}

func TestRecoverPendingDiscardsStaleJournal(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "workbuddy-u4.json")
	current := []byte(`{"auth":{"accessToken":"current","refreshToken":"current-rt"},"account":{"uid":"u4"}}`)
	if err := os.WriteFile(fp, current, 0o600); err != nil {
		t.Fatal(err)
	}
	doc := map[string]any{"auth": map[string]any{"accessToken": "stale", "refreshToken": "stale-rt"}, "account": map[string]any{"uid": "u4"}}
	raw, _ := json.Marshal(authPending{BaseHash: hex.EncodeToString(make([]byte, 32)), Doc: doc})
	if err := os.WriteFile(fp+authPendingSuffix, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RecoverPending(fp); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(fp)
	if string(got) != string(current) {
		t.Fatalf("stale journal overwrote current auth: %s", got)
	}
}

func TestRecoverPendingClearsStaleCrashLock(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "workbuddy-u5.json")
	seed := []byte(`{"auth":{"accessToken":"old","refreshToken":"old-rt"},"account":{"uid":"u5"}}`)
	if err := os.WriteFile(fp, seed, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(seed)
	doc := map[string]any{"auth": map[string]any{"accessToken": "new", "refreshToken": "new-rt"}, "account": map[string]any{"uid": "u5"}}
	raw, _ := json.Marshal(authPending{BaseHash: hex.EncodeToString(sum[:]), Doc: doc})
	if err := os.WriteFile(fp+authPendingSuffix, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	lockPath := fp + ".lock"
	if err := os.WriteFile(lockPath, []byte("crashed-owner"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-authLockStale - time.Second)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	if err := RecoverPending(fp); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(fp)
	if !strings.Contains(string(got), `"new-rt"`) {
		t.Fatalf("pending journal not applied after stale lock cleanup: %s", got)
	}
}

func TestRecoverPendingMergesRTAfterMetadataOnlyWrite(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "workbuddy-u6.json")
	seed := []byte(`{"auth":{"accessToken":"old","refreshToken":"old-rt"},"account":{"uid":"u6","nickname":"old-name"}}`)
	if err := os.WriteFile(fp, seed, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(seed)
	doc := map[string]any{"auth": map[string]any{"accessToken": "new", "refreshToken": "new-rt"}, "account": map[string]any{"uid": "u6", "nickname": "old-name"}}
	raw, _ := json.Marshal(authPending{BaseHash: hex.EncodeToString(sum[:]), BaseRefreshToken: "old-rt", Doc: doc})
	if err := os.WriteFile(fp+authPendingSuffix, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// 另一个进程只改 metadata，RT 仍是 journal 的旧票。
	metadataWrite := []byte(`{"auth":{"accessToken":"old","refreshToken":"old-rt"},"account":{"uid":"u6","nickname":"new-name"},"proxy":"keep-me"}`)
	if err := os.WriteFile(fp, metadataWrite, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RecoverPending(fp); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(fp)
	disk, err := Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	if disk.RefreshToken != "new-rt" {
		t.Fatalf("new RT lost after metadata-only write: %q", disk.RefreshToken)
	}
	if !strings.Contains(string(got), `"new-name"`) || !strings.Contains(string(got), `"proxy": "keep-me"`) {
		t.Fatalf("metadata-only write was overwritten: %s", got)
	}
}

func TestSaveAtomicMergedRefusesConcurrentRTChange(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "workbuddy-u7.json")
	seed := []byte(`{"auth":{"accessToken":"at-old","refreshToken":"rt-old"},"account":{"uid":"u7"}}`)
	if err := os.WriteFile(fp, seed, 0o600); err != nil {
		t.Fatal(err)
	}
	a := &Auth{UID: "u7", AccessToken: "at-login", RefreshToken: "rt-login", FilePath: fp}
	a.SetExpectedDiskRefreshToken("rt-old")
	concurrent := []byte(`{"auth":{"accessToken":"at-refresh","refreshToken":"rt-refresh"},"account":{"uid":"u7"}}`)
	if err := os.WriteFile(fp, concurrent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveAtomicMerged(); !errors.Is(err, ErrAuthFileChanged) {
		t.Fatalf("err=%v, want ErrAuthFileChanged", err)
	}
	got, _ := os.ReadFile(fp)
	if !strings.Contains(string(got), `"rt-refresh"`) {
		t.Fatalf("concurrent refresh RT was overwritten: %s", got)
	}
}

func TestSaveAtomicMergedRequiresExistingFileAndClearsGuard(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "workbuddy-u9.json")
	seed := []byte(`{"auth":{"accessToken":"at-old","refreshToken":"rt-old"},"account":{"uid":"u9"}}`)
	if err := os.WriteFile(fp, seed, 0o600); err != nil {
		t.Fatal(err)
	}
	a := &Auth{UID: "u9", AccessToken: "at-login", RefreshToken: "rt-login", FilePath: fp}
	a.SetExpectedDiskRefreshToken("rt-old")
	a.SetRequireExistingFile(true)
	if err := a.SaveAtomicMerged(); err != nil {
		t.Fatalf("first save: %v", err)
	}
	// 登录保存成功后，后续 refresh 不应再被 expected 旧票拦住。
	a.AccessToken, a.RefreshToken = "at-refresh", "rt-refresh"
	if err := a.SaveAtomic(); err != nil {
		t.Fatalf("post-login refresh save: %v", err)
	}

	missing := &Auth{UID: "u10", AccessToken: "at", RefreshToken: "rt", FilePath: filepath.Join(dir, "workbuddy-u10.json")}
	missing.SetRequireExistingFile(true)
	if err := missing.SaveAtomicMerged(); !errors.Is(err, ErrAuthFileChanged) {
		t.Fatalf("missing required file err=%v, want ErrAuthFileChanged", err)
	}
}

func TestFindFilesByUIDUsesParsedUID(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "workbuddy-custom-name.json")
	seed := []byte(`{"auth":{"accessToken":"at","refreshToken":"rt"},"account":{"uid":"u8"}}`)
	if err := os.WriteFile(fp, seed, 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := FindFilesByUID(dir, "u8")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0] != fp {
		t.Fatalf("FindFilesByUID=%v, want [%s]", files, fp)
	}
}

func TestSaveAtomicRefusesRecreateAfterDelete(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "workbuddy-u2.json")
	seed := []byte(`{"auth":{"accessToken":"at","refreshToken":"rt"},"account":{"uid":"u2"}}`)
	if err := os.WriteFile(fp, seed, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := Parse(seed)
	if err != nil {
		t.Fatal(err)
	}
	a.FilePath = fp
	if err := os.Remove(fp); err != nil {
		t.Fatal(err)
	}
	a.Nickname = "late-write"
	if err := a.SaveAtomic(); !errors.Is(err, ErrAuthFileChanged) {
		t.Fatalf("deleted-file save err=%v, want ErrAuthFileChanged", err)
	}
	if _, err := os.Stat(fp); !os.IsNotExist(err) {
		t.Fatalf("late save recreated deleted auth file: %v", err)
	}
}
