package assistant

import (
	"maps"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// mark is what the apps are shown of conversation id's model recovery (#7824): the working copy of what the session's
// record keeps, nil for nothing. known is false while only the record can say, as after a restart; a mark that was ended is
// known to be none, also before the record says so. Treat the mark as immutable.
func (o *Owner) mark(id string) (r *proto.ModelRecovery, known bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	r, known = o.marks[id]
	return r, known
}

func (o *Owner) setMark(id string, r *proto.ModelRecovery) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.setMarkLocked(id, r)
}

func (o *Owner) setMarkLocked(id string, r *proto.ModelRecovery) {
	if o.marks == nil {
		o.marks = map[string]*proto.ModelRecovery{}
	}
	o.marks[id] = r
}

// swapMark puts r in the place of what mark said, unless it says something else by now.
func (o *Owner) swapMark(id string, was *proto.ModelRecovery, known bool, r *proto.ModelRecovery) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if now, ok := o.marks[id]; now != was || ok != known {
		return false
	}
	o.setMarkLocked(id, r)
	return true
}

func (o *Owner) allMarks() map[string]*proto.ModelRecovery {
	o.mu.Lock()
	defer o.mu.Unlock()
	return maps.Clone(o.marks)
}

// RecordMark has the session's record keep conversation id's mark. One after the other, each with the mark as it is then,
// so the record ends with the last one. Once LeaveHolds took the marks away the record is the next connection's, and stays
// as it is. The Node's mutex is not held.
func (o *Owner) RecordMark(d MarkRecords, id string) {
	o.recording.Lock()
	defer o.recording.Unlock()
	r, known := o.mark(id)
	if !known {
		return
	}
	d.KeepMark(id, r)
}

// W122ProtectedState is the owner predicate for the main and leader/supervisor
// conversations.
func W122ProtectedState(found, main, followsSetting bool) bool {
	return found && (main || followsSetting)
}

// ModelRecords projects the session store for one connection. The owner alone
// decides when to persist a marker and when to refresh the displayed list.
type ModelRecords struct {
	rows    *record.Store
	changed func()
}

func NewModelRecords(rows *record.Store, changed func()) ModelRecords {
	return ModelRecords{rows: rows, changed: changed}
}

func (d ModelRecords) ModelSession(id string) W122ModelSession {
	st, ok := d.rows.Get(id)
	return W122NewModelSession(ok, st.IsMain(), st.FollowsSetting(), st.Launcher(), st.ModelFromRecovery(), st.ModelRecovery())
}

func (d ModelRecords) ModelSessions() map[string]W122ModelSession {
	sessions := d.rows.ModelSessions()
	out := make(map[string]W122ModelSession, len(sessions))
	for id, s := range sessions {
		out[id] = W122NewModelSession(true, s.Main, s.FollowsSetting, s.Launcher, s.FromRecovery, s.Recovery)
	}
	return out
}

func (d ModelRecords) KeepMark(id string, r *proto.ModelRecovery) {
	d.rows.SaveModelRecovery(id, r)
}

func (d ModelRecords) MarksChanged() { d.changed() }

func (d ModelRecords) Protected(id string) bool {
	return d.ModelSession(id).protected
}
