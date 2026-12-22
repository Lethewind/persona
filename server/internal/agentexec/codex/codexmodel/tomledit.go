package codexmodel

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// TopLevel TOML editing for the few Codex settings the app changes inside a
// config.toml it does not own. Only top-level bare `key = value` lines are read
// or written as settings; dotted keys (a.b = ...) are recognized so their
// multi-line values are followed, but are never reported as settings. Every
// table, comment and array stays byte for byte. Multi-line basic and literal
// strings are followed so their contents are never taken for a key or table
// header.

var (
	tomlHeader    = lazyre.New(`^\s*\[\s*[A-Za-z0-9_-]+(?:\s*\.\s*[A-Za-z0-9_-]+)*\s*\]\s*(?:#.*)?$`)
	tomlAnyHeader = lazyre.New(`^\s*\[`)
	// A top-level dotted key (a.b = ...) must match as well: only its key line
	// arms the multi-line continuation skip, so lookalike key/header lines inside
	// its value are never rewritten or treated as a table boundary.
	tomlKV = lazyre.New(`^\s*([A-Za-z0-9_-]+(?:\s*\.\s*[A-Za-z0-9_-]+)*)\s*=\s*(.*)$`)
)

type tomlLine struct {
	header bool // a [table] line
	key    string
	value  string
	inner  bool // continuation of a multi-line string or array
}

// normDotted canonicalizes whitespace around the dots of a dotted key, matching
// the pre-migration node TOML scanner.
func normDotted(k string) string {
	parts := strings.Split(k, ".")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, ".")
}

// scanTopLevel labels each line well enough for top-level reads and writes.
func scanTopLevel(lines []string) []tomlLine {
	out := make([]tomlLine, len(lines))
	closer := ""   // `"""`, `'''` or "]" closing the multi-line value in progress
	arrQuote := "" // `"""` or `'''` when inside a multi-line string within an array
	depth := 0
	for i, l := range lines {
		if closer != "" {
			out[i] = tomlLine{inner: true}
			if closer == "]" {
				var d int
				d, arrQuote = scanArrayLine(l, arrQuote)
				depth += d
				if depth <= 0 {
					closer, arrQuote = "", ""
				}
			} else if closer == `"""` {
				if hasUnescapedTripleQuote(l) {
					closer = ""
				}
			} else if strings.Contains(l, closer) {
				closer = ""
			}
			continue
		}
		if tomlHeader.MatchString(l) || tomlAnyHeader.MatchString(l) {
			out[i] = tomlLine{header: true}
			continue
		}
		m := tomlKV.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		out[i] = tomlLine{key: normDotted(m[1]), value: m[2]}
		v := strings.TrimSpace(m[2])
		switch {
		case strings.HasPrefix(v, `"""`) && !hasUnescapedTripleQuote(v[3:]):
			closer = `"""`
		case strings.HasPrefix(v, `'''`) && !strings.Contains(v[3:], `'''`):
			closer = `'''`
		case strings.HasPrefix(v, "["):
			if d, q := scanArrayLine(v, ""); d > 0 {
				closer, depth, arrQuote = "]", d, q
			}
		}
	}
	return out
}

// hasUnescapedTripleQuote reports whether s contains an unescaped `"""` closing
// delimiter, skipping backslash-escaped bytes such as `\"""`.
func hasUnescapedTripleQuote(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '"' && i+2 < len(s) && s[i+1] == '"' && s[i+2] == '"' {
			return true
		}
	}
	return false
}

// scanArrayLine counts [ minus ] outside strings and comments on one line of a
// TOML array, carrying multi-line string delimiter state (`"""` or `”'`) across
// lines so brackets inside multi-line elements are ignored and a closing `]` on
// the closing triple-quote line ends the array cleanly.
func scanArrayLine(s, mlQuote string) (int, string) {
	d := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case mlQuote != "":
			delim := mlQuote[0]
			if delim == '"' && c == '\\' {
				i++
				continue
			}
			if c == delim {
				run := 1
				for i+run < len(s) && s[i+run] == delim {
					run++
				}
				if run >= 3 {
					// In TOML, 3-5 consecutive quotes close a multi-line string
					// (up to 2 trailing literal quotes plus the 3 closing quotes).
					i += min(run, 5) - 1
					mlQuote = ""
				} else {
					i += run - 1
				}
			}
		case quote != 0:
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			if i+2 < len(s) && s[i+1] == c && s[i+2] == c {
				mlQuote = s[i : i+3]
				i += 2
			} else {
				quote = c
			}
		case c == '#':
			return d, ""
		case c == '[':
			d++
		case c == ']':
			d--
		}
	}
	return d, mlQuote
}

