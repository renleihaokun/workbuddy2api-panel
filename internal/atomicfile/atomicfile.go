// Package atomicfile 提供「临时文件 + fsync + rename + 目录 fsync」的原子写。
//
// 用于落盘内含凭证/账本状态的文件：断电或进程被杀时，要么保留旧文件，要么得到
// 完整新文件，不会留下被截断的半截内容。临时文件名随机，避免并发写互相踩。
//
// 同一路径的并发写不是本包的契约：rename 覆盖在 Windows 上可能瞬时失败；
// 调用方应自行串行化（现有账本都在各自锁内写）。
package atomicfile

import (
	"io/fs"
	"os"
	"path/filepath"
)

// Write 将 data 原子写入 path，文件权限为 perm（通常 0600）。
//
// 步骤：同目录 CreateTemp → Chmod → Write → Sync → Close → Rename → 目录 Sync。
// rename 之前的任一步失败都会清理临时文件并返回错误，旧文件保持不变。
// 目录 Sync 在平台/文件系统不支持时忽略（Windows 常见），不影响写入结果。
func Write(path string, data []byte, perm fs.FileMode) error {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	f, err := os.CreateTemp(dir, "."+base+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() { _ = os.Remove(tmp) }
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		cleanup()
		return err
	}
	syncDir(dir)
	return nil
}

// syncDir 尽力 fsync 目录项（rename 的持久化）。失败不向上抛：
// Windows/部分文件系统不支持目录 fsync，且此时文件内容本身已经落盘。
func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer d.Close()
	_ = d.Sync()
}
