package proto

import (
	"bytes"
	"regexp"
)

// WatchRegexMatch reports whether a compiled watch pattern matches captured
// command output.
//
// CLI output normally ends with a line break: "echo finished" emits
// "finished\n". RE2 without the multiline flag anchors $ to the very end of
// the text, so a whole-line pattern such as ^(finished|failed)$ misses
// "finished\n" even though the command succeeded and printed the expected
// state. Match the raw output first so exact, already-matching semantics are
// unchanged; only when that fails, accept the common line-ending tolerances:
// a stripped run of trailing CR/LF bytes and CRLF/CR normalized to LF (which
// also lets (?m) anchors see every line of CRLF output).
//
// The raw check preserves patterns that deliberately require a newline (for
// example "finished\n"); normalization is only a fallback, never a rewrite of
// the pattern itself.
func WatchRegexMatch(re *regexp.Regexp, output []byte) bool {
	if re == nil {
		return false
	}
	if re.Match(output) {
		return true
	}
	if trimmed := bytes.TrimRight(output, "\r\n"); len(trimmed) != len(output) && re.Match(trimmed) {
		return true
	}
	if normalized := normalizeWatchNewlines(output); !bytes.Equal(normalized, output) {
		if re.Match(normalized) {
			return true
		}
		if trimmed := bytes.TrimRight(normalized, "\n"); len(trimmed) != len(normalized) && re.Match(trimmed) {
			return true
		}
	}
	return false
}

// normalizeWatchNewlines maps CRLF and lone CR line endings to LF. Output
// without any CR is returned unchanged so the common Unix path copies nothing.
func normalizeWatchNewlines(output []byte) []byte {
	if bytes.IndexByte(output, '\r') < 0 {
		return output
	}
	normalized := bytes.ReplaceAll(output, []byte{'\r', '\n'}, []byte{'\n'})
	return bytes.ReplaceAll(normalized, []byte{'\r'}, []byte{'\n'})
}
