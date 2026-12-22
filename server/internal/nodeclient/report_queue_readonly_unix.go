//go:build linux || darwin

package nodeclient

import (
	"errors"
	"os"
	"syscall"
)

func reportStorageReadOnly(err error) bool {
	return errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EROFS)
}
