package dispatchcontrol

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// InitialPermit authorizes only an unfenced initial route proposal. Project and
// attempt checks are already part of StartSnapshot; the lease ties the gate to it.
func InitialPermit(_ context.Context, q Snapshot) Gate {
	return Gate{Authorized: !q.Locked && q.Kind != "unknown" && q.Kind != "", Budget: true, Lease: q.Attempt}
}

type InitialProfileFunc func(context.Context) (*assistantwire.ModelProfile, error)
type InitialRouteSink func(role, route, launcher, model, effort string)

// InitialRouteCommit resolves a validated proposal against the active profile and
// hands the exact candidate to the root start path.
func InitialRouteCommit(profile InitialProfileFunc, sink InitialRouteSink) func(context.Context, Snapshot, Proposal) error {
	return func(ctx context.Context, q Snapshot, p Proposal) error {
		prof, err := profile(ctx)
		if err != nil {
			return err
		}
		role, route, launcher, model, effort, err := ResolveInitialRoute(q, p, prof)
		if err != nil {
			return err
		}
		sink(role, route, launcher, model, effort)
		return nil
	}
}

// ResolveInitialRoute maps a validated alias back to the exact profile candidate
// that Initial projected. It never synthesizes a missing candidate.
func ResolveInitialRoute(q Snapshot, p Proposal, profile *assistantwire.ModelProfile) (role, route, launcher, model, effort string, err error) {
	if profile == nil || p.Action != "route" || p.Route == "" || q.Locked {
		return "", "", "", "", "", ErrRejected
	}
	role = Role(q.Kind, "", profile.Tiers)
	if role == "" {
		return "", "", "", "", "", ErrRejected
	}
	index := slices.Index(q.Routes, p.Route)
	if index < 0 {
		return "", "", "", "", "", ErrRejected
	}
	list := profile.Tiers[role].List()
	if index >= len(list) {
		return "", "", "", "", "", ErrRejected
	}
	c := list[index]
	if c.Launcher == "" || c.Model == "" {
		return "", "", "", "", "", ErrRejected
	}
	return role, p.Route, c.Launcher, c.Model, c.Effort, nil
}
