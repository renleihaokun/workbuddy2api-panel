package pool

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	if !strings.Contains(buf.String(), "已隔离") {
		t.Fatalf("隔离应有 ERROR 级日志，得到 %q", buf.String())
	}
	if _, ok := p.Status("u1"); ok {
		t.Fatal("坏文件不应恢复出账号")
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
	if got := buf.String(); strings.Contains(got, "state.json") {
		t.Fatalf("首次启动不应打 state.json 日志，得到 %q", got)
	}
}
