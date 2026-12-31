//go:build !windows

package app

import "io/fs"

func centerUploadPlatformHidden(fs.FileInfo, bool) bool { return false }
