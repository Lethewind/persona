package codexstart

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// ReviewWait bounds one owner decision independently of the initial start.
const ReviewWait = 10 * time.Minute

type ReviewPorts = reviewPorts

type reviewPorts struct {
	Host                       host.Host
	Created                    *host.Created
	RawThread, Session, CardID string
	Ask                        func(context.Context, proto.Interaction) proto.Resolution
	Connected                  func() bool
	Owners                     func() map[string]string
	MatchesThread              func(string, string) bool
	Wait                       Wait
}

type pinnedDialog interface {
	PinStartDialog(context.Context, host.PaneRef, string, string) (orcahost.PinnedBox, int, error)
}

// A transport ending is not a cancellation of a reserved start. Keep explicit
// cancellation for local callers and the absolute review deadline in all cases.
func ReviewContext(ctx context.Context, peer *rpc.Peer, reserved bool) (context.Context, context.CancelFunc) {
	conn := rpc.ConnContext(ctx)
	if !reserved || conn == ctx {
		return context.WithTimeout(ctx, ReviewWait)
	}
	detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), ReviewWait)
	stop := context.AfterFunc(ctx, func() {
		if peer.Err() == nil && conn.Err() == nil {
			cancel()
		}
	})
	return detached, func() { stop(); cancel() }
}

// The card has no trust action. The owner can inspect individual hooks in
// Codex. The irreversible decision flag also excludes scoped credentials.
// The Codex observer namespace excludes autonomous, standing and delegated answers.
func (r *Review) Card(ctx context.Context, id, session, cwd string) proto.Interaction {
	lang := i18n.From(ctx)
	until, _ := ctx.Deadline()
	return proto.Interaction{
		ID: "codex-start-" + id, Agent: "codex", SessionID: session, Cwd: cwd,
		Kind: proto.IxQuestion, ToolName: "codex_start_hooks", Private: true, Reversible: new(false),
		Resumable: true, CanCancel: true, CreatedAt: time.Now().UTC(), ExpiresAt: until.UTC(),
		Questions: []proto.Question{{
			Question: i18n.T(lang, "node-codex-start.review_wait", i18n.Args{"count": r.count}),
			Options: []proto.QuestionOption{
				{Label: i18n.T(lang, "node-codex-start.review_terminal")},
				{Label: i18n.T(lang, "node-codex-start.review_without")},
				{Label: i18n.T(lang, "node-codex-start.review_cancel")},
			},
		}},
	}
}

var errReviewChanged = errors.New("Codex startup terminal changed")

// inspect pins reads and the single allowed key to the original process.
// Orca can reuse a pane key after replacing its terminal. Its creation receipt
// fences the write itself, including a replacement after the last read.
func (r *Review) inspect(ctx context.Context) (string, func() error, error) {
	h, ref := r.ports.Host, r.ports.Created.Pane
	pane := ref.String()
	var pid int
	read := func() (string, error) {
		return h.Read(ctx, ref, host.ReadOpts{Source: "visible", Lines: screen.DialogLines})
	}
	escape := func() error { return h.SendKeys(ctx, ref, "escape") }
	if ref.Kind == host.Orca {
		pin, ok := h.(pinnedDialog)
		if !ok {
			return "", nil, errReviewChanged
		}
		box, front, err := pin.PinStartDialog(ctx, ref, "codex", r.ports.RawThread)
		if errors.Is(err, orcahost.ErrBoxUnfenced) || errors.Is(err, orcahost.ErrNoTerminal) {
			return "", nil, errReviewChanged
		}
		if err != nil {
			return "", nil, err
		}
		pid = front
		read = func() (string, error) { return box.Read(ctx) }
		escape = func() error { return box.Type(ctx, "\x1b") }
	} else {
		a, err := h.Agent(ctx, ref)
		if err != nil {
			return "", nil, err
		}
		if a == nil || a.Agent != "codex" || a.PaneID != pane || a.TabID != r.ports.Created.SlotID ||
			a.WorkspaceID != r.ports.Created.SpaceID && r.ports.Created.SpaceID != "" {
			return "", nil, errReviewChanged
		}
		if id := a.SessionID(); id != "" {
			if r.thread != "" && r.thread != id || r.ports.RawThread != "" && id != r.ports.RawThread && id != r.ports.Session {
				return "", nil, errReviewChanged
			}
			r.thread = id
		}
		pid = a.ForegroundPID
		if pid == 0 {
			ps, err := h.PaneProcesses(ctx, ref)
			if err != nil || len(ps) == 0 {
				return "", nil, errReviewChanged
			}
			pid = ps[0]
		}
	}
	if pid <= 0 || r.pid != 0 && r.pid != pid {
		return "", nil, errReviewChanged
	}
	birth := procinfo.StartMark(pid)
	if birth == "" || r.birth != "" && r.birth != birth {
		return "", nil, errReviewChanged
	}
	r.pid, r.birth = pid, birth
	text, err := read()
	if err != nil {
		return "", nil, err
	}
	if procinfo.StartMark(pid) != birth {
		return "", nil, errReviewChanged
	}
	return text, escape, nil
}

