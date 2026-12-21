// Package afterwake matches dependency waits and routes readiness notifications.
//
//persona:layer library
package afterwake

import (
	"net/url"
	"slices"
	"strings"
	"time"

	wire "github.com/nwverse/persona/server/internal/assistantwire"
)

// AfterWait matches only a structured dependency report naming a current edge.
func AfterWait(after []string, phase wire.TaskPhase, w *wire.TaskWaitState) bool {
	return phase == wire.TaskPhaseWaiting && w != nil && w.WaitingOn == wire.WaitDependency &&
		(w.Target.Kind == "" || w.Target.Kind == wire.WaitTargetTodo) && w.Target.Ref != "" && slices.Contains(after, w.Target.Ref)
}

// AfterPark requires both the named prerequisite and its task page. Never infer
// a binding from a date, free text or a separate external observer.
func AfterPark(after []string, target, raw string) bool {
	if target == "" || !slices.Contains(after, target) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	path := strings.TrimSuffix(u.Path, "/")
	return strings.HasSuffix(path, "/todos/"+target) || strings.HasSuffix(path, "/todos") && u.Query().Get("id") == target
}

// AfterKey is independent of prerequisite order and of whether a prerequisite
// was first satisfied by a merge or completion. Match Postgres time precision.
func AfterKey(ids []string, reopened *time.Time, generation func(string) *time.Time, blockerRound string) string {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	key := "after:" + strings.Join(ids, ",")
	stamp := func(t *time.Time) string { return t.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano) }
	if reopened != nil && !reopened.IsZero() {
		key += "@reopen:" + stamp(reopened)
	}
	if generation != nil {
		for _, id := range ids {
			if at := generation(id); at != nil {
				key += "@" + id + ":" + stamp(at)
			}
		}
	}
	if blockerRound != "" {
		key += "@blocker:" + blockerRound
	}
	return key
}

// AfterOwner prefers the dependent's own live routes. A shared prerequisite
// leader is only a fallback when the dependent has no direction of its own.
func AfterOwner(main, supervisor, direction, origin, conversation, parent string, after []string, live func(string) bool, leader func(string) string) string {
	for _, id := range []string{supervisor, direction, origin, conversation} {
		if id != "" && (id == main || live(id)) {
			return id
		}
	}
	if parent != "" {
		if id := leader(parent); id != "" {
			return id
		}
	}
	if direction != "" {
		return main
	}
	shared := ""
	for _, id := range after {
		lead := leader(id)
		if lead == "" {
			continue
		}
		if shared != "" && shared != lead {
			return main
		}
		shared = lead
	}
	if shared != "" {
		return shared
	}
	return main
}
