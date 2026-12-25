package kb

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSearchOutwardCoverageSwitches(t *testing.T) {
	for _, tc := range []struct{ name, query, padding string }{
		{"snapshot", "amber harbor", ""},
		{"stream", "amber", ""},
		{"overflow", "amber harbor", strings.Repeat("x", (64<<10)+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := NewStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path := store.Path(KindPerson, "sample", "summary.md")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			body := profileViewLabel + " amber harbor opinion\n" +
				"amber harbor fact\nquoted " + profileInferenceLabel + " amber harbor guess\n" + tc.padding
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			// Make the file eligible for reuse without sleeping between requests.
			old := time.Now().Add(-time.Hour)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}

			e := &Engine{Store: store}
			var denied bool
			skipPath := func(rel string) bool { return denied && rel == "people/sample/summary.md" }
			var hide string
			skipLine := func(line string) bool { return strings.Contains(line, hide) }
			for _, step := range []struct {
				reader, hide string
				deny         bool
				want         []string
			}{
				{"owner", "", false, []string{"fact", "opinion", "guess"}},
				{"outward", "", false, []string{"fact"}},
				{"outward", "", true, nil},
				{"outward", "", false, []string{"fact"}},
				{"custom", "opinion", false, []string{"fact", "guess"}},
				{"custom", "guess", false, []string{"fact", "opinion"}},
				{"outward", "", false, []string{"fact"}},
				{"owner", "", false, []string{"fact", "opinion", "guess"}},
			} {
				denied, hide = step.deny, step.hide
				check := func(text string, total int, ids []string, truncated, expanded bool) {
					t.Helper()
					if total != len(step.want) || len(ids) != 0 || truncated || expanded || (text == "") != (total == 0) {
						t.Fatalf("%+v: total=%d ids=%v truncated=%t expanded=%t text=%q", step, total, ids, truncated, expanded, text)
					}
					for _, marker := range []string{"fact", "opinion", "guess"} {
						if strings.Contains(text, marker) != slices.Contains(step.want, marker) {
							t.Fatalf("%+v: wrong visibility for %q in %q", step, marker, text)
						}
					}
				}
				switch step.reader {
				case "outward":
					check(e.SearchOutwardCoverage(tc.query, KindPerson, false, 1, skipPath))
				case "owner":
					check(e.SearchCoverage(tc.query, KindPerson, false, 10, nil))
				case "custom":
					check(e.SearchCoverage(tc.query, KindPerson, false, 10, nil, skipLine))
				default:
					t.Fatal(step.reader)
				}
			}
		})
	}
}
