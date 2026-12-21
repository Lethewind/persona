package machineops

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/nwverse/persona/server/internal/node/workspace"
)

// TrashID is the opaque, signed-with-nothing-but-validation identifier for an
// item the usage-map flow moved into the trash. The concrete record is
// unexported; the alias lets the node and its white-box tests construct ids.
type TrashID = trashID

type trashID struct {
	Name  string `json:"n"`
	Real  string `json:"r"`
	Shown string `json:"s"`
}

// Encode renders the id as URL-safe base64.
func (t TrashID) Encode() string {
	b, _ := json.Marshal(t)
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeTrashID parses and validates a trash id: the name must be a legal entry
// name and Real must be an absolute clean path that is not a volume root.
func DecodeTrashID(s string) (TrashID, error) {
	var t trashID
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(b, &t)
	}
	if err != nil || !validEntryName(t.Name) || !filepath.IsAbs(t.Real) || filepath.Clean(t.Real) != t.Real ||
		filepath.Dir(t.Real) == t.Real || !validEntryName(filepath.Base(t.Real)) {
		return trashID{}, fmt.Errorf("bad trash_id")
	}
	return t, nil
}

func validEntryName(name string) bool {
	return workspace.CheckName(name) == nil
}

// trashRecordMost is how many items the usage flow's trash ledger remembers for
// a purge; the oldest are forgotten first.
const trashRecordMost = 2000

// trashedRecord is one id the usage flow put in the trash.
type trashedRecord struct {
	real  string
	bytes int64
}

// TrashLedger remembers only the items this flow moved, so purge can delete
// exactly those and nothing the user put in the trash themselves.
type TrashLedger struct {
	mu      sync.Mutex
	trashed map[string]trashedRecord
	order   []string
}

// Remember records an id this flow put in the trash, evicting the oldest past
// trashRecordMost.
func (l *TrashLedger) Remember(id, real string, bytes int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.trashed == nil {
		l.trashed = map[string]trashedRecord{}
	}
	if _, ok := l.trashed[id]; !ok {
		l.order = append(l.order, id)
	}
	l.trashed[id] = trashedRecord{real: real, bytes: bytes}
	for len(l.order) > trashRecordMost {
		delete(l.trashed, l.order[0])
		l.order = l.order[1:]
	}
}

// Take forgets id and reports whether this flow had put it in the trash.
func (l *TrashLedger) Take(id string) (real string, bytes int64, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	t, ok := l.trashed[id]
	if ok {
		delete(l.trashed, id)
		l.order = deleteFromSlice(l.order, id)
	}
	return t.real, t.bytes, ok
}

func deleteFromSlice(in []string, want string) []string {
	out := in[:0]
	for _, x := range in {
		if x != want {
			out = append(out, x)
		}
	}
	return out
}
