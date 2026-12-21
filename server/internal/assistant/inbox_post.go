package assistant

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The assistant's own Inbox source (#6430, docs/assistant/inbox.md "Assistant rows"): a row the assistant puts into the
// Inbox for one of its conversations, so a result is not missed behind a quiet unread dot. Only the user's own request
// or a task they set makes one (the tool's description says so; a task's `inbox` is the user's setting). The source is
// internal, like a push subscription's: the manager writes the rows itself and no connector or hub reads anything.
//
// A row is the generic connector block the apps already draw for a source they do not know (thread, label, the
// conversation's page as url), so an older app shows a normal row and opens the conversation. One conversation has
// one row: a post within inboxPostWindow of the row's last one updates it (and opens it again when handled); a later
// one starts a new row.
//
// A post's text is the assistant's Markdown (a briefing with headings and lists). The row keeps it as it was written in
// body, which the detail draws (#9041); its summary, preview and chain message are the same words without the marks
// on one line, so a list row or an app that does not know body never shows ** or - .
const (
	inboxPostSource = "assistant"
	inboxPostKind   = "assistant_post"
	inboxPostWindow = 30 * time.Minute
	// A post's fields are cut like the Inbox's own: a title and a line for the list, a summary for the detail. The body
	// is the whole text of a long briefing, cut only past a few screens.
	inboxPostTitleMax, inboxPostSummaryMax, inboxPostReasonMax, inboxPostBodyMax = 80, 600, 120, 6000
)

// inboxPostOn: the assistant may put rows into the Inbox (the Inbox Sources page's switch; on unless turned off).
func (s *Service) inboxPostOn(ctx context.Context) bool {
	v := s.settings(ctx).InboxPost
	return v == nil || *v
}

// inboxPostArgs are inbox_post's arguments.
type inboxPostArgs struct {
	Title       string `json:"title"`
	Summary     string `json:"summary"`
	Tier        string `json:"tier"`
	Reason      string `json:"reason"`
	SourceLabel string `json:"source_label"`
	folder      string
}

func (a *inboxPostArgs) applyTaskDestination(task schedule.Task) {
	if a.SourceLabel == "" {
		a.SourceLabel = task.InboxSource
		if a.SourceLabel == "" {
			a.SourceLabel = i18n.InboxScheduledSourceLabel
		}
	}
	a.folder = task.InboxFolder
}

// toolInboxPost puts the conversation the call comes from into the user's Inbox (prompts/mcp/inbox/inbox_post.md).
func (s *Service) toolInboxPost(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var a inboxPostArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	if strings.TrimSpace(a.Title) == "" || strings.TrimSpace(a.Summary) == "" {
		return "", errors.New("title and summary are required")
	}
	if strings.TrimSpace(a.Reason) == "" {
		return "", errors.New("reason is required: say which request of the user's (or which task setting) makes this post")
	}
	switch a.Tier {
	case "", TierFYI, TierAction:
	default:
		return "", fmt.Errorf("tier %q: use \"action\" (needs the user) or \"fyi\" (worth knowing)", a.Tier)
	}
	if pol := s.selfPolicy(ctx, self); s.justMeNow(machine, self) || pol.Redact || pol.HideFromExtensions {
		// Like notify_user: a meeting's side turn and a conversation of a private space put nothing where the lists
		// (and the extensions that read them) can show it.
		return "", errors.New("this conversation can't be put into the Inbox")
	}
	if !s.inboxPostOn(ctx) {
		return "The user turned off \"Put assistant results in the Inbox\" (Inbox Sources), so nothing was added. If it matters, say so in this conversation.", nil
	}
	a.SourceLabel = strings.TrimSpace(a.SourceLabel)
	if err := assistantwire.CheckInboxSourceLabel(a.SourceLabel); err != nil {
		return "", err
	}
	if task, ok := s.schedule().ScheduledInboxTask(ctx, machine, self); ok {
		a.applyTaskDestination(task)
	}
	posted, err := s.postToInbox(ctx, machine, self, a, time.Now())
	if err != nil {
		return "", err
	}
	if posted.updated {
		return "The Inbox row for this conversation was updated.", nil
	}
	return "Added to the user's Inbox: it opens this conversation.", nil
}

// inboxPosted is what a post did.
type inboxPosted struct {
	id      string
	updated bool
}

// inboxPostConversation stamps only a post's save: ordinary edits of previously
// derived Inbox rows remain independent of their source conversation.
type inboxPostConversation struct{}

