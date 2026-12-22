package logicalhistory

import (
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/proto"
)

// SegmentGenerations records each contributing machine that supplied a
// complete list. Publication owns the map and retains it after a good send.
type SegmentGenerations map[string]*byte

// Current rejects a snapshot if a contributing connection changed while its
// rows were being projected or decorated.
func (segments SegmentGenerations) Current(devs ports.Devices) bool {
	for id, generation := range segments {
		if PublicationGeneration(devs, id) != generation {
			return false
		}
	}
	return true
}

// ReadSnapshot distinguishes a missing machine from a failed read. Only a
// publication needs to collect the active segment generations. The physical
// source and pruning gates stay independent of those generations.
func ReadSnapshot(devs ports.Devices, machine string, buf []proto.Session, useLastGood bool, segments SegmentGenerations) ([]proto.Session, bool, bool, bool) {
	if devs == nil {
		return buf[:0], true, true, true
	}
	if d, ok := devs.(*LogicalDevices); ok {
		list, found, complete, sourceComplete, err := d.ReadSessionsSnapshot(buf[:0], machine, useLastGood, segments)
		if err != nil {
			return buf[:0], false, false, false
		}
		return list, found || !d.Devices.Has(machine), complete, sourceComplete
	}
	list, found, complete := fleetinventory.SnapshotDeviceSessions(devs, buf[:0], machine)
	return list, found || !devs.Has(machine), complete, complete
}
