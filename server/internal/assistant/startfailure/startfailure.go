package startfailure

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// DirectoryMissing: the start's directory is not on that computer (node/control.go "directory %s does not exist").
// Choosing another directory or computer helps; a plain retry starts in the same one and fails again.
const DirectoryMissing = proto.CodeDirectoryMissing

// directoryMissingWords is the node's words for a missing start directory; its group is the directory.
var directoryMissingWords = lazyre.New(`^directory (.+?) does not exist(?::|$)`)

// signInScreenWords is the node's words for a start that met Claude Code's sign-in screen (node/claudeready.go
// firstRunScreen); a captured screen may follow them.
const signInScreenWords = "has not been set up yet: it is showing the sign-in screen"

// FromWords is the code (and its details) the node's uncoded words for a failed start name, or "" when they name
// none. With its code the hub's sentence says what to do, and no screen the node captured reaches the to-do.
func FromWords(text string) (string, map[string]string) {
	text = strings.TrimSpace(text)
	if m := directoryMissingWords.Regexp().FindStringSubmatch(text); m != nil {
		return DirectoryMissing, map[string]string{"directory": m[1]}
	}
	if strings.Contains(text, signInScreenWords) {
		return proto.CodeClaudeNotLoggedIn, nil
	}
	return "", nil
}

// Coded is a failed start's code and details: its plan task's (code, args), else what its words name (a to-do written
// before the hub named them, FromWords), with args kept.
func Coded(code string, args map[string]string, text string) (string, map[string]string) {
	args = maps.Clone(args)
	if code != "" {
		return code, args
	}
	named, more := FromWords(text)
	if named == "" {
		return "", args
	}
	if args == nil {
		args = map[string]string{}
	}
	maps.Copy(args, more)
	return named, args
}

// Text is a failed start's start_error in l: for a start the node refused with a code the hub words itself (a
// launcher or claude the new tab's shell does not have, node/shellmiss.go, #1642) that sentence, naming machine, for
// every app in the user's language; else the node's text as it is. The code and its details stay on the session.
func Text(l i18n.Lang, machine string, s proto.Session) string {
	if s.StartErrorCode == "" {
		return s.StartError
	}
	data := map[string]any{"machine_name": machine}
	for k, v := range s.StartErrorArgs {
		data[k] = v
	}
	if text := apierr.Sentence(l, s.StartErrorCode, data); text != "" {
		return text
	}
	return s.StartError
}

// WordsText is the hub's sentence for words that name a code (FromWords), in l, naming machine and the launcher the
// start ran (the sign-in sentence names the profile to sign in); "" when the words name none.
func WordsText(l i18n.Lang, machine, launcher, text string) string {
	code, args := FromWords(text)
	switch code {
	case "":
		return ""
	case DirectoryMissing:
		return i18n.T(l, "assistant-tasks.start_directory_missing", i18n.Args{"directory": args["directory"], "machine": machine})
	}
	return Text(l, machine, proto.Session{StartError: text, StartErrorCode: code, StartErrorArgs: map[string]string{"launcher": launcher}})
}

// RetryCannotHelp: a start refused with code fails the same way when started again as it was (its directory, its
// launcher's sign-in, a launcher or Claude Code that is not there); what helps is said by the code, and a launcher the
// hub suggests instead (retry_with) is a different start.
func RetryCannotHelp(code string) bool {
	switch code {
	case DirectoryMissing, proto.CodeDirectoryUnavailable, proto.CodeDirectoryUntypable,
		proto.CodeClaudeNotLoggedIn, proto.CodeCodexNotLoggedIn, proto.CodeAgyNotLoggedIn,
		proto.CodeClaudeMissing, proto.CodeLauncherMissing, proto.CodeLauncherIncompatible:
		return true
	}
	return false
}

// RetryHelps: the task page offers Retry for a failed start (not cancelled), from a conversation, whose code a plain
// retry can get past. Not the Needs you ask's 48-hour window: the page is where the owner starts an older one again.
func RetryHelps(failed, fromConversation bool, code string) bool {
	return failed && fromConversation && !RetryCannotHelp(code)
}

// AdmissionWaitKey formats the durable supervision fingerprint for a queued admission stretch.
func AdmissionWaitKey(planID string, queuedAt time.Time) string {
	return planID + "@" + queuedAt.UTC().Format(time.RFC3339Nano)
}

// NextAdmissionQueue computes the next attempt counter, stretch timestamps, retry flag,
// and gateway-wait preservation flag when parking an admission refusal.
func NextAdmissionQueue(now time.Time, interval time.Duration, retry bool, continueStretch, resetStretch bool, beforeAttempt int, beforeQueuedAt time.Time, beforeRetry bool) (attempt int, queuedAt, nextAt time.Time, outRetry, keepGateway bool) {
	attempt, queuedAt, nextAt, outRetry = 1, now, now.Add(interval), retry
	if !continueStretch {
		return attempt, queuedAt, nextAt, outRetry, false
	}
	queuedAt, attempt, outRetry, keepGateway = beforeQueuedAt, beforeAttempt+1, beforeRetry, true
	if resetStretch {
		queuedAt, attempt = now, 1
	}
	return attempt, queuedAt, nextAt, outRetry, keepGateway
}

// AdmissionQueueClaimRecoverable reports whether a persisted Claimed=true queue entry
// is an ordinary admission-queue retry that startup recovery may unclaim.
func AdmissionQueueClaimRecoverable(claimed, special, noReplay bool) bool {
	return claimed && !special && !noReplay
}

// AdmissionQueueExpired reports whether a bounded admission-queue entry exceeded its attempt or duration cap.
func AdmissionQueueExpired(bounded bool, attempt, maxAttempts int, queuedAt, now time.Time, maxWait time.Duration) bool {
	return bounded && (attempt >= maxAttempts || now.Sub(queuedAt) >= maxWait)
}

// Failure is why a task's Agent did not start, for the task page: its code and details (Coded), the computer's name,
// and whether Retry can help (RetryHelps). It leaves only as JSON: {"code","args","machine","retry"}.
type Failure struct {
	code    string
	args    map[string]string
	machine string
	retry   bool
	// open: a failed start (not cancelled) from a conversation, which Retry may start again once its code allows it.
	open bool
}

// Of is the start failure of a task whose start_error is text, from its plan task's code, details, computer name and
// suggested launchers; and those launchers while the start stays failed (a cancelled one suggests none).
func Of(text, code string, args map[string]string, machine string, retryWith []string, failed, fromConversation bool) (*Failure, []string) {
	code, args = Coded(code, args, text)
	if !failed {
		retryWith = nil
	}
	return &Failure{code: code, args: args, machine: machine, retry: RetryHelps(failed, fromConversation, code), open: failed && fromConversation}, retryWith
}

// SignInRecords are the hub's launcher checks: whether launcher on machine was found signed in at or after since
// (launcher health, models.(*Component).SignedInSince, #24290).
type SignInRecords interface {
	SignedInSince(ctx context.Context, machine, launcher string, since time.Time) bool
}

// SignedInAgain is f with Retry on when its start was refused as signed out (claude_not_logged_in,
// codex_not_logged_in) and records hold a passing check of the launcher it ran on machine (its id) since failedAt
// (#24471): the hub's verdict that signing in there helped, never the owner's word. f as it is otherwise.
func (f *Failure) SignedInAgain(ctx context.Context, records SignInRecords, machine string, failedAt *time.Time) *Failure {
	signedOut := f != nil && (f.code == proto.CodeClaudeNotLoggedIn || f.code == proto.CodeCodexNotLoggedIn || f.code == proto.CodeAgyNotLoggedIn)
	if !signedOut || f.retry || !f.open || failedAt == nil || machine == "" || f.args["launcher"] == "" ||
		!records.SignedInSince(ctx, machine, f.args["launcher"], *failedAt) {
		return f
	}
	again := *f
	again.retry = true
	return &again
}

// MarshalJSON writes f as the task page reads it.
func (f Failure) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Code    string            `json:"code,omitempty"`
		Args    map[string]string `json:"args,omitempty"`
		Machine string            `json:"machine,omitempty"`
		Retry   bool              `json:"retry"`
	}{f.code, f.args, f.machine, f.retry})
}

// transientWords are failures that read as passing: timeouts, dropped or refused connections, a busy node or upstream,
// and upstream HTTP answers that mean "not now" (404 included: a gateway that has not picked up its route yet).
var transientWords = lazyre.New(`(?i)deadline exceeded|timed? ?out|i/o timeout|connection (?:reset|refused|closed|aborted)|` +
	`broken pipe|unexpected eof|\beof\b|temporar(?:y|ily) (?:unavailable|failure)|try again|\bbusy\b|overloaded|` +
	`too many (?:requests|concurrent|starts|sessions)|concurrency limit|rate[- ]limit|no route to host|network is unreachable|` +
	`bad gateway|service unavailable|gateway time-?out|\b(?:http|status|upstream|code)\W{0,3}(?:404|429|5\d\d)\b|\b(?:502|503|504)\b`)

// permanentWords are failures that say something definite about the request: retrying them changes nothing.
var permanentWords = lazyre.New(`(?i)does not exist|no such file|not a directory|permission denied|not permitted|` +
	`\binvalid\b|unknown (?:launcher|permission|effort|agent)|unsupported|not installed|unauthori[sz]ed|forbidden|` +
	`authenticat|api key|usage limit|quota`)

// ReadsPermanent reports whether text contains definite failure markers (permanentWords) that retrying cannot fix.
func ReadsPermanent(text string) bool {
	return permanentWords.MatchString(text)
}

// ReadsPassing: text reads as a failure that passes (transientWords) and says nothing definite (permanentWords).
func ReadsPassing(text string) bool {
	return !ReadsPermanent(text) && transientWords.MatchString(text)
}

// WaitWords is how long a start waited in its queue, for people: "30 minutes", "2 hours", "1 hour 30 minutes";
// never Go's "30m0s".
func WaitWords(l i18n.Lang, d time.Duration) string {
	total := max(1, int(d.Round(time.Minute)/time.Minute))
	h, m := total/60, total%60
	minutes := i18n.T(l, "assistant-tasks.queue_wait_minutes", i18n.Args{"count": m})
	if h == 0 {
		return minutes
	}
	hours := i18n.T(l, "assistant-tasks.queue_wait_hours", i18n.Args{"count": h})
	if m == 0 {
		return hours
	}
	return i18n.T(l, "assistant-tasks.queue_wait_hours_minutes", i18n.Args{"hours": hours, "minutes": minutes})
}
