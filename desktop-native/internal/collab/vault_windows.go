//go:build windows

package collab

import (
	"crypto/rand"
	"errors"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// SealedSecret keeps sensitive session cookie material encrypted in memory via
// Windows DPAPI (CryptProtectData with CRYPTPROTECT_UI_FORBIDDEN) plus random
// per-secret entropy so plaintext only exists transiently during HTTP signing.
type SealedSecret struct {
	mu      sync.Mutex
	entropy []byte
	blob    []byte
}

func (s *SealedSecret) Set(plain string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wipeLocked()
	if plain == "" {
		return nil
	}
	data := []byte(plain)
	defer zeroBytes(data)

	entropy := make([]byte, 32)
	if _, err := rand.Read(entropy); err != nil {
		return err
	}
	inBlob := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	entBlob := windows.DataBlob{Size: uint32(len(entropy)), Data: &entropy[0]}
	var outBlob windows.DataBlob
	if err := windows.CryptProtectData(&inBlob, nil, &entBlob, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &outBlob); err != nil {
		zeroBytes(entropy)
		return err
	}
	defer func() {
		if outBlob.Data != nil {
			_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.Data)))
		}
	}()
	sealed := make([]byte, outBlob.Size)
	copy(sealed, unsafe.Slice(outBlob.Data, outBlob.Size))
	s.entropy = entropy
	s.blob = sealed
	return nil
}

func (s *SealedSecret) Get() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.blob) == 0 || len(s.entropy) == 0 {
		return "", false
	}
	inBlob := windows.DataBlob{Size: uint32(len(s.blob)), Data: &s.blob[0]}
	entBlob := windows.DataBlob{Size: uint32(len(s.entropy)), Data: &s.entropy[0]}
	var outBlob windows.DataBlob
	if err := windows.CryptUnprotectData(&inBlob, nil, &entBlob, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &outBlob); err != nil {
		return "", false
	}
	defer func() {
		if outBlob.Data != nil {
			slice := unsafe.Slice(outBlob.Data, outBlob.Size)
			zeroBytes(slice)
			_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.Data)))
		}
	}()
	return string(unsafe.Slice(outBlob.Data, outBlob.Size)), true
}

func (s *SealedSecret) Has() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.blob) > 0
}

func (s *SealedSecret) Wipe() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wipeLocked()
}

func (s *SealedSecret) CopyFrom(src *SealedSecret) error {
	val, ok := src.Get()
	if !ok {
		s.Wipe()
		return nil
	}
	if err := s.Set(val); err != nil {
		return errors.New("无法复制本机会话凭据")
	}
	return nil
}

func (s *SealedSecret) wipeLocked() {
	zeroBytes(s.entropy)
	zeroBytes(s.blob)
	s.entropy = nil
	s.blob = nil
}

func zeroBytes(b []byte) {
	clear(b)
}
