// Package ossandbox restricts a spawned assistant process and its children to
// the engine's required runtime directories and the configured writable roots.
//
//persona:layer application
package ossandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
		return []string{"/usr/bin/sandbox-exec", "-p", seatbeltProfile(roots)}, nil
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

// seatbeltProfile is the macOS write-deny profile allowing writes only beneath roots.
func seatbeltProfile(roots []string) string {
	var profile strings.Builder
	profile.WriteString("(version 1)\n(allow default)\n(deny file-write*)\n(allow file-write-data (literal \"/dev/null\" \"/dev/tty\"))\n")
	seen := make(map[string]struct{}, len(roots)*2)
	for _, root := range roots {
		for _, spelling := range spellings(root) {
			if _, ok := seen[spelling]; ok {
				continue
			}
			seen[spelling] = struct{}{}
			profile.WriteString("(allow file-write* (subpath " + seatbeltString(spelling) + "))\n")
		}
	}
	return profile.String()
}

// spellings returns root and, when an ancestor of root is a symbolic link, the path those links
// resolve to. macOS reaches /tmp and /var through /private, and Seatbelt matches the resolved path,
// so a root named by way of such a link can leave the directory it names refusing writes. Both
// name the same directory, so allowing both grants nothing beyond root. When root itself is a
// link, ends in a dot segment, does not resolve, or resolves to the volume root or a control-byte
// path, only the given spelling is used, so a link in the last component never widens what root
// allows.
func spellings(root string) []string {
	trimmed := strings.TrimRight(root, string(filepath.Separator))
	if trimmed == "" {
		return []string{root}
	}
	if base := filepath.Base(trimmed); base == "." || base == ".." {
		return []string{root}
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil || real == root || real == filepath.VolumeName(real)+string(filepath.Separator) || strings.ContainsAny(real, "\x00\r\n") {
		return []string{root}
	}
	if info, err := os.Lstat(trimmed); err != nil || info.Mode()&os.ModeSymlink != 0 {
		return []string{root}
	}
	return []string{root, real}
}

// seatbeltString writes s as a Seatbelt string literal, escaping only backslash and double quote
// and leaving every other rune as is. strconv.Quote also rewrote some runes as \x.. or \u...., which
// the profile reader is not known to accept. Invalid UTF-8 becomes U+FFFD.
func seatbeltString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\', '"':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return b.String()
}