func reviewComposerReady(text string) bool {
	view := screen.ReadCodex(text)
	return view.View == screen.CodexComposer && view.Draft == "" && len(view.Queued) == 0 &&
		!view.Working && !view.Compacting && !codexask.LoadingRE.MatchString(text) && !codexask.BusyStarting(text)
}

// Only one exact answer to this question can authorize input. No key, text,
// default, remembered choice or supervisor decision is ever forwarded.
func reviewAnswer(q proto.Question, res proto.Resolution) (skip, cancel bool) {
	if res.AnsweredBy != "" || res.Late || res.Always || res.Remembered || res.Dismiss || res.AlwaysAllow != nil ||
		len(res.Keys)+len(res.PreKeys)+len(res.Options) > 0 || res.Text != "" || res.Option != "" ||
		res.Action != "" || res.Allow != nil || res.Approve != nil {
		return false, false
	}
	if res.Cancel || len(res.Answers) != 1 {
		return false, res.IsQuestionCancel()
	}
	pick := res.Answers[q.Question]
	return pick == q.Options[1].Label, pick == q.Options[2].Label
}

// Wait owns the one pending occurrence. Recheck before cleanup too. The
// person at the keyboard can finish review while cancellation is in flight.
func (r *Review) Wait(ctx context.Context, p ReviewPorts, cwd, filePrompt string, began time.Time) (string, error) {
	r.ports = p
	id, err := r.wait(ctx, cwd, filePrompt, began)
	if err != nil && !r.Uncertain(filePrompt != "") {
		check, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer stop()
		text, _, readErr := r.inspect(check)
		if readErr != nil || !screen.CodexHooksReview(text) {
			r.replaced = true
		}
	}
	return id, err
}

