//go:build windows

package claude

import "strings"

// psProgramBaseName is the command line's program name on Windows. It splits the
// path itself rather than through path/filepath so Windows paths are handled
// correctly, lower-cases it and strips .exe/.cmd/.bat, matching the node
// package's winProgName: npm installs an Agent as a .cmd shim, and a launcher
// that names the shim leaves its word as argv[0] of the .exe it starts.
func psProgramBaseName(argv0 string) string {
	name := strings.TrimRight(argv0, `\/`)
	if i := strings.LastIndexAny(name, `\/:`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.ToLower(name)
	for _, ext := range [...]string{".exe", ".cmd", ".bat"} {
		if base, ok := strings.CutSuffix(name, ext); ok {
			return base
		}
	}
	return name
}
