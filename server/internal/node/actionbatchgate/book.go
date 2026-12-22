// Package actionbatchgate owns the connection-local, in-memory approval ledger.
//
//persona:layer application
package actionbatchgate

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/actionbatch"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Book is scoped to a single Node, never the proxy that can survive it.
// Entries contain only hashes and audit coordinates, never drafts or credentials.
type Book struct {
	mu      sync.Mutex
	batches map[wireids.InteractionID]*batch
}

type batch struct {
	generation uint64
	machine    wireids.MachineID
	session    wireids.SessionID
	until      time.Time
	epoch      uint64
	items      []slot
}

type slot struct {
	request [32]byte
	state   uint8
}

const (
	inspected = iota // no authority until a separate authenticated approval arrives
	issued
	armed
	consumed
)

var ErrUnavailable = errors.New("exact action batch unavailable")

func (book *Book) Reset() {
	book.mu.Lock()
	defer book.mu.Unlock()
	clear(book.batches)
}

func (book *Book) prune(now time.Time) {
	for id, b := range book.batches {
		if !now.Before(b.until) {
			delete(book.batches, id)
		}
	}
}

// Prepare records only a bounded, non-executable inspection. Approval must
// arrive on the same connection and match the entire ordered list.
func (book *Book) Prepare(b proto.ActionBatch, machine string, epoch, generation uint64, gates []proto.CommandGate, approve bool) error {
	if machine == "" || machine != string(b.MachineID) || strings.TrimSpace(string(b.SessionID)) == "" || b.InteractionID == "" ||
		len(b.Items) < 1 || len(b.Items) > actionbatch.MaxItems || len(gates) != len(b.Items) {
		return ErrUnavailable
	}
	next := &batch{machine: b.MachineID, session: b.SessionID, until: b.ExpiresAt, generation: generation, epoch: epoch}
	seen := make(map[[32]byte]bool)
	for i, a := range b.Items {
		adapter, known := actionbatch.For(a.Connector)
		if !known || gates[i].Command != a.Command || gates[i].Auth == nil || execpolicy.GatePathPrefix(gates[i].PathPrefix) != "/agent/v1" || gates[i].Relay {
			return ErrUnavailable
		}
		_, _, _, valid := adapter.Inspect(a)
		hash, bound := actionbatch.Fingerprint(a)

		if !valid || !bound || seen[hash] {
			return ErrUnavailable
		}
		seen[hash] = true
		next.items = append(next.items, slot{request: hash, state: inspected})
	}
	book.mu.Lock()
	defer book.mu.Unlock()
	now := time.Now()
	book.prune(now)
	if !now.Before(b.ExpiresAt) || b.ExpiresAt.After(now.Add(actionbatch.MaxLifetime)) {
		return ErrUnavailable
	}
	old := book.batches[b.InteractionID]
	if !approve {
		if old != nil || len(book.batches) >= 128 {
			return ErrUnavailable
		}
		if book.batches == nil {
			book.batches = make(map[wireids.InteractionID]*batch)
		}
		book.batches[b.InteractionID] = next
		return nil
	}
	if old == nil || old.machine != next.machine || old.session != next.session || old.generation != generation || old.epoch != epoch || !old.until.Equal(next.until) || len(old.items) != len(next.items) {
		return ErrUnavailable
	}
	for i, item := range next.items {
		if old.items[i] != item {
			return ErrUnavailable
		}
	}
	// Never leave two live authorizations for one identical command in
	// the same conversation. A retry must not pick a different card.
	for _, other := range book.batches {
		if other == old || other.machine != old.machine || other.session != old.session || other.epoch != epoch || other.generation != generation {
			continue
		}
		for _, item := range other.items {
			if (item.state == issued || item.state == armed) && seen[item.request] {
				return ErrUnavailable
			}
		}
	}
	for i := range old.items {
		old.items[i].state = issued
	}
	return nil
}

// Arm and Consume perform separate compare-and-transition operations. A second
// hook cannot arm an armed slot, and a direct HTTP request cannot use an issued one.
func (book *Book) Arm(machine, session string, epoch, generation uint64, a proto.ExternalAction, received func(string) bool) (proto.LarkLetThrough, bool) {
	return book.advance(machine, session, epoch, generation, a, issued, received)
}
func (book *Book) Consume(machine, session string, epoch, generation uint64, a proto.ExternalAction) (proto.LarkLetThrough, bool) {
	return book.advance(machine, session, epoch, generation, a, armed, nil)
}
func (book *Book) advance(machine, session string, epoch, generation uint64, a proto.ExternalAction, from uint8, received func(string) bool) (proto.LarkLetThrough, bool) {
	var none proto.LarkLetThrough
	if machine == "" || session == "" {
		return none, false
	}
	key, ok := actionbatch.Fingerprint(a)
	if !ok {
		return none, false
	}
	book.mu.Lock()
	defer book.mu.Unlock()
	book.prune(time.Now())
	for id, b := range book.batches {
		if machine != string(b.machine) || session != string(b.session) || b.generation != generation || b.epoch != epoch {
			continue
		}
		for i, s := range b.items {
			if s.state == from && s.request == key {
				if from == issued {
					// A lost install response must not silently authorize a send.
					// Do not hold the ledger lock across the authenticated round trip.
					book.mu.Unlock()
					ok := received != nil && received(string(id))
					book.mu.Lock()
					if !ok || book.batches[id] != b || b.items[i] != s || !time.Now().Before(b.until) {
						return none, false
					}
					b.items[i].state = armed
				} else {
					b.items[i].state = consumed
				}
				return proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: string(id), BatchItem: i + 1}, true
			}
		}
	}
	return none, false
}

// HTTP must route the exact path and account the hook saw. In particular
// net/http strips headers named by Connection before proxying a request.
func ExactHTTP(r *http.Request, g proto.CommandGate, rest, path, accountHeader string) bool {
	if r.Method != "POST" || "/"+rest != execpolicy.GatePathPrefix(g.PathPrefix)+path || len(r.Header.Values("Connection")) != 0 || len(r.Trailer) != 0 {
		return false
	}
	for _, k := range g.Headers {
		switch k {
		case "accept", "content-type", "accept-encoding", "accept-language", "user-agent", "origin":
			continue // standard proxy headers; ServeHTTP already validated the JSON content type
		}
		if values := r.Header.Values(k); len(values) > 1 || len(values) == 1 && (k != accountHeader || values[0] == "") {
			return false
		}
	}
	return true
}
