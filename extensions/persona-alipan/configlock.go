package main

import (
	"os"
	"path/filepath"
)

// lockConfigDir tightens the aliyunpan config directory and every token-bearing
// file inside it to owner-only permissions. The CLI creates the config with
// 0755/0644 by default; tokens must not be group/world readable.
func lockConfigDir(dir string) error {
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			_ = os.Chmod(p, 0o700)
			continue
		}
		// Config JSON, history and any token/cache files get 0600.
		_ = os.Chmod(p, 0o600)
	}
	return nil
}
