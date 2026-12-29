package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
)

// This approval covers one immutable offline fixture, not a deployment.
// Pin the decision and both original records, never a caller's pass flag.
const advisorPolicy = "synthetic-u1-v1"
const approvalHash = "3323c57f6ca83f52f9047a3b9f8e17476fe86fbc23e7b41c16407bce9d11202f"
const originalG1Hash = "998d6ed8fe9e799ba2c226167807e8281a778cb818260a77700f79e49f0e8679"

func evidenceDigest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func advisorGate(root string) bool {
	if root == "" || runtime.Version() != "go1.27.3" || runtime.GOOS != "windows" || runtime.GOARCH != "amd64" ||
		os.Getenv("ALMA_MCP_SEARCH") != "local" || os.Getenv("ALMA_MCP_POLICY") != "on" || os.Getenv("ALMA_COLLAB_NATIVE") != "1" ||
		os.Getenv("ALMA_ADVISOR_DELEGATE") != "1" || os.Getenv("ALMA_LOCAL_MODELS_ONLY") != "1" {
		return false
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer dir.Close()
	read := func(name, hash string) []byte {
		b, err := dir.ReadFile(name)
		if err != nil {
			return nil
		}
		b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
		if evidenceDigest(b) != hash {
			return nil
		}
		return b
	}
	var migration struct{ Artifacts map[string]string }
	if json.Unmarshal(read("shared/mcp-g3/dev-migration.json", "83454686c2dec9848c49d31f6d49331eb704b677efe16f87a8de80107c681e4b"), &migration) != nil {
		return false
	}
	var pass struct {
		G1, G2 struct{ SHA256 string }
		Policy string
	}
	if json.Unmarshal(read("shared/mcp-g2/r8-pass.json", approvalHash), &pass) != nil || pass.Policy != advisorPolicy {
		return false
	}
	var record struct {
		Artifacts map[string]string
		Policy    string
	}
	if json.Unmarshal(read("shared/mcp-g2/r8/g2-record.json", pass.G2.SHA256), &record) != nil || record.Policy != pass.Policy ||
		len(record.Artifacts) != 77 || record.Artifacts["shared/mcp-g2/r8-g1/shared/mcp-p0/g1-record.json"] != pass.G1.SHA256 {
		return false
	}
	// R8 contains a separate replay. The parent also depends on the
	// original approval and six files outside the R8 manifest.
	var original struct{ Artifacts map[string]string }
	if json.Unmarshal(read("shared/mcp-p0/g1-pass.json", originalG1Hash), &original) != nil {
		return false
	}
	for name, hash := range original.Artifacts {
		if record.Artifacts[name] != hash && read(name, hash) == nil {
			return false
		}
	}
	for name, hash := range record.Artifacts {
		if replacement, ok := migration.Artifacts[name]; ok {
			hash = replacement
		}
		if read(name, hash) == nil {
			return false
		}
	}
	return true
}
