package deliveryhost

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
)

func lockPath(lockDir, userRef, profileRef string) string {
	sum := sha256.Sum256([]byte(userRef + "\x00" + profileRef))
	return filepath.Join(lockDir, "delivery-host-"+hex.EncodeToString(sum[:12])+".lock")
}
