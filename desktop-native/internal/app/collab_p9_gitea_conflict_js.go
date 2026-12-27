//go:build js

package app

import (
	"context"
	"errors"
	"strings"
)

func hasConflictMarkers(content string) bool {
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "<<<<<<<") || strings.HasPrefix(line, ">>>>>>>") || line == "=======" {
			return true
		}
	}
	return false
}

func listWorktreeConflictFiles(_ context.Context, _ string) ([]string, error) {
	return nil, errors.New("浏览器端不支持操作本地 Git 工作树")
}

func readWorktreeConflictFile(_, _ string) (string, error) {
	return "", errors.New("浏览器端不支持读取本地 Git 工作树")
}

func saveAndStageWorktreeConflictFile(_ context.Context, _, _, _ string) error {
	return errors.New("浏览器端不支持写入本地 Git 工作树")
}

func applyWorktreeConflictSide(_ context.Context, _, _, _ string) (string, error) {
	return "", errors.New("浏览器端不支持操作本地 Git 工作树")
}

func commitWorktreeConflictResolution(_ context.Context, _, _ string) (string, error) {
	return "", errors.New("浏览器端不支持提交本地 Git 工作树")
}

func pushWorktreeConflictResolution(_ context.Context, _, _, _ string) error {
	return errors.New("浏览器端不支持推送本地 Git 工作树")
}
