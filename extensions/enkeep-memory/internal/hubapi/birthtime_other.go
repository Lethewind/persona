//go:build !darwin

package hubapi

import (
	"os"
	"time"
)

// birthTime is zero where the system does not say when a file was created: the memory's created time is then left
// empty, matching hubs that omit file creation time.
func birthTime(os.FileInfo) time.Time { return time.Time{} }
