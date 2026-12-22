package sessionspatch

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ResetArchived requests a new archive after a Hub handshake, even when a
// machine published its primary list before FleetUp.
func (h *History) ResetArchived() { h.archived = nil }

// archivedSent is what was told of a machine's archived rows last (fleet.archived): the record set and listed keys the archive's own rows came from (archiveTail), the reviewers left out, and the node's archived rows by the length and SHA-256 of their JSON. While it is the same, the archive's rows are not made again, let alone told.
type archivedSent struct {
	of     *map[string]archiveread.Record
	listed string
	hidden string
	n      int
	sum    [sha256.Size]byte
}

// TellArchived tells the hub machine's archived rows (fleet.archived) when they are not what it was told last, the reviewers in hide left out as from the list. sentMu is held.
func (h *History) TellArchived(machine string, part archiveread.Part, hide map[[2]string]bool, attach func(string, []proto.Session), tell func(string, any) error) bool {
	var hidden []string
	for k := range hide {
		if k[0] == machine {
			hidden = append(hidden, k[1])
		}
	}
	sort.Strings(hidden)
	rows := make([]proto.Session, 0, len(part.Rows))
	for _, r := range part.Rows {
		if !hide[[2]string{machine, r.SessionID}] {
			rows = append(rows, r)
		}
	}
	b, _ := json.Marshal(rows)
	sent := archivedSent{of: part.Of, listed: part.Listed, hidden: strings.Join(hidden, "\n"), n: len(b), sum: sha256.Sum256(b)}
	if last, ok := h.archived[machine]; ok && last == sent {
		return true
	}
	rows = slices.Grow(rows, len(part.Keys))
	release := part.Read()
	for _, key := range part.Keys {
		if r := archiveread.Row(part.Records[key]); !hide[[2]string{machine, r.SessionID}] {
			rows = append(rows, r)
		}
	}
	release()
	if h.archived == nil {
		h.archived = map[string]archivedSent{}
	}
	attach(machine, rows)
	if err := tell(assistantwire.EventFleetArchived, assistantwire.FleetArchived{
		MachineID: wireids.MachineID(machine),
		Sessions:  rows,
	}); err != nil {
		delete(h.archived, machine)
		return false
	}
	h.archived[machine] = sent
	return true
}
