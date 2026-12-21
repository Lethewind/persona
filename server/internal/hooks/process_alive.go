package hooks

import "strings"

// ProcessAlive decides whether pid is still the process seen with start. Where
// the start is known it is compared against the platform mark (a reused pid
// with a different program is not alive); otherwise only liveness is read.
//
// The node supplies the two platform reads as narrow callbacks so this package
// stays free of internal/node and OS-specific process code.
func ProcessAlive(pid int, start string, currentMark func(int) string, alive func(int) bool) bool {
	if pid <= 0 {
		return false
	}
	if start != "" {
		if cur := currentMark(pid); cur != "" || strings.HasPrefix(start, "linux:") ||
			strings.HasPrefix(start, "windows:") || strings.HasPrefix(start, "darwin:") {
			return cur == start
		}
	}
	return alive(pid)
}