// postToInbox puts machine's conversation session into the Inbox. Under the hood it is a generic connector row of the
// source "assistant", thread = the conversation. A post within inboxPostWindow of the conversation's row updates that
// row, reopened when it was handled; any other makes a new one. The user's own policy for the source still applies.
func (s *Service) postToInbox(ctx context.Context, machine, session string, a inboxPostArgs, now time.Time) (inboxPosted, error) {
	// A delayed tool call or scheduled completion must not copy a deleted
	// transcript into a new or existing Inbox row. Keep the check and save
	// together with respect to deletion, while preserving already saved rows.
	defer s.conversationGuard.HoldRead()()
	if err := s.conversationAvailable(ctx, machine, session); err != nil {
		return inboxPosted{}, err
	}
	if err := s.inboxReady(ctx); err != nil {
		return inboxPosted{}, err
	}
	title := clip(oneLine(strings.TrimSpace(a.Title)), inboxPostTitleMax)
	body, summary := inboxPostText(a.Summary)
	tier := a.Tier
	if tier == "" {
		tier = TierFYI
	}
	l := s.inbox.userLang()
	label := i18n.T(l, "assistant-inbox_post.label")
	link := ""
	if web := s.webBase(ctx); web != "" { // an older app opens the row's url in its link card; without an address it has none
		link = sessionLink(web, machine, session, true)
	}
	thread := machine + "/" + session
	sum := sha1.Sum([]byte(thread + "\n" + now.UTC().Format(time.RFC3339Nano)))
	thing := connector.InboxThing{Thread: thread, Kind: inboxPostKind, Label: label, Title: title,
		Preview: clip(summary, 120), Context: title + "\n" + body, At: now, Last: hex.EncodeToString(sum[:8]), URL: link,
		Tier: connector.Tier(tier), Why: clip(oneLine(strings.TrimSpace(a.Reason)), inboxPostReasonMax)}
	// The chain's received entry says the post in plain words, not the context's Markdown lines.
	said := []InboxChainMessage{{Text: clip(summary, chainMessageText)}}

	b := &s.inbox
	// The candidate remains detached until its guarded DB commit succeeds. A
	// reader of the live Book must never see a post that admission can reject.
	it := &InboxItem{ID: inboxPostSource + ":" + hex.EncodeToString(sum[:8]), Source: inboxPostSource,
		Kind: inboxPostKind, Account: inboxPostSource, AccountName: label, StartedAt: now, Count: 1}
	var live *InboxItem
	var before InboxItem
	var updated bool
	var published bool
	apply := func(row *InboxItem) {
		prev := seenOf(row)
		fillConnectorItem(row, thing)
		if a.SourceLabel != "" {
			row.SourceLabel = a.SourceLabel
		}
		if a.folder != "" {
			row.Folder, row.FolderBy, row.FolderOf = a.folder, FolderByUser, ""
		}
		if row.DoneAt != nil {
			row.detachTurn()
			row.retireTurn(false)
		}
		row.DoneAt, row.DoneBy, row.Read = nil, "", false
		b.noteReceived(row, prev, said)
		row.Summary, row.Body, row.TriagedBy, row.Urgent = summary, body, "rules", false
		b.noteTriaged(row)
		b.applyPolicyTier(row)
	}
	syncExtRuleVis(ctx, s)
	writeCtx := context.WithValue(ctx, inboxPostConversation{}, [2]string{machine, session})
	failed := s.saveInboxPrepared(writeCtx, []*InboxItem{it}, func(row *InboxItem) *InboxItem {
		// Saving is serialized before selecting the target, so concurrent posts
		// still coalesce into the latest committed row for this conversation.
		for _, current := range b.items {
			if current.Source == inboxPostSource && current.Connector != nil && current.Connector.Thread == thread &&
				(live == nil || newerItem(current, live)) {
				live = current
			}
		}
		updated = live != nil && now.Sub(live.UpdatedAt) <= inboxPostWindow
		if updated {
			before = *live
			before.Chain = slices.Clone(live.Chain)
			*row = before
			row.Chain = slices.Clone(before.Chain)
		} else {
			live = nil
		}
		apply(row)
		return row
	}, func(failed map[string]bool) {
		if failed[it.ID] {
			return // nothing private entered the shared Book; there is nothing to roll back
		}
		if live == nil {
			if b.items[it.ID] != nil {
				return
			}
			b.publishItem(it.ID, it)
		} else if b.items[it.ID] == live && live.timing == before.timing && reflect.DeepEqual(*live, before) {
			// The identity check above keeps reflection out of distinct live timers.
			*live = *it // publish the exact committed snapshot when no concurrent edit needs rebasing
		} else if b.items[it.ID] == live {
			// Rebase the committed post on the live item: notes added while IO
			// was pending keep their chain entries, and concurrent user fields
			// (for example Read or DoneAt) remain the user's newer values.
			latest := *live
			live.Chain = slices.Clone(live.Chain)
			apply(live)
			live.ArrivedOf, live.ArrivedAt = it.ArrivedOf, it.ArrivedAt
			value, previous, current := reflect.ValueOf(live).Elem(), reflect.ValueOf(before), reflect.ValueOf(latest)
			for i := range value.NumField() {
				field := value.Type().Field(i)
				if !field.IsExported() {
					continue // reflect can neither read nor set it: rebaseInboxBookkeeping does, below
				}
				if field.Name == "Chain" || field.Name == "ChainSeq" {
					continue // apply appended the post to the chain that already holds the concurrent notes
				}
				if !reflect.DeepEqual(current.Field(i).Interface(), previous.Field(i).Interface()) {
					value.Field(i).Set(current.Field(i))
				}
			}
			rebaseInboxBookkeeping(live, &before, &latest)
		} else {
			return // a concurrent removal/replacement owns the live row now
		}
		b.touched(it.ID)
		published = true
	})
	if failed[it.ID] || !published {
		return inboxPosted{}, errInboxNotPersisted
	}
	return inboxPosted{id: it.ID, updated: updated}, nil
}

