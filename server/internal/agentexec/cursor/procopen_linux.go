//go:build linux

package cursor

import "context"

// The display can still use positive writer matches from an incomplete scan.
func findOpenPaths(targets []string, excludePID int) map[string]int {
	found, _ := inspectOpenPaths(context.Background(), "/proc", targets, excludePID)
	return found
}
