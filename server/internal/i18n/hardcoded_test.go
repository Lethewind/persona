package i18n

import (
	"encoding/json"
	"fmt"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Text the hub writes for people (API errors, statuses, pushes, notify, server-rendered pages) comes from the
// catalogs, not from Chinese written into the code (docs/protocol/i18n.md). This is a ratchet while the strings move: per
// file, the number of string literals with CJK text may only go down (hardcoded-baseline.json; a file at zero leaves
// it), the same as the web's src/i18n/hardcoded-baseline.json. Only a rise fails: a file under its record is noted, and
// lowering the record is tidying anyone can do (docs/operations/testing.md, "Count ratchets"). Comments and tests
// don't count; a line that has to keep its Chinese (it is matched by its original, it goes to a model, it is stored)
// says `i18n-ignore` in a comment on that line or the line above.
const hardcodedBaseline = "hardcoded-baseline.json"

// hardcodedDirs are the packages (with their subpackages) whose text can reach a client, relative to server/.
// Left out on purpose: cmd/ and link/ (command-line output: terminalSources' ratchet), node/ and transcript/ (node-side text the hub rewrites
// by its original, hub/transcripttext/text.go), kb/ (stored knowledge keeps its language), prompts/ (text for models),
// lcuconfirm/ (card labels matched back by their original), office/ (document content).
var hardcodedDirs = []string{
	"internal/ai",
	"internal/assistant",
	"internal/assistantwire",
	"internal/channel",
	"internal/connector",
	"internal/devices",
	"internal/extension",
	"internal/extmgr",
	"internal/botcard",
	"internal/modules/lark",
	"internal/hub",
	"internal/githubwire",
	"internal/mailwire",
	"internal/quota",
	"internal/update",
	"internal/modules/voice",
	"internal/workspaceboard",
	"plugins",
}

// hardcodedSkip are files in those packages that only write for a terminal or must keep the original, with why.
var hardcodedSkip = map[string]string{
	"internal/hub/transcripttext/text.go": "node's original text, matched to rewrite it",
	"internal/extmgr/extension_build.go":  "personad extension build's terminal output",
}

// hardcodedSkipDir: conformance kits are test harnesses that happen to live outside _test.go files.
func hardcodedSkipDir(rel string) bool {
	return filepath.Base(rel) == "conformance" || filepath.Base(rel) == "testdata"
}

var cjk = regexp.MustCompile(`[　-〿぀-ヿ㐀-䶿一-鿿！-｠]`)

type hardcodedHit struct {
	line int
	text string
}

// hardcodedIn lists src's string literals with CJK text, less those marked i18n-ignore.
func hardcodedIn(name string, src []byte) []hardcodedHit {
	fset := token.NewFileSet()
	f := fset.AddFile(name, -1, len(src))
	var s scanner.Scanner
	s.Init(f, src, nil, scanner.ScanComments)
	ignored := map[int]bool{}
	var hits []hardcodedHit
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		switch tok {
		case token.COMMENT:
			if strings.Contains(lit, "i18n-ignore") {
				// The comment's last line covers itself and the next one.
				end := f.Line(pos) + strings.Count(lit, "\n")
				ignored[end], ignored[end+1] = true, true
			}
		case token.STRING:
			decoded, err := strconv.Unquote(lit)
			if err == nil && cjk.MatchString(decoded) {
				text := lit
				if r := []rune(text); len(r) > 60 {
					text = string(r[:60]) + "…"
				}
				hits = append(hits, hardcodedHit{f.Line(pos), text})
			}
		}
	}
	// A trailing // i18n-ignore comes after the literal on its line, so filter once every comment is known.
	return slices.DeleteFunc(hits, func(h hardcodedHit) bool { return ignored[h.line] })
}

