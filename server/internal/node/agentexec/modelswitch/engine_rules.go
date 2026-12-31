package modelswitch

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// stretchGrace is how long after leaving a session its last activity still counts.
const stretchGrace = 2 * time.Minute

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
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

// AbsConfigDir resolves a config directory to an absolute cleaned path.
func AbsConfigDir(d, home string) (string, bool) {
	d = proto.ExpandHome(strings.TrimSpace(d), home)
	if d == "" || !filepath.IsAbs(d) {
		return "", false
	}
	return filepath.Clean(d), true
}

// UnconfirmedStart wraps a start error whose message delivery is unknown.
func UnconfirmedStart(err error) error {
	b, _ := json.Marshal(map[string]string{"delivered": "unknown"})
	return &rpc.Error{Message: err.Error(), Data: b}
}

// ParkedRow reports whether a session row is a parked engine session the list
// may leave out during a switch.
func ParkedRow(s *proto.Session) bool {
	if s == nil {
		return false
	}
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
			if prev, ok := until[l.SessionID]; !ok || l.Until.After(prev) {
				until[l.SessionID] = l.Until
			}
		}
		for id, left := range until {
			if j, listed := index[id]; listed && j != i && ParkedRow(&list[j]) && !list[j].UpdatedAt.After(left.Add(stretchGrace)) {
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
