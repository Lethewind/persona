//go:build !darwin

package larkgate

import "os"

// Dataless reports whether a file is a dataless placeholder. Only macOS marks
// such placeholders; everywhere else the answer is false.
func Dataless(os.FileInfo) bool { return false }
