package archive

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/proto"
)

// quietFacts are the fail-closed ownership and protection facts for a quiet-run
// archive. Known fields are false whenever their authoritative read failed.
type quietFacts struct {
	SettingsKnown   bool
	Main            string
	Background      string
	Pinned          []string
	SupervisorKnown bool
	Supervisor      string
	OriginKnown     bool
	Origin          string
	HumanKnown      bool
	HumanSpoke      bool
}

// Protected reports whether every fact needed to hide this conversation is
// known and none of the human/role protections applies.
func (f quietFacts) protected(id string) bool {
	return f.SettingsKnown && f.SupervisorKnown && f.OriginKnown && f.HumanKnown &&
		f.Origin == "task" && f.Main != id && f.Background != id &&
		!slices.Contains(f.Pinned, id) &&
		f.Supervisor == "" && !f.HumanSpoke
}

type quietProfile struct {
	Main                 string `json:"main"`
	BackgroundSupervisor string `json:"background_supervisor"`
	Pinned               []struct {
		ConversationID string `json:"conversation_id"`
		MachineID      string `json:"machine_id"`
	} `json:"pinned_conversations"`
}

type quietOrigin struct {
	MachineID string `json:"machine_id"`
	Origin    string `json:"origin"`
}

// loadQuietFacts reads the durable protection records and the supervisor
// directory. A missing settings or origin document is a known empty record; a
// read error, unavailable human-message table or stale supervisor directory is
// not safety evidence and makes Protected false.
func loadQuietFacts(ctx context.Context, store any, seats supervisionstore.Directory, machine, id string) quietFacts {
	f := quietFacts{}
	st, ok := store.(interface {
		Setting(context.Context, string, any) (bool, error)
	})
	if !ok {
		return f
	}
	var profile quietProfile
	if _, err := st.Setting(ctx, "assistant", &profile); err != nil {
		return f
	}
	f.SettingsKnown = true
	f.Main, f.Background = profile.Main, profile.BackgroundSupervisor
	for _, pin := range profile.Pinned {
		f.Pinned = append(f.Pinned, pin.ConversationID)
	}
	seat, known, err := seats.ActiveSupervisorKnown(ctx, id)
	if err != nil {
		return f
	}
	f.SupervisorKnown = known
	if known {
		f.Supervisor = seat.ID
	}
	var origins map[string]quietOrigin
	if _, err := st.Setting(ctx, "assistant.origins", &origins); err != nil {
		return f
	}
	f.OriginKnown = true
	if origin := origins[id]; origin.MachineID == "" || origin.MachineID == machine {
		f.Origin = origin.Origin
	}
	_, f.HumanSpoke, f.HumanKnown = LastHumanMessageAt(ctx, store, machine, id)
	return f
}

// CheckQuiet atomically serializes user activity with the final session/fact
// checks and the archive settings commit. expectedRev and expectedUpdatedAt
// are the terminal quiet-turn fence observed by the scheduler.
func (a *Archive) CheckQuiet(
	ctx context.Context,
	store any,
	seats supervisionstore.Directory,
	lookup func(context.Context, string, string) (proto.Session, bool),
	machine, id string,
	expectedRev int64,
	expectedUpdatedAt time.Time,
) (bool, error) {
	expectedGeneration := a.activity.generation(machine, id)
	return a.checkedSet(ctx, checkedArchiveRequest{
		Machine: machine, ID: id, On: true, By: "schedule_quiet", Generation: expectedGeneration,
		Check: func(checkCtx context.Context) (bool, error) {
			facts := loadQuietFacts(checkCtx, store, seats, machine, id)
			current, ok := lookup(checkCtx, machine, id)
			if !ok || !facts.protected(id) || current.Archived || current.IsDeleted() ||
				!scheduledrun.QuietRunSession(current) || current.Rev != expectedRev ||
				!current.UpdatedAt.Equal(expectedUpdatedAt) {
				return false, nil
			}
			return true, nil
		},
	})
}
