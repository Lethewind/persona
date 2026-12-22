//go:build windows

package nodeclient

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func reportStorageReadOnly(err error) bool {
	return errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.EROFS) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_WRITE_PROTECT)
}
