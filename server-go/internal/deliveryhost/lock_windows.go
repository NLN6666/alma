//go:build windows

package deliveryhost

import (
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

type instanceLock struct {
	handle windows.Handle
	path   string
}

func acquireLock(lockDir, userRef, profileRef string) (*instanceLock, error) {
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		return nil, err
	}
	p := lockPath(lockDir, userRef, profileRef)
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil, err
	}
	namePtr, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		namePtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0, // exclusive share mode: a second process fails immediately
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		if err == windows.ERROR_SHARING_VIOLATION || err == windows.ERROR_LOCK_VIOLATION {
			return nil, ErrSingleInstance
		}
		return nil, fmt.Errorf("deliveryhost: open lock %s: %w", abs, err)
	}
	var ol windows.Overlapped
	if err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol); err != nil {
		_ = windows.CloseHandle(h)
		return nil, ErrSingleInstance
	}
	_ = unsafe.Sizeof(ol)
	return &instanceLock{handle: h, path: abs}, nil
}

func (l *instanceLock) Release() {
	if l == nil || l.handle == 0 || l.handle == windows.InvalidHandle {
		return
	}
	var ol windows.Overlapped
	_ = windows.UnlockFileEx(l.handle, 0, 1, 0, &ol)
	_ = windows.CloseHandle(l.handle)
	l.handle = 0
}