// rebaseInboxBookkeeping is postToInbox's rebase for InboxItem's unexported fields, which the reflect loop there
// cannot read (reflect.Value.Interface panics on them): as for the exported ones, a value that changed on the live row
// while the post's IO was pending (latest differs from before) stays the live row's; otherwise live keeps what the
// post's apply gave it. A new unexported field of InboxItem belongs here (TestInboxPostRebaseCoversUnexportedFields).
func rebaseInboxBookkeeping(live, before, latest *InboxItem) {
	live.timing = latest.timing // Posting never starts a draft. The next version check retires a stale observation.
	if !reflect.DeepEqual(latest.externalMoves, before.externalMoves) {
		live.externalMoves = latest.externalMoves
	}
	if latest.externalChecking != before.externalChecking {
		live.externalChecking = latest.externalChecking
	}
	// lastText and lastTextOf need nothing: a fill sets them and noteReceived drops them in one step under b.mu.
	if latest.replyClassifySerial != before.replyClassifySerial {
		live.replyClassifySerial = latest.replyClassifySerial
	}
	if latest.receivedInCollection != before.receivedInCollection {
		live.receivedInCollection = latest.receivedInCollection
	}
}

// inboxPostText is a post's text as the row keeps it: body, the Markdown as written (cut past inboxPostBodyMax), and
// summary, its words without the marks on one line (cut to inboxPostSummaryMax). Text that is all marks keeps them.
func inboxPostText(text string) (body, summary string) {
	body = clip(strings.TrimSpace(text), inboxPostBodyMax)
	summary = oneLine(textfmt.PlainMarkdown(body))
	if summary == "" {
		summary = oneLine(body)
	}
	return body, clip(summary, inboxPostSummaryMax)
}

// inboxPostEvery ends a run of a task set to "every": its conversation (machine, session) just finished a turn, and the
// row says what the run answered: its whole last reply, read from the conversation, as written (the session list's
// last_text is a line cut at 200 characters, kept only when the reply cannot be read). A run that failed or answered
// nothing puts nothing there (the failure is told as ever).
func (s *Service) inboxPostEvery(ctx context.Context, machine, session string) {
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return
	}
	var task schedule.Task
	for i := range sc.Tasks {
		t := sc.Tasks[i]
		if t.InboxEvery() && ((t.RunMachineID == "" || t.RunMachineID == machine) && t.RunSessionID == session ||
			(t.MachineID == "" || t.MachineID == machine) && t.SessionID == session) {
			task = t
			break
		}
	}
	if task.InboxEvery() {
		// Several one-off tasks can run in one chat. Its most recent run owns the result.
		for i := len(sc.Runs) - 1; i >= 0; i-- {
			run := sc.Runs[i]
			if !notifylog.RunEligible(run) || !notifylog.RunMatchesSession(run, machine, session) {
				continue
			}
			task = schedule.Task{}
			if index := sc.IndexLocked(run.RefID); index >= 0 {
				task = sc.Tasks[index]
			}
			break
		}
	}
	sc.Mu.Unlock()
	if !task.InboxEvery() || !s.inboxPostOn(ctx) {
		return
	}
	sess, ok := s.session(ctx, machine, session)
	if !ok || sess.Status == proto.StatusWorking || strings.TrimSpace(sess.TurnError) != "" || strings.TrimSpace(sess.LastText) == "" {
		return
	}
	text := sess.LastText
	if _, answer := s.lastTurn(ctx, machine, session); answer != "" {
		text = wire.AssistantCardText(answer) // a view block as the words it falls back to, as last_text has it
	}
	reason := i18n.T(s.inbox.userLang(), "assistant-inbox_post.every_reason")
	a := inboxPostArgs{Title: task.LabelIn(s.inbox.userLang()), Summary: text, Tier: TierFYI, Reason: reason}
	a.applyTaskDestination(task)
	if _, err := s.postToInbox(ctx, machine, session, a, time.Now()); err != nil {
		s.logf("task %s: Inbox row: %v", task.ID, err)
	}
}
