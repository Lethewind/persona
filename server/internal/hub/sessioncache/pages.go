package sessioncache

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Keep one contiguous prefix per machine. Only a fresh offer from the same manager
// can carry that prefix across a handshake. Data pages never start a revision.
type fleetSessionPages struct {
	epoch    *byte
	attempt  uint64
	owner    string
	revision string
	size     int
	data     []byte
}

// Keep the high water mark so a late offer cannot restart a superseded attempt.
func (s *fleetSessionPages) discard() {
	*s = fleetSessionPages{epoch: s.epoch, attempt: s.attempt}
}

// Page acknowledges a prefix only for its current attempt. The caller holds the machine's
// list lock through take, just as it does for an ordinary fleet.sessions event.
func (b *FleetList) Page(epoch *byte, owner string, page assistantwire.FleetSessionsPage, take PublishList) (assistantwire.FleetSessionsProgress, error) {
	var progress assistantwire.FleetSessionsProgress
	invalid := &rpc.Error{Code: bus.CodeInvalidParams, Message: "invalid or stale fleet session page"}
	if page.MachineID == "" || page.Size <= 0 || page.Size > assistantwire.MaxFleetSessionsBytes ||
		page.Attempt == 0 || len(page.Revision) != 2*sha256.Size {
		return progress, invalid
	}
	s := &b.pages
	same := s.owner == owner && s.revision == page.Revision && s.size == page.Size
	if len(page.Data) == 0 {
		if page.Offset != 0 || s.epoch == epoch && page.Attempt <= s.attempt {
			return progress, invalid
		}
		if !same {
			*s = fleetSessionPages{owner: owner, revision: page.Revision, size: page.Size}
		}
		s.epoch, s.attempt = epoch, page.Attempt
		return assistantwire.FleetSessionsProgress{Next: len(s.data)}, nil
	}
	if !same || s.epoch != epoch || s.attempt != page.Attempt ||
		page.Offset != len(s.data) || len(page.Data) > s.size-len(s.data) {
		return progress, invalid
	}
	s.data = append(s.data, page.Data...)
	if len(s.data) < s.size {
		return assistantwire.FleetSessionsProgress{Next: len(s.data)}, nil
	}
	full := s.data
	s.discard()
	sum := sha256.Sum256(full)
	if hex.EncodeToString(sum[:]) != page.Revision {
		return progress, invalid
	}
	p, rows, err := DecodeFleetList(full)
	if err != nil || p.MachineID != page.MachineID || !take(p, rows, nil, 0) {
		return progress, invalid
	}
	return assistantwire.FleetSessionsProgress{Next: len(full)}, nil
}
