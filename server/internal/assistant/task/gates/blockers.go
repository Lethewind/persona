package gates

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// SharedGroup is one target several to-dos wait on: how many, which to-dos, which blockers and of which kinds.
type SharedGroup struct {
	TargetRef  string   `json:"target_ref"`
	Count      int      `json:"count"`
	TodoIDs    []string `json:"todo_ids"`
	BlockerIDs []string `json:"blocker_ids"`
	Kinds      []string `json:"kinds"`
}

// SharedBlockers aggregates active blockers sharing the same target_ref across
// at least 2 distinct to-dos, sorted deterministically by Count descending then TargetRef ascending.
func SharedBlockers(active []db.TodoBlockerRow) []SharedGroup {
	type acc struct {
		todos    map[string]struct{}
		blockers map[string]struct{}
		kinds    map[string]struct{}
	}
	byTarget := make(map[string]*acc)
	for _, b := range active {
		if b.State != "" && b.State != db.TodoBlockerStateActive {
			continue
		}
		target := strings.TrimSpace(b.TargetRef)
		todoID := strings.TrimSpace(b.TodoID)
		if target == "" || todoID == "" {
			continue
		}
		g := byTarget[target]
		if g == nil {
			g = &acc{
				todos:    make(map[string]struct{}),
				blockers: make(map[string]struct{}),
				kinds:    make(map[string]struct{}),
			}
			byTarget[target] = g
		}
		g.todos[todoID] = struct{}{}
		if b.ID != "" {
			g.blockers[b.ID] = struct{}{}
		}
		if b.Kind != "" {
			g.kinds[b.Kind] = struct{}{}
		}
	}

	var out []SharedGroup
	for target, g := range byTarget {
		if len(g.todos) < 2 {
			continue
		}
		todoIDs := make([]string, 0, len(g.todos))
		for id := range g.todos {
			todoIDs = append(todoIDs, id)
		}
		slices.Sort(todoIDs)

		blockerIDs := make([]string, 0, len(g.blockers))
		for id := range g.blockers {
			blockerIDs = append(blockerIDs, id)
		}
		slices.Sort(blockerIDs)

		kinds := make([]string, 0, len(g.kinds))
		for k := range g.kinds {
			kinds = append(kinds, k)
		}
		slices.Sort(kinds)

		out = append(out, SharedGroup{
			TargetRef:  target,
			Count:      len(todoIDs),
			TodoIDs:    todoIDs,
			BlockerIDs: blockerIDs,
			Kinds:      kinds,
		})
	}

	slices.SortFunc(out, func(a, b SharedGroup) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return cmp.Compare(a.TargetRef, b.TargetRef)
	})
	return out
}

// NormalizePRRef is a PR reference in the form blockers compare and store: trimmed and without a trailing slash, and
// for an http or https URL with its scheme and host in lower case (its user info, path, query and fragment keep
// theirs).
func NormalizePRRef(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return ""
	}
	scheme, rest, found := strings.Cut(s, "://")
	if !found {
		return s
	}
	lowerScheme := strings.ToLower(scheme)
	if lowerScheme != "http" && lowerScheme != "https" {
		return s
	}
	end := strings.IndexAny(rest, "/?#")
	authority := rest
	suffix := ""
	if end >= 0 {
		authority = rest[:end]
		suffix = rest[end:]
	}
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		authority = authority[:at+1] + strings.ToLower(authority[at+1:])
	} else {
		authority = strings.ToLower(authority)
	}
	return lowerScheme + "://" + authority + suffix
}

const maxBlockedByPRURLs = 20

// ParseBlockedByPRs validates and deduplicates external PR URLs for blocked_by_pr inputs (#16099).
func ParseBlockedByPRs(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > maxBlockedByPRURLs {
		return nil, fmt.Errorf("blocked_by_pr accepts at most %d URLs", maxBlockedByPRURLs)
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		norm := NormalizePRRef(item)
		if norm == "" {
			return nil, errors.New("blocked_by_pr contains an empty URL")
		}
		u, err := url.Parse(norm)
		if err != nil || !strings.EqualFold(u.Scheme, "https") || strings.TrimSpace(u.Host) == "" {
			return nil, fmt.Errorf("blocked_by_pr URL %q must be a valid https:// URL", item)
		}
		key := strings.ToLower(norm)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, norm)
	}
	return out, nil
}

// LaterResolution reports whether row resolved after previous: a resolved row beats an unresolved one, and of two
// resolved at the same instant the one with the greater id wins, so the latest does not depend on the rows' order.
func LaterResolution(row, previous db.TodoBlockerRow) bool {
	return row.ResolvedAt != nil && (previous.ResolvedAt == nil || row.ResolvedAt.After(*previous.ResolvedAt) ||
		row.ResolvedAt.Equal(*previous.ResolvedAt) && row.ID > previous.ID)
}

// Record is a stored blocker row as the task API's gate record (moved from the assistant root, #36515).
func Record(g db.TodoBlockerRow) assistantwire.TaskGateRecord {
	gate := assistantwire.TaskGateRecord{
		ID: assistantwire.TodoBlockerID(g.ID), Kind: assistantwire.TaskGateKind(g.Kind), Target: g.TargetRef,
		Condition: assistantwire.TaskGateCondition(g.ConditionJSON), State: assistantwire.TaskGateState(g.State), EdgeEpoch: g.EdgeEpoch,
		CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
	}
	if g.ResolvedAt != nil {
		gate.ResolvedAt = *g.ResolvedAt
	}
	return gate
}
