//go:build windows

package larkgate

import "os"

func OpenNoBlockInRoot(root *os.Root, path string) (*os.File, error) {
	return root.OpenFile(path, os.O_RDONLY, 0)
}

func OpenKnowledgeFile(root *os.Root, path string) (*os.File, error) {
	return OpenNoBlockInRoot(root, path)
}
