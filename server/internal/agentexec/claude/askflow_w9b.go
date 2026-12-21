package claude

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Claude Code asks every session of a config directory that was already open when a plugin was first installed there
// whether to turn it on (2.1.337):
//
//	Turn on the plugin persona@persona?
//	It was installed while this session was open. This reloads your plugins, as /reload-plugins does.
//	❯ 1. Not now
//	  2. Turn it on
//	  3. Chat about this
//
// No hook is asked; the Agent in the session waits until someone answers in its terminal (#24458). For the plugin this
// build carries, installed by the resident node's keeper or `persona-link plugin install`, the resident node answers
// "Turn it on" itself in the terminals it drives (#24553), and only when the screen shows exactly that question for
// exactly this build's plugin (PluginAskKeys), still does when read again right before the key goes. The node keeps the
// per-pane state and the effectful checks; this file holds the strict classifier, the pure verdict cores and the
// outside-terminal question-card projection.

const (
	// PluginAskMark is in every screen that can show the question: the only screens parsed for it.
	PluginAskMark = "installed while this session was open"
	// PluginAskQuestionFormat and PluginAskBody are the question for one plugin, with nothing updated along with it
	// ("Turning it on also updates …"), as Claude Code 2.1.337 asks it. PluginAskQuestionFormat is the %s format.
	PluginAskQuestionFormat = "Turn on the plugin %s?"
	PluginAskBody           = "It was installed while this session was open. This reloads your plugins, as /reload-plugins does."
	PluginAskHeader         = "Plugins"
)

// PluginAskAgain is how soon the same question in the same pane is taken up again, after a check that did not hold (a
// check may run while the keeper is still installing) or keys that did not close it.
const PluginAskAgain = 30 * time.Second

// PluginAskWait bounds one answer: the session check, Owns (two CLI commands under the check lock, which waits for a
// check under way) and the keys.
const PluginAskWait = 3 * time.Minute

// PluginAskForget is how long a pane not looked at is kept before it is forgotten.
const PluginAskForget = 10 * time.Minute

// OutsideAskPrefix starts the id of an outside-terminal question card; codex.answer tells it from a Codex card by it.
const OutsideAskPrefix = "clq_"

// askToolName is the AskUserQuestion tool name the transcript reader and card stamp match. The node keeps the same
// literal as its askTool constant.
const askToolName = "AskUserQuestion"

// PluginAskKeys are the keys that answer "Turn it on" to Claude Code's question about plugin id (its number, 2, which
// picks a choice of its question picker as a card's answer does), nil when d is not exactly that question: its header
// (when drawn) "Plugins", the question and its one sentence word for word (wrapped rows joined), the choices "Not now"
// and "Turn it on" with no detail, at most "Chat about this" after them, and the cursor on one of them. Nothing else
// may be on it: no command, warning, steps, check boxes, review or free-text field.
func PluginAskKeys(d *screen.Dialog, id string) []string {
	if d == nil || id == "" || d.Cursor == "" || d.Multi || len(d.Steps) > 0 || d.Review || d.Incomplete ||
		d.Command != "" || d.CommandCut || d.Warning != "" || d.Description != "" {
		return nil
	}
	if d.Header != "" && d.Header != PluginAskHeader {
		return nil
	}
	if strings.Join(strings.Fields(d.Question+" "+d.Detail), " ") != fmt.Sprintf(PluginAskQuestionFormat, id)+" "+PluginAskBody {
		return nil
	}
	opts := d.Options
	chat := len(opts) == 3 && opts[2].Kind == screen.KindChat
	if chat {
		opts = opts[:2]
	}
	if len(opts) != 2 {
		return nil
	}
	no, yes := opts[0], opts[1]
	// The parser takes the choice above "Chat about this" for AskUserQuestion's free-text field showing typed text
	// (screen.typedOption): this question has no such field, so that text is the choice's own label.
	if chat && yes.Kind == screen.KindTypeSomething {
		yes.Label, yes.Kind, yes.Text = yes.Text, "", ""
	}
	if no.Label != "Not now" || yes.Label != "Turn it on" {
		return nil
	}
	for _, o := range []screen.Option{no, yes} {
		if o.Kind != "" || o.Detail != "" || o.Checked || o.Text != "" {
			return nil
		}
	}
	if !slices.ContainsFunc(d.Options, func(o screen.Option) bool { return o.Key == d.Cursor }) || !slices.Equal(yes.Keys, []string{"2"}) {
		return nil
	}
	return []string{"2"}
}

