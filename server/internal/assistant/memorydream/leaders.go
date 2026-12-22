package memorydream

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
)

// LeadersSwitchKey is the opt-in store setting for feeding direction-leader corrections into memory dreaming.
// It lives in the component's own settings key rather than the root Settings profile, so the root package needs no
// new profile field. Unset or unreadable defaults to off.
const LeadersSwitchKey = "assistant.memory_dreaming_leaders"

// leadersEnabled reads the opt-in switch from the component store. Failing closed (missing key or read error) keeps
// the pass off.
func leadersEnabled(ctx context.Context, store Store) bool {
	if store == nil {
		return false
	}
	var on bool
	ok, err := store.Setting(ctx, LeadersSwitchKey, &on)
	if err != nil || !ok {
		return false
	}
	return on
}

// leaderTargetsFromSeats maps active supervision seats to internal dream candidates using the same scope and machine
// rules the root used before the mapping moved into the component: only active direction seats, excluding the main
// chat, space supervisors and outside directions; an empty projection machine_id is resolved through the root's
// authoritative conversation-machine lookup before falling back to the binding machine. The seats come from the
// root's own supervisionstore.Directory, which already applies the restricted-origin safety filter at load time, so
// this does not re-implement that filtering.
func leaderTargetsFromSeats(ctx context.Context, seats []supervisionstore.Record, b Binding) []dreamLeaderTarget {
	out := make([]dreamLeaderTarget, 0, len(seats))
	for _, seat := range seats {
		if seat.ID == "" || seat.ID == b.main || !seat.IsDirection() || len(seat.Outside) > 0 {
			continue
		}
		host := seat.MachineID
		if host == "" && b.leaderMachine != nil {
			host = b.leaderMachine(ctx, seat.ID)
		}
		if host == "" {
			host = b.machine
		}
		out = append(out, dreamLeaderTarget{machine: host, session: seat.ID})
	}
	return out
}

// leaderTargets reads active seats through the shared supervised directory and maps them in the component. The
// directory is the same value the root constructs with its restricted-origin closure; no second safety filter is
// written here.
func leaderTargets(ctx context.Context, dir supervisionstore.Directory, b Binding) []dreamLeaderTarget {
	seats, err := dir.ActiveSupervisors(ctx)
	if err != nil {
		return nil
	}
	return leaderTargetsFromSeats(ctx, seats, b)
}