func TestHardcodedIn(t *testing.T) {
	src := []byte("package x\n" +
		"var a = \"中文\"\n" +
		"var b = \"中文\" // i18n-ignore: matched\n" +
		"// i18n-ignore: stored\n" +
		"var c = `中文`\n" +
		"var d = \"plain\" // 注释\n" +
		"var e = \"かな\"\n" +
		"var f = \"\\u4e2d\\u6587\"\n" +
		"var g = `plain\n中文`\n" +
		"/* i18n-ignore: original label */\n" +
		"var h = \"中文\"\n")
	got := hardcodedIn("x.go", src)
	var lines []int
	for _, h := range got {
		lines = append(lines, h.line)
	}
	if !slices.Equal(lines, []int{2, 7, 8, 9}) {
		t.Fatalf("hits on lines %v, want [2 7 8 9]", lines)
	}
}

// updateHardcodedBaseline also guards the write path: update mode is not an escape hatch for new literals.
func updateHardcodedBaseline(name string, counts, baseline map[string]int) error {
	for rel, n := range counts {
		if n > baseline[rel] {
			return fmt.Errorf("refusing to raise %s from %d to %d", rel, baseline[rel], n)
		}
	}
	raw, err := json.MarshalIndent(counts, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(name, append(raw, '\n'), 0o644)
}

func TestUpdateHardcodedBaseline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		counts  map[string]int
		blocked bool
	}{
		{"unchanged", map[string]int{"existing.go": 2}, false},
		{"lower", map[string]int{"existing.go": 1}, false},
		{"removed", map[string]int{}, false},
		{"increase", map[string]int{"existing.go": 3}, true},
		{"new file", map[string]int{"existing.go": 2, "new.go": 1}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := filepath.Join(t.TempDir(), "baseline.json")
			original := []byte("{\"existing.go\":2}\n")
			if err := os.WriteFile(name, original, 0o644); err != nil {
				t.Fatal(err)
			}
			err := updateHardcodedBaseline(name, tc.counts, map[string]int{"existing.go": 2})
			if (err != nil) != tc.blocked {
				t.Fatalf("error = %v, blocked = %v", err, tc.blocked)
			}
			raw, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if tc.blocked {
				if string(raw) != string(original) {
					t.Fatal("blocked update changed the file")
				}
				return
			}
			var got map[string]int
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.counts) {
				t.Fatalf("written counts = %v", got)
			}
			for rel, n := range tc.counts {
				if got[rel] != n {
					t.Fatalf("written counts = %v", got)
				}
			}
		})
	}
}

// terminalBaseline is the same ratchet for the command lines (#5520): what they print for people comes from the
// catalogs in i18n.Terminal's language, so their files may only lose hard-coded Chinese too. A line that has to keep it
// (it is matched against another program's output, it goes to a model) says `i18n-ignore` the same way.
const terminalBaseline = "hardcoded-terminal-baseline.json"

// terminalSources are the command lines' code, relative to server/: a directory (with its subpackages) or one file.
// Files hardcodedDirs already count are not listed again.
var terminalSources = []string{
	"cmd",
	"internal/hubcli",
	"internal/managercli",
	"internal/link",
	"internal/extmgr/extension_cli.go",
	"internal/extmgr/extension_model_cli.go",
	"internal/extmgr/extension_devcli.go",
	"internal/extmgr/extension_build.go",
	"internal/hub/admin_cli.go",
	"internal/hub/peer_cli.go",
	"internal/hub/doctor.go",
	"internal/hub/setup.go",
	"internal/hub/setup_config.go",
	"internal/hub/setup_database.go",
	"internal/hub/setup_finish.go",
	"internal/hub/setup_service.go",
	"internal/hub/setup_manager.go",
	"internal/machineops/doctor/doctor.go",
	"internal/node/preflight.go",
	"internal/manager/join.go",
	"internal/manager/run.go",
	"internal/manager/service.go",
	"internal/scriptcli",
	"internal/nodecmd",
}

