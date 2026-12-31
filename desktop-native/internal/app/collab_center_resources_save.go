package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

// Re-resolve the pinned selection, including a ZIP leaf, and never overwrite an existing download.
func (r centerReader) saveResource(ctx context.Context, x centerRef) (string, error) {
	item, err := r.resolve(ctx, x, false)
	if err != nil {
		return "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return saveCenterFile(ctx, filepath.Join(home, "Downloads", "Alma-Collab"), item)
}
func saveCenterFile(ctx context.Context, dir string, item centerResource) (string, error) {
	if !filepath.IsLocal(item.Title) || strings.ContainsAny(item.Title, "/\\:") || item.Title == "." || item.Data == nil && len(item.Children) > 0 {
		return "", errCenterResource
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path := filepath.Join(dir, item.Title)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	if item.Data != nil {
		_, err = f.Write(item.Data)
	} else {
		_, err = f.WriteString(item.Body)
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}
