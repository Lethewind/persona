package modelswitch

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Switch timing budgets mirrored from the node root's launcher switch.
const (
	SwitchMaxAge      = 24 * time.Hour
	SwitchProbeWait   = time.Minute
	SwitchExitWait    = 10 * time.Second
	SwitchStartWait   = 90 * time.Second
	SwitchBudget      = 5 * time.Minute
	EngineSwitchExtra = 30 * time.Second
)

// EngineSwitchBudget bounds a cross-engine switch from the first Ctrl+C on.
const EngineSwitchBudget = SwitchBudget + EngineSwitchExtra

// StretchGrace is how long after leaving a session its last activity still counts.
const StretchGrace = 2 * time.Minute

// IsSwitchEngine reports whether engine participates in cross-engine switching.
func IsSwitchEngine(engine string) bool {
	return agentexec.SupportsEngineSwitch(agentexec.Family(engine))
}

// AgentEngine is the engine a live agent runs; "" for any other kind.
func AgentEngine(a host.Agent) string {
	if engine := firstNonEmpty(a.Agent, "claude"); IsSwitchEngine(engine) {
		return engine
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// EngineUnsupported is the refusal for a session that cannot switch engines.
func EngineUnsupported(why string) error {
	return Refusal(proto.CodeSwitchUnsupported, "only a Claude Code, Codex, or Antigravity Agent running in a terminal Persona drives can switch to another engine: "+why)
}

// SwitchUnsupported is the refusal for a launcher switch that cannot run.
func SwitchUnsupported(why string) error {
	return Refusal(proto.CodeSwitchUnsupported, "only a Claude Code Agent running in a terminal can switch to another launcher: "+why)
}

// SwitchUnderWay is the refusal while a switch is already moving.
func SwitchUnderWay() error {
	return Refusal(proto.CodeSwitchUnderWay, "the agent is moving to another launcher right now: try again once it runs")
}

// EngineName is the human name for an engine.
func EngineName(agent string) string {
	switch agent {
	case "claude":
		return "Claude Code"
	case "codex":
		return "Codex"
	case "agy":
		return "Antigravity"
	}
	return agent
}

// AsSwitchError keeps a coded switch_* error, otherwise classifies err as unsupported.
func AsSwitchError(err error, unsupported func(why string) error) error {
	var re *rpc.Error
	if errors.As(err, &re) && strings.HasPrefix(re.Code, "switch_") {
		return err
	}
	return unsupported(err.Error())
}

// AbsConfigDir resolves a config directory to an absolute cleaned path.
func AbsConfigDir(d, home string) (string, bool) {
	d = proto.ExpandHome(strings.TrimSpace(d), home)
	if d == "" || !filepath.IsAbs(d) {
		return "", false
	}
	return filepath.Clean(d), true
}

// CdFirstKey marks a start that changes directory before its typed command.
type cdFirstKey struct{}

// WithCdFirst marks ctx for a cd-first switch start.
func WithCdFirst(ctx context.Context) context.Context {
	return context.WithValue(ctx, cdFirstKey{}, true)
}

// CdFirst reports whether ctx carries the cd-first marker.
func CdFirst(ctx context.Context) bool { v, _ := ctx.Value(cdFirstKey{}).(bool); return v }

// EngineHistoryKey carries earlier engine stretches into a switch start.
type engineHistoryKey struct{}

// WithEngineHistory attaches legs to ctx.
func WithEngineHistory(ctx context.Context, legs []proto.EngineLeg) context.Context {
	return context.WithValue(ctx, engineHistoryKey{}, legs)
}

// EngineHistoryOf returns the attached legs.
func EngineHistoryOf(ctx context.Context) ([]proto.EngineLeg, bool) {
	legs, ok := ctx.Value(engineHistoryKey{}).([]proto.EngineLeg)
	return slices.Clone(legs), ok
}

// UnconfirmedStart wraps a start error whose message delivery is unknown.
func UnconfirmedStart(err error, deliveredUnknown string) error {
	b, _ := json.Marshal(map[string]string{"delivered": deliveredUnknown})
	return &rpc.Error{Message: err.Error(), Data: b}
}

// ParkedRow reports whether a session row is a parked engine session the list
// may leave out during a switch.
func ParkedRow(s *proto.Session) bool {
	if s.Starting {
		ps := s.PendingSwitchValue()
		return ps != nil && ps.Agent != ""
	}
	if s.PaneID != "" {
		return false
	}
	switch s.SourceKind {
	case proto.SourceClaudeBg, proto.SourceClaudeDesktop, proto.SourceClaudeTerminal:
		return false
	}
	switch s.Status {
	case proto.StatusIdle, proto.StatusDone, proto.StatusOffline, proto.StatusInterrupted:
		return true
	}
	return false
}

// handoffSpan is one engine-history stretch a handoff covers.
type handoffSpan struct {
	SessionID string
	Agent     string
	After     time.Time
	Until     time.Time
}

// HandoffSpan is the exported alias of handoffSpan.
type HandoffSpan = handoffSpan

// HandoffSpans builds the spans for legs after index after plus the current leg.
func HandoffSpans(legs []proto.EngineLeg, after int, cur, from string) []HandoffSpan {
	var out []HandoffSpan
	var prev time.Time
	for i, l := range legs {
		if i > after {
			out = append(out, HandoffSpan{SessionID: l.SessionID, Agent: l.Agent, After: prev, Until: l.Until})
		}
		prev = l.Until
	}
	return append(out, HandoffSpan{SessionID: cur, Agent: from, After: prev})
}

// JoinStretches assigns engine history onto the listed sessions and returns the
// session ids that must be hidden because a stretch was resumed elsewhere. It
// also copies a manual/title from the first stretch when appropriate.
func JoinStretches(list []proto.Session, chains map[string][]proto.EngineLeg) map[string]bool {
	var rows []int
	for i := range list {
		if legs := chains[list[i].SessionID]; legs != nil {
			list[i].SetEngineHistory(legs)
		}
		if len(list[i].EngineHistory()) > 0 {
			rows = append(rows, i)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	index := make(map[string]int, len(list))
	for i := range list {
		index[list[i].SessionID] = i
	}
	last := func(i int) time.Time { legs := list[i].EngineHistory(); return legs[len(legs)-1].Until }
	sort.SliceStable(rows, func(x, y int) bool { return last(rows[x]).After(last(rows[y])) })
	hidden := map[string]bool{}
	for _, i := range rows {
		s := &list[i]
		if hidden[s.SessionID] {
			continue
		}
		until := map[string]time.Time{}
		for _, l := range s.EngineHistory() {
			until[l.SessionID] = l.Until
		}
		for id, left := range until {
			if j, listed := index[id]; listed && j != i && ParkedRow(&list[j]) && !list[j].UpdatedAt.After(left.Add(StretchGrace)) {
				hidden[id] = true
			}
		}
		first, ok := index[s.EngineHistory()[0].SessionID]
		if !ok || first == i || s.TitleManual || s.TitleSource == proto.TitleSourceManual || list[first].Title == "" {
			continue
		}
		s.Title, s.TitleManual, s.TitleSource = list[first].Title, list[first].TitleManual, list[first].TitleSource
	}
	return hidden
}
