package switchflow

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// EngineUnsupported is the refusal for a session that cannot switch engines.
func EngineUnsupported(why string) error {
	return refuse(proto.CodeSwitchUnsupported, "%s", "only a Claude Code, Codex, or Antigravity Agent running in a terminal Persona drives can switch to another engine: "+why)
}

// SwitchUnsupported is the refusal for a launcher switch that cannot run.
func SwitchUnsupported(why string) error {
	return refuse(proto.CodeSwitchUnsupported, "%s", "only a Claude Code Agent running in a terminal can switch to another launcher: "+why)
}

// SwitchUnderWay is the refusal while a switch is already moving.
func SwitchUnderWay() error {
	return refuse(proto.CodeSwitchUnderWay, "the agent is moving to another launcher right now: try again once it runs")
}

// AsSwitchError keeps a coded switch_* error, otherwise classifies err as unsupported.
func AsSwitchError(err error, unsupported func(why string) error) error {
	if err == nil {
		return nil
	}
	var re *rpc.Error
	if errors.As(err, &re) && strings.HasPrefix(re.Code, "switch_") {
		return err
	}
	if unsupported == nil {
		return err
	}
	return unsupported(err.Error())
}

// cdFirstKey marks a start that changes directory before its typed command.
type cdFirstKey struct{}

// withCdFirst marks ctx for a cd-first switch start.
func withCdFirst(ctx context.Context) context.Context {
	return context.WithValue(ctx, cdFirstKey{}, true)
}

// CdFirst reports whether ctx carries the cd-first marker.
func CdFirst(ctx context.Context) bool { v, _ := ctx.Value(cdFirstKey{}).(bool); return v }

// engineHistoryKey carries earlier engine stretches into a switch start.
type engineHistoryKey struct{}

// withEngineHistory attaches legs to ctx.
func withEngineHistory(ctx context.Context, legs []proto.EngineLeg) context.Context {
	return context.WithValue(ctx, engineHistoryKey{}, slices.Clone(legs))
}

// EngineHistoryOf returns the attached legs.
func EngineHistoryOf(ctx context.Context) ([]proto.EngineLeg, bool) {
	legs, ok := ctx.Value(engineHistoryKey{}).([]proto.EngineLeg)
	return slices.Clone(legs), ok
}

// takenUp reports whether a session a switch left at `left` has since been
// taken up: it is live again, or a newer pending switch was picked after left.
func takenUp(live bool, pendingAt time.Time, hasPending bool, left time.Time) bool {
	if live {
		return true
	}
	return hasPending && pendingAt.After(left)
}

// launcherPick is the pure classification of the lock-held launcher
// switch decision. The root supplies the current ownership and pending state;
// the leaf returns the branch the Node should take.
type launcherPick struct {
	OwnLauncher  string
	FromLauncher string
	Requested    string
	OffLauncher  bool
	Checked      bool

	HasWaiting      bool
	WaitingLauncher string
}

// pickProceeds is the resulting branch.
const (
	pickProceeds = iota
	pickStale
	pickCancels
)

// decidePick applies the exact stale/cancel/back predicates from
// Flow.Pick after the input turn is taken.
func decidePick(d launcherPick) int {
	back := d.Requested == d.OwnLauncher && d.OffLauncher && (!d.HasWaiting || d.WaitingLauncher == d.OwnLauncher)
	if d.FromLauncher != "" && d.FromLauncher != d.OwnLauncher {
		return pickStale
	}
	if (d.Requested != d.OwnLauncher || back) && !d.Checked {
		return pickStale
	}
	if d.Requested == d.OwnLauncher && !back {
		return pickCancels
	}
	return pickProceeds
}
