package larkgate

import (
	"bytes"
	"os"
	"unicode/utf8"
)

// RemoveLegacyLarkCLIWrapper removes a managed lark-cli wrapper script when it
// carries one of the two historical Persona headers. A non-UTF8 or binary file
// is left untouched. It is the pure file-shape rule the node env cleanup uses.
func RemoveLegacyLarkCLIWrapper(path string) {
	b, err := os.ReadFile(path)
	if err != nil || bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
		return
	}
	for line := range bytes.Lines(b) {
		if bytes.HasPrefix(line, []byte("# lark-cli as manager.json")) ||
			bytes.HasPrefix(line, []byte("# lark-cli runtime approval; not a credential sandbox.")) {
			_ = os.Remove(path)
			return
		}
	}
}
