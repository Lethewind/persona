package supervisequeue

import (
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// InputUnconfirmed is the code SetupHeldNotice takes for a conversation that rests with a message in its own runtime
// queue whose delivery is unconfirmed (QueuedUnconfirmed): the runtime does not send it again, so the owner is asked
// to look at the conversation and send it again or delete it (#38479).
const InputUnconfirmed = "input_unconfirmed"

// UnconfirmedRestAfter is how long a conversation rests with such a message before its owner hears about it.
const UnconfirmedRestAfter = 30 * time.Minute

type unconfirmedRest struct {
	key   string    // the unconfirmed messages, by their texts
	since time.Time // since when the conversation rests with them
	told  bool
}

// UnconfirmedRestDue returns the sessions in list that have rested (idle or done, not starting) for at least after
// with the same unconfirmed messages in their own runtime queue, and whose owner was not told about those messages
// yet; it notes them as told. Work starts the rest over; other messages start over untold; a listed session with
// none is forgotten. Each message is told about once per hub run.
func (t *SetupTracker) UnconfirmedRestDue(list []proto.Session, now time.Time, after time.Duration) []proto.Session {
	var due []proto.Session
	for _, c := range list {
		key := unconfirmedKey(c)
		if key == "" {
			delete(t.unconfirmed, c.SessionID)
			continue
		}
		r, ok := t.unconfirmed[c.SessionID]
		if !ok || r.key != key {
			r = unconfirmedRest{key: key, since: now}
		}
		if (c.Status != proto.StatusIdle && c.Status != proto.StatusDone) || c.Starting {
			r.since = now
		} else if !r.told && now.Sub(r.since) >= after {
			r.told = true
			due = append(due, c)
		}
		if t.unconfirmed == nil {
			t.unconfirmed = map[string]unconfirmedRest{}
		}
		t.unconfirmed[c.SessionID] = r
	}
	return due
}

// unconfirmedKey names c's own runtime queue entries (before the relayed ones) whose delivery is unconfirmed, by
// their texts; "" for none.
func unconfirmedKey(c proto.Session) string {
	n := len(c.Queued) - int(c.QueuedRelayed)
	if c.Hierarchy == nil || n <= 0 {
		return ""
	}
	var texts []string
	for _, i := range c.Hierarchy.QueuedUnconfirmed {
		if i >= 0 && i < n {
			texts = append(texts, c.Queued[i])
		}
	}
	slices.Sort(texts)
	return strings.Join(slices.Compact(texts), "\x00")
}

// ConversationTitle is c's own title once it has one: not the folder's name or Claude Code's default.
func ConversationTitle(c proto.Session) (string, bool) {
	t := strings.TrimSpace(c.Title)
	return t, t != "" && t != "Claude Code" && t != path.Base(c.Cwd)
}

// OwnerConversationName is how a notice to the owner names conversation conv: the main chat in lang, else its own
// title (c, when listed), else fallback.
func OwnerConversationName(lang i18n.Lang, conv, main, fallback string, c proto.Session, listed bool) string {
	if conv == main && main != "" {
		return i18n.T(lang, "assistant-conversations.main_chat")
	}
	if t, ok := ConversationTitle(c); listed && ok {
		return t
	}
	return fallback
}
