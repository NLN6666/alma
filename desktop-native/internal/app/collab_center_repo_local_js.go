//go:build js

package app

import "context"

func (r centerReader) repoLocalPath(context.Context, centerRef, string) (string, error) {
	return "", errCenterResource
}
