package sessioncache

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// CountsWithHeld augments the index counts with the held/supervised-needs-You totals: the state count that drives
// the extra card-grading ids. The index and the per-machine ownership scope are supplied by the hub (the index is
// the shared transport index; the limited path counts each owned machine separately). This is the pure projection
// core of Hub.countsWithHeld; locking and the interaction read stay in the root. interactions is read after the
// index is counted, so the held totals are no older than the counts.
func CountsWithHeld(index *sessionlist.Index, opts sessionlist.Options, own []string, limited bool,
	interactions func() []proto.Interaction) (sessionlist.Counts, error) {
	var (
		counts sessionlist.Counts
		err    error
	)
	if limited {
		counts, err = sessionlist.OwnCounts(index, opts, own)
	} else {
		counts, err = index.Counts(opts)
	}
	if err != nil {
		return sessionlist.Counts{}, err
	}
	held, supervised := HeldNeedsIDs(interactions(), opts.CrossMachineHierarchy)
	if counts.State[proto.StateNeedsYou] == 0 {
		return counts, nil
	}
	count := func(ids []string) (int, error) {
		if len(ids) == 0 {
			return 0, nil
		}
		if !limited {
			return index.CountMatchingState(opts, proto.StateNeedsYou, ids)
		}
		n := 0
		for _, mid := range own {
			o := opts
			if o.Under != "" && o.UnderMachine == "" && o.CrossMachineHierarchy {
				o.UnderMachine = o.Machine
			}
			o.Machine, o.Cursor = mid, ""
			c, err := index.CountMatchingState(o, proto.StateNeedsYou, ids)
			if err != nil {
				return 0, err
			}
			n += c
		}
		return n, nil
	}
	if counts.HeldNeeds, err = count(held); err != nil {
		return sessionlist.Counts{}, err
	}
	if counts.SupervisorHeld, err = count(supervised); err != nil {
		return sessionlist.Counts{}, err
	}
	return counts, nil
}