// hardcodedCounts are the CJK string literals per file under sources (directories or files, relative to server/),
// less tests, test kits and the files skip refuses. A missing or unreadable source is reported with t.Errorf and
// recorded in failed so later sources and the baseline comparison still run.
func hardcodedCounts(t *testing.T, sources []string, skip func(rel string) bool) (map[string]int, map[string][]hardcodedHit, map[string]bool) {
	t.Helper()
	root := filepath.Join("..", "..")
	counts := map[string]int{}
	hits := map[string][]hardcodedHit{}
	failed := map[string]bool{}
	for _, source := range sources {
		err := filepath.WalkDir(filepath.Join(root, source), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if hardcodedSkipDir(rel) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") || skip(rel) {
				return nil
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if h := hardcodedIn(rel, src); len(h) > 0 {
				counts[rel], hits[rel] = len(h), h
			}
			return nil
		})
		if err != nil {
			t.Errorf("%s: %v", source, err)
			failed[source] = true
			continue
		}
	}
	return counts, hits, failed
}

func TestHardcodedChineseBaseline(t *testing.T) {
	counts, hits, _ := hardcodedCounts(t, hardcodedDirs, func(rel string) bool {
		return strings.HasSuffix(rel, "cli.go") || hardcodedSkip[rel] != ""
	})
	for rel := range hardcodedSkip {
		if _, err := os.Stat(filepath.Join("..", "..", rel)); err != nil {
			t.Errorf("hardcodedSkip lists %s, which is gone: drop it", rel)
		}
	}
	checkHardcodedBaseline(t, hardcodedBaseline, counts, hits, "TestHardcodedChineseBaseline",
		"move it into locales/ with i18n.T / i18n.Err (or mark text that must stay with // i18n-ignore: <why>)")
}

func TestHardcodedTerminalBaseline(t *testing.T) {
	counts, hits, failed := hardcodedCounts(t, terminalSources, func(string) bool { return false })
	for _, rel := range terminalSources {
		if failed[rel] {
			continue
		}
		if _, err := os.Stat(filepath.Join("..", "..", rel)); err != nil {
			t.Errorf("terminalSources lists %s, which is gone: drop it", rel)
		}
	}
	checkHardcodedBaseline(t, terminalBaseline, counts, hits, "TestHardcodedTerminalBaseline",
		"move it into locales/ and print it with i18n.T(i18n.Terminal(), …) (or mark text that must stay with // i18n-ignore: <why>)")
}

// checkHardcodedBaseline fails when a file has more literals than the baseline file name records, and notes the files
// that have fewer, which pass; UPDATE_I18N_BASELINE=1 writes the lower record (never higher).
func checkHardcodedBaseline(t *testing.T, name string, counts map[string]int, hits map[string][]hardcodedHit, test, fix string) {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var baseline map[string]int
	if err := json.Unmarshal(raw, &baseline); err != nil {
		t.Fatal(err)
	}
	var grew, stale []string
	for rel, n := range counts {
		if n > baseline[rel] {
			var b strings.Builder
			fmt.Fprintf(&b, "%s: %d (baseline %d)", rel, n, baseline[rel])
			for _, h := range hits[rel] {
				fmt.Fprintf(&b, "\n  %s:%d %s", rel, h.line, h.text)
			}
			grew = append(grew, b.String())
		}
	}
	for rel, n := range baseline {
		if counts[rel] < n {
			stale = append(stale, fmt.Sprintf("%s: %d (baseline %d)", rel, counts[rel], n))
		}
	}
	slices.Sort(grew)
	slices.Sort(stale)
	if len(grew) > 0 {
		t.Errorf("more Chinese written into the code: %s\n%s", fix, strings.Join(grew, "\n"))
		return // Update mode must not bless an increase either.
	}
	if os.Getenv("UPDATE_I18N_BASELINE") != "" {
		if t.Failed() {
			return
		}
		if err := updateHardcodedBaseline(name, counts, baseline); err != nil {
			t.Fatal(err)
		}
		return
	}
	if len(stale) > 0 {
		t.Logf("fewer hard-coded strings now; lowering %s is tidying anyone can do, not this change's job: "+
			"python3 scripts/ci/lower_baselines.py, or UPDATE_I18N_BASELINE=1 go test ./internal/i18n/ -run %s\n%s",
			name, test, strings.Join(stale, "\n"))
	}
}
