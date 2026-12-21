package local

import (
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// copyPlainExt matches a short plain extension (same rule as the node upload
// name splitter it was extracted from).
var copyPlainExt = lazyre.New(`^\.[\p{L}\p{N}]{1,12}$`)

var copyCompoundExts = []string{".tar.gz", ".tar.bz2", ".tar.xz", ".tar.zst"}

// copySplitName splits off the extension and shortens the stem so the full name
// stays well under 255 bytes. Behavior is identical to the node splitName.
func copySplitName(name string) (stem, ext string) {
	lower := strings.ToLower(name)
	for _, c := range copyCompoundExts {
		if strings.HasSuffix(lower, c) && len(name) > len(c) {
			stem, ext = name[:len(name)-len(c)], name[len(name)-len(c):]
		}
	}
	if ext == "" {
		ext = filepath.Ext(name)
		stem = strings.TrimSuffix(name, ext)
		if stem == "" || !copyPlainExt.MatchString(ext) {
			stem, ext = name, ""
		}
	}
	const maxStem = 180
	for len(stem) > maxStem {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	return stem, ext
}
