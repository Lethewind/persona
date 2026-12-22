package promptcontent

import (
	"errors"
	"strings"
	"testing"
)

func TestFileReferencesOnlyUseLeadingTypedSelections(t *testing.T) {
	block := `<persona-context kind="file" path="notes &amp; more.txt" machine="box" cwd="/work" launcher="claude" runtime="">Display</persona-context>`
	refs, err := Files(block + "\nRead it")
	if err != nil || len(refs) != 1 || refs[0].Path != "notes & more.txt" {
		t.Fatalf("refs: %+v %v", refs, err)
	}
	if prefix, body := Split(block + "\nRead it"); prefix != block || body != "\nRead it" {
		t.Fatal("changed envelope")
	}
	for _, text := range []string{"Literal @notes", "Quoted: " + block} {
		refs, err := Files(text)
		if err != nil || len(refs) != 0 {
			t.Fatal("invented a selection")
		}
	}
	for _, text := range []string{strings.Replace(block, `machine="box"`, "", 1), strings.Replace(block, `path="notes &amp; more.txt"`, `path="one" path="two"`, 1), strings.Replace(block, `runtime=""`, `unknown="x"`, 1), strings.Repeat(block, 17)} {
		if _, err := Files(text); err == nil {
			t.Fatal("accepted invalid reference")
		}
	}
}

func TestFilesStopsAtBlankLineEnvelopeBoundary(t *testing.T) {
	ctxBlock := `<persona-context kind="context" title="Thread">Summary</persona-context>`
	skillBlock := `<persona-context kind="skill" ref="abc123">Skill</persona-context>`
	validFile := `<persona-context kind="file" path="real.txt" machine="box" cwd="/work" launcher="claude" runtime="">Real</persona-context>`
	proseFile := `<persona-context kind="file" path="prose.txt" machine="other" cwd="/bad" launcher="claude" runtime="">Prose</persona-context>`
	badProseFile := `<persona-context kind="file" path="prose.txt">Broken</persona-context>`

	for _, text := range []string{
		ctxBlock + "\n\n" + proseFile,
		ctxBlock + "\r\n\r\n" + proseFile,
		ctxBlock + "\n\n" + badProseFile,
	} {
		prefix, _ := Split(text)
		if prefix != ctxBlock {
			t.Fatalf("Split(%q) prefix = %q, want %q", text, prefix, ctxBlock)
		}
		refs, err := Files(text)
		if err != nil || len(refs) != 0 {
			t.Fatalf("Files(%q) crossed blank-line boundary: refs=%+v err=%v", text, refs, err)
		}
	}

	multi := skillBlock + "\n" + validFile + "\n\n" + proseFile
	refs, err := Files(multi)
	if err != nil || len(refs) != 1 || refs[0].Path != "real.txt" {
		t.Fatalf("Files(multi) = %+v, %v; want only real.txt before blank line", refs, err)
	}
}

func TestFilesMalformedKindParsing(t *testing.T) {
	malformedNonFile := `<persona-context kind="context" title="Notes on "file" picker">Body</persona-context>`
	refs, err := Files(malformedNonFile)
	if err != nil || len(refs) != 0 {
		t.Fatalf("malformed non-file block falsely rejected: refs=%+v err=%v", refs, err)
	}

	for _, text := range []string{
		`<persona-context kind='file' bad=>Body</persona-context>`,
		`<persona-context kind=file path="a.txt">Body</persona-context>`,
		`<persona-context KIND="file" bad=>Body</persona-context>`,
		`<persona-context kind="file path="a.txt">Body</persona-context>`,
		`<persona-context KIND="file" path="a.txt" machine="box" cwd="/work" launcher="claude" runtime="">Body</persona-context>`,
		`<persona-context kind="FILE" path="a.txt" machine="box" cwd="/work" launcher="claude" runtime="">Body</persona-context>`,
	} {
		if _, err := Files(text); !errors.Is(err, ErrFile) {
			t.Fatalf("Files(%q) = %v, want ErrFile", text, err)
		}
	}
}
