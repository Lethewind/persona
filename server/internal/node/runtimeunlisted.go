package node

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/runtimereg"
)

// A runtime that runs Claude Code's command line itself (Paseo) writes
// transcripts that say "sdk-cli", as a script running `claude -p` does, and the
// offline list leaves those out. While the runtime lists a session its row is
// the session. Once it no longer lists it only the transcript is left, and
// nothing in it says whose it was (#4521). The runtime names those transcripts
// with unlisted_transcripts; the retention rules live in runtimereg.

const (
	unlistedMax  = runtimereg.UnlistedMax
	unlistedKeep = runtimereg.UnlistedKeep
)

// unlistedOf is the transcripts a runtime named, and when its last connection left.
type unlistedOf struct {
	set  map[string]bool
	gone time.Time
}

func unlistedSet(ids []string) map[string]bool {
	return runtimereg.UnlistedSet(ids, validID)
}

func unlistedTranscripts(params json.RawMessage) (set map[string]bool, said bool) {
	return runtimereg.ParseUnlistedTranscripts(params, validID)
}

// setUnlisted replaces the transcripts h's runtime names as its own though it
// does not list them, and says whether they changed.
func (b *runtimeRegistry) setUnlisted(h *runtimeConn, m map[string]bool) (changed bool) {
	id := h.id()
	if id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	old := b.unlisted[id].set
	changed = runtimereg.SetChanged(old, m)
	if b.unlisted == nil {
		b.unlisted = map[string]unlistedOf{}
	}
	b.unlisted[id] = unlistedOf{set: m}
	return changed
}

// leftUnlisted notes that runtime id has no connection any more: what it named stands for unlistedKeep.
// Callers hold b.mu.
func (b *runtimeRegistry) leftUnlisted(id string) {
	u, ok := b.unlisted[id]
	if !ok || id == "" {
		return
	}
	for _, h := range b.conns {
		if h.id() == id {
			return // another connection of the same runtime (it reconnected before the old one was gone)
		}
	}
	if len(u.set) == 0 {
		delete(b.unlisted, id)
		return
	}
	u.gone = time.Now()
	b.unlisted[id] = u
}

// namesUnlisted: runtime rt names transcript id as a session of its own that it does not list.
// Callers hold b.mu.
func (b *runtimeRegistry) namesUnlisted(rt, id string) bool {
	u, ok := b.unlisted[rt]
	return ok && runtimereg.Retained(runtimereg.Unlisted{Set: u.set, Gone: u.gone}, id, time.Now())
}

// unlistedTranscripts is every transcript a runtime names as a session of its
// own that it does not list: the connected ones, and for unlistedKeep those
// that left; nil when none does.
func (b *runtimeRegistry) unlistedTranscripts() map[string]bool {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	in := make(map[string]runtimereg.Unlisted, len(b.unlisted))
	for id, u := range b.unlisted {
		in[id] = runtimereg.Unlisted{Set: u.set, Gone: u.gone}
	}
	out := runtimereg.AllTranscripts(in, time.Now())
	// Expired keys were deleted from in; remove them from b.unlisted as well.
	for id := range b.unlisted {
		if _, kept := in[id]; !kept {
			delete(b.unlisted, id)
		}
	}
	return out
}
