package channelpace

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrMessageNotOwner marks a payload from a non-owner. The root translates it
// with the bot language only on this rejection path, so the language lookup
// (a hub Hello) stays out of the hot receive path and cannot contend with an
// in-flight device call.
var ErrMessageNotOwner = errors.New("the message is not from the owner")

// ReceiveMessage validates and normalizes one channels.receive payload before
// admission: the JSON must be a channel message with an id, a non-owner
// message is rejected, and default tags are normalized. Every returned error
// is a plain validation failure the root wraps as badRequest; the hub retry
// and admission stay in the root shell.
func ReceiveMessage(raw json.RawMessage) (channel.Message, error) {
	var m channel.Message
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, err
	}
	if m.ID == "" {
		return m, errors.New("a message without an id")
	}
	if m.Owner != nil && !*m.Owner {
		return m, ErrMessageNotOwner
	}
	if len(m.DefaultTags) > 0 {
		tags, err := convtags.NormalizeTags(m.DefaultTags)
		if err != nil {
			return m, err
		}
		m.DefaultTags = tags
	}
	return m, nil
}

// EnsureAnnounceMaps allocates the announcement maps the first event writes.
// The caller keeps the book lock and assigns the returned maps back to the
// book, since a nil map cannot be grown through a parameter.
func EnsureAnnounceMaps(announced map[string]bool, announcedAt map[string]time.Time,
) (map[string]bool, map[string]time.Time) {
	if announced == nil {
		announced = map[string]bool{}
	}
	if announcedAt == nil {
		announcedAt = map[string]time.Time{}
	}
	return announced, announcedAt
}

// AnnounceAccept ensures the announcement maps and applies one announced
// occurrence. The bool is ApplyAnnounce's acceptance decision; the maps are
// returned (possibly freshly allocated) for the caller to store under lock.
func AnnounceAccept(announced map[string]bool, announcedAt map[string]time.Time,
	ended map[string]time.Time, endedAt map[string]time.Time, id string, createdAt time.Time,
) (bool, map[string]bool, map[string]time.Time) {
	announced, announcedAt = EnsureAnnounceMaps(announced, announcedAt)
	return ApplyAnnounce(announced, announcedAt, ended, endedAt, id, createdAt), announced, announcedAt
}

// HoldAnnounced records an id as announced without an occurrence timestamp
// (an escalation push tiering that holds a card back).
func HoldAnnounced(announced map[string]bool, id string) map[string]bool {
	if announced == nil {
		announced = map[string]bool{}
	}
	announced[id] = true
	return announced
}

// EndedApplyMaps ensures the terminal-occurrence maps and applies one ended
// event. The announcement maps are only deleted from (nil reads and deletes are
// safe), so they stay the caller's references.
func EndedApplyMaps(ended map[string]time.Time, endedAt map[string]time.Time,
	announced map[string]bool, announcedAt map[string]time.Time,
	id string, createdAt, now time.Time,
) (map[string]time.Time, map[string]time.Time) {
	if ended == nil {
		ended = map[string]time.Time{}
	}
	if endedAt == nil {
		endedAt = map[string]time.Time{}
	}
	ApplyEnded(announced, announcedAt, ended, endedAt, id, createdAt, now)
	return ended, endedAt
}

// AsksWhenLoaded returns the persisted asks only once the channel state has
// loaded; otherwise it returns nil so the catch-up plan sees no asks.
func AsksWhenLoaded(loaded bool, asks []*channel.Ask) []*channel.Ask {
	if loaded {
		return asks
	}
	return nil
}

// EnsureNotified allocates the push-copy map the first record writes.
func EnsureNotified(notified map[[3]string]time.Time) map[[3]string]time.Time {
	if notified == nil {
		return map[[3]string]time.Time{}
	}
	return notified
}

// FollowKeys returns the conversations with at least one run following them,
// in map iteration order. The root collects them under the book lock.
func FollowKeys(follows map[[2]string]int) [][2]string {
	var keys [][2]string
	for key, n := range follows {
		if n > 0 {
			keys = append(keys, key)
		}
	}
	return keys
}

// QuietFromReport builds the [machine, session] set of quiet task
// conversations from a todo report. A nil report yields nil, matching the
// root's "no quiet set" so a missing report changes no dispatch.
func QuietFromReport(report *assistantwire.TodoReport) map[[2]string]bool {
	if report == nil {
		return nil
	}
	quiet := map[[2]string]bool{}
	for _, q := range report.Quiet {
		quiet[[2]string{q.MachineID, q.SessionID}] = true
	}
	return quiet
}

// InChatResolution reports that an ended card was taken back because the user
// wrote in its conversation: a dismiss with no answerer on the in-chat reason.
func InChatResolution(r *proto.Resolution) bool {
	return r != nil && r.Dismiss && r.Reason == proto.DismissedInChat && r.AnsweredBy == ""
}

// ResolutionHow renders how an interaction ended for its closed card. The root
// supplies the text resolver (fleetview.ResolutionText) so prompt/copy logic
// stays out of this package.
type ResolutionHow func(l i18n.Lang, ix proto.Interaction, r proto.Resolution) string

// EndedHow selects the closed-card wording: the generic "ended" copy unless
// the interaction has a resolution, whose text the root resolver renders.
func EndedHow(l i18n.Lang, ix proto.Interaction, r *proto.Resolution, resolve ResolutionHow) string {
	how := i18n.T(l, "assistant-channels.ended")
	if r != nil {
		how = resolve(l, ix, *r)
	}
	return how
}

// ReplyToolsHidden reports whether the channel reply tool set is withheld:
// no machine/session, or an aside caller (an internal decision path that must
// not expose the reply tool).
func ReplyToolsHidden(machine, session string, aside bool) bool {
	return machine == "" || session == "" || aside
}

// AnchorPresent reports whether a reply anchor exists for the canonical
// machine/session.
func AnchorPresent(anchors channelroute.Anchors, canonicalMachine, session string) bool {
	_, ok := anchors.Lookup(canonicalMachine, session)
	return ok
}
