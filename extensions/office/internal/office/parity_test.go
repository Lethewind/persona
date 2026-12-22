package office

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// Output parity with the built-in: what `personad office` made of the fixtures in testdata/parity at the commit
// port.json names is in testdata/parity/golden.json, and this package must make the same. For each case the golden
// holds the exit code, what was printed (but the absolute "file" and the zip's "bytes", which follows the deflate of
// a timestamp), and every entry of the written file in order with the SHA-256 of its contents. docProps/core.xml holds
// time.Now(): its two timestamps are masked before it is hashed, so its title and the rest are still compared.
//
// To regenerate the goldens (after moving port.json's source to a new commit, say), build personad at that commit
// and run this test with it; the same cases run against it and golden.json is rewritten:
//
//	git -C <persona checkout> checkout <port.json source>
//	(cd <persona checkout>/server && go build -o /tmp/personad-host ./cmd/personad)
//	PERSONA_OFFICE_HOST=/tmp/personad-host go -C extensions/office test -count=1 -run TestParityWithTheBuiltIn ./internal/office/
//
// then run it again without PERSONA_OFFICE_HOST, and read golden.json's diff.

type parityCase struct {
	Name string `json:"name"`
	// Args are the command's arguments, with {in} for testdata/parity and {out} for a fresh directory.
	Args []string `json:"args"`
	// Output is the file the case writes, under {out}; "" when it writes none.
	Output  string         `json:"output,omitempty"`
	Exit    int            `json:"exit"`
	Stdout  map[string]any `json:"stdout,omitempty"`
	Entries []parityEntry  `json:"entries,omitempty"`
}

type parityEntry struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

type parityGolden struct {
	// Source is the Persona commit the goldens were made at: port.json's.
	Source string       `json:"source"`
	Cases  []parityCase `json:"cases"`
}

// parityCases are the cases, without what they give.
var parityCases = []parityCase{
	{Name: "docx from Markdown", Args: []string{"docx", "{in}/report.md", "-o", "{out}/report.docx"}, Output: "report.docx"},
	{Name: "pptx from Markdown", Args: []string{"pptx", "{in}/deck.md", "-o", "{out}/deck.pptx"}, Output: "deck.pptx"},
	{Name: "pptx split at headings, with a title", Args: []string{"pptx", "{in}/report.md", "--title", "Report deck", "-o", "{out}/report.pptx"}, Output: "report.pptx"},
	{Name: "xlsx from JSON", Args: []string{"xlsx", "{in}/book.json", "-o", "{out}/book.xlsx"}, Output: "book.xlsx"},
	{Name: "xlsx from CSV", Args: []string{"xlsx", "{in}/table.csv", "-o", "{out}/table.xlsx"}, Output: "table.xlsx"},
	{Name: "check a workbook made elsewhere", Args: []string{"check", "{in}/elsewhere.xlsx"}},
	{Name: "an Office file as the input", Args: []string{"docx", "{in}/elsewhere.xlsx", "-o", "{out}/elsewhere.docx"}},
	{Name: "-o of another kind", Args: []string{"docx", "{in}/report.md", "-o", "{out}/report.txt"}},
}

