//go:build !windows

package codexstart

// CheckCommandLine is a no-op outside Windows: POSIX exec carries argv as a
// native array with no command-line length limit to validate.
func CheckCommandLine([]string) error { return nil }
