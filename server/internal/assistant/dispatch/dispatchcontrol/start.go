package dispatchcontrol

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type policyAdviceClient interface {
	DispatchPolicyAdvice(context.Context, json.RawMessage) (proto.ToolResult, bool)
}

func Advice(ctx context.Context, ext any, c Config, q Snapshot) ([]byte, error) {
	manager, ok := ext.(policyAdviceClient)
	if !ok || c.Provider != "dispatch-policy" {
		return nil, ErrRejected
	}
	raw, err := json.Marshal(q)
	if err != nil {
		return nil, err
	}
	result, ok := manager.DispatchPolicyAdvice(ctx, raw)
	if ctx.Err() != nil || result.IsError || len(result.Content) != 1 || result.Content[0].Type != "text" || !ok {
		return nil, ErrRejected
	}
	return []byte(result.Content[0].Text), nil
}

// Start observes in production. Only the isolated harness supplies a route writer.
func Start(ctx context.Context, ext any, prior string, permit func(context.Context, Snapshot) Gate, read func(context.Context) (string, error), snapshot func(context.Context, Config) (Snapshot, error), emit func(string, string, string, map[string]any), route func(context.Context, Snapshot, Proposal) error) func(string, string, string, string) {
	ctx, cancel := context.WithTimeout(ctx, 450*time.Millisecond)
	defer cancel()
	raw, err := read(ctx)
	if err != nil {
		return nil
	}
	cfg, err := Parse([]byte(raw))
	if err != nil || cfg.Mode == "off" || cfg.Mode == "live" && route == nil {
		return nil
	}
	q, err := snapshot(ctx, cfg)
	if err != nil {
		return nil
	}

	evaluate := func(ctx context.Context, commit Commit) (Proposal, error) {
		b, err := Advice(ctx, ext, cfg, q)
		if err != nil {
			return Proposal{}, err
		}
		g := Gate{Mode: cfg.Mode}
		if cfg.Mode == "live" {
			if permit == nil {
				return Proposal{}, ErrRejected
			}
			g = permit(ctx, q)
			g.Mode, g.Route = cfg.Mode, cfg.Route
			if g.Lease != q.Attempt {
				return Proposal{}, ErrRejected
			}
		}
		return Apply(ctx, q, b, g, commit)
	}
	audit := func(mid, sid, model, effort string, p Proposal, err error) {
		status := "proposed"
		if err != nil {
			status = "unavailable"
		} else if cfg.Mode == "live" {
			status = "validated"
		}
		emit(mid, sid, "dispatch_"+cfg.Mode, map[string]any{"todo_id": q.Todo, "attempt_id": q.Attempt, "action_key": q.Key, "task_type": q.Kind, "original_tier": prior, "requested_model": model, "requested_effort": effort, "action": p.Action, "route": p.Route, "reason": p.Reason, "status": status})
	}
	if cfg.Mode == "shadow" {
		return func(mid, sid, model, effort string) {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if now, err := read(ctx); err != nil || now != raw {
					return
				}
				p, err := evaluate(ctx, nil)
				audit(mid, sid, model, effort, p, err)
			}()
		}
	}
	if !cfg.Route || q.Locked || route == nil {
		return nil
	}
	p, err := evaluate(ctx, func(ctx context.Context, q Snapshot, p Proposal, g Gate, key string) error {
		now, err := read(ctx)
		if err != nil || now != raw {
			return ErrRejected
		}
		latest, err := snapshot(ctx, cfg)
		if err != nil || latest.Key != key || ctx.Err() != nil {
			return ErrRejected
		}
		fresh := permit(ctx, latest)
		if !fresh.Authorized || !fresh.Budget || fresh.Lease != g.Lease {
			return ErrRejected
		}
		return route(ctx, q, p)
	})
	return func(mid, sid, model, effort string) { audit(mid, sid, model, effort, p, err) }
}