// ScreenPolledPane reports whether pane is in an engine whose screens the node reads and types into for a dialog
// (restingClaude).
func ScreenPolledPane(pane string) bool {
	k := host.ParsePane(pane).Kind
	return k == host.Herdr || k == host.HerdrCore || k == host.Tern || k == host.Rex || k == host.Orca
}

// PluginAskSessionWhy is the pure verdict of the session-location switch: a non-empty sessionWhy already says what did
// not hold; otherwise the question's pane must be the pane the session is listed in. "" means the session is the one
// the node answers in.
func PluginAskSessionWhy(sessionWhy, listed, pane string) string {
	if sessionWhy != "" {
		return sessionWhy
	}
	if listed != pane {
		return "the question is in pane " + pane + ", the session in " + listed
	}
	return ""
}

// PluginAskRecheckWhy re-validates the screen read again right before the keys go: the dialog must still be the same
// revision and classify to the identical answer keys. "" means the question is unchanged and the keys may be sent.
func PluginAskRecheckWhy(d *screen.Dialog, rev, plugin string, keys []string) string {
	if d == nil || d.Rev != rev || !slices.Equal(PluginAskKeys(d, plugin), keys) {
		return "the question changed before the answer"
	}
	return ""
}

// CopyItemPtr returns a shallow copy of it so a cached item cannot be mutated through the caller; nil in, nil out.
func CopyItemPtr(it *proto.Item) *proto.Item {
	if it == nil {
		return nil
	}
	cp := *it
	return &cp
}

// ReadPendingOutsideAskFile refreshes f read-only (no pushLock, no subscriber push) and walks back through branch-aware
// PageTurns until it finds the current turn's boundary or latest tool call, returning that call when it is an open
// AskUserQuestion that has neither a tool_result nor a subsequent active-branch turn close.
func ReadPendingOutsideAskFile(f *transcript.File) (*proto.Item, error) {
	if _, _, err := f.RefreshExportSpan(); err != nil {
		return nil, err
	}
	answered := map[string]bool{}
	beforeSeq := 0
	for {
		items, hasMore, _ := f.PageTurns(beforeSeq, 2, 2000)
		var last *proto.Item
		sawBoundary := false
		for i := range items {
			it := items[i]
			switch {
			case it.Kind == proto.KindToolResult && it.ToolUseID != "":
				answered[it.ToolUseID] = true
			case IsOutsideTurnPrompt(it):
				last = nil
				sawBoundary = true
			case it.Role == "assistant" && it.Kind == proto.KindToolUse:
				cp := it
				last = &cp
				sawBoundary = true
			}
		}
		if sawBoundary || !hasMore || len(items) == 0 {
			if last == nil || last.ToolName != askToolName || last.ToolUseID == "" || answered[last.ToolUseID] || f.TurnClosedAfter(last.Seq) {
				return nil, nil
			}
			return last, nil
		}
		nextBefore := items[0].Seq
		if nextBefore <= 1 || (beforeSeq > 0 && nextBefore >= beforeSeq) {
			return nil, nil
		}
		beforeSeq = nextBefore
	}
}

// OutsideAnswerText is the user's answers as the message the session takes for them (agents/answer), "" when the
// resolution answers none of the card's questions.
func OutsideAnswerText(ix proto.Interaction, r proto.Resolution) string {
	return OutsideAnswerTextIn(ix, r, "")
}

// OutsideAnswerTextIn builds the same answer message with an explicit output language (the node passes the chat
// language for the assistant-authored reason).
func OutsideAnswerTextIn(ix proto.Interaction, r proto.Resolution, language string) string {
	a := prompts.AgentAnswer{Language: language, ByAssistant: r.AnsweredBy == proto.AnsweredByAssistant}
	if a.ByAssistant {
		a.Reason = OneLineText(r.Reason)
	}
	for _, qa := range proto.QuestionAnswers(ix, r) {
		if answer := strings.TrimSpace(qa.Answer); answer != "" {
			a.Items = append(a.Items, prompts.AgentAnswerItem{Question: OneLineText(qa.Question), Answer: answer})
		}
	}
	if len(a.Items) == 0 {
		return ""
	}
	return prompts.RenderAgentAnswer(a)
}

