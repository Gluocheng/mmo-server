//go:build !windows

package main

import (
	"os"
	"syscall"
)

// tryLock 只支持具备本机文件互斥语义的作业卷。
func tryLock(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }
