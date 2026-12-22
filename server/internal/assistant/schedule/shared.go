package schedule

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// What the schedule uses of the root package's small helpers, here so it does not reach back for them. Each is a copy
// of the root's (named after it), which keeps its own: the request's body, the settings' compare-and-swap, what a
// turn's items say, and a few of the turn and time rules.

// randomHex is n random bytes in hex. The root's service.go.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// writeBodyErr answers a body decodeBody could not use: 413 (proto.CodeTooLarge) when err is over the limit, else 400
// with bad (the caller's own message, or err itself). The root's body.go.
func writeBodyErr(w http.ResponseWriter, err, bad error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	apierr.Write(w, http.StatusBadRequest, bad)
}

func marshalCanonicalJSON(v any) []byte { return scheduledrun.MarshalCanonicalJSON(v) }
func settingJSONEqual(a, b any) bool    { return scheduledrun.SettingJSONEqual(a, b) }
func cloneViaJSON[T any](v T) T         { return scheduledrun.CloneViaJSON(v) }
func mergeMapDelta[V any](base, target, fresh map[string]V) map[string]V {
	return scheduledrun.MergeMapDelta(base, target, fresh)
}

// settingRevisionCAS is the row-revision compare-and-set interface exposed by *db.DB and repositorystore.Store.
// The root's writer_lease.go.
type settingRevisionCAS interface {
	SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error)
	CompareSettingRevision(ctx context.Context, key string, expectedRev int64, value any) (int64, bool, error)
}

func splitLastTurn(items []proto.Item) (earlier, last []proto.Item) {
	return scheduledrun.SplitLastTurn(items)
}

func turnExchange(items []proto.Item) (ask, answer string) {
	return scheduledrun.TurnExchange(items)
}

func taskReplyItem(items []proto.Item) proto.Item {
	return scheduledrun.TaskReplyItem(items)
}

func turnReplyText(text string, clipped bool) string {
	return scheduledrun.TurnReplyText(text, clipped)
}

// userStoppedNotice is the notice the transcript reader puts where the user stopped a turn (Claude Code's "[Request
// interrupted by user]", Codex's turn_aborted; transcript/user_text.go, codex.go). The root's done.go.
const userStoppedNotice = transcript.InterruptedNotice

// silentTurn: a turn the node could read (it has items, at least the prompt) in which the agent neither replied nor
// called a tool. Claude Code ends a turn so, without an error, when the model service answers 200 with nothing in it
// (it retries once with a hidden "no visible output" prompt, then stops); Codex's rollout maps to the same items.
// Thinking alone is no output: the user sees nothing. The root's done.go.
func silentTurn(items []proto.Item) bool {
	none, stopped := turnWithoutOutput(items)
	return none && !stopped // stopped: the user stopped it (Esc), no failure to report
}

func turnWithoutOutput(items []proto.Item) (none, stopped bool) {
	return scheduledrun.TurnWithoutOutput(items)
}

// sameOptionalTime: a and b are both unset, or the same time. The root's receipt_rechecks.go.
func sameOptionalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// nodeOutdated: the hub refused a call for something the node is too old for. The root's start_profile.go.
func nodeOutdated(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == proto.CodeNodeOutdated
}

// LastRunes is the end of s, at most n characters, starting with … where it was cut. The root's chat_reply.go.
func LastRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n+1:])
}

// The root's own words and numbers the schedule names, here so they are not interface methods: a constant is no
// collaborator (#24453). Each is a copy of the root's, which keeps its own, and its comment names the file it has to
// agree with.

// silentTurnErrorIn is the interrupted receipt's detail for a turn with no output at all, in l. The root's
// tasks_follow.go.
func silentTurnErrorIn(l i18n.Lang) string { return i18n.T(l, "assistant-tasks.silent_turn") }

// skillReferenceError is the refusal a task carrying a skill reference it may not gets. The root's skill_mentions.go.
func skillReferenceError() error {
	return &rpc.Error{Code: "skill_unavailable", Message: assistantskills.ErrReference.Error(),
		Data: []byte(`{"delivered":"none","retryable":false}`)}
}

// maxSettingCASAttempts is how many times a settings compare-and-swap is replayed. The root's state_cas.go.
const maxSettingCASAttempts = 16

// meetingProfile is the profile a meeting's conversation starts with. The root's start_profile.go.
const meetingProfile = "legacy"

// The card sources a scheduled run's notices carry (docs/assistant/assistant.md "Scheduled tasks"). The root's
// card_layers.go, which lists them with every other source.
const (
	cardBriefFallback      = "brief_fallback"       // the briefing itself, when its run failed
	cardScheduleFailed     = "schedule_failed"      // a scheduled run failed
	cardScheduleLimitRetry = "schedule_limit_retry" // a run waiting out a usage limit
	cardScheduleRecovered  = "schedule_recovered"   // a task that completed after an alerted failure
	cardScheduleSkipped    = "schedule_skipped"     // a skipped scheduled run
	cardScheduleStreak     = "schedule_streak"      // scheduled runs failing in a row
)