// OneLineText folds a question's line breaks: each answer is one line of the list the session reads.
func OneLineText(s string) string { return strings.Join(strings.Fields(s), " ") }

// BuildOutsideAskCard stamps the parsed question interaction into the clq_ card for the open call. It is the pure
// projection tail of Node.outsideAskCard: the caller has already confirmed the call is uncovered and parsed the
// questions, and supplies the transcript-derived title/cwd metadata and the already-hashed card id. now is the instant
// used for the fallback created time and the 24-hour expiry.
func BuildOutsideAskCard(
	ix proto.Interaction,
	call *proto.Item,
	cardID, sessionID string,
	cwd, name, nameSource string,
	metaTitle, metaCwd string,
	now time.Time,
) proto.Interaction {
	for i, q := range ix.Questions {
		if q.Options == nil {
			ix.Questions[i].Options = []proto.QuestionOption{}
		}
	}
	ix.ID = cardID
	ix.SessionID, ix.Agent, ix.ToolName, ix.ToolUseID = sessionID, "claude", askToolName, call.ToolUseID
	// No Skip: the inbox carries messages only, and any message to the session is taken as its answer.
	ix.CanCancel = false
	// Without a waiting hook or plugin response, the inbox can only abort the
	// question. Keep the answer owned and explain the fallback before doing so.
	ix.CanQueueAnswer, ix.CanInterruptAnswer = true, true
	ix.Cwd = cwd
	ix.CreatedAt = call.TS.UTC()
	if call.TS.IsZero() {
		ix.CreatedAt = now.UTC()
	}
	ix.ExpiresAt = now.Add(24 * time.Hour).UTC()
	ix.SessionTitle = metaTitle
	if ix.Cwd == "" {
		ix.Cwd = metaCwd
	}
	if ix.SessionTitle == "" && nameSource != "derived" {
		ix.SessionTitle = name
	}
	if ix.SessionTitle == "" && ix.Cwd != "" {
		ix.SessionTitle = filepath.Base(ix.Cwd)
	}
	return ix
}

// PluginAskKeeper is what the plugin-answer flow needs of the resident keeper
// (the node's claudeplugin.Keeper). The node aliases its own interface to it so
// white-box tests keep assigning fake keepers.
type PluginAskKeeper interface {
	PluginID() string
	Owns(ctx context.Context, id, dir string) (bool, string)
}

// The small function seams the node supplies for the effectful plugin-ask flow.
// They are method values or one-line closures over the node's own state, so the
// sink never imports node and no broad host interface or DTO is introduced.
type (
	// AskLogf logs one node line.
	AskLogf func(format string, args ...any)
	// AskBookBegin takes a question rev in a pane up.
	AskBookBegin func(pane, rev string, now time.Time) bool
	// AskBookEnd records how a question was left.
	AskBookEnd func(pane, rev, why string, now time.Time) bool
	// AskBookDue starts a lone screen read for a pane.
	AskBookDue func(pane string, now time.Time) bool
	// AskBookDone marks a lone read finished.
	AskBookDone func(pane string)
	// PluginAskSessionFn resolves the session location and config directory.
	PluginAskSessionFn func(id string) (pane string, pid int, dir, why string)
	// PluginAskAnswerFn is the background answer driver the see flow starts.
	PluginAskAnswerFn func(id, pane, rev string, keys []string, k PluginAskKeeper, plugin string)
)

