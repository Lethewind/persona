package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Importing books (Persona docs/extensions/extensions.md "Files from the user"): the Import books button on the shelf page
// and on the side panel's shelf asks for .epub / .txt files (each ui's upload in the manifest); the hub hands them over
// in this extension's data directory, and Import puts each into the books folder under its own name, never over a book
// already there.

// importAccept are the file name extensions the shelf and the side panel take, as the manifest declares them.
var importAccept = []string{".epub", ".txt"}

// importMost is how many files one press takes, as the manifest declares.
const importMost = 10

// importSection is the shelf's import button (the page's and the side panel's).
func importSection(t *texts) wire.Section {
	return wire.Section{Items: []wire.Component{
		{Type: "button", Title: t.importBooks, Action: &wire.Action{ID: "import", Upload: true}},
	}}
}

// withImport is secs with the import button after them, on the shelf page and the side panel's shelf alike (both
// declare the same upload in the manifest).
func (a *App) withImport(secs []wire.Section) []wire.Section {
	return append(secs, importSection(a.tx()))
}

// The import's own reasons for leaving a file out; the page says them in the reader's words (texts.importError).
var (
	errNotBook      = errors.New("only .epub and .txt can be imported")
	errTooManyNames = errors.New("too many books with the same name")
)

// tooLargeError is a file over the largest book there is room for, of mb megabytes.
type tooLargeError struct{ mb int64 }

func (e *tooLargeError) Error() string { return fmt.Sprintf("larger than %d MB", e.mb) }

// Import puts the file at src, called name by the user, into the books folder (created if it is not there) and answers
// the name it got there: name itself, or "name (2).epub", "name (3).epub"… when one is taken. src is moved when it
// can be, else copied and removed.
func (l *Library) Import(name, src string) (string, error) {
	name = strings.TrimLeft(filepath.Base(strings.ReplaceAll(name, "\\", "/")), ".")
	if formatOf(name) == "" || name == "" {
		return "", errNotBook
	}
	info, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	if info.Size() > maxBookBytes {
		return "", &tooLargeError{mb: maxBookBytes >> 20}
	}
	if err := os.MkdirAll(l.Dir, 0o755); err != nil {
		return "", err
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for n := 1; n <= 1000; n++ {
		got := name
		if n > 1 {
			got = fmt.Sprintf("%s (%d)%s", stem, n, ext)
		}
		dst := filepath.Join(l.Dir, got)
		// a hard link never replaces a file that is there; across file systems the copy is made the same way
		err := os.Link(src, dst)
		if err == nil {
			_ = os.Remove(src)
			return got, nil
		}
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		err = copyNew(src, dst)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_ = os.Remove(src)
		return got, nil
	}
	return "", errTooManyNames
}

// copyNew copies src to dst, which must not exist yet; a failed copy leaves nothing at dst.
func copyNew(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return err
}

// importBooks answers Import books: each file into the folder, then the shelf with a word on what came in and what did not.
func (a *App) importBooks(files []wire.UIFile) *wire.ActionResult {
	t := a.tx()
	if len(files) == 0 {
		return &wire.ActionResult{Toast: t.importWhere}
	}
	var got, failed []string
	for _, f := range files {
		name, err := a.Lib.Import(f.Name, f.Path)
		if err != nil {
			log.Printf("import %s: %v", f.Name, err)
			failed = append(failed, t.failed(f.Name, t.importError(err)))
			continue
		}
		got = append(got, name)
	}
	var say []string
	if len(got) > 0 {
		say = append(say, fmt.Sprintf(t.imported, len(got), strings.Join(got, t.listSep)))
	}
	if len(failed) > 0 {
		say = append(say, fmt.Sprintf(t.notImported, strings.Join(failed, t.listSep)))
	}
	return &wire.ActionResult{View: a.shelf(), Toast: strings.Join(say, t.clauseSep)}
}
