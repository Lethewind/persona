package assistant

import (
	"context"
	"errors"
	"sync"

	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// RuntimeWrites is the single per-connection record of verified OS confinement.
// No claim from a companion can replace an unknown or invalidated policy.
type RuntimeWrites struct{ keys sync.Map }

// WriteSupport is a single observation of a runtime hello and connection.
type WriteSupport struct {
	confines, local, environment, boundary, profiles, ready bool
}

func ObserveWrites(agent, daemon string, remote, environment, boundary, profiles, ready bool) WriteSupport {
	local := !remote && daemon == ""
	return WriteSupport{confines: agent == "agy", local: local, environment: local && environment, boundary: boundary, profiles: profiles, ready: ready}
}

func (r WriteSupport) Confines() bool { return r.confines }

func (r WriteSupport) Profiles() bool { return r.local && r.profiles }

func (r WriteSupport) CanRefresh() bool { return r.Profiles() && r.confines && r.environment }

func (r *RuntimeWrites) Key(id string) string { return writeboundary.LoadConfinement(&r.keys, id) }

func (r *RuntimeWrites) Started(id string, p writeboundary.RuntimeProfile, main, agy bool) {
	if main && agy {
		writeboundary.StoreConfinement(&r.keys, id, p.ConfinementKey())
	}
}

func (r *RuntimeWrites) Sending(id string, p writeboundary.RuntimeProfile, main, agy bool) {
	if main && agy && !p.Sandboxed() {
		r.keys.Delete(id)
	}
}

func (r *RuntimeWrites) Sent(id string, p writeboundary.RuntimeProfile, main, agy, queued, steer bool) {
	if !queued && !steer {
		r.Started(id, p, main, agy)
	}
}

func (r *RuntimeWrites) Abandoned(id string) { r.keys.Delete(id) }

func (r *RuntimeWrites) Sync(support WriteSupport, snapshot execpolicy.Snapshot, pids map[string]int, reported map[string]bool, profiles map[string]string, valid func(string) bool) {
	if !support.confines || !support.environment || !support.ready || !support.boundary {
		return
	}
	cfg, _, known := snapshot.Boundary()
	allow := known && !cfg.IsZero() && cfg.OSSandbox
	writeboundary.SyncConfinementMap(&r.keys, allow, pids, reported, profiles, valid)
}

func (n Writes) Runtime(ctx context.Context, support WriteSupport, cwd string, main bool, dirs func() []string) (writeboundary.RuntimeProfile, error) {
	if !main {
		return writeboundary.RuntimeProfile{}, nil
	}
	cfg, generation, known := n.snapshot(ctx).Boundary()
	profile := writeboundary.NewRuntimeProfile(!cfg.IsZero(), known, generation, nil)
	if cfg.IsZero() {
		return profile, nil
	}
	if !support.boundary || !support.confines || !support.environment {
		return profile, errors.New("main conversation write boundary requires a compatible local Antigravity runtime")
	}
	active, err := n.runtimeProfile(cfg, cwd, known, generation, dirs)
	if err != nil {
		return profile, err
	}
	return active, nil
}

func (n Writes) runtimeProfile(cfg proto.AssistantWriteBoundary, cwd string, known bool, generation int64, dirs func() []string) (writeboundary.RuntimeProfile, error) {
	var sandbox []string
	var err error
	if cfg.OSSandbox && !cfg.IsZero() {
		sandbox, err = n.writeSandboxPrefix(cfg, cwd, writeboundary.AgyEngineRoots(dirs()))
	}
	key := writeboundary.ConfinementKey(n.home, !cfg.IsZero(), cfg.OSSandbox && len(sandbox) > 0, n.Roots(cfg, cwd))
	return writeboundary.NewRuntimeProfile(!cfg.IsZero(), known, generation, sandbox).WithConfinementKey(key), err
}

func (r *RuntimeWrites) Apply(params map[string]any, id string, profile writeboundary.RuntimeProfile, support WriteSupport) {
	writeboundary.ApplyRuntimeProfile(params, profile, support.Profiles())
	if !profile.Sandboxed() {
		r.keys.Delete(id)
	}
}

// Refresh blocks queued writes when the replacement sandbox could not be
// built. Forget the old key before the caller sends the mode change.
func (n Writes) Refresh(r *RuntimeWrites, support WriteSupport, cfg proto.AssistantWriteBoundary, generation int64, id, cwd string, dirs func() []string) (map[string]any, error) {
	p, err := n.runtimeProfile(cfg, cwd, true, generation, dirs)
	params := map[string]any{"session_id": id, "assistant": true}
	writeboundary.ApplyRuntimeProfile(params, p, support.Profiles())
	if err != nil {
		params["assistant_write_blocked"] = true
	}
	if err != nil || !p.Sandboxed() {
		r.keys.Delete(id)
	}
	return params, err
}
