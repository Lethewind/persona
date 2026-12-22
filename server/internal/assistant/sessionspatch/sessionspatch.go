// Package sessionspatch prepares fleet.sessions snapshots and patches for the manager's hub connection.
//
//persona:layer library
package sessionspatch

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"slices"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// History keeps each machine's last list as seen by the hub, with one encoding buffer shared by all machines.
// Its zero value is ready to use. The caller serializes access through delivery.
type History struct {
	sent     map[string]sentList
	archived map[string]archivedSent
	sources  map[string]source
	enc      bytes.Buffer
}

// Reset forgets all the lists on a new connection and retains the encoding buffer.
func (h *History) Reset() {
	h.sent, h.sources, h.archived = nil, nil, nil
}

// Forget drops one machine's list so the next publication starts with a whole list.
func (h *History) Forget(machine string) { delete(h.sent, machine) }

// Prepare records the next list to send and returns its event and payload. An empty event means there is nothing to
// send. On a failed write to a patch-capable hub, the caller must forget the machine's list.
func (h *History) Prepare(msg assistantwire.FleetSessions, patches bool) (string, rpc.Marshaled) {
	// Compare json.Marshal's bytes by length and SHA-256 so unchanged lists need neither a send nor a retained copy
	// (#3197: 3.6 MB at 20 computers of 200 sessions, when each computer's last bytes were kept).
	h.enc.Reset()
	var b []byte // nil when the list does not encode, as json.Marshal gives
	var told sentList
	machine := string(msg.MachineID)
	last := h.sent[machine]
	if jsonv2.MarshalWrite(&h.enc, msg, json.DefaultOptionsV1()) == nil {
		told.listDigest = digestList(h.enc.Bytes())
		if told.listDigest == last.listDigest {
			return "", nil
		}
		b = h.enc.Bytes()
	} else if last.n == 0 {
		return "", nil
	}
	event := assistantwire.EventFleetSessions
	if patches && b != nil {
		var patch []byte
		told.patch, patch = patchFleetSessions(msg, b, last.patch)
		if patch != nil {
			event, b = assistantwire.EventFleetSessionsPatch, patch
		}
	}
	if event == assistantwire.EventFleetSessions {
		b = bytes.Clone(b) // enc is the next list's: what is told is never written again
	}
	if h.sent == nil {
		h.sent = map[string]sentList{}
	}
	h.sent[machine] = told
	// As json.Marshal wrote them (rpc.Marshaled): the bus puts them into its line as they are. As json.RawMessage its
	// encoder checked and copied the whole list twice more to write the same line. A nil payload is told as null.
	return event, rpc.Marshaled(b)
}

type listDigest struct {
	n   int
	sum [sha256.Size]byte
}

func digestList(b []byte) listDigest { return listDigest{n: len(b), sum: sha256.Sum256(b)} }

// sentList is what the hub holds of one machine, as far as the manager can tell. A zero digest is no list or an
// encoding failure (told as null). An older hub needs only the whole list's digest.
type sentList struct {
	listDigest
	patch *sentListPatch
}

// sentListPatch keeps one digest per row, in addition to the ids in order and the two list fields' digests.
// None of it refers to the encoded list's bytes.
type sentListPatch struct {
	rows          map[wireids.SessionID]listDigest
	order         []wireids.SessionID
	muted, spaces listDigest
	patches       int
}

// patchFleetSessions indexes the rows exactly as they were encoded in full. If last is known, it also returns
// the patch that turns it into full. A list without a usable index is sent whole and leaves no patch base.
func patchFleetSessions(msg assistantwire.FleetSessions, full []byte, last *sentListPatch) (*sentListPatch, []byte) {
	if len(full) > bus.MaxMessage-assistantwire.FleetSessionsEnvelopeBytes {
		return nil, nil // a patch must not bypass the whole list's bus limit
	}
	rest, rows, ok := proto.ScanSessionList(full)
	if !ok || len(rows) != len(msg.Sessions) {
		return nil, nil // includes sessions:null, which is distinct from sessions:[]
	}
	var fields struct {
		Muted  json.RawMessage `json:"muted"`
		Spaces json.RawMessage `json:"spaces"`
	}
	if json.Unmarshal(rest, &fields) != nil {
		return nil, nil
	}
	next := &sentListPatch{
		rows:   make(map[wireids.SessionID]listDigest, len(rows)),
		order:  make([]wireids.SessionID, len(rows)),
		muted:  digestList(fields.Muted),
		spaces: digestList(fields.Spaces),
	}
	p := assistantwire.FleetSessionsPatch{MachineID: msg.MachineID, Rows: make(map[wireids.SessionID]assistantwire.FleetSessionRow)}
	for i, row := range rows {
		id := wireids.SessionID(msg.Sessions[i].SessionID)
		if _, twice := next.rows[id]; twice || id == "" || !utf8.ValidString(string(id)) {
			return nil, nil
		}
		digest := digestList(row)
		next.rows[id], next.order[i] = digest, id
		if last != nil && last.rows[id] != digest {
			p.Rows[id] = assistantwire.FleetSessionRow(row)
		}
	}
	if last == nil {
		return next, nil
	}
	p.Base = &last.patches
	if !slices.Equal(next.order, last.order) {
		p.Order = &next.order
	}
	if next.muted != last.muted {
		if msg.Muted == nil {
			msg.Muted = []string{}
		}
		p.Muted = &msg.Muted
	}
	if next.spaces != last.spaces {
		if msg.Spaces == nil {
			msg.Spaces = []assistantwire.FleetSpace{}
		}
		p.Spaces = &msg.Spaces
	}
	b, err := json.Marshal(p)
	const patchEnvelopeBytes = assistantwire.FleetSessionsEnvelopeBytes +
		len(assistantwire.EventFleetSessionsPatch) - len(assistantwire.EventFleetSessions)
	if err != nil || len(b) > bus.MaxMessage-patchEnvelopeBytes {
		return next, nil
	}
	next.patches = last.patches + 1
	return next, b
}