// PluginAskSessionFlow is the whole pluginAskSession decision body: it resolves
// the listed polled Claude pane, the single live pid and its config directory,
// returning the first reason that does not hold. Node state is reached only
// through the supplied primitive seams; the lazy order (session run and config
// dir are read only after the pane gates pass) is preserved.
func PluginAskSessionFlow(id string,
	readAgent func() (agent, paneID string, ok, onList bool),
	personaOnly func() bool,
	personaStarted func() bool,
	run func() (pid int, start string, ok bool),
	startMark func(pid int) string,
	configDir func(pid int) (string, bool),
) (pane string, pid int, dir, why string) {
	agent, paneID, ok, onList := readAgent()
	switch {
	case !ok || agent != "claude" || paneID == "":
		return "", 0, "", "not a Claude Code pane the node lists"
	case !ScreenPolledPane(paneID):
		return "", 0, "", "its terminal is not one whose screen the node reads"
	case onList:
		return "", 0, "", "it is on Claude's agents list"
	case personaOnly() && !personaStarted():
		return "", 0, "", "Persona shows only the sessions it started"
	}
	runPID, start, runOK := run()
	if !runOK || runPID <= 0 {
		return "", 0, "", "no single live claude runs it"
	}
	if start != "" && startMark(runPID) != start {
		return "", 0, "", "its claude has exited"
	}
	dir, ok = configDir(runPID)
	if !ok {
		return "", 0, "", "its claude's config directory is unknown"
	}
	return paneID, runPID, dir, ""
}

// SeePluginAskFlow is the whole seePluginAsk body minus the node's keeper
// resolution: it rejects screens without the mark, classifies the exact
// question, takes the pane's slot and either logs the mismatch or starts the
// background answer. All state and effects go through the supplied seams.
func SeePluginAskFlow(id, pane, text string, k PluginAskKeeper,
	begin AskBookBegin, end AskBookEnd, logf AskLogf, answer PluginAskAnswerFn,
) {
	if !strings.Contains(text, PluginAskMark) {
		return
	}
	if k == nil {
		return
	}
	plugin := k.PluginID()
	d := screen.ParseDialog(text)
	keys := PluginAskKeys(d, plugin)
	rev := ""
	if d != nil {
		rev = d.Rev
	}
	now := time.Now()
	if !begin(pane, rev, now) {
		return
	}
	if keys == nil {
		if end(pane, rev, "not exactly the question for "+plugin, now) {
			logf("claude plugin: session %s (pane %s) shows a plugin question that is not exactly the one for %s; left for a person", id, pane, plugin)
		}
		return
	}
	go answer(id, pane, rev, keys, k, plugin)
}

// AnswerPluginAskFlow is the whole answerPluginAsk body: it checks the session
// and the plugin ownership, reads the screen again and presses the keys only
// when the question is unchanged. The deferred book end and reason log stay
// here so the why/changed semantics are identical to the node original.
func AnswerPluginAskFlow(id, pane, rev, plugin string, keys []string, k PluginAskKeeper,
	session PluginAskSessionFn,
	readScreen func(ctx context.Context, pane string) (string, error),
	sendKeys func(ctx context.Context, pane string, keys ...string) error,
	forget func(pane string),
	poke func(),
	logf AskLogf,
	endBook AskBookEnd,
) {
	ctx, cancel := context.WithTimeout(context.Background(), PluginAskWait)
	defer cancel()
	why := ""
	defer func() {
		if endBook(pane, rev, why, time.Now()) && why != "" {
			logf("claude plugin: session %s (pane %s) asks to turn %s on; left for a person: %s", id, pane, plugin, why)
		}
	}()
	listed, pid, dir, w := session(id)
	if why = PluginAskSessionWhy(w, listed, pane); why != "" {
		return
	}
	if ok, w := k.Owns(ctx, plugin, dir); !ok {
		why = w
		return
	}
	text, err := readScreen(ctx, pane)
	if err != nil {
		why = "the screen could not be read again: " + err.Error()
		return
	}
	d := screen.ParseDialog(text)
	if why = PluginAskRecheckWhy(d, rev, plugin, keys); why != "" {
		return
	}
	if err := sendKeys(ctx, pane, keys...); err != nil {
		why = "the keys did not go: " + err.Error()
		return
	}
	forget(pane)
	poke()
	logf("claude plugin: turned %s on in session %s (pane %s, config directory %s, claude %d): Claude Code asked because it was installed while the session was open",
		plugin, id, pane, dir, pid)
}

// LookForPluginAskFlow is the whole lookForPluginAsk body: it gates on a
// polled Claude pane with a keeper and a due slot, then reads that pane alone
// in the background and feeds the screen to the see flow.
func LookForPluginAskFlow(id string, a host.Agent, hasKeeper bool,
	due AskBookDue, done AskBookDone,
	readScreen func(ctx context.Context, pane string) (string, error),
	see func(id, pane, text string),
) {
	if a.Agent != "claude" || !ScreenPolledPane(a.PaneID) || !hasKeeper || !due(a.PaneID, time.Now()) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		text, err := readScreen(ctx, a.PaneID)
		cancel()
		done(a.PaneID)
		if err == nil {
			see(id, a.PaneID, text)
		}
	}()
}

