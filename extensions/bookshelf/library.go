package main

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// maxBookBytes: larger files are listed but not opened.
const maxBookBytes = 200 << 20

// maxBooks: a folder with more books lists only this many.
const maxBooks = 2000

// Entry is one book file on the shelf.
type Entry struct {
	ID      string // stable: from the path relative to the folder
	Path    string
	Rel     string
	Format  string
	Title   string
	Author  string
	Size    int64
	ModTime time.Time
}

// Library reads the books under Dir, read-only, and keeps what it parsed while the files stay the same.
type Library struct {
	Dir string

	mu    sync.Mutex
	metas map[string]metaCache
	books map[string]bookCache
}

type metaCache struct {
	size          int64
	mod           time.Time
	title, author string
}

type bookCache struct {
	size int64
	mod  time.Time
	book *Book
}

// ExpandDir turns "~" and "~/x" into the hub user's home directory, and makes the path absolute.
func ExpandDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		dir = "~/Books"
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		home := ""
		if u, err := user.Current(); err == nil {
			home = u.HomeDir
		}
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		dir = filepath.Join(home, strings.TrimPrefix(dir, "~"))
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return dir
}

// ErrNoDir: the folder is not there (or cannot be seen from where the extension runs).
var ErrNoDir = errors.New("the books folder does not exist")

// bookID is a book's id: from its path relative to the folder, so it stays the same while the file stays put.
func bookID(rel string) string {
	h := sha1.Sum([]byte(filepath.ToSlash(rel)))
	return hex.EncodeToString(h[:6])
}

func formatOf(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".epub":
		return "epub"
	case ".txt":
		return "txt"
	}
	return ""
}

// List is the books under the folder (and its subfolders), by title.
func (l *Library) List() ([]Entry, error) {
	st, err := os.Stat(l.Dir)
	if err != nil || !st.IsDir() {
		return nil, ErrNoDir
	}
	var out []Entry
	err = filepath.WalkDir(l.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == l.Dir {
				return err
			}
			return nil // an unreadable subfolder: skip it
		}
		name := d.Name()
		if d.IsDir() {
			if p != l.Dir && strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || formatOf(name) == "" || len(out) >= maxBooks {
			return nil
		}
		info, err := os.Stat(p) // follows a symlink to a book
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(l.Dir, p)
		e := Entry{ID: bookID(rel), Path: p, Rel: rel, Format: formatOf(name), Size: info.Size(), ModTime: info.ModTime()}
		e.Title, e.Author = l.meta(e)
		out = append(out, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Title < out[j].Title })
	return out, nil
}

// Find is the book with id, or false.
func (l *Library) Find(id string) (Entry, bool, error) {
	list, err := l.List()
	if err != nil {
		return Entry{}, false, err
	}
	for _, e := range list {
		if e.ID == id {
			return e, true, nil
		}
	}
	return Entry{}, false, nil
}

func fileTitle(e Entry) string {
	return strings.TrimSuffix(filepath.Base(e.Path), filepath.Ext(e.Path))
}

// meta is a book's title and author, cheap: an epub's from its OPF, a txt's from its name (and an author line, 作者：…).
func (l *Library) meta(e Entry) (string, string) {
	l.mu.Lock()
	c, ok := l.metas[e.Path]
	l.mu.Unlock()
	if ok && c.size == e.Size && c.mod.Equal(e.ModTime) {
		return c.title, c.author
	}
	title, author := fileTitle(e), ""
	switch e.Format {
	case "epub":
		if f, err := os.Open(e.Path); err == nil {
			if t, a, err := EpubMeta(f, e.Size); err == nil {
				if t != "" {
					title = t
				}
				author = a
			}
			f.Close()
		}
	case "txt":
		if f, err := os.Open(e.Path); err == nil {
			head := make([]byte, 4096)
			n, _ := f.Read(head)
			f.Close()
			if b, err := ParseTXT(e.Path, trimPartial(head[:n])); err == nil {
				author = b.Author
			}
		}
	}
	l.mu.Lock()
	if l.metas == nil {
		l.metas = map[string]metaCache{}
	}
	l.metas[e.Path] = metaCache{e.Size, e.ModTime, title, author}
	l.mu.Unlock()
	return title, author
}

// trimPartial drops a cut character at the end of a file's first bytes (so UTF-8 stays valid).
func trimPartial(b []byte) []byte {
	for i := 0; i < 4 && len(b) > 0; i++ {
		if b[len(b)-1] < 0x80 {
			return b
		}
		b = b[:len(b)-1]
	}
	return b
}

// Open parses the book (cached while the file is unchanged). It only ever reads the file.
func (l *Library) Open(e Entry) (*Book, error) {
	l.mu.Lock()
	c, ok := l.books[e.Path]
	l.mu.Unlock()
	if ok && c.size == e.Size && c.mod.Equal(e.ModTime) {
		return c.book, nil
	}
	if e.Size > maxBookBytes {
		return nil, fmt.Errorf("file too large (%d MB); books up to %d MB open", e.Size>>20, maxBookBytes>>20)
	}
	f, err := os.Open(e.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var b *Book
	switch e.Format {
	case "epub":
		b, err = ParseEPUB(f, e.Size)
	case "txt":
		var raw []byte
		raw, err = os.ReadFile(e.Path)
		if err == nil {
			b, err = ParseTXT(e.Path, raw)
		}
	default:
		err = fmt.Errorf("unsupported format %s", e.Format)
	}
	if err != nil {
		return nil, err
	}
	if b.Title == "" {
		b.Title = fileTitle(e)
	}
	l.mu.Lock()
	if l.books == nil {
		l.books = map[string]bookCache{}
	}
	// keep a few books parsed; drop the rest
	if len(l.books) >= 4 {
		for k := range l.books {
			delete(l.books, k)
			break
		}
	}
	l.books[e.Path] = bookCache{e.Size, e.ModTime, b}
	l.mu.Unlock()
	return b, nil
}
