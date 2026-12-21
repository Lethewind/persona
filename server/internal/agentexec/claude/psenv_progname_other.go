//go:build !windows

package claude

import "path/filepath"

// psProgramBaseName is the command line's program base name on Unix (the path
// separator is "/"), matching the node package's progName on !windows.
func psProgramBaseName(argv0 string) string { return filepath.Base(argv0) }
