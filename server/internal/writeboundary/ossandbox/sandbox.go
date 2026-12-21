// Package ossandbox restricts a spawned assistant process and its children to
// the engine's required runtime directories and the configured writable roots.
//
//persona:layer application
package ossandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const Command = "assistant-write-sandbox"

type supportedOverrideEntry struct {
	fn func() bool
}

var supportedOverride atomic.Pointer[supportedOverrideEntry]

// Supported reports whether the host OS supports process write sandboxing.
func Supported() bool {
	return supported(testing.Testing())
}

func supported(inTest bool) bool {
	if inTest {
		if entry := supportedOverride.Load(); entry != nil && entry.fn != nil {
			return entry.fn()
		}
	}
	return supportedOS()
}

// SetSupportedForTest replaces Supported for the duration of a test and returns
// a restore function that reinstates the previous value captured at set time.
// It has no effect outside go test binaries and is not safe for parallel tests.
func SetSupportedForTest(fn func() bool) func() {
	return setSupportedForTest(testing.Testing(), fn)
}

func setSupportedForTest(inTest bool, fn func() bool) func() {
	if !inTest {
		return func() {}
	}
	next := &supportedOverrideEntry{fn: fn}
	prev := supportedOverride.Swap(next)
	var once sync.Once
	return func() {
		once.Do(func() {
			supportedOverride.CompareAndSwap(next, prev)
		})
	}
}

// Prefix returns the argv used before a native engine's executable.
func Prefix(bin string, roots []string) ([]string, error) {
	if len(roots) == 0 {
		return nil, errors.New("assistant write sandbox requires writable directories")
	}
	for _, root := range roots {
		if !filepath.IsAbs(root) || root == filepath.VolumeName(root)+string(filepath.Separator) || strings.ContainsAny(root, "\x00\r\n") {
			return nil, errors.New("invalid assistant write sandbox root")
		}
	}
	switch runtime.GOOS {
	case "darwin":
		var profile strings.Builder
		profile.WriteString("(version 1)\n(allow default)\n(deny file-write*)\n(allow file-write-data (literal \"/dev/null\" \"/dev/tty\"))\n")
		for _, root := range roots {
			profile.WriteString("(allow file-write* (subpath " + strconv.Quote(root) + "))\n")
		}
		return []string{"/usr/bin/sandbox-exec", "-p", profile.String()}, nil
	case "linux":
		if !filepath.IsAbs(bin) {
			return nil, errors.New("assistant write sandbox requires an absolute node binary")
		}
		raw, err := json.Marshal(roots)
		if err != nil {
			return nil, err
		}
		return []string{bin, Command, string(raw), "--"}, nil
	default:
		return nil, fmt.Errorf("assistant write sandbox is unavailable on %s", runtime.GOOS)
	}
}

func Run(args []string) error {
	if len(args) < 3 || args[1] != "--" {
		return errors.New("assistant write sandbox requires roots and an executable")
	}
	var roots []string
	if err := json.Unmarshal([]byte(args[0]), &roots); err != nil || len(roots) == 0 {
		return errors.New("invalid assistant write sandbox directories")
	}
	return replaceWithRestrictedProcess(roots, args[2:])
}
