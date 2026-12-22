package driver

import (
	"context"
	"sort"
	"time"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

// snapshotRows is the single row projection used by runtime.sessions pushes,
// session.list and the periodic watcher. Disk rows come from Store.RowsFrom
// (whose started_by_persona is driven by the persisted ownership registry);
// live app-server state and node-id aliases are overlaid on top. A disk thread
// that is bound to a node-facing session id is emitted under that id so the
// hub sees one row instead of a live alias plus a native duplicate.
func (d *Driver) snapshotRows() ([]runtimesdk.SessionRow, error) {
	sessions, err := d.store.Scan()
	if err != nil {
		return nil, err
	}
	return d.projectSessions(sessions), nil
}

// sessionView is a lock-safe scalar snapshot of one sessionState. It is copied
// while d.mu is held so projection can read mode/model/effort without racing
// handleModes/startTurn writers; the book has its own mutex and its high-water
// mark is captured through that lock.
type sessionView struct {
	ID        string
	AppThread string
	CWD       string
	Model     string
	Effort    string
	Mode      string
	owned     bool
	rev       int64
}

// viewLocked copies the mutable scalars. Callers must hold d.mu.
func (st *sessionState) viewLocked() sessionView {
	v := sessionView{
		ID:        st.ID,
		AppThread: st.AppThread,
		CWD:       st.CWD,
		Model:     st.Model,
		Effort:    st.Effort,
		Mode:      st.Mode,
		owned:     st.owned,
	}
	if st.book != nil {
		v.rev = st.book.highWater()
	}
	return v
}

// projectSessions merges one scanned disk catalog with live driver state. It is
// also used by the watcher after a single Scan so the snapshot push and the
// incremental tail share the same scan.
func (d *Driver) projectSessions(sessions []traexstore.Session) []runtimesdk.SessionRow {
	disk := d.store.RowsFrom(sessions)

	d.mu.Lock()
	states := make(map[string]sessionView, len(d.sessions))
	for k, v := range d.sessions {
		states[k] = v.viewLocked()
	}
	d.mu.Unlock()

	// Index live state by canonical thread id deterministically instead of
	// relying on Go map iteration order: prefer the active node alias over a
	// discovered canonical entry, then owned states, then lexicographic ID.
	byThread := map[string]sessionView{}
	for _, st := range states {
		if st.AppThread == "" {
			continue
		}
		existing, ok := byThread[st.AppThread]
		if !ok || preferSessionView(st, existing, d.identity.ResolveNodeID(st.AppThread)) {
			byThread[st.AppThread] = st
		}
	}

	out := make([]runtimesdk.SessionRow, 0, len(disk)+len(states))
	seenNode := map[string]bool{}

	for _, row := range disk {
		canonical := row.SessionID
		nodeID := d.identity.ResolveNodeID(canonical)
		if nodeID != "" {
			row.SessionID = nodeID
		}
		seenNode[row.SessionID] = true
		seenNode[canonical] = true

		if st, ok := states[nodeID]; ok {
			overlayState(&row, st)
		} else if st, ok := byThread[canonical]; ok {
			overlayState(&row, st)
		} else if st, ok := states[canonical]; ok {
			overlayState(&row, st)
		}
		out = append(out, row)
	}

	// Live-only sessions (e.g. an app-server thread whose rollout has not been
	// flushed yet, or the in-process fake) are not on disk; append them in
	// deterministic order without duplicating entries sharing a thread.
	liveKeys := make([]string, 0, len(states))
	for sid := range states {
		liveKeys = append(liveKeys, sid)
	}
	sort.Strings(liveKeys)
	for _, sid := range liveKeys {
		st := states[sid]
		nodeID := sid
		if st.AppThread != "" {
			if mapped := d.identity.ResolveNodeID(st.AppThread); mapped != st.AppThread && mapped != "" {
				nodeID = mapped
			}
			if preferred, ok := byThread[st.AppThread]; ok && preferred.ID != sid {
				continue
			}
		} else if mapped := d.identity.ResolveNodeID(sid); mapped != "" {
			nodeID = mapped
		}
		if seenNode[nodeID] || seenNode[sid] {
			continue
		}
		row := runtimesdk.SessionRow{
			SessionID:        nodeID,
			CWD:              st.CWD,
			Status:           "working",
			Agent:            "traex",
			AgentLabel:       "TRAE CLI",
			Model:            st.Model,
			UpdatedAt:        time.Now().UTC().Format(time.RFC3339Nano),
			Launcher:         "traex",
			StartedByPersona: st.owned || d.identity.IsOwned(st.AppThread),
		}
		if st.Effort != "" {
			row.Effort = runtimesdk.DriverEffortLevel(st.Effort)
		}
		if st.Mode != "" {
			row.PermissionMode = runtimesdk.DriverPermissionMode(st.Mode)
		}
		if st.rev > 0 {
			row.Rev = st.rev
		}
		out = append(out, row)
		seenNode[nodeID] = true
		if st.AppThread != "" {
			seenNode[st.AppThread] = true
		}
	}
	return out
}

func preferSessionView(candidate, current sessionView, resolvedNodeID string) bool {
	candAlias := resolvedNodeID != "" && candidate.ID == resolvedNodeID
	currAlias := resolvedNodeID != "" && current.ID == resolvedNodeID
	if candAlias != currAlias {
		return candAlias
	}
	if candidate.owned != current.owned {
		return candidate.owned
	}
	return candidate.ID < current.ID
}

// overlayState fills transient live fields onto a disk row from a lock-safe
// scalar view.
func overlayState(row *runtimesdk.SessionRow, st sessionView) {
	if st.Model != "" {
		row.Model = st.Model
	}
	if st.Effort != "" {
		row.Effort = runtimesdk.DriverEffortLevel(st.Effort)
	}
	if st.Mode != "" {
		row.PermissionMode = runtimesdk.DriverPermissionMode(st.Mode)
	}
	if st.owned {
		row.StartedByPersona = true
	}
}

// pushSnapshot is the context-aware wrapper used by the hello resync.
func (d *Driver) pushSnapshot(ctx context.Context) error {
	rows, err := d.snapshotRows()
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	_, err = d.rt.PushSessions(rows, nil)
	return err
}
