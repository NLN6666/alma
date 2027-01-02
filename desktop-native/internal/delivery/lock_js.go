//go:build js

package delivery

// InstanceLock is unavailable in WASM builds.
type InstanceLock struct{}

// AcquireWorkerLock always rejects in WASM builds.
func AcquireWorkerLock(_, _, _ string) (*InstanceLock, error) {
	return nil, ErrWASMDisabled
}

// Release is a no-op in WASM builds.
func (l *InstanceLock) Release() {}
