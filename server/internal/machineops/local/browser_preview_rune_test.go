package local

// Deterministic regression for the W10-1d1 split follow-up (Refs #33387,
// follow-up to #35987). Preview bounds a text read to MaxBytes and, when more
// bytes remain, must drop the UTF-8 rune sliced at the END of the bounded
// prefix. The split accidentally called the leading-rune trim instead, which is
// a no-op at the tail, so a long single-line multibyte file cut mid-rune kept
// dangling continuation bytes and returned invalid UTF-8.
//
// The case is fully deterministic: the cut length is computed from the rune's
// own encoded width and a fixed number of whole runes, so it always lands inside
// a multibyte sequence without any timing or concurrency.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestBrowserPreviewTruncatesTrailingPartialRune(t *testing.T) {
	cases := []struct {
		name     string
		r        string // a single multibyte rune repeated to build the file
		complete int    // whole runes guaranteed before the cut rune
		partial  int    // bytes of the cut rune retained by MaxBytes (1..width-1)
	}{
		{name: "cjk-3-byte-cut-after-first-byte", r: "中", complete: 8, partial: 1},
		{name: "cjk-3-byte-cut-after-second-byte", r: "中", complete: 8, partial: 2},
		{name: "emoji-4-byte-cut-after-first-byte", r: "😀", complete: 6, partial: 1},
		{name: "emoji-4-byte-cut-after-third-byte", r: "😀", complete: 6, partial: 3},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, root, eng := leafSetup(t)

			width := utf8.RuneLen([]rune(tc.r)[0])
			if width < 2 {
				t.Fatalf("test rune must be multibyte, got width %d", width)
			}
			if tc.partial <= 0 || tc.partial >= width {
				t.Fatalf("partial cut %d is not inside a %d-byte rune", tc.partial, width)
			}

			// A long file with no '\n': the only truncation cleanup is the
			// trailing-rune trim, so a missing trim cannot be masked by the
			// last-newline cut.
			const totalRunes = 10000
			payload := strings.Repeat(tc.r, totalRunes)
			target := filepath.Join(root, "multibyte-single-line.txt")
			if err := os.WriteFile(target, []byte(payload), 0o644); err != nil {
				t.Fatal(err)
			}

			// Read exactly `complete` whole runes plus `partial` bytes of the
			// next rune: the boundary splits a multibyte rune.
			maxBytes := tc.complete*width + tc.partial
			prev, err := eng.Preview(proto.MachineFilePreviewRequest{
				Path:     target,
				Root:     root,
				MaxBytes: maxBytes,
			})
			if err != nil {
				t.Fatalf("Preview: %v", err)
			}
			if prev.Binary {
				t.Fatalf("multibyte text preview was classified binary: mime=%q", prev.Mime)
			}
			if !prev.Truncated {
				t.Fatalf("expected Truncated=true for size=%d MaxBytes=%d", len(payload), maxBytes)
			}
			if !utf8.ValidString(prev.Text) {
				t.Fatalf("Preview.Text is not valid UTF-8: % x", []byte(prev.Text))
			}
			if prev.BytesRead != int64(len(prev.Text)) {
				t.Fatalf("BytesRead=%d != len(Text)=%d", prev.BytesRead, len(prev.Text))
			}

			want := strings.Repeat(tc.r, tc.complete)
			if prev.Text != want {
				t.Fatalf("Preview.Text = %q (%d bytes), want intact prefix %q (%d bytes); raw=% x",
					prev.Text, len(prev.Text), want, len(want), []byte(prev.Text))
			}
			if strings.ContainsRune(prev.Text, utf8.RuneError) {
				t.Fatalf("Preview.Text contains a U+FFFD replacement rune: %q", prev.Text)
			}
		})
	}
}
