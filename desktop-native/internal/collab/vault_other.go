//go:build !windows

package collab

import (
	"crypto/rand"
	"sync"
)

// SealedSecret obfuscates sensitive session material in memory with a random
// per-secret XOR pad and zeroes all buffers on Wipe.
type SealedSecret struct {
	mu     sync.Mutex
	key    []byte
	cipher []byte
}

func (s *SealedSecret) Set(plain string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wipeLocked()
	if plain == "" {
		return nil
	}
	data := []byte(plain)
	defer clear(data)
	key := make([]byte, len(data))
	if _, err := rand.Read(key); err != nil {
		return err
	}
	cipher := make([]byte, len(data))
	for i := range data {
		cipher[i] = data[i] ^ key[i]
	}
	s.key = key
	s.cipher = cipher
	return nil
}

func (s *SealedSecret) Get() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cipher) == 0 || len(s.key) != len(s.cipher) {
		return "", false
	}
	plain := make([]byte, len(s.cipher))
	for i := range s.cipher {
		plain[i] = s.cipher[i] ^ s.key[i]
	}
	defer clear(plain)
	return string(plain), true
}

func (s *SealedSecret) Has() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.cipher) > 0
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
	return s.Set(val)
}

func (s *SealedSecret) wipeLocked() {
	clear(s.key)
	clear(s.cipher)
	s.key = nil
	s.cipher = nil
}
