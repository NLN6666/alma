package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

const centerPanelWorkspaceFileLimit = 96 << 10 // One server-authorized workspace file response.

func (r centerReader) panelFile(ctx context.Context, ref centerRef, ai bool) (centerResource, error) {
	if ai && ref.Version == "" || ref.Kind == "knowledge" && ref.Path != "" {
		return centerResource{}, errCenterResource
	}
	var knowledge collab.KnowledgeFile
	if ref.Kind == "knowledge" {
		if err := r.panelWalkKnowledge(ctx, ref.Project, ai, func(item collab.KnowledgeFile) bool {
			if item.File.FileID != ref.ID {
				return true
			}
			knowledge = item
			return false
		}); err != nil || knowledge.File.FileID == "" {
			return centerResource{}, errCenterResource
		}
	}
	var data []byte
	var name string
	if ai {
		var chunk struct {
			Name   string        `json:"name"`
			Size   *collab.Int64 `json:"size"`
			Offset *int          `json:"offset"`
			Bytes  []byte        `json:"bytes"`
		}
		if err := r.panelWorkspace(ctx, centerWorkspaceRead{Project: ref.Project, FileID: ref.ID, Op: "file"}, &chunk); err != nil ||
			chunk.Size == nil || chunk.Offset == nil || *chunk.Offset != 0 || *chunk.Size > centerPanelWorkspaceFileLimit || *chunk.Size != collab.Int64(len(chunk.Bytes)) || chunk.Bytes == nil {
			return centerResource{}, errCenterResource
		}
		name, data = chunk.Name, chunk.Bytes
	} else {
		var err error
		name, data, err = r.client.DownloadCenterAttachment(ctx, ref.Project, ref.ID)
		if err != nil {
			return centerResource{}, errCenterResource
		}
	}
	if name == "" || strings.ContainsAny(name, "/\\") || ctx.Err() != nil ||
		ref.Kind == "knowledge" && (knowledge.File.Name != name || knowledge.File.Size != len(data)) {
		return centerResource{}, errCenterResource
	}
	hash := sha256.Sum256(data)
	version := hex.EncodeToString(hash[:])
	if ref.Version != "" && ref.Version != version {
		return centerResource{}, errCenterResource
	}
	ref.Version, ref.Title = version, name
	out := centerResource{Ref: ref, Title: name}
	if ref.Kind == "knowledge" && centerPanelID(knowledge.NodeID) {
		out.Task = knowledge.NodeID
	}
	if ref.Kind == "file" && strings.EqualFold(path.Ext(name), ".zip") {
		return centerPanelZip(ctx, out, data, ai)
	}
	if ref.Path != "" {
		return centerResource{}, errCenterResource
	}
	return centerPanelFileBody(out, data, ai)
}

func centerPanelText(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	for len(data) != 0 {
		r, n := utf8.DecodeRune(data)
		if unicode.IsControl(r) && r != '\t' && r != '\r' && r != '\n' {
			return false
		}
		data = data[n:]
	}
	return true
}

func centerPanelFileBody(out centerResource, data []byte, ai bool) (centerResource, error) {
	if len(data) > centerPanelBodyLimit || !centerPanelText(data) {
		if ai {
			return centerResource{}, errCenterResource
		}
		out.Data = data
	} else {
		out.Body = string(data)
	}
	return out, nil
}

func centerPanelZipPath(value string) bool {
	// Match the Center wire's UTF-16 limits, and bound work on member ancestry.
	if value == "" || len(value) > 3*1024 || !utf8.ValidString(value) ||
		strings.ContainsAny(value, "\\:%") || strings.ContainsFunc(value, unicode.IsControl) {
		return false
	}
	total, depth := 0, 0
	for segment := range strings.SplitSeq(value, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
		units := 0
		for _, ch := range segment {
			units++
			if ch > '\uffff' {
				units++
			}
		}
		if units > 255 {
			return false
		}
		total += units + 1
		depth++
		if total > 1025 || depth > 64 {
			return false
		}
	}
	return true
}

const (
	centerPanelZipMembers = 256
	centerPanelZipBytes   = 50 << 20
)

