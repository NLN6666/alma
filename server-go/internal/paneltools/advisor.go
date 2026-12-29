package paneltools

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/yetone/alma/server-go/internal/toolpolicy"
)

func AdvisorEnabled() bool {
	root := os.Getenv("ALMA_G3_ROOT")
	path, err := filepath.Abs(os.Getenv("ALMA_G1_GATE_EVIDENCE"))
	if err != nil || root == "" || os.Getenv("ALMA_ADVISOR_DELEGATE") != "1" || os.Getenv("ALMA_MCP_SEARCH") != "local" || os.Getenv("ALMA_MCP_POLICY") != "on" || path != filepath.Join(root, "shared/mcp-p0/g1-pass.json") || !Enabled() {
		return false
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer dir.Close()
	migrated, err := toolpolicy.MigrationArtifacts(dir)
	if err != nil {
		return false
	}
	read := func(name, hash string) []byte {
		data, err := dir.ReadFile(name)
		data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != hash {
			return nil
		}
		return data
	}
	var pass struct{ G2 struct{ SHA256 string } }
	var record struct{ Artifacts map[string]string }
	if json.Unmarshal(read("shared/mcp-g2/r8-pass.json", "3323c57f6ca83f52f9047a3b9f8e17476fe86fbc23e7b41c16407bce9d11202f"), &pass) != nil || json.Unmarshal(read("shared/mcp-g2/r8/g2-record.json", pass.G2.SHA256), &record) != nil {
		return false
	}
	for file, hash := range record.Artifacts {
		if replacement, ok := migrated[file]; ok {
			hash = replacement
		}
		if read(file, hash) == nil {
			return false
		}
	}
	return true
}
