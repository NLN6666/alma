// Package collabcaller binds local agent commands to their spawning thread.
package collabcaller

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
)

var key = rand.Text()

func Proof(thread string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(thread))
	return hex.EncodeToString(m.Sum(nil))
}

func Valid(thread, proof string) bool {
	return thread != "" && hmac.Equal([]byte(Proof(thread)), []byte(proof))
}
