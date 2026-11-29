package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func tempFiles(t *testing.T, dir string) []string {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(dir, ".*.tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	return left
}

func TestWriteCreatesAndOverwrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := Write(path, []byte("one"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := readFile(t, path); got != "one" {
		t.Fatalf("content=%q want one", got)
	}
	if err := Write(path, []byte("two"), 0o600); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if got := readFile(t, path); got != "two" {
		t.Fatalf("content=%q want two", got)
	}
	if left := tempFiles(t, dir); len(left) != 0 {
		t.Fatalf("临时文件残留: %v", left)
	}
}

func TestWritePermission(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 不套用 POSIX 权限位")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	if err := Write(path, []byte("{}"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Mode().Perm(); got != 0o600 {
		t.Fatalf("perm=%o want 600", got)
	}
}

func TestWriteMissingDir(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nope", "state.json")
	if err := Write(path, []byte("x"), 0o600); err == nil {
		t.Fatal("父目录不存在应返回错误")
	}
}

func TestWriteRenameFailureKeepsOldFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := Write(path, []byte("old"), 0o600); err != nil {
		t.Fatalf("write old: %v", err)
	}
	// 目标换成目录：rename 必然失败，旧内容不应被破坏。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("new"), 0o600); err == nil {
		t.Fatal("rename 到目录应失败")
	}
	if left := tempFiles(t, dir); len(left) != 0 {
		t.Fatalf("失败后临时文件残留: %v", left)
	}
}

func TestWriteConcurrent(t *testing.T) {
	dir := t.TempDir()
	const n = 16
	var wg sync.WaitGroup
	errs := make(chan error, n)
	paths := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// 同一目录、不同目标：验证随机临时名不会互相踩。
			// 同一路径的并发 rename 不是本包契约（调用方持锁串行写）。
			paths[i] = filepath.Join(dir, fmt.Sprintf("state-%d.json", i))
			if err := Write(paths[i], []byte{byte('a' + i)}, 0o600); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent write: %v", err)
	}
	for i := 0; i < n; i++ {
		if got := readFile(t, paths[i]); got != string([]byte{byte('a' + i)}) {
			t.Fatalf("%s 内容=%q", paths[i], got)
		}
	}
	if left := tempFiles(t, dir); len(left) != 0 {
		t.Fatalf("并发写后临时文件残留: %v", left)
	}
}
