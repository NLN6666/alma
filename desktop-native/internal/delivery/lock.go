package delivery

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
)

// WorkerLockPath returns a deterministic lock path for the worker process.
// Intentionally distinct from server-go's "delivery-host-*.lock" so parent
// supervisor and child worker both enforce single-instance independently.
func WorkerLockPath(lockDir, userRef, profileRef string) string {
	sum := sha256.Sum256([]byte(userRef + "\x00" + profileRef))
	return filepath.Join(lockDir, "delivery-worker-"+hex.EncodeToString(sum[:12])+".lock")
}
