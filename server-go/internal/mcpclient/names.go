package mcpclient

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/lazyre"
)

var (
	nonDNS       = lazyre.New(`[^a-z0-9-]+`)
	hyphens      = lazyre.New(`-+`)
	nonToolName  = lazyre.New(`[^a-zA-Z0-9_-]+`)
	underscores  = lazyre.New(`_+`)
	manyNewlines = lazyre.New(`\n{3,}`)
	// DESCRIPTION_DIRECTIVE_REGEX (JS \s is Unicode whitespace).
	safetyDirective = lazyre.New(`(?i)\[alma-output-safety:[\s\x{0B}\x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]*(exact|compact|passthrough)[\s\x{0B}\x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]*\]`)
)

// ToDNSFormat is toDnsFormat.
func ToDNSFormat(name string) string {
	s := nonDNS.ReplaceAllString(strings.ToLower(name), "-")
	s = hyphens.ReplaceAllString(s, "-")
	s = strings.TrimPrefix(s, "-")
	return strings.TrimSuffix(s, "-")
}

// SanitizeToolName is sanitizeMCPToolName.
func SanitizeToolName(name string) string {
	s := nonToolName.ReplaceAllString(name, "_")
	s = underscores.ReplaceAllString(s, "_")
	s = strings.TrimPrefix(s, "_")
	s = strings.TrimSuffix(s, "_")
	if s == "" {
		return "unnamed_tool"
	}
	return s
}

// ToolID is buildMCPToolId.
func ToolID(server, tool string) string {
	return ToDNSFormat(server) + "__" + SanitizeToolName(tool)
}

// CanonicalToolKey returns a lossless, collision-free internal key for an MCP
// tool using the raw server instance ID and raw tool name.
func CanonicalToolKey(server, tool string) string {
	return "mcp\x00" + server + "\x00" + tool
}

// StableAliasSuffix returns a deterministic 6-hex-char suffix for disambiguating
// colliding sanitized server/tool names.
func StableAliasSuffix(server, tool string) string {
	sum := sha256.Sum256([]byte(server + "\x00" + tool))
	return hex.EncodeToString(sum[:3])
}

// UniqueToolIDs assigns deterministic, collision-free API names for the given
// (server, tool) pairs. When no collision exists, the legacy ToolID is kept;
// when two distinct (server, tool) pairs normalize to the same ToolID, each
// colliding entry receives a deterministic "-<hash>" suffix so resolution
// remains unambiguous and reversible.
func UniqueToolIDs(pairs [][2]string) map[string]string {
	type item struct {
		key  string
		base string
		srv  string
		tool string
	}
	items := make([]item, 0, len(pairs))
	counts := make(map[string]int, len(pairs))
	seenKey := make(map[string]bool, len(pairs))
	for _, p := range pairs {
		k := CanonicalToolKey(p[0], p[1])
		if seenKey[k] {
			continue
		}
		seenKey[k] = true
		base := ToolID(p[0], p[1])
		counts[base]++
		items = append(items, item{key: k, base: base, srv: p[0], tool: p[1]})
	}
	out := make(map[string]string, len(items))
	for _, it := range items {
		if counts[it.base] == 1 {
			out[it.key] = it.base
			continue
		}
		out[it.key] = ToDNSFormat(it.srv) + "-" + StableAliasSuffix(it.srv, "") + "__" + SanitizeToolName(it.tool)
	}
	return out
}

// EncodeURIComponent is encodeURIComponent.
func EncodeURIComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

// ToolDescription is resolveMCPToolMetadata(...).description.
func ToolDescription(tool *jsonx.Object, server string) string { return toolDescription(tool, server) }

// toolDescription is resolveMCPToolMetadata(...).description.
func toolDescription(tool *jsonx.Object, server string) string {
	desc, _ := tool.Val("description").(string)
	text := desc
	if m := safetyDirective.FindStringSubmatchIndex(desc); m != nil {
		mode := desc[m[2]:m[3]]
		if mode == "exact" || mode == "compact" || mode == "passthrough" {
			text = desc[:m[0]] + desc[m[1]:]
			text = jsonx.TrimJS(manyNewlines.ReplaceAllString(text, "\n\n"))
		}
	}
	if text != "" {
		return text
	}
	if desc != "" {
		return desc
	}
	return "Tool from MCP server: " + server
}

// SafetyDirective is the mode the description's [alma-output-safety: …]
// directive names, as written ("" for none); extractToolResultSafetyDirective
// keeps it only when parseToolResultSafetyMode accepts it.
func SafetyDirective(desc string) string {
	if m := safetyDirective.FindStringSubmatch(desc); m != nil {
		return m[1]
	}
	return ""
}
