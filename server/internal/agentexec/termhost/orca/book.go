package orca

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// The Orca bridge's book of chats: each chat it listed, under the Persona session id it gave it, with what a row of it
// needs once Orca no longer lists it. Kept in the node's private cache folder, so a node that restarts gives every
// chat the id it had and keeps listing the chats closed in Orca.
const (
	// BookMax bounds the book: the chats listed last.
	BookMax = 300
	// ClosedMax and ClosedWindow bound the closed chats listed: the latest 80 of the last 7 days.
	ClosedMax    = 80
	ClosedWindow = 7 * 24 * time.Hour
	// StartPrefix starts the Orca session id of a chat Persona started: the rest is its id.
	StartPrefix = "persona-"
)

// runtimeID is the Persona runtime/session id shape.
var runtimeID = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// BookPath is the book's file; "" keeps it in memory only (tests).
func BookPath() string {
	dir, err := localpath.PrivateCacheDir("orca")
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "chats.json")
}

// Entry is one chat the bridge listed; its JSON shape lives in the orcawire contract package so the application
// package declares no exported-field record.
type Entry = orcawire.BookEntry

// Book is the bridge's book, by Orca session id.
type Book struct {
	writeMu sync.Mutex // serializes disk flushes; lock order: writeMu -> mu
	mu      sync.Mutex
	path    string
	byOrca  map[string]*Entry
	dirty   bool
	savedAt time.Time
}

// OpenBook reads the book at path ("": an empty one kept in memory).
func OpenBook(path string) *Book {
	b := &Book{path: path, byOrca: map[string]*Entry{}}
	if path == "" {
		return b
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return b
	}
	var entries []Entry
	if json.Unmarshal(raw, &entries) != nil {
		return b
	}
	for i := range entries {
		e := entries[i]
		if e.Orca == "" || !runtimeID.MatchString(e.Persona) {
			continue
		}
		b.byOrca[e.Orca] = &e
	}
	return b
}

// PersonaID is the Persona session id of a chat the book has no entry for.
func PersonaID(orca, agent, provider string) string {
	if rest, ok := strings.CutPrefix(orca, StartPrefix); ok && runtimeID.MatchString(rest) {
		return rest
	}
	if agent == "claude" && nodeclient.ValidSessionID(provider) {
		return provider
	}
	if runtimeID.MatchString(orca) {
		return orca
	}
	return "orca-" + strings.Trim(orca, "-_")
}

// firstOf returns the first non-empty, non-"." , non-"/" value.
func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" && v != "." && v != "/" {
			return v
		}
	}
	return ""
}

// Note records a chat seen open in Orca now and returns its entry (a copy): the id it has, else the one it gets.
func (b *Book) Note(e Entry, now time.Time) Entry {
	b.mu.Lock()
	defer b.mu.Unlock()
	old := b.byOrca[e.Orca]
	if old != nil {
		e.Persona = old.Persona
		e.Provider = firstOf(e.Provider, old.Provider)
		e.Title = firstOf(e.Title, old.Title)
		e.Updated = max(e.Updated, old.Updated)
	} else {
		e.Persona = PersonaID(e.Orca, e.Agent, e.Provider)
		if e.Updated == 0 { // a chat with no turn yet: it changed when it was opened, as far as anyone can tell
			e.Updated = now.UnixMilli()
		}
	}
	e.Seen = now.UnixMilli()
	if old == nil || *old != e {
		// Seen alone moving is not worth a write: it only orders the closed chats, and an hour does not change that.
		if old == nil || old.Seen < e.Seen-int64(time.Hour/time.Millisecond) || EntryChanged(*old, e) {
			b.dirty = true
		}
		c := e
		b.byOrca[e.Orca] = &c
	}
	return e
}

// EntryChanged reports whether a and b differ in more than when they were last seen.
func EntryChanged(a, b Entry) bool {
	a.Seen, b.Seen = 0, 0
	return a != b
}

// Closed is the chats of the book not open in Orca now (open: their Orca ids) seen within ClosedWindow, newest first,
// at most ClosedMax, skipping those whose Persona id an open chat has.
func (b *Book) Closed(open map[string]bool, taken map[string]string, now time.Time) []Entry {
	b.mu.Lock()
	defer b.mu.Unlock()
	since := now.Add(-ClosedWindow).UnixMilli()
	var out []Entry
	for orca, e := range b.byOrca {
		if open[orca] || e.Seen < since || taken[e.Persona] != "" {
			continue
		}
		out = append(out, *e)
	}
	slices.SortFunc(out, func(x, y Entry) int {
		if d := max(y.Updated, y.Seen) - max(x.Updated, x.Seen); d != 0 {
			if d > 0 {
				return 1
			}
			return -1
		}
		return strings.Compare(x.Orca, y.Orca)
	})
	if len(out) > ClosedMax {
		out = out[:ClosedMax]
	}
	return out
}

// Forget drops a chat from the book (closed from Persona, or Orca no longer has it).
func (b *Book) Forget(orca string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.byOrca[orca]; ok {
		delete(b.byOrca, orca)
		b.dirty = true
	}
}

// Entry returns the book's entry of a chat (a copy), ok false when it has none.
func (b *Book) Entry(orca string) (Entry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.byOrca[orca]; e != nil {
		return *e, true
	}
	return Entry{}, false
}

// Flush writes the book when it changed, at most every few seconds (any time when force), keeping the BookMax chats
// seen last. Disk writes are serialized through writeMu and staged through a unique 0600 temp file so concurrent
// flushes cannot corrupt chats.json or reorder snapshots, and failed writes keep dirty set for retry.
func (b *Book) Flush(now time.Time, force bool) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()

	b.mu.Lock()
	if !b.dirty || !force && now.Sub(b.savedAt) < 5*time.Second {
		b.mu.Unlock()
		return
	}
	entries := make([]Entry, 0, len(b.byOrca))
	for _, e := range b.byOrca {
		entries = append(entries, *e)
	}
	slices.SortFunc(entries, func(x, y Entry) int {
		if x.Seen != y.Seen {
			if x.Seen > y.Seen {
				return -1
			}
			return 1
		}
		return strings.Compare(x.Orca, y.Orca)
	})
	if len(entries) > BookMax {
		for _, e := range entries[BookMax:] {
			delete(b.byOrca, e.Orca)
		}
		entries = entries[:BookMax]
	}
	b.dirty = false
	path := b.path
	b.mu.Unlock()
	if path == "" {
		b.mu.Lock()
		b.savedAt = now
		b.mu.Unlock()
		return
	}
	if err := writeBookFile(path, entries); err != nil {
		b.mu.Lock()
		b.dirty = true
		b.mu.Unlock()
		return
	}
	b.mu.Lock()
	b.savedAt = now
	b.mu.Unlock()
}

func writeBookFile(path string, entries []Entry) error {
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	renamed = true
	return nil
}