// A terminal change retires the card before any more input is considered.
// Only a fresh composer (prepared/empty) or the original native argument in
// a new rollout proves readiness.
func (r *Review) wait(ctx context.Context, cwd, filePrompt string, began time.Time) (string, error) {
	p := r.ports
	ix := r.Card(ctx, p.CardID, p.Session, cwd)
	ask, cancel := context.WithCancel(ctx)
	defer cancel()
	var answer <-chan proto.Resolution
	var asked bool
	var reply *proto.Resolution
	var since time.Time
	for {
		if ctx.Err() != nil {
			return "", r.err
		}
		text, escape, err := r.inspect(ctx)
		if err != nil {
			if errors.Is(err, errReviewChanged) || r.pid > 0 && hostproc.ProcGone(r.pid, r.birth) {
				r.replaced = true
				return "", r.err
			}
			if since.IsZero() {
				since = time.Now()
			}
			if time.Since(since) >= nodeclient.ResumeWait {
				r.replaced = true
				return "", r.err
			}
		} else if r.Matches(text) {
			since = time.Time{}
			switch {
			case !asked:
				asked = true
				ch := make(chan proto.Resolution, 1)
				answer = ch
				go func() { ch <- p.Ask(ask, ix) }()
			case reply != nil:
				skip, stop := reviewAnswer(ix.Questions[0], *reply)
				reply = nil
				if stop {
					return "", r.err
				}
				if skip && ctx.Err() == nil && time.Now().Before(ix.ExpiresAt) {
					r.released = true
					// A transport error may be a lost reply. Poll for evidence,
					// never issue the key a second time.
					_ = escape()
				}
			}
		} else {
			cancel()
			asked, answer, reply = true, nil, nil
			if err := p.Wait.terminal.Failure(ctx, text); err != nil {
				return "", err
			}
			if SignInScreen(text) {
				return "", NotSignedIn()
			}
			if filePrompt == "" && reviewComposerReady(text) && p.Connected() {
				return p.Session, nil
			}
			if filePrompt != "" && !screen.CodexHooksReview(text) &&
				(r.released || screen.ReadCodex(text).View == screen.CodexComposer || codexask.MessageShown(text, filePrompt)) {
				r.released = true
				if p.Connected() {
					if id := r.firstThread(cwd, filePrompt, began, text); id != "" {
						return id, nil
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", r.err
		case res := <-answer:
			answer, reply = nil, &res
		case <-time.After(p.Wait.poll):
		}
	}
}

// The ordinary CLI already has the argument and starts the turn itself.
// The writer or the original pane's own echo must corroborate the rollout.
func (r *Review) firstThread(cwd, prompt string, began time.Time, text string) string {
	w, pane := r.ports.Wait, r.ports.Created.Pane.String()
	var match string
	owners := r.ports.Owners()
	for row := range w.threads(cwd, prompt, began) {
		if other, held := owners[row]; held && other != pane {
			continue
		}
		if r.thread != "" {
			if row != r.thread && !r.ports.MatchesThread(row, r.thread) {
				continue
			}
		} else if owners[row] != pane && !codexask.MessageShown(text, prompt) {
			continue
		}
		if match != "" && match != row {
			return ""
		}
		match = row
	}
	if match != "" && w.terminal.Claim(match) {
		return match
	}
	return ""
}

// Ready checks the same terminal again immediately before a prepared send.
func (r *Review) Ready(ctx context.Context) bool {
	text, _, err := r.inspect(ctx)
	return err == nil && ctx.Err() == nil && reviewComposerReady(text)
}

// Uncertain forbids destructive cleanup and replay after a replacement or
// after a native prompt may have entered its first turn.
func (r *Review) Uncertain(hasArgument bool) bool { return r.replaced || hasArgument && r.released }

// StartFailure preserves sign-in and coded startup failures through cleanup.
// If the pane could not be closed, automatic retries would be unsafe.
func StartFailure(err, cleanupErr error, tail string) error {
	message := fmt.Sprintf("%v\n%s", err, tail)
	var coded *rpc.Error
	if cleanupErr != nil {
		// A start that met Codex's sign-in screen stays that refusal: what stopped it is the launcher's sign-in,
		// whatever became of its tab (the cleanup's words follow).
		if errors.As(err, &coded) && coded.Code == proto.CodeCodexNotLoggedIn {
			return &rpc.Error{Code: coded.Code, Message: message + "\n" + cleanupErr.Error(), Data: coded.Data}
		}
		return &rpc.Error{Code: proto.CodeAgentStartStalled, Message: message + "\n" + cleanupErr.Error()}
	}
	if errors.As(err, &coded) {
		return &rpc.Error{Code: coded.Code, Message: message, Data: coded.Data}
	}
	return fmt.Errorf("%w\n%s", err, tail)
}

// FailureScreen retains the review even if only the footer fits in the
// bottom rows of a tall terminal.
func FailureScreen(ctx context.Context, pane string, review bool, read func(context.Context, string, string, int) (string, error)) string {
	shown, _ := read(ctx, pane, "recent-unwrapped", 30)
	if strings.TrimSpace(shown) == "" { // a screen Codex draws from the top of a tall pane: the bottom rows are blank
		shown, _ = read(ctx, pane, "visible", screen.DialogLines)
	} else if review && !screen.CodexHooksReview(shown) {
		// A tall pane whose footer sits near the bottom leaves recent-unwrapped non-empty with only the footer.
		if vis, visErr := read(ctx, pane, "visible", screen.DialogLines); visErr == nil && strings.TrimSpace(vis) != "" {
			shown = vis
		}
	}

	return shown
}
