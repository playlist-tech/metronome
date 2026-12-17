//go:build unix

package clitest

import (
	"os"
	"syscall"
)

func TryLockShared(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
}

func TryLockExclusive(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func MakeTestFifo(path string) error { return syscall.Mkfifo(path, 0600) }