var coreTimestamp = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ`)

// runParity runs a case with run (this package's Main, or the built-in's) and says what it gave.
func runParity(t *testing.T, c parityCase, run func(args []string, stdout, stderr io.Writer) int) parityCase {
	t.Helper()
	in, err := filepath.Abs(filepath.Join("..", "..", "testdata", "parity"))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	args := make([]string, len(c.Args))
	for i, a := range c.Args {
		args[i] = strings.NewReplacer("{in}", in, "{out}", out).Replace(a)
	}
	var stdout, stderr bytes.Buffer
	got := parityCase{Name: c.Name, Args: c.Args, Output: c.Output}
	got.Exit = run(args, &stdout, &stderr)
	if stdout.Len() > 0 {
		if err := json.Unmarshal(stdout.Bytes(), &got.Stdout); err != nil {
			t.Fatalf("%s: stdout is not JSON: %v\n%s", c.Name, err, stdout.String())
		}
		delete(got.Stdout, "file")
		delete(got.Stdout, "bytes")
	}
	if got.Exit != 0 && stderr.Len() == 0 {
		t.Errorf("%s: exit %d with nothing on stderr", c.Name, got.Exit)
	}
	if c.Output == "" {
		return got
	}
	z, err := zip.OpenReader(filepath.Join(out, c.Output))
	if err != nil {
		t.Fatalf("%s: %v (stderr %q)", c.Name, err, stderr.String())
	}
	defer z.Close()
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		if f.Name == "docProps/core.xml" {
			data = coreTimestamp.ReplaceAll(data, []byte("<now>"))
		}
		sum := sha256.Sum256(data)
		got.Entries = append(got.Entries, parityEntry{Name: f.Name, SHA256: hex.EncodeToString(sum[:])})
	}
	return got
}

func TestParityWithTheBuiltIn(t *testing.T) {
	goldenPath := filepath.Join("..", "..", "testdata", "parity", "golden.json")
	var port struct {
		Source string `json:"source"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "port.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &port); err != nil {
		t.Fatal(err)
	}

	if host := os.Getenv("PERSONA_OFFICE_HOST"); host != "" {
		builtIn := func(args []string, stdout, stderr io.Writer) int {
			cmd := exec.Command(host, append([]string{"office"}, args...)...)
			cmd.Stdout, cmd.Stderr = stdout, stderr
			if err := cmd.Run(); err != nil {
				if exit, ok := err.(*exec.ExitError); ok {
					return exit.ExitCode()
				}
				t.Fatal(err)
			}
			return 0
		}
		golden := parityGolden{Source: port.Source}
		for _, c := range parityCases {
			golden.Cases = append(golden.Cases, runParity(t, c, builtIn))
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(golden); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenPath, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s from %s", goldenPath, host)
		return
	}

	raw, err = os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	var golden parityGolden
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if golden.Source != port.Source {
		t.Fatalf("golden.json was made at %s, port.json names %s: regenerate it (see the comment at the top)", golden.Source, port.Source)
	}
	if len(golden.Cases) != len(parityCases) {
		t.Fatalf("golden.json has %d cases, the test %d: regenerate it", len(golden.Cases), len(parityCases))
	}
	for i, c := range parityCases {
		want := golden.Cases[i]
		if want.Name != c.Name || !reflect.DeepEqual(want.Args, c.Args) || want.Output != c.Output {
			t.Fatalf("golden.json's case %d is %q %v, the test's %q %v: regenerate it", i, want.Name, want.Args, c.Name, c.Args)
		}
		got := runParity(t, c, Main)
		// Through JSON both, so numbers compare as the golden's do.
		var norm parityCase
		b, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &norm); err != nil {
			t.Fatal(err)
		}
		if norm.Exit != want.Exit {
			t.Errorf("%s: exit %d, the built-in's %d", c.Name, norm.Exit, want.Exit)
		}
		if !reflect.DeepEqual(norm.Stdout, want.Stdout) {
			t.Errorf("%s: printed\n%v\nthe built-in\n%v", c.Name, norm.Stdout, want.Stdout)
		}
		if !reflect.DeepEqual(norm.Entries, want.Entries) {
			t.Errorf("%s: entries\n%v\nthe built-in's\n%v", c.Name, norm.Entries, want.Entries)
		}
	}
}

// The refusals the goldens hold, stated: an Office file is never read as the text it is made from, and -o names a
// file of the command's kind.
func TestParityRefusals(t *testing.T) {
	refused := map[string]bool{"an Office file as the input": true, "-o of another kind": true}
	for _, c := range parityCases {
		if !refused[c.Name] {
			continue
		}
		delete(refused, c.Name)
		if got := runParity(t, c, Main); got.Exit != 2 {
			t.Errorf("%s: exit %d, want 2", c.Name, got.Exit)
		}
	}
	for name := range refused {
		t.Errorf("no case %q", name)
	}
}
