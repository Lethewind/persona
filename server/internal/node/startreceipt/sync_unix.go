//go:build unix

package startreceipt

import "os"

// syncDir makes the entries just created or removed in path durable.
func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
