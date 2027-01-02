//go:build windows

package delivery

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// InstanceLock binds an OS-level exclusive lock to the worker process lifetime.
type InstanceLock struct {
	handle windows.Handle
	path   string
}

// AcquireWorkerLock acquires a non-blocking exclusive lock for (userRef, profileRef).
func AcquireWorkerLock(lockDir, userRef, profileRef string) (*InstanceLock, error) {
	if lockDir == "" {
		return nil, fmt.Errorf("%w: empty lockDir", ErrSingleInstance)
	}
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		return nil, fmt.Errorf("%w: mkdir: %v", ErrSingleInstance, err)
	}
	path := WorkerLockPath(lockDir, userRef, profileRef)
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, fmt.Errorf("%w: path: %v", ErrSingleInstance, err)
	}
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0, // exclusive sharing prevents any second worker opening the lock
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSingleInstance, err)
	}
	var ol windows.Overlapped
	if err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol); err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("%w: %v", ErrSingleInstance, err)
	}
	return &InstanceLock{handle: h, path: filepath.Clean(path)}, nil
}

// Release unlocks and closes the lock handle.
func (l *InstanceLock) Release() {
	if l == nil || l.handle == 0 {
		return
	}
	var ol windows.Overlapped
	_ = windows.UnlockFileEx(l.handle, 0, 1, 0, &ol)
	_ = windows.CloseHandle(l.handle)
	l.handle = 0
}
