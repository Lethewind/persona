//go:build !linux && !darwin

package cursor

import "context"

func agyOpenFiles(context.Context, int) ([]string, bool) { return nil, true }

// No complete native writer inventory is available on this platform.
func cursorStoresQuiet(context.Context, []string) bool { return false }
