package termhost

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// FitRecord is a fit on disk: enough to give it back after the node restarted.
// The fields are exported because the JSON file uses them; the record type
// itself stays internal to the package so it adds no exported record shape.
type fitRecord struct {
	ID   string    `json:"id"`
	Kind string    `json:"kind"`
	Pane string    `json:"pane"`
	Hold string    `json:"hold"`
	At   time.Time `json:"at"`
}

// fit is one drive's fit: the host that made it, the pane, the host's hold and the record that keeps it on disk.
type fit struct {
	f    host.Fitter
	pane host.PaneRef
	hold string
	id   string // the record's id (FitBook)
	cols int
	rows int
}

// FitBook is what the node has fitted and not given back, by pane, kept in a file while anything is in it. One per
// node directory and process: a resident node makes a Node per hub connection, and the next connection's must know
// what the last one's left. Live are the records a drive of this process holds now; any other is a sweep's to
// give back.
type FitBook struct {
	mu     sync.Mutex
	path   string
	loaded bool
	fits   map[string]fitRecord // pane -> its record
	live   map[string]bool      // record id -> a drive of this process holds it
	locks  map[string]*sync.Mutex
}

// FitBooks is the registry of books keyed by node directory.
var FitBooks = struct {
	sync.Mutex
	by map[string]*FitBook
}{by: map[string]*FitBook{}}

// BookFor returns the book of a node directory (an in-memory one without a directory: tests).
func BookFor(dir string) *FitBook {
	FitBooks.Lock()
	defer FitBooks.Unlock()
	b := FitBooks.by[dir]
	if b == nil {
		b = &FitBook{}
		if dir != "" {
			b.path = filepath.Join(dir, FitsFile)
		}
		FitBooks.by[dir] = b
	}
	return b
}

// ForgetBook drops the cached book for dir so the next BookFor reloads its file from disk. It models a fresh
// process reading a record a previous run left; tests use it to seed the file before the sweep.
func ForgetBook(dir string) {
	FitBooks.Lock()
	defer FitBooks.Unlock()
	delete(FitBooks.by, dir)
}

// FitsFile is where a node keeps the fits it has not given back (in its directory, there only while one is).
const FitsFile = "terminal-fits.json"

// FitRecordMaxAge bounds how long a sweep keeps a record the host never answers for.
const FitRecordMaxAge = 24 * time.Hour

// FitUnfitWait bounds giving a fit back.
const FitUnfitWait = 10 * time.Second

// Lock serializes what is done to one pane's fit (a fit, giving it back, a sweep): the next drive's fit waits until
// the last one let go.
func (b *FitBook) Lock(pane string) func() {
	b.mu.Lock()
	if b.locks == nil {
		b.locks = map[string]*sync.Mutex{}
	}
	l := b.locks[pane]
	if l == nil {
		l = &sync.Mutex{}
		b.locks[pane] = l
	}
	b.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (b *FitBook) loadLocked() {
	if b.loaded {
		return
	}
	b.loaded = true
	b.fits, b.live = map[string]fitRecord{}, map[string]bool{}
	if b.path == "" {
		return
	}
	data, err := os.ReadFile(b.path)
	if err != nil {
		return
	}
	var recs []fitRecord
	if json.Unmarshal(data, &recs) != nil {
		return
	}
	for _, r := range recs {
		if r.ID != "" && r.Pane != "" {
			b.fits[r.Pane] = r
		}
	}
}

// saveLocked writes the records (tmp + rename), or removes the file when none is left.
func (b *FitBook) saveLocked() error {
	if b.path == "" {
		return nil
	}
	if len(b.fits) == 0 {
		if err := os.Remove(b.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	recs := make([]fitRecord, 0, len(b.fits))
	for _, r := range b.fits {
		recs = append(recs, r)
	}
	data, err := json.Marshal(recs)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(b.path), 0o700); err != nil {
		return err
	}
	tmp := b.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, b.path)
}

// Keep records a fit a drive of this process holds (under its pane's lock), replacing the pane's record.
func (b *FitBook) Keep(r fitRecord) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	if old, ok := b.fits[r.Pane]; ok {
		delete(b.live, old.ID)
	}
	b.fits[r.Pane] = r
	b.live[r.ID] = true
	return b.saveLocked()
}

// Drop removes the pane's record if it is still the record id (one a later drive wrote stays).
func (b *FitBook) Drop(pane, id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	delete(b.live, id)
	if r, ok := b.fits[pane]; ok && r.ID == id {
		delete(b.fits, pane)
		_ = b.saveLocked()
	}
}

// Orphan: no drive holds the record any more (it could not be given back): a sweep's to retry.
func (b *FitBook) Orphan(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.live, id)
}

// Left are the records no drive of this process holds: a node run before this one's, or a drive that could not
// give its fit back.
func (b *FitBook) Left() []fitRecord {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	var out []fitRecord
	for _, r := range b.fits {
		if !b.live[r.ID] {
			out = append(out, r)
		}
	}
	return out
}

// Still: the pane's record is still r and no drive holds it.
func (b *FitBook) Still(r fitRecord) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	cur, ok := b.fits[r.Pane]
	return ok && cur.ID == r.ID && !b.live[r.ID]
}

// NewFitID returns a random record id.
func NewFitID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
