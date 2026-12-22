package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Progress is where a book was left: the chapter and the rune offset in it (the page is derived from the offset, so
// a changed page size still opens at the same text), with what was shown then for the shelf and the card.
type Progress struct {
	Title        string    `json:"title"`
	Rel          string    `json:"rel"`
	Chapter      int       `json:"chapter"`
	Offset       int       `json:"offset"`
	Page         int       `json:"page"`
	ChapterTitle string    `json:"chapter_title"`
	Percent      float64   `json:"percent"`
	Updated      time.Time `json:"updated"`
}

// Store keeps every book's progress in one JSON file in the extension's own data directory (never next to the books).
type Store struct {
	Path string

	mu    sync.Mutex
	data  map[string]Progress
	prefs map[string]int
}

// file is the progress file: every book's progress, and the reader's choices made on the pages (how long a page is).
type file struct {
	Books map[string]Progress `json:"books"`
	Prefs map[string]int      `json:"prefs,omitempty"`
}

func (s *Store) load() {
	if s.data != nil {
		return
	}
	s.data, s.prefs = map[string]Progress{}, map[string]int{}
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		return
	}
	var f file
	if json.Unmarshal(raw, &f) == nil {
		if f.Books != nil {
			s.data = f.Books
		}
		if f.Prefs != nil {
			s.prefs = f.Prefs
		}
	}
}

// Pref is a choice the reader made (0 when none).
func (s *Store) Pref(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	return s.prefs[name]
}

// SetPref keeps a choice the reader made; 0 forgets it.
func (s *Store) SetPref(name string, v int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	if v == 0 {
		delete(s.prefs, name)
	} else {
		s.prefs[name] = v
	}
	return s.save()
}

// Get is a book's progress.
func (s *Store) Get(id string) (Progress, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	p, ok := s.data[id]
	return p, ok
}

// Put saves a book's progress (written to a temporary file, then renamed over the old one).
func (s *Store) Put(id string, p Progress) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	s.data[id] = p
	return s.save()
}

// save writes the file (to a temporary file, then renamed over the old one); the caller holds mu.
func (s *Store) save() error {
	raw, err := json.MarshalIndent(file{Books: s.data, Prefs: s.prefs}, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	tmp := s.Path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.Path)
}

// Recent is the ids of books with progress, the most recently read first.
func (s *Store) Recent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	ids := make([]string, 0, len(s.data))
	for id := range s.data {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return s.data[ids[i]].Updated.After(s.data[ids[j]].Updated) })
	return ids
}
