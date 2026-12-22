package runtimereg

import (
	"encoding/json"
	"time"
)

// UnlistedMax bounds what one runtime may name: more than a week of anyone's
// archived sessions.
const UnlistedMax = 2000

// UnlistedKeep is how long what a runtime named stands once it is gone, and the
// rows it listed whose conversation is a transcript here (away rows): as long
// as the list of sessions not running goes back.
const UnlistedKeep = 7 * 24 * time.Hour

// UnlistedOf is the transcripts a runtime named, and when its last connection
// left (zero while it is connected). The type is unexported with exported
// fields so the package adds no app-exported-record; Unlisted is its exported
// alias for the node kernel's map.
type unlistedOf struct {
	Set  map[string]bool
	Gone time.Time
}

// Unlisted is the node kernel's retained-unlisted state record.
type Unlisted = unlistedOf

// UnlistedSet builds the set of valid Claude session ids a push names, keeping
// the last UnlistedMax of them (a runtime naming more than fit says which
// matter most last). nil when it names none.
func UnlistedSet(ids []string, validID func(string) bool) map[string]bool {
	var out map[string]bool
	for i := len(ids) - 1; i >= 0 && len(out) < UnlistedMax; i-- {
		if !validID(ids[i]) {
			continue
		}
		if out == nil {
			out = make(map[string]bool, min(len(ids), UnlistedMax))
		}
		out[ids[i]] = true
	}
	return out
}

// ParseUnlistedTranscripts reads the unlisted_transcripts field of a
// runtime.sessions push. said is false when the push lacks the field or carries
// something other than a list of ids.
func ParseUnlistedTranscripts(params json.RawMessage, validID func(string) bool) (set map[string]bool, said bool) {
	var p struct {
		Unlisted []string `json:"unlisted_transcripts"`
	}
	if json.Unmarshal(params, &p) != nil || p.Unlisted == nil {
		return nil, false
	}
	return UnlistedSet(p.Unlisted, validID), true
}

// SetChanged reports whether replacing old with m changes the retained set.
func SetChanged(old, m map[string]bool) bool {
	if len(m) != len(old) {
		return true
	}
	for t := range m {
		if !old[t] {
			return true
		}
	}
	return false
}

// Retained reports whether rt's named transcript id still stands: connected
// (Gone zero) or within UnlistedKeep of the last departure.
func Retained(u Unlisted, id string, now time.Time) bool {
	return u.Set[id] && (u.Gone.IsZero() || now.Sub(u.Gone) <= UnlistedKeep)
}

// PruneExpired drops runtime entries whose departure is past the keep window,
// returning the runtime ids removed.
func PruneExpiredUnlisted(unlisted map[string]Unlisted, now time.Time) []string {
	var removed []string
	for id, u := range unlisted {
		if !u.Gone.IsZero() && now.Sub(u.Gone) > UnlistedKeep {
			delete(unlisted, id)
			removed = append(removed, id)
		}
	}
	return removed
}

// AllTranscripts unions every retained runtime's named transcript set,
// dropping expired entries.
func AllTranscripts(unlisted map[string]Unlisted, now time.Time) map[string]bool {
	var out map[string]bool
	for id, u := range unlisted {
		if !u.Gone.IsZero() && now.Sub(u.Gone) > UnlistedKeep {
			delete(unlisted, id)
			continue
		}
		for t := range u.Set {
			if out == nil {
				out = make(map[string]bool, len(u.Set))
			}
			out[t] = true
		}
	}
	return out
}

// ParseCodexThreads reads the codex_thread of each session in a runtime.sessions push: session → thread.
func ParseCodexThreads(params json.RawMessage, valid func(string, string) bool) map[string]string {
	var p struct {
		Sessions []struct {
			SessionID   string `json:"session_id"`
			CodexThread string `json:"codex_thread"`
		} `json:"sessions"`
	}
	if json.Unmarshal(params, &p) != nil {
		return nil
	}
	var out map[string]string
	for _, s := range p.Sessions {
		if valid(s.SessionID, s.CodexThread) {
			if out == nil {
				out = map[string]string{}
			}
			out[s.SessionID] = s.CodexThread
		}
	}
	return out
}
