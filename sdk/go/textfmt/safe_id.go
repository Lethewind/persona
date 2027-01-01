package textfmt

import (
	"strings"
	"unicode"
)

func unsafeInID(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !strings.ContainsRune("._@+-", r)
}

// SafeID turns a source id into a directory name.
func SafeID(s string) string {
	if i := strings.IndexFunc(s, unsafeInID); i >= 0 {
		var b strings.Builder
		b.Grow(len(s))
		b.WriteString(s[:i])
		inRun := false
		for _, r := range s[i:] {
			if !unsafeInID(r) {
				b.WriteRune(r)
				inRun = false
			} else if !inRun {
				b.WriteByte('_')
				inRun = true
			}
		}
		s = b.String()
	}
	s = strings.Trim(s, "._")
	if len(s) > 120 {
		// Cut back to a whole character: a name that is not valid UTF-8 cannot be created on macOS.
		s = strings.ToValidUTF8(s[:120], "")
		s = strings.TrimRight(s, "._")
	}
	return s
}