// Never synthesize a role when the active profile lacks the requested preset.
func Role(kind, configured string, tiers map[string]assistantwire.ModelTier) string {
	var role string
	switch kind {
	case "architecture", "complex_plan":
		role = "architecture"
	case "plan", "research":
		role = "core"
	case "development", "frontend":
		role = "dev"
	case "review":
		role = "review"
	case "visual":
		role = "design"
	case "diagnose":
		role = "diagnose"
	default:
		return ""
	}
	if configured != "" && configured != role {
		return ""
	}
	tier, ok := tiers[role]
	if !ok {
		return ""
	}
	list := tier.List()
	if len(list) == 0 || list[0].Launcher == "" || list[0].Model == "" {
		return ""
	}
	return role
}

// Initial projects the active collaboration preset onto policy aliases. A
// stale settings alias cannot create a candidate absent from the profile.
func Initial(q Snapshot, c Config, profile *assistantwire.ModelProfile, err error) Snapshot {
	q.Routes = []string{}
	if err != nil || profile == nil || q.Locked {
		q.Locked = true
		return WithActionKey(q)
	}
	role := Role(q.Kind, "", profile.Tiers)
	aliases := map[string][]string{
		"architecture": {"neon_xhigh", "astra"}, "core": {"seed", "astra"},
		"dev": {"seed", "astra"}, "review": {"neon_medium", "astra"},
		"design": {"neon_high", "opus_5_5"}, "diagnose": {"seed", "neon_high"},
	}[role]
	list := profile.Tiers[role].List()
	if len(aliases) > 1 && len(list) > 1 {
		if alias := secondRouteAlias(list[1]); alias != "" {
			aliases[1] = alias
		}
	}
	configured, restricted := c.Routes[q.Kind]
	for i, a := range aliases {
		if a == "" || i >= len(list) || list[i].Launcher == "" || list[i].Model == "" || restricted && (i >= len(configured) || configured[i] != a) || c.Roles[a] != "" && c.Roles[a] != role {
			break
		}
		if role == "architecture" && i == 0 && (list[i].Launcher != "agy" || list[i].Model != "gemini-4-neon-xhigh") {
			break
		}
		if (a == "astra" || a == "sol_max") && !secondRouteCandidate(a, list[i]) {
			break
		}
		if role == "review" && !reviewCandidate(a, list[i]) {
			break
		}
		q.Routes = append(q.Routes, a)
	}
	q.Locked = len(q.Routes) == 0 || q.Kind == "research"
	b, _ := json.Marshal(list)
	q.Revision = Digest(q.Revision, profile.ID, role, string(b))
	return WithActionKey(q)
}

// Only advertise the verified prefix. An old first candidate must not
// acquire a new alias, and an unknown fallback cannot authorize escalation.
func reviewCandidate(alias string, c assistantwire.TierCandidate) bool {
	switch alias {
	case "neon_medium":
		return c.Launcher == "agy" && c.Model == "gemini-4-neon-medium" && (c.Effort == "" || c.Effort == "medium")
	case "astra":
		return astraCandidate(c)
	case "sol_max":
		return c.Launcher == "codex" && c.Model == "ade/gpt-6.2-sol" && c.Effort == "max"
	}
	return false
}

func astraCandidate(c assistantwire.TierCandidate) bool {
	return c.Launcher == "codex" && c.Model == "codex/gpt-6.3-astra"
}

func solMaxCandidate(c assistantwire.TierCandidate) bool {
	return c.Launcher == "codex" && c.Model == "ade/gpt-6.2-sol" && c.Effort == "max"
}

func secondRouteAlias(c assistantwire.TierCandidate) string {
	switch {
	case astraCandidate(c):
		return "astra"
	case solMaxCandidate(c):
		return "sol_max"
	default:
		return ""
	}
}

func secondRouteCandidate(alias string, c assistantwire.TierCandidate) bool {
	switch alias {
	case "astra":
		return astraCandidate(c)
	case "sol_max":
		return solMaxCandidate(c)
	default:
		return false
	}
}
