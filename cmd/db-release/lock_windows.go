package main

import (
	"golang.org/x/sys/windows"
	"os"
)

// tryLock 保留句柄直到本次命令退出，进程崩溃由系统释放，跨命令的占用另由日志保存。
func tryLock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}
