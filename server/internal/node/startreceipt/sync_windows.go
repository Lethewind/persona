//go:build windows

package startreceipt

// syncDir is a no-op: Windows cannot open a directory to sync it.
func syncDir(path string) error { return nil }