func centerPanelZipIndex(ctx context.Context, data []byte) (map[string]*zip.File, error) {
	if ctx.Err() != nil {
		return nil, errCenterResource
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(archive.File) == 0 || len(archive.File) > centerPanelZipMembers {
		return nil, errCenterResource
	}
	entries := make(map[string]*zip.File, len(archive.File))
	var expanded uint64
	for _, file := range archive.File {
		name := strings.TrimSuffix(file.Name, "/")
		if ctx.Err() != nil || !centerPanelZipPath(name) || !(file.Mode().IsRegular() || file.Mode().IsDir()) ||
			file.UncompressedSize64 > centerPanelZipBytes-expanded || file.Mode().IsDir() && file.UncompressedSize64 != 0 {
			return nil, errCenterResource
		}
		if _, exists := entries[name]; exists {
			return nil, errCenterResource
		}
		entries[name] = file
		expanded += file.UncompressedSize64
	}
	for name := range entries {
		if ctx.Err() != nil {
			return nil, errCenterResource
		}
		for i := range len(name) {
			if name[i] == '/' {
				if f := entries[name[:i]]; f != nil && !f.Mode().IsDir() {
					return nil, errCenterResource
				}
			}
		}
	}
	return entries, nil
}

func centerPanelZip(ctx context.Context, out centerResource, data []byte, ai bool) (centerResource, error) {
	selection := out.Ref.Path
	if selection != "" && !centerPanelZipPath(selection) {
		return centerResource{}, errCenterResource
	}
	entries, err := centerPanelZipIndex(ctx, data)
	if err != nil {
		if ctx.Err() != nil || ai || selection != "" {
			return centerResource{}, errCenterResource
		}
		out.Data = data // Ordinary ZIP outside the folder-reader format: download only.
		return out, nil
	}
	if selection != "" {
		out.Title = path.Base(selection)
		if file := entries[selection]; file != nil && file.Mode().IsRegular() {
			out.Ref.Title = out.Title
			limit := centerPanelZipBytes
			if ai {
				limit = centerPanelBodyLimit
			}
			content, err := centerPanelZipEntry(ctx, file, limit)
			if err != nil {
				return centerResource{}, errCenterResource
			}
			return centerPanelFileBody(out, content, ai)
		}
		out.Title += "/"
		out.Ref.Title = out.Title
	}

	prefix := selection
	if prefix != "" {
		prefix += "/"
	}
	var names []string
	for name := range entries {
		if ctx.Err() != nil {
			return centerResource{}, errCenterResource
		}
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	if len(names) == 0 && entries[selection] == nil {
		return centerResource{}, errCenterResource
	}
	slices.Sort(names)
	if ai {
		var text strings.Builder
		for _, name := range names {
			if entries[name].Mode().IsDir() {
				continue
			}
			remaining := centerPanelBodyLimit - text.Len() - len(name) - 2
			content, err := centerPanelZipEntry(ctx, entries[name], remaining)
			if err != nil || !centerPanelText(content) {
				return centerResource{}, errCenterResource
			}
			text.WriteString(name)
			text.WriteByte('\n')
			text.Write(content)
			text.WriteByte('\n')
		}
		out.Body = text.String()
		return out, nil
	}
	seen := make(map[string]struct{})
	var body centerPanelBody
	for _, name := range names {
		base, _, nested := strings.Cut(strings.TrimPrefix(name, prefix), "/")
		if _, duplicate := seen[base]; duplicate {
			continue
		}
		seen[base] = struct{}{}
		child := out.Ref
		child.Path, child.Title = prefix+base, base
		if nested || entries[name].Mode().IsDir() {
			child.Title += "/"
		}
		out.Children = append(out.Children, child)
		body.line(child.Title)
	}
	if selection == "" {
		out.Data = data
	}
	out.Body = body.String()
	return out, nil
}

func centerPanelZipEntry(ctx context.Context, file *zip.File, limit int) ([]byte, error) {
	if ctx.Err() != nil || limit < 0 || file.UncompressedSize64 > uint64(limit) {
		return nil, errCenterResource
	}
	stream, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	data, err := io.ReadAll(io.LimitReader(stream, int64(limit)+1))
	if err != nil || ctx.Err() != nil || uint64(len(data)) != file.UncompressedSize64 {
		return nil, errCenterResource
	}
	return data, nil
}