// TomlEntry is one top-level key/value pair whose scalar value is a string or
// bool. Fields stay unexported so the library package adds no exported record;
// the node adapter reads them through accessors when projecting to its legacy
// untyped map.
type TomlEntry struct {
	key   string
	value any
}

// Key is the top-level TOML key.
func (e TomlEntry) Key() string { return e.key }

// Value is the decoded string or bool scalar.
func (e TomlEntry) Value() any { return e.value }

// TomlTopLevelEntries reads the top-level key/value lines (before the first
// table) whose value is a string or bool, in file order.
func TomlTopLevelEntries(text string) []TomlEntry {
	var out []TomlEntry
	for _, l := range scanTopLevel(strings.Split(text, "\n")) {
		if l.header {
			break
		}
		if l.inner || l.key == "" || strings.Contains(l.key, ".") {
			continue
		}
		if v, ok := TomlScalar(l.value); ok {
			out = append(out, TomlEntry{key: l.key, value: v})
		}
	}
	return out
}

// TomlTopLevel is the typed-entry projection for callers that only need the
// decoded scalars; it returns a key/value slice rather than an untyped map so
// the execution payload guard has no map-any edge.
func TomlTopLevel(text string) []TomlEntry { return TomlTopLevelEntries(text) }

// TomlScalar parses a basic or literal string or a bool, with an optional
// trailing comment.
func TomlScalar(raw string) (any, bool) {
	raw = strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(raw, `"`):
		if strings.HasPrefix(raw, `"""`) {
			return nil, false
		}
		var b strings.Builder
		for i := 1; i < len(raw); i++ {
			c := raw[i]
			if c == '\\' && i+1 < len(raw) {
				i++
				switch raw[i] {
				case 'n':
					b.WriteByte('\n')
				case 't':
					b.WriteByte('\t')
				case 'r':
					b.WriteByte('\r')
				default:
					b.WriteByte(raw[i])
				}
				continue
			}
			if c == '"' {
				return b.String(), true
			}
			b.WriteByte(c)
		}
		return nil, false
	case strings.HasPrefix(raw, `'`):
		if strings.HasPrefix(raw, `'''`) {
			return nil, false
		}
		if j := strings.Index(raw[1:], `'`); j >= 0 {
			return raw[1 : 1+j], true
		}
		return nil, false
	}
	word := strings.TrimSpace(strings.SplitN(raw, "#", 2)[0])
	if b, err := strconv.ParseBool(word); err == nil && (word == "true" || word == "false") {
		return b, true
	}
	return nil, false
}

// TomlValue renders a scalar value as TOML.
func TomlValue(v any) string {
	switch x := v.(type) {
	case bool:
		return strconv.FormatBool(x)
	case string:
		r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\r", `\r`)
		return `"` + r.Replace(x) + `"`
	}
	return fmt.Sprint(v)
}

// TomlSet sets (or, with nil / "", removes) one top-level key: its line is
// replaced in place, or a new line goes after the last top-level line, before
// the first table.
func TomlSet(text, key string, value any) string {
	lines := strings.Split(text, "\n")
	scan := scanTopLevel(lines)
	end := len(lines) // first table header
	for i, l := range scan {
		if l.header {
			end = i
			break
		}
	}
	remove := value == nil || value == ""
	for i := 0; i < end; i++ {
		if scan[i].inner || scan[i].key != key {
			continue
		}
		valEnd := i + 1
		for valEnd < len(lines) && scan[valEnd].inner {
			valEnd++
		}
		if remove {
			return strings.Join(append(lines[:i:i], lines[valEnd:]...), "\n")
		}
		out := append(append(append([]string{}, lines[:i]...), key+" = "+TomlValue(value)), lines[valEnd:]...)
		return strings.Join(out, "\n")
	}
	if remove {
		return text
	}
	at := end // after the last non-blank top-level line, so a blank line before the first table stays
	for at > 0 && strings.TrimSpace(lines[at-1]) == "" && !scan[at-1].inner {
		at--
	}
	line := key + " = " + TomlValue(value)
	if text == "" {
		return line + "\n"
	}
	out := append(append(append([]string{}, lines[:at]...), line), lines[at:]...)
	return strings.Join(out, "\n")
}
