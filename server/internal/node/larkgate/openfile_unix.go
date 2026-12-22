//go:build !windows

package larkgate

import (
	"os"
	"syscall"
)

func OpenNoBlockInRoot(root *os.Root, path string) (*os.File, error) {
	return root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
}

func OpenKnowledgeFile(root *os.Root, path string) (*os.File, error) {
	return OpenNoBlockInRoot(root, path)
}