// OutsideAskCacheEntry caches a private read-only transcript.File and its last
// derived pending AskUserQuestion for one file identity (os.SameFile + size +
// mtime). The node keeps a type alias so the codex card book can name the same
// map field without the sink importing node.
type OutsideAskCacheEntry struct {
	path  string
	stat  os.FileInfo
	size  int64
	mtime time.Time
	file  *transcript.File
	item  *proto.Item
}

// PendingOutsideAsk is the whole pendingOutsideAsk cache driver. It reads
// through a private branch-aware transcript.File (never acquiring subscriber
// push locks) and shares one source of truth across rewound branches, trailing
// text, meta intervals and large metadata tails. cache and mu are the node
// card book's map and its mutex, passed as standard seams. A transient open or
// read failure is never cached as a false negative.
func PendingOutsideAsk(cache *map[string]OutsideAskCacheEntry, mu *sync.Mutex, id, path, status string) *proto.Item {
	if status != "waiting" || path == "" {
		return nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	var f *transcript.File
	mu.Lock()
	if e, ok := (*cache)[id]; ok && e.path == path && e.stat != nil && os.SameFile(e.stat, st) {
		if e.size == st.Size() && e.mtime.Equal(st.ModTime()) {
			item := CopyItemPtr(e.item)
			mu.Unlock()
			return item
		}
		f = e.file // same underlying file grew or was edited: refresh incrementally
	}
	mu.Unlock()

	if f == nil {
		f = transcript.NewFile(path)
	}
	item, err := ReadPendingOutsideAskFile(f)
	if err != nil {
		// Transient open/read failure: never cache a false negative.
		return nil
	}
	mu.Lock()
	if *cache == nil {
		*cache = map[string]OutsideAskCacheEntry{}
	} else if len(*cache) >= 64 {
		clear(*cache)
	}
	(*cache)[id] = OutsideAskCacheEntry{
		path: path, stat: st, size: st.Size(), mtime: st.ModTime(), file: f, item: CopyItemPtr(item),
	}
	mu.Unlock()
	return item
}

// OutsideAnswerFlow is the whole outsideAnswer body: it rejects cancellation,
// dismisses from the computer, locates the live card, builds the answer text,
// sends it through the session inbox and holds the card while the transcript
// catches up. Every node effect (dismiss/hold book, card lookup, language,
// priority send and the typed gone refusal) is a small seam.
func OutsideAnswerFlow(
	ctx context.Context, session, id string, r proto.Resolution,
	dismiss func(session, id string),
	findCard func() *proto.Interaction,
	language func(context.Context) string,
	send func(context.Context, string) (handled bool, err error),
	hold func(session, id string),
	goneErr func() error,
) error {
	if r.Cancel {
		return fmt.Errorf("question cancellation is unavailable for a Claude session outside Persona's terminals")
	}
	if r.Dismiss {
		dismiss(session, id)
		return nil
	}
	card := findCard()
	if card == nil {
		return goneErr()
	}
	text := OutsideAnswerTextIn(*card, r, language(ctx))
	if text == "" {
		return fmt.Errorf("没有回答任何一道题")
	}
	handled, err := send(ctx, text)
	if !handled {
		return goneErr()
	}
	if err == nil {
		hold(session, id) // its transcript may show the question closed a moment after the inbox took the answer
	}
	return err
}

// PluginAskAnswersFor is the answersPluginAskFor scan: among the node's Claude
// session ids it finds one whose live run is pid and whose session resolution
// still returns that same pid with no rejection why. The node supplies the id
// list, the per-id run pid lookup and the session resolution seam.
func PluginAskAnswersFor(pid int, ids []string, runPID func(id string) (int, bool), session PluginAskSessionFn) bool {
	for _, id := range ids {
		if got, ok := runPID(id); ok && got == pid {
			_, runs, _, why := session(id)
			return why == "" && runs == pid
		}
	}
	return false
}
