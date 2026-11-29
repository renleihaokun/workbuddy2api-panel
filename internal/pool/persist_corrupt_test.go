package pool

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// captureLog 替换全局 logger，返回缓冲；测试结束自动恢复。
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

type fakeStateStore struct {
	data []byte
	ok   bool
}

func (f *fakeStateStore) SaveState([]byte)          {}
func (f *fakeStateStore) LoadState() ([]byte, bool) { return f.data, f.ok }

// 坏 state.json 必须被改名隔离并打日志，不能被随后的 flusher 原地覆盖。
func TestLoadCorruptStateQuarantines(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")
	const bad = `{"accounts":`
	if err := os.WriteFile(fp, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	buf := captureLog(t)
	p := New(fp)
	t.Cleanup(p.Close)

	if _, err := os.Stat(fp); !os.IsNotExist(err) {
		t.Fatalf("坏文件应被改名隔离，Stat err=%v", err)
	}
	matches, err := filepath.Glob(fp + ".corrupt-*")
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("应生成 1 个 .corrupt 文件，得到 %v", matches)
	}
	got, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != bad {
		t.Fatalf("隔离文件内容=%q want %q", got, bad)
	}
	if !strings.Contains(buf.String(), "解析失败") || !strings.Contains(buf.String(), "已隔离") {
		t.Fatalf("隔离应有明确日志，得到 %q", buf.String())
	}
	if _, ok := p.Status("u1"); ok {
		t.Fatal("坏文件不应恢复出账号")
	}
}

// 读错误（不是 ENOENT）也必须停写：目录通常仍可写，放行就会覆盖原文件。
func TestLoadReadErrorBlocksPersist(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")
	if err := os.Mkdir(fp, 0o700); err != nil {
		t.Fatal(err)
	}
	buf := captureLog(t)
	p := New(fp)
	t.Cleanup(p.Close)

	p.mu.RLock()
	blocked := p.persistBlocked
	p.mu.RUnlock()
	if !blocked {
		t.Fatal("读错误后应置 persistBlocked")
	}
	if !strings.Contains(buf.String(), "已停写") {
		t.Fatalf("读错误日志应说明已停写，得到 %q", buf.String())
	}
}

// persistBlocked 后 Flush 不得写盘。
func TestPersistBlockedSkipsFlush(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")
	p := New(fp)
	t.Cleanup(p.Close)

	p.mu.Lock()
	p.persistBlocked = true
	p.dirty.Store(true)
	p.mu.Unlock()

	p.Flush()
	if _, err := os.Stat(fp); !os.IsNotExist(err) {
		t.Fatalf("停写后不应生成 state.json，Stat err=%v", err)
	}
}

// 隔离成功后本地不可用 → RestoreFromSnapshot 应采用 Redis 快照。
func TestQuarantineThenSnapshotRestores(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")
	if err := os.WriteFile(fp, []byte(`{"accounts":`), 0o600); err != nil {
		t.Fatal(err)
	}
	snapRaw, err := json.Marshal(snapshot{
		stateFile: stateFile{Accounts: map[string]stateAccount{"u1": {Credits: 321}}},
		SavedAt:   time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	p := New(fp)
	t.Cleanup(p.Close)
	p.SetStore(&fakeStateStore{data: snapRaw, ok: true})
	p.RestoreFromSnapshot()

	st, ok := p.Status("u1")
	if !ok || st.Credits != 321 {
		t.Fatalf("应从快照恢复 u1 credits=321，得到 ok=%v st=%+v", ok, st)
	}
}

// 正常 state.json 仍按原路径加载，credits 不丢。
func TestLoadValidStateKeepsCredits(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")
	seed := `{"accounts":{"u1":{"credits":123}}}`
	if err := os.WriteFile(fp, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	buf := captureLog(t)
	p := New(fp)
	t.Cleanup(p.Close)

	st, ok := p.Status("u1")
	if !ok {
		t.Fatal("账号未从 state.json 恢复")
	}
	if st.Credits != 123 {
		t.Fatalf("credits=%d want 123", st.Credits)
	}
	if strings.Contains(buf.String(), "解析失败") {
		t.Fatalf("正常文件不应报解析失败: %q", buf.String())
	}
}

// 首次启动（文件不存在）是正常态：不隔离、不打日志。
func TestLoadMissingStateIsSilent(t *testing.T) {
	dir := t.TempDir()
	buf := captureLog(t)
	p := New(filepath.Join(dir, "state.json"))
	t.Cleanup(p.Close)
	got := buf.String()
	if strings.Contains(got, "读取失败") || strings.Contains(got, "解析失败") {
		t.Fatalf("首次启动不应打 state.json 加载日志，得到 %q", got)
	}
}
