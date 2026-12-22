package store

import (
	"sort"
	"sync/atomic"
)

const graphSealedBit uint64 = 1 << 63

// Graph is the entity and relation graph: nodes that point at knowledge-base entities where there is one, and
// assertions (typed, dated, cited relations) between them. Nothing is overwritten: a change is a new assertion
// that supersedes the old one, a removal is a status, a merge is a record that can be undone.
type Graph struct {
	// rev tracks in-place mutation revisions and CoW snapshot sealing for O(1) derived-index validation.
	// Kept first for 64-bit atomic alignment; accessed exclusively via sync/atomic.
	// Bit 63 marks a CoW-published immutable snapshot (Store.ReadProjection / SealSnapshot).
	// Bits 0..62 carry a monotonic revision bumped by BumpRev on mutations. Zero means an unsealed
	// struct literal (&Graph{...}) with no tracked revision.
	rev        uint64
	Nodes      map[string]*Node      `json:"nodes"`
	Assertions map[string]*Assertion `json:"assertions"`
	Merges     []*MergeRec           `json:"merges"`
	NextNode   int                   `json:"next_node"`
}

// Rev returns the graph's current mutation revision (excluding the snapshot-sealed bit).
func (g *Graph) Rev() uint64 {
	if g == nil {
		return 0
	}
	return atomic.LoadUint64(&g.rev) &^ graphSealedBit
}

// Sealed reports whether g has been published as an immutable CoW snapshot via Store.ReadProjection
// or SealSnapshot. Once sealed, Store.MutateGraph clones g before mutating instead of writing in place.
func (g *Graph) Sealed() bool {
	if g == nil {
		return false
	}
	return atomic.LoadUint64(&g.rev)&graphSealedBit != 0
}

// SnapshotToken atomically returns g's current (rev, sealed) pair for O(1) derived-index validation.
func (g *Graph) SnapshotToken() (rev uint64, sealed bool) {
	if g == nil {
		return 0, false
	}
	v := atomic.LoadUint64(&g.rev)
	return v &^ graphSealedBit, v&graphSealedBit != 0
}

// BumpRev advances g's mutation revision and clears any snapshot-sealed bit so derived caches
// invalidate immediately on in-place graph writes.
func (g *Graph) BumpRev() uint64 {
	if g == nil {
		return 0
	}
	for {
		old := atomic.LoadUint64(&g.rev)
		next := ((old &^ graphSealedBit) + 1) &^ graphSealedBit
		if next == 0 {
			next = 1
		}
		if atomic.CompareAndSwapUint64(&g.rev, old, next) {
			return next
		}
	}
}

// SealSnapshot marks g as an immutable published snapshot (idempotent and concurrent-safe).
// When rev is 0 it assigns revision 1 alongside the sealed bit so SnapshotToken is non-zero.
func (g *Graph) SealSnapshot() uint64 {
	if g == nil {
		return 0
	}
	for {
		old := atomic.LoadUint64(&g.rev)
		if old&graphSealedBit != 0 {
			return old &^ graphSealedBit
		}
		rev := old &^ graphSealedBit
		if rev == 0 {
			rev = 1
		}
		if atomic.CompareAndSwapUint64(&g.rev, old, rev|graphSealedBit) {
			return rev
		}
	}
}

// Node is an entity.
type Node struct {
	ID         string            `json:"id"` // n-<type>-<n>, or "me"
	Type       string            `json:"type"`
	Name       string            `json:"name"`
	Aliases    []Alias           `json:"aliases,omitempty"`
	Refs       []string          `json:"refs,omitempty"` // "<kind>/<id>" of knowledge-base entities it is
	MergedInto string            `json:"merged_into,omitempty"`
	Status     string            `json:"status"` // candidate | active | not_entity
	Created    string            `json:"created"`
	LastSeen   string            `json:"last_seen"`
	Attrs      map[string]string `json:"attrs,omitempty"` // task: due, status (open | done | dropped)
}

// Alias is a name a node went by, with the line that used it that way.
type Alias struct {
	Name     string    `json:"name"`
	Evidence *Evidence `json:"evidence,omitempty"`
	From     string    `json:"from,omitempty"`
}

// Assertion is a relation.
type Assertion struct {
	ID         string            `json:"id"` // sha1(s, p, o, first evidence anchor)
	S          string            `json:"s"`
	P          string            `json:"p"`
	O          string            `json:"o"`
	Attrs      map[string]string `json:"attrs,omitempty"`
	ValidFrom  string            `json:"valid_from"`
	ValidTo    string            `json:"valid_to,omitempty"`
	Observed   string            `json:"observed"`
	Status     string            `json:"status"` // candidate | active | stale | superseded | retracted | rejected
	Confidence string            `json:"confidence"`
	Source     string            `json:"source"` // extract | user | kb_import | rule
	Supersedes string            `json:"supersedes,omitempty"`
	Evidence   []Evidence        `json:"evidence"`
	Flags      []string          `json:"flags,omitempty"`
	Prompt     string            `json:"prompt,omitempty"`
	Ruleset    string            `json:"ruleset,omitempty"`
}

// MergeRec is a merge of one node into another; undoing it makes the node stand alone again. Assertions and
// aliases keep pointing at the node they were made about, which is what makes the undo exact.
type MergeRec struct {
	From     string `json:"from"`
	Into     string `json:"into"`
	At       string `json:"at"`
	Proposal string `json:"proposal,omitempty"`
	Undone   string `json:"undone,omitempty"`
}

func (g *Graph) init() {
	if g.Nodes == nil {
		g.Nodes = map[string]*Node{}
	}
	if g.Assertions == nil {
		g.Assertions = map[string]*Assertion{}
	}
}

// Resolve follows merges to the node that stands for id now.
func (g *Graph) Resolve(id string) string {
	for i := 0; i < 32; i++ {
		n := g.Nodes[id]
		if n == nil || n.MergedInto == "" {
			return id
		}
		id = n.MergedInto
	}
	return id
}

// About returns the assertions where id (or a node merged into it) is subject or object, in order.
func (g *Graph) About(id string, keep func(*Assertion) bool) []*Assertion {
	id = g.Resolve(id)
	var out []*Assertion
	for _, a := range g.Assertions {
		if (g.Resolve(a.S) == id || g.Resolve(a.O) == id) && (keep == nil || keep(a)) {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ValidFrom != out[j].ValidFrom {
			return out[i].ValidFrom > out[j].ValidFrom
		}
		return out[i].ID < out[j].ID
	})
	return out
}
