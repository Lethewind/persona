//go:build unix

package main

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// readProcessOSMemory returns current RSS and peak RSS (MaxRSS) in bytes using OS facilities
// when /proc/self/status is unavailable (e.g., macOS / darwin).
func readProcessOSMemory() (rssBytes, maxRSSBytes int64) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err == nil && ru.Maxrss > 0 {
		if runtime.GOOS == "darwin" {
			// On macOS, ru_maxrss is reported in bytes.
			maxRSSBytes = ru.Maxrss
		} else {
			// On Linux and other Unix systems, ru_maxrss is reported in KiB.
			maxRSSBytes = ru.Maxrss * 1024
		}
	}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output(); err == nil {
			if kib, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); err == nil && kib > 0 {
				rssBytes = kib * 1024
			}
		}
	}
	return rssBytes, maxRSSBytes
}
