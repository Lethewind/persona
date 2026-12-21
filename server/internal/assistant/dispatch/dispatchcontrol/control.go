// Package dispatchcontrol validates untrusted dispatch advice before a hub-owned action.
//
//persona:layer library
package dispatchcontrol

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

type Snapshot = assistantwire.DispatchSnapshot

type Proposal = assistantwire.DispatchProposal

func Digest(parts ...string) string {
	b, _ := json.Marshal(parts)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func WithActionKey(s Snapshot) Snapshot {
	s.Schema = 1
	s.Key = ""
	b, _ := json.Marshal(s)
	s.Key = Digest(string(b))
	return s
}

var identifier = lazyre.New("^[a-zA-Z0-9_.-]{1,80}$")

func decode(b []byte, out any) bool {
	if len(b) > 4096 {
		return false
	}
	return StrictJSON(b, out) == nil
}

var ErrRejected = errors.New("dispatch proposal rejected")

func Validate(s Snapshot, b []byte) (Proposal, error) {
	var p Proposal
	if !decode(b, &p) || s.Schema != 1 || s.Todo == "" || s.Requirements == "" || s.Revision == "" || s.Attempt == "" || s.Policy == "" || s.Key != WithActionKey(s).Key || p.Schema != 1 || p.Key != s.Key || p.Revision != s.Revision || p.Policy != s.Policy || !identifier.MatchString(p.Reason) || s.Failures != nil && *s.Failures < 0 {
		return Proposal{}, ErrRejected
	}
	if p.Action == "keep" && p.Route == "" {
		return p, nil
	}
	// Stall observations never authorize corrective actions, even after the review window.
	if s.Signal == "stalled" || s.Locked || s.Kind == "unknown" || s.Kind == "" {
		return Proposal{}, ErrRejected
	}
	if s.Phase == "initial" && s.Signal == "none" && p.Action == "route" && p.Route != "" && slices.Contains(s.Routes, p.Route) {
		return p, nil
	}
	if s.Phase != "execution" || s.Trigger == "" {
		return Proposal{}, ErrRejected
	}
	if p.Route == "" && (s.Signal == "external" && p.Action == "wait" || s.Signal == "decision" && p.Action == "ask") {
		return p, nil
	}
	if s.Failure == "" {
		return Proposal{}, ErrRejected
	}
	quality := s.Signal == "quality" && s.Failures != nil
	if quality && *s.Failures == 1 && p.Action == "retry" && p.Route == "" {
		return p, nil
	}
	i := slices.Index(s.Routes, s.Current)
	if quality && *s.Failures == 2 && p.Action == "handoff" && i >= 0 && i+1 < len(s.Routes) && p.Route == s.Routes[i+1] && p.Route != "" && p.Route != s.Current {
		return p, nil
	}
	return Proposal{}, ErrRejected
}

// Gate is populated only from hub state, never from the extension response.
type Gate = assistantwire.DispatchGate

// Commit must recheck the gate and version, consume the key and fence the old
// lease in the same transaction as the action. Never retry an uncertain write.
type Commit func(context.Context, Snapshot, Proposal, Gate, string) error

func Apply(ctx context.Context, s Snapshot, b []byte, g Gate, commit Commit) (Proposal, error) {
	p, err := Validate(s, b)
	if err != nil {
		return Proposal{}, err
	}
	if g.Mode == "shadow" || g.Mode == "off" || p.Action == "keep" {
		return p, nil
	}
	if g.Mode != "live" || !g.Authorized || !g.Budget || g.Lease == "" || commit == nil || ctx.Err() != nil {
		return Proposal{}, ErrRejected
	}
	key := s.Key
	switch p.Action {
	case "route":
		if !g.Route {
			return Proposal{}, ErrRejected
		}
	case "wait", "ask":
		if !g.Wait {
			return Proposal{}, ErrRejected
		}
	case "retry", "handoff":
		if !g.Handoff || !g.Escalation || !g.SafePoint || g.RequirementsAck != s.Requirements {
			return Proposal{}, ErrRejected
		}
		key = Digest(s.Todo, s.Failure)
	default:
		return Proposal{}, ErrRejected
	}
	return p, commit(ctx, s, p, g, key)
}

// Receipt only accepts evidence from the same request. Session defaults and
// requested settings are never substituted for missing response fields.
type Receipt = assistantwire.DispatchReceipt

func Match(want, got Receipt) string {
	if want.Request == "" || want.Request != got.Request || want.Model == "" || got.Model == "" {
		return "unknown"
	}
	if got.Model != want.Model {
		return "mismatch"
	}
	if want.Effort != "" && got.Effort == "" {
		return "unknown"
	}
	if want.Effort != "" && got.Effort != want.Effort {
		return "mismatch"
	}
	return "matched"
}
