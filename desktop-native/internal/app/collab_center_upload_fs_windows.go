package app

import (
	"io/fs"
	"syscall"
)

func centerUploadPlatformHidden(info fs.FileInfo, selected bool) bool {
	attrs, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && (attrs.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		(selected && attrs.FileAttributes&(syscall.FILE_ATTRIBUTE_HIDDEN|syscall.FILE_ATTRIBUTE_SYSTEM) != 0))
}
