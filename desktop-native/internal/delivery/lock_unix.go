//go:build !windows && !js

package delivery

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// InstanceLock binds an OS-level exclusive flock to the worker process lifetime.
type InstanceLock struct {
	file *os.File
	path string
}

// AcquireWorkerLock acquires a non-blocking exclusive flock for (userRef, profileRef).
func AcquireWorkerLock(lockDir, userRef, profileRef string) (*InstanceLock, error) {
	if lockDir == "" {
		return nil, fmt.Errorf("%w: empty lockDir", ErrSingleInstance)
	}
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		return nil, fmt.Errorf("%w: mkdir: %v", ErrSingleInstance, err)
	}
	path := WorkerLockPath(lockDir, userRef, profileRef)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSingleInstance, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("%w: %v", ErrSingleInstance, err)
	}
	return &InstanceLock{file: f, path: filepath.Clean(path)}, nil
}

// Release unlocks and closes the lock file.
func (l *InstanceLock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}
