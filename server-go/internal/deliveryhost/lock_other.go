//go:build !windows

package deliveryhost

import (
	"fmt"
	"os"
	"syscall"
)

type instanceLock struct {
	file *os.File
}

func acquireLock(lockDir, userRef, profileRef string) (*instanceLock, error) {
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		return nil, err
	}
	p := lockPath(lockDir, userRef, profileRef)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("deliveryhost: open lock %s: %w", p, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, ErrSingleInstance
	}
	return &instanceLock{file: f}, nil
}

func (l *instanceLock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}
