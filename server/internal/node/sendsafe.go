package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/inputbox"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/engineport"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// Typing into someone's terminal is the riskiest thing Persona does. Before a message goes into a running agent's
// pane the node reads the screen and refuses — nothing typed — when
//   - a dialog has the keyboard (permission prompt, picker, rewind): the text would pick an option (dialog_open);
//     A notice that Enter only closes (Claude Code's auto mode billing notice) is closed first when the send asks
//     for it (dismiss_notice); a refusal says what the dialog is (its first line) and whether it is such a notice;
//   - Claude's input box holds a draft typed at the computer, or bash mode: the message would be appended to it and
//     sent together, or run as a command (input_draft, with the box's text). The app may ask to clear that exact
//     draft and send (clear_draft).
// Sends carry the app's client_msg_id: a retry of one already delivered (the response was lost) is acknowledged
// without typing it again. See docs/protocol/protocol.md "Sending messages".

// dialogKeys checks that the session's screen still shows the dialog a card was made from (same revision) and
// returns it with the keys for option, worked out from the screen as it is now (an unnumbered list moves from where the
// cursor is): keys nil when no option is named (the caller's keys stand). A changed or gone dialog refuses with
// prompt_changed, nothing pressed.
func (n *Node) dialogKeys(ctx context.Context, id, rev, option string) (d *screen.Dialog, keys, pre []string, err error) {
	pane, err := n.paneFor(ctx, id)
	if err != nil {
		return nil, nil, nil, err
	}
	if d, err = n.dialogIn(ctx, pane); err != nil {
		return nil, nil, nil, err
	}
	if !sameDialog(d, rev) && d != nil && d.CommandCut {
		// A card made from the whole prompt (cardScreen, #23323): its revision covers the command from its first row,
		// which the bottom rows do not show, so it is checked against the whole prompt, read again now. A card made
		// from the bottom rows (an older hub's) matched them above, as before.
		if whole, ok := n.wholePrompt(ctx, pane); ok {
			if w := screen.ParseDialog(whole); sameDialog(w, rev) {
				d = w
			}
		}
	}
	if d, err = n.answerable(id, pane, rev, d); err != nil || option == "" {
		return d, nil, nil, err
	}
	o := d.Option(option)
	if o == nil {
		return nil, nil, nil, fmt.Errorf("the dialog has no option %q", option)
	}
	if o.Kind == screen.KindTypeSomething {
		return d, []string{"enter"}, o.Keys, nil
	}
	return d, o.Keys, nil, nil
}

// dialogIn is the dialog on pane's screen, nil when there is none; one too long to read refuses an answer.
func (n *Node) dialogIn(ctx context.Context, pane string) (*screen.Dialog, error) {
	text, err := n.dialogScreen(ctx, pane)
	if errors.Is(err, errDialogCut) {
		return nil, refusal(notDelivered, dialogCutMessage, nil)
	}
	if err != nil {
		return nil, err
	}
	return screen.ParseDialog(text), nil
}

// answerable is d, read from pane, when it is the dialog with revision rev and may be answered; else the refusal. The
// screen can be an old picture (#45688): what the session's hooks wait on goes before it.
func (n *Node) answerable(id, pane, rev string, d *screen.Dialog) (*screen.Dialog, error) {
	if !sameDialog(d, rev) {
		return nil, n.promptChanged(id, pane, rev, d)
	}
	if n.activeAskTable().Replaced(id, d) {
		n.logf("session %s: its hook waits on another question than dialog %s, which its screen shows", id, rev)
		return nil, n.promptChanged(id, pane, rev, nil)
	}
	return d, nil
}

// dialogMulti answers the multi-select question of the dialog a card was made from (same revision), by until
// (claude.AnswerMulti). A changed or gone dialog refuses with prompt_changed before any key.
func (n *Node) dialogMulti(ctx context.Context, id, rev string, want []string, text string, until time.Time) error {
	pane, err := n.paneFor(ctx, id)
	if err != nil {
		return err
	}
	d, err := n.dialogIn(ctx, pane)
	if err != nil {
		return err
	}
	if d == nil || !d.Multi {
		return n.promptChanged(id, pane, rev, d)
	}
	if d, err = n.answerable(id, pane, rev, d); err != nil {
		return err
	}
	text = strings.Join(strings.Fields(text), " ") // one line: a newline would be enter
	if text != "" && !n.canTypeText(pane) {
		return refusal(cannotType, cannotTypeMessage, nil)
	}
	wanted := map[string]bool{}
	for _, k := range want {
		if o := d.Option(k); o == nil || o.Kind != "" {
			return fmt.Errorf("the dialog has no option %q to check", k)
		}
		wanted[k] = true
	}
	pressed, err := claude.AnswerMulti(ctx, pane, d, wanted, text, until, n.dialogPorts(id))
	if pressed {
		return uncertain(err)
	}
	return err
}

// dialogPorts are the terminal of session id for an answer under way: a dialog another question has replaced is none.
func (n *Node) dialogPorts(id string) claude.DialogPorts {
	return claude.DialogPorts{SendKeys: n.sendKeys, SendText: n.sendText,
		Read: func(ctx context.Context, pane string) (*screen.Dialog, error) {
			text, err := n.dialogScreen(ctx, pane)
			if err != nil {
				n.logf("session %s: reading pane %s for its dialog: %v", id, pane, err)
				return nil, err
			}
			d := screen.ParseDialog(text)
			if n.activeAskTable().Replaced(id, d) {
				return nil, nil
			}
			return d, nil
		}}
}

// sameDialog: d is the dialog whose revision a card carries. A hub from before #5538 made the card with the old
// formula (screen.Dialog.LegacyRev). The squashed formula that ignored command spaces is deliberately not accepted:
// it collided between commands, so a card carrying it fails closed.
func sameDialog(d *screen.Dialog, rev string) bool {
	return d != nil && rev != "" && (d.Rev == rev || d.LegacyRev == rev)
}

// dialogRev is the revision of the dialog on a session.screen read, for the hub to make its card with: the same read
// dialogKeys checks against (plain, visible, screen.DialogLines rows), parsed by the same code. A hub and a node of
// different builds may parse a screen differently; with the node's own revision on the card they still agree.
// "" for any other read, or no dialog.
func dialogRev(text string, lines int, source, format string) string {
	if lines != screen.DialogLines || (source != "" && source != "visible") || format == "ansi" {
		return ""
	}
	if d := screen.ParseDialog(text); d != nil {
		return d.Rev
	}
	return ""
}

// promptChanged refuses an answer to the dialog with revision rev, d being what pane shows now (nil: none). The
// refusal and the log say both revisions and what the node read, so a mismatch can be seen (#5538). The log also
// names the agent's pane, the one session.screen reads for the card, in case the answer read another.
func (n *Node) promptChanged(id, pane, rev string, d *screen.Dialog) error {
	cardPane := "none"
	if a, ok := n.agent(id); ok {
		cardPane = a.PaneID
	}
	data := map[string]any{"rev": rev}
	if d == nil {
		n.logf("session %s: prompt_changed: the card's dialog %s, none in pane %s (the agent's pane: %s)", id, rev, pane,
			cardPane)
	} else {
		data["seen_rev"], data["seen_question"], data["seen_options"] = d.Rev, d.Question, len(d.Options)
		n.logf("session %s: prompt_changed: the card's dialog %s, %s in pane %s (the agent's pane: %s), %d options, question %q",
			id, rev, d.Rev, pane, cardPane, len(d.Options), d.Question)
	}
	return refusal(screen.PromptChanged, "终端上的对话框已经变了（可能在电脑上答过了），这次什么都没按：看看新的再答。", data)
}

// sendOpts are the optional fields of session.send.
type sendOpts struct {
	OnceID         assistantwire.RelayOnceID `json:"once_id,omitempty"`
	Steer          bool                      `json:"steer,omitempty"`
	ClientMsgID    string                    `json:"client_msg_id"`
	TaskID         string                    `json:"task_id"`
	WorkspaceID    string                    `json:"workspace_id"`
	WorkspaceLabel string                    `json:"workspace_label"`
	// ClearDraft is the draft the user saw in a refusal and chose to clear: cleared only if the box still shows it.
	ClearDraft string `json:"clear_draft"`
	// WaitForEffort says the sender can keep the message if the thinking effort is still pending.
	WaitForEffort bool `json:"wait_for_effort"`
	// DismissNotice: a notice that Enter only closes («Enter to continue», no options) is closed before the text is
	// typed. Any other dialog is refused as before.
	DismissNotice bool `json:"dismiss_notice"`
	// Launcher (and its model) resumes a session that is not running when nothing on this machine says which
	// launcher it ran with: the hub sends "New Agent"'s (hub/send.go). A recorded or inferred launcher wins.
	Launcher         string `json:"launcher"`
	Model            string `json:"model"`
	Effort           string `json:"effort"`
	ModelFingerprint string `json:"model_fingerprint"`
	// ApplySwitch: the user's own message from the chat of a session with a pending launcher switch, which carries the
	// switch out before it is typed (sessionexec/switchflow/launcher.go). Without it (any other sender) the message goes on the launcher
	// the agent runs on and the switch keeps waiting.
	ApplySwitch bool `json:"apply_switch"`
	// SwitchNow: the assistant's agent_switch (#5973), which picked the switch a moment before. It is carried out with
	// this message now or not at all: where apply_switch alone would type the message on the launcher the agent runs on
	// and keep the switch waiting (the agent busy, a draft or a dialog in the box), the message is refused with nothing
	// typed and the switch is dropped, so none waits for the user's next message (switchflow.Flow.Apply).
	SwitchNow bool `json:"switch_now"`
	// OwnerInput: the owner typed this message in their own app (the devices manager sets it from the hub's
	// human-input marker and drops any a caller sent). A Claude outside Persona's terminals takes it as the person's
	// input through its tmux pane, or through Persona's plugin when it has no pane; every other message keeps its inbox.
	OwnerInput bool `json:"owner_input"`
	// RelayFrom, RelayFromMachine, RelayFromRuntime and RelayFromSession: who wrote a non-owner message
	// (agent_send); hub drops them from app/extension sends. Used for the relay head (#25790, #16407) and held cards (#25941).
	RelayFrom        string `json:"relay_from"`
	RelayFromMachine string `json:"relay_from_machine"`
	RelayFromRuntime string `json:"relay_from_runtime"`
	RelayFromSession string `json:"relay_from_session"`
	// CompactIfFull: the assistant's agent_send (#11137): a Claude Code or Codex Agent whose context is nearly full when
	// the message would go in is compacted with its own /compact first (compact_before_send.go).
	CompactIfFull bool `json:"compact_if_full"`
	// Older managers set CompactIfFull on every nearly full wake. Only callers that saw
	// idle_compact_if_full can require checked idle compaction before Agy task input.
	RequireIdleCompact bool `json:"require_idle_compact,omitempty"`
	// readBox: a screen that cannot be read refuses (unreadBoxRefusal) instead of passing for an empty box. After a
	// command that may still sit in the box (agentexec/claude/ultracode), not knowing is not enough to type after it.
	readBox       bool
	lockedSession string // only a send holding this session's input lock may recover a takeback, or probe a herdr box
	// boxByCaller: the caller reads Claude's box itself right after this check, to refuse in words of its own (an
	// effort or speed change: claudeBox). On a plain screen the box is then left to it, not probed here as well.
	boxByCaller bool
}

// resumeLauncher is the launcher an offline session is resumed with to take a message, and the model to run it
// with: the one Persona started it with; else the one whose base URL and model its process showed (a session
// started outside Persona); else the one launcher whose config directory is the profile its transcript lives in
// (profileLauncher); else the hub's pick, with its model; plain claude only when there is none of them, marked as a
// guess (launcherGuessed). The first three keep the model it ran with.
func (n *Node) resumeLauncher(st record.View, id string, opts sendOpts) (string, modelExecution) {
	ran := modelExecution{Model: st.Model(), Fingerprint: st.ModelFingerprint()}
	if st.Launcher() != "" {
		return st.Launcher(), ran
	}
	if l := n.inferLauncher(id); l != "" {
		return l, ran
	}
	if l := n.profileLauncher(id); l != "" {
		return l, ran
	}
	if opts.Launcher != "" {
		return opts.Launcher, modelExecution{Model: opts.Model, Effort: opts.Effort, UseEffort: opts.ModelFingerprint != "", Fingerprint: opts.ModelFingerprint}
	}
	ran.launcherGuessed = true
	return "claude", ran
}

// Delivery states a failed send reports: "none" when nothing reached the pane (safe to resend), "unknown" when the
// failure came after typing started.
const (
	deliveredNone    = sessionexec.DeliveredNone
	deliveredUnknown = sessionexec.DeliveredUnknown
)

func refusal(code, message string, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	data["delivered"] = deliveredNone
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: b}
}

// rawMap crosses a typed-port JSON document back to the untyped map the node's
// legacy projection and runtime helpers mutate. The modelpool package carries
// only json.RawMessage payloads; this conversion lives at the adapter.
func rawMap(raw json.RawMessage) map[string]any {
	var data map[string]any
	_ = json.Unmarshal(raw, &data)
	if data == nil {
		return map[string]any{}
	}
	return data
}

// failure is a coded failure of something other than a message (a tab, a pane, a start's new tab): code and data for
// the hub to word in the reader's language (apierr), message the default language's words. Unlike refusal it says
// nothing about delivery.
func failure(code, message string, data map[string]any) error {
	e := &rpc.Error{Code: code, Message: message}
	if len(data) > 0 {
		e.Data, _ = json.Marshal(data)
	}
	return e
}

// hostFailure is the failure code (terminal_open_failed, tab_close_failed…) of something the engine would not do, err
// its words, which the hub's words name (data detail, #17057). It still matches what err matches (errors.Is, As), and
// a coded refusal err already is stays as it is: it says more.
func hostFailure(ctx context.Context, code string, err error) error {
	var re *rpc.Error
	if errors.As(err, &re) && re.Code != "" {
		return err
	}
	return host.Mark(failure(code, i18n.T(i18n.From(ctx), "rpc-errors."+code, i18n.Args{"detail": err.Error()}),
		map[string]any{"detail": err.Error()}), err)
}

// checkPaneFor checks that a pane is ready for input and reconciles a vanished pane before refusing.
func (n *Node) checkPaneFor(ctx context.Context, pane, kind string, opts sendOpts) error {
	return checkPaneOwner(n, ctx, pane, n.cli(kind), opts)
}

// checkPaneOwner runs one CLI owner's readiness check and reconciles a terminal that ended.
func checkPaneOwner(n *Node, ctx context.Context, pane string, owner cliSource, opts sendOpts) error {
	err := owner.paneReady(ctx, pane, opts)
	if !errors.Is(err, errTerminalFinished) {
		return err
	}
	n.refreshFinishedHerdrPane(pane)
	if opts.readBox {
		return n.unreadScreen(pane, err)
	}
	return deliveryRefusal(host.Mark(err, host.ErrNotDelivered))
}

// noticeTries is how many notices in a row a send closes at most (one may follow another).
const noticeTries = 3

// checkPaneReady asks the CLI that owns the pane whether typed input is safe.
func (n *Node) checkPaneReady(ctx context.Context, pane, kind string, opts sendOpts) error {
	return n.cli(kind).paneReady(ctx, pane, opts)
}

// preTypeDialogWait is the dialog check every CLI shares before a send may type:
// a session whose hook still waits on a dialog the node knows refuses, nothing pressed.
func (n *Node) preTypeDialogWait(ctx context.Context, pane string, opts sendOpts) error {
	id := cmp.Or(opts.lockedSession, n.paneCaller(pane))
	if !n.typesInto(pane) || !n.waitsForInput(id) {
		return nil
	}
	text, err := n.readPane(ctx, pane, "visible", 60)
	if errors.Is(err, errTerminalFinished) {
		return err
	}
	if !opts.DismissNotice || err != nil || !n.waitsOnNotice(id, text) {
		return dialogRefusalOf(text, false)
	}
	return nil
}

// genericPaneReady checks the numbered approvals and pickers of CLIs with no box
// of their own, and closes a notice the send asked it to.
func genericPaneReady(n *Node, ctx context.Context, pane string, opts sendOpts) error {
	text, err := n.readPane(ctx, pane, "visible", 60)
	if errors.Is(err, errTerminalFinished) {
		return err
	}
	if err != nil && opts.readBox {
		return n.unreadScreen(pane, err)
	}
	if err == nil && opts.DismissNotice {
		if text, err = n.closeNotices(ctx, pane, text, false); err != nil {
			return err
		}
	}
	if err == nil && screen.Choosing(text) {
		return dialogRefusal(text)
	}
	return nil
}

// paneReady is the generic CLI readiness check; the CLI types override it.
func (c plainCLI) paneReady(ctx context.Context, pane string, opts sendOpts) error {
	if err := c.n.preTypeDialogWait(ctx, pane, opts); err != nil {
		return err
	}
	return genericPaneReady(c.n, ctx, pane, opts)
}

// paneReady for Codex and TRAE CLI: their own screen (codexask.go); the botmux
// route queues the message as a turn of its own.
func codexPaneReady(n *Node, ctx context.Context, pane string) error {
	if host.ParsePane(pane).Kind == host.Botmux {
		return nil
	}
	return n.codexReady(ctx, pane, false)
}

func (c codexCLI) paneReady(ctx context.Context, pane string, _ sendOpts) error {
	return codexPaneReady(c.n, ctx, pane)
}

func (c traexCLI) paneReady(ctx context.Context, pane string, _ sendOpts) error {
	return codexPaneReady(c.n, ctx, pane)
}

func (c claudeCLI) paneReady(ctx context.Context, pane string, opts sendOpts) error {
	n := c.n
	if err := n.preTypeDialogWait(ctx, pane, opts); err != nil {
		return err
	}
	return claude.CheckPane(ctx, pane, claude.PaneCheckOptions{
		ClearDraft: opts.ClearDraft, ReadBox: opts.readBox, DismissNotice: opts.DismissNotice,
		BoxByCaller: opts.boxByCaller, LockedSession: opts.lockedSession,
	}, n.claudePaneCheckPorts(), n.plainScreen(pane))
}

// claudePaneCheckPorts binds the Claude pane check to the node's terminal,
// draft and dialog effects. Refusal codes and text stay built by the node.
func (n *Node) claudePaneCheckPorts() claude.PaneCheckPorts {
	return claude.PaneCheckPorts{
		ReadANSI:          n.readPaneANSI,
		ReadPlain:         n.readPane,
		BottomRead:        n.bottomRead,
		SendKeys:          n.sendKeys,
		UnreadScreen:      n.unreadScreen,
		CloseNotices:      n.closeNotices,
		CloseEffortPicker: n.closeStrayEffortPicker,
		OurInput:          n.ourInput,
		ClearWithdrawn:    n.clearWithdrawnDraft,
		HoldsSuggestion: func(ctx context.Context, pane, lockedSession string) bool {
			return n.holdsSuggestion(ctx, pane, sendOpts{lockedSession: lockedSession})
		},
		Logf:          n.logf,
		ForgetDraft:   func(pane string) { n.boxDrafts.Forget(pane) },
		DialogRefusal: func(plain string, whole bool) error { return dialogRefusalOf(plain, whole) },
		DraftRefusal: func(code, draft, clearable string) error {
			data := map[string]any{"draft": draft}
			if clearable != "" {
				data["clearable"] = clearable
			}
			return refusal(code, draftMessage(draft), data)
		},
		PlainBoxRefusal:   n.plainBoxRefusal,
		EffortPickerShown: modelpool.EffortPickerShown,
	}
}

// plainBoxRefusal checks Claude's input box on a plain screen (host.PlainScreen: Orca) before a message or one of
// Persona's commands goes in, shown being the screen as just read (#19340, #17042). An empty box, or the new-session
// tip, takes it. Other text is a draft typed at the computer or Claude's grey suggestion, which look the same without
// colors: the box probe tells them apart (inputbox.Probe). The suggestion takes it (the paste replaces it); a draft
// refuses it with its text (input_draft, as herdr's colored check does; clearable when it fills one row, which
// ctrl+k ctrl+u empty), and is left as it was; a probe that cannot tell refuses it too (input_box_unclear). A send
// whose user chose to clear that exact draft (clear_draft) has it cleared and the box confirmed free first
// (clearClaudeBox). A host that cannot probe keeps the check from before the probe: only dialogs refuse.
func (n *Node) plainBoxRefusal(ctx context.Context, pane, shown, clearDraft string) error {
	text, _ := inputbox.Text(shown)
	if inputbox.Empty(text) {
		return nil
	}
	if h, _, err := n.paneHost(pane); err != nil {
		return nil // as before the probe: the send goes on to the host, which finds the pane or refuses
	} else if _, ok := h.(boxProbeHost); !ok {
		return nil
	}
	// What we typed a moment ago may still show while Claude takes it: wait for the box to empty rather than probe our
	// own message and call it a draft (as herdr's check does).
	for wait := time.Now().Add(2 * time.Second); n.ourInput(pane, text) && time.Now().Before(wait); {
		if !sleepCtx(ctx, 100*time.Millisecond) {
			return n.unreadScreen(pane, ctx.Err())
		}
		s, err := n.readPane(ctx, pane, "visible", 60)
		if errors.Is(err, errTerminalFinished) {
			return err
		}
		if err != nil {
			return n.unreadScreen(pane, err)
		}
		if text, _ = inputbox.Text(s); inputbox.Empty(text) {
			return nil
		}
	}
	var box boxState
	var err error
	if clearDraft != "" && clearDraft == text && inputbox.OneRow(text) {
		box, err = n.clearClaudeBox(ctx, pane, text)
	} else {
		box, err = n.probedBox(ctx, pane, text)
	}
	switch {
	case box.plain || !box.draft:
		return nil
	case err != nil:
		if r := deliveryRefusal(err); r != nil {
			return r // the terminal could not be pinned for the probe (a permission dialog, no agent in front)
		}
		return modelpool.UnclearBoxRefusal(box.text)
	case box.unclear:
		return modelpool.UnclearBoxRefusal(box.text)
	}
	// Never the draft's text in the log.
	n.logf("send to %s refused: text typed in the box (box probe)", pane)
	data := map[string]any{"draft": box.text}
	if inputbox.OneRow(box.text) {
		data["clearable"] = box.text
	}
	return refusal(screen.InputDraft, draftMessage(box.text), data)
}

// errTerminalFinished marks a terminal that has ended or disappeared. ErrNotDelivered separately marks that no input was typed.
// It is the same sentinel the moved herdr-core host marks, so errors.Is survives the package boundary.
var errTerminalFinished = termherdr.ErrTerminalFinished

// Refusals of a host that takes input on its own terms (herdr-core): it refused the text with nothing typed, or it
// cannot type text without submitting it.
const (
	notDelivered      = "not_delivered"
	botmuxDownMessage = "这个会话在 botmux 里的机器人（%s）这次没有应答（%s），这条消息没有发出去：稍后再发。"
	cannotType        = "cannot_type"
	cannotTypeMessage = "电脑上的这个终端只能整条发送（粘贴后回车），不能只输入文字，这次什么都没按：在电脑上回答，或者直接发消息。"
)

// unreadBoxRefusal refuses a send whose screen could not be read, so a command typed a moment ago may still be in the
// box: nothing typed. The hub words it by its reason (apierr's notDeliveredKeys, #17057).
func unreadBoxRefusal() error {
	return refusal(notDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered_screen_unreadable"), map[string]any{"reason": "screen_unreadable"})
}

// unreadScreen is unreadBoxRefusal for a read of pane that failed with err: the error to the node's log with the pane
// and its host, its class (never its words, which may carry paths) to the refusal's read_error (#36072).
func (n *Node) unreadScreen(pane string, err error) error {
	class := nodekit.ReadErrorClass(err, herdr.ErrTruncated, errTerminalFinished)
	n.logf("send to %s refused: screen unreadable (%s host, %s): %v", pane, host.ParsePane(pane).Kind, class, err)
	return refusal(notDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered_screen_unreadable"), map[string]any{"reason": "screen_unreadable", "read_error": class})
}

// shellOnlyRefusal refuses a send into a pane whose agent exited, its terminal back at the shell: nothing typed. The
// hub words it by its reason (apierr's reasonKeys, #17057).
func shellOnlyRefusal() error {
	return refusal(notRunning, i18n.T(i18n.Default, "rpc-errors.not_running_agent_exited"), map[string]any{"reason": notRunningAgentExited})
}

// The reasons of a not_delivered refusal for botmux's 403 on a send as the owner (botmuxOwnerRefusedError), each worded
// by rpc-errors.not_delivered_<reason>.
const (
	botmuxOwnerUnresolvedReason = "botmux_owner_unresolved"
	botmuxOwnerMismatchReason   = "botmux_owner_mismatch"
	botmuxOwnerRefusedReason    = "botmux_owner_refused"
)

// deliveryRefusal is the refusal for a host's error that typed nothing (host.ErrNotDelivered, host.ErrAgentBlocked),
// nil for any other.
func deliveryRefusal(err error) error {
	if errors.Is(err, host.ErrAgentBlocked) {
		return refusal(screen.DialogOpen, dialogMessage, nil)
	}
	if !errors.Is(err, host.ErrNotDelivered) {
		return nil
	}
	if errors.Is(err, host.ErrDialogOpen) {
		return refusal(screen.DialogOpen, dialogMessage, nil)
	}
	if errors.Is(err, errShellOnly) {
		return shellOnlyRefusal()
	}
	if errors.Is(err, errTerminalFinished) {
		return refusal(notDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered_finished"), map[string]any{"reason": "terminal_finished"})
	}
	if app, why, ok := botmuxDaemonDown(err); ok {
		return refusal(notDelivered, fmt.Sprintf(botmuxDownMessage, app, why), nil)
	}
	if code, ok := botmuxOwnerRefusalKind(err); ok {
		// botmux's 403 for the owner: say which, so the hub words it (apierr notDeliveredKeys), not "try again shortly".
		reason := botmuxOwnerRefusedReason
		switch code {
		case engineport.BotmuxCodeOwnerUnresolved:
			reason = botmuxOwnerUnresolvedReason
		case engineport.BotmuxCodeOwnerMismatch:
			reason = botmuxOwnerMismatchReason
		}
		return refusal(notDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered_"+reason), map[string]any{"reason": reason})
	}
	return refusal(notDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered"), map[string]any{"reason": "terminal_refused"})
}

// typingRefusal refuses, before anything is pressed, keys that type text into a host that cannot type without
// submitting (host.TextTyper) — unless it is only text and enter, which goes as a prompt. Dialog answers with keys to
// press first (a free-text option) are refused here, not after the field was opened. Only a session the node already
// knows is checked: herdr's path makes no extra call.
func (n *Node) typingRefusal(id, text string, keys, pre []string) error {
	if text == "" {
		return nil
	}
	a, ok := n.agent(id)
	if !ok || n.canTypeText(a.PaneID) {
		return nil
	}
	if len(pre) == 0 && len(keys) == 1 && keys[0] == "enter" {
		return nil
	}
	return refusal(cannotType, cannotTypeMessage, nil)
}

const dialogMessage = "电脑上的终端正开着一个对话框（确认、选择列表等），这条消息没有发出去：先回答或关掉它再发。"

// dialogRefusal refuses a send into a pane whose screen (plain) shows a dialog, saying which: its first line, and
// notice when Enter only closes it (a send with dismiss_notice would close it and go through).
func dialogRefusal(plain string) error { return dialogRefusalOf(plain, true) }

// dialogRefusalOf is dialogRefusal for a screen read whole or only its bottom rows (bottomRead): those never make a
// notice, since the dialog's head and other options may be above them.
func dialogRefusalOf(plain string, whole bool) error {
	head, notice := screen.DialogHead(plain), whole && screen.NoticeOnly(plain)
	picker := whole && !notice && modelpool.EffortPickerShown(plain) // Esc closes it, nothing changed: dismiss_notice may (claude_modes.go)
	msg := dialogMessage
	if head != "" {
		msg = "电脑上的终端正开着一个对话框（「" + clipDialog(head, 120) + "」），这条消息没有发出去："
		switch {
		case notice:
			msg += "它只是一条通知，按回车就关掉，可以让发送先关掉它再发。"
		case picker:
			msg += effortPickerNotice
		default:
			msg += "先回答或关掉它再发。"
		}
	}
	data := map[string]any{"notice": notice || picker}
	if picker {
		data["picker"] = "effort"
	}
	if head != "" {
		data["dialog"] = head
	}
	return refusal(screen.DialogOpen, msg, data)
}

func clipDialog(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// closeNotices presses Enter on the notice shown at the bottom of pane (shown: its screen, with colors when ansi),
// and again on another notice that takes its place, up to noticeTries; it returns the screen after. Enter goes in
// only on a notice, and once per notice: after each press the screen is read until the notice is gone or another
// one shows (noticeSettle), never again on the same one — a second Enter on Claude's input box would send its
// suggestion. A notice still there then refuses the send. A failed key press refuses it too: nothing was typed.
func (n *Node) closeNotices(ctx context.Context, pane, shown string, ansi bool) (string, error) {
	read := func() (string, error) {
		if ansi {
			if s, err := n.readPaneANSI(ctx, pane, "visible", 60); err == nil {
				return s, nil
			}
		}
		return n.readPane(ctx, pane, "visible", 60)
	}
	for try := 0; try < noticeTries; try++ {
		plain := screen.Plain(shown)
		if !screen.NoticeOnly(plain) {
			return shown, nil
		}
		head := screen.DialogHead(plain)
		if n.logger != nil {
			n.logger.Printf("closing a notice in %s before sending (dismiss_notice): %s", pane, head)
		}
		if err := n.sendKeys(ctx, pane, "enter"); err != nil {
			return "", dialogRefusal(plain)
		}
		n.forgetDialog(pane)
		gone := false
		for end := time.Now().Add(noticeSettle); ; {
			time.Sleep(noticeSettle / 10)
			s, err := read()
			if err != nil {
				return "", err
			}
			shown = s
			p := screen.Plain(s)
			if !screen.NoticeOnly(p) || screen.DialogHead(p) != head {
				gone = true
				break
			}
			if time.Now().After(end) {
				break
			}
		}
		if !gone {
			return "", dialogRefusal(screen.Plain(shown)) // Enter did not close it: not pressed again
		}
	}
	return shown, nil
}

// noticeSettle is how long Claude has to take a notice off the screen after Enter. Tests doctor.Shorten it.
var noticeSettle = time.Second

func draftMessage(draft string) string {
	if r := []rune(draft); len(r) > 200 {
		draft = string(r[:200]) + "…"
	}
	if draft == "" {
		return "电脑上的输入框里有没发出去的内容，这条消息没有发出去，免得拼在一起。"
	}
	return "电脑上的输入框里有没发出去的内容：「" + draft + "」。这条消息没有发出去，免得拼在一起。"
}

func uncertain(err error) error       { return sessionexec.Uncertain(err) }
func maybeDelivered(err error) bool   { return sessionexec.MaybeDelivered(err) }
func deliveredOf(e *rpc.Error) string { return sessionexec.DeliveredOf(e) }

// Herdr resumes offline sessions in a new pane, and so does Orca (all but Claude Code since #17044) once nothing has
// the session open: a Claude session once its last pane runs no agent (suspended, in the background) and start's openElsewhereRefusal finds
// no live claude on it; a Codex thread once no process holds its rollout (codex_resume.go); a TRAE CLI session once no
// pane runs it.
const (
	notRunning = "not_running"
	notInFront = "agent_not_in_front"
)

// Why a session is not running, beside proto.NotRunningEngine (not_running's data reason, apierr's reasonKeys, #17057):
// its folder is gone, its resume in a new tab never came up, its agent exited back to the shell.
const (
	notRunningDirectoryGone = "directory_gone"
	notRunningResumeTimeout = "resume_timeout"
	notRunningAgentExited   = "agent_exited"
)

// notRunningRefusal refuses, with nothing typed, a send to a session that is not live when the machine's engine
// cannot start sessions (no host.Launcher) or is Orca, instead of trying to resume it there: when the pane it was last
// seen in is still there, its agent is not in front (suspended, in the background); otherwise it is gone. nil when the
// engine can resume it: herdr, and Orca for a session it continues (orcaContinues). A resume (resumeOtherWith) checks
// the engine with resumeEngineRefusal instead: it does not stop at the pane a stopped agent left its shell in.
func (n *Node) notRunningRefusal(ctx context.Context, id string) error {
	h := n.hosts.Get(n.startKind(ctx))
	if h == nil {
		return nil
	}
	if _, ok := h.(host.Launcher); ok && h.Kind() != host.Orca {
		return nil
	}
	pane := n.panes.View().LastPane(id)
	if pane != "" {
		if ph, ref := n.hosts.Pane(pane); ph != nil {
			if _, err := ph.Agent(ctx, ref); err == nil {
				log.Printf("send %s: not on the live list; its last pane %s is still open: refused as not in front", id, pane)
				return refusal(notInFront, i18n.T(i18n.From(ctx), "rpc-errors.agent_not_in_front"), nil)
			}
		}
	}
	if h.Kind() == host.Orca && n.orcaContinues(id) {
		log.Printf("send %s: not on the live list (last pane %q): resuming it in Orca", id, pane)
		return nil
	}
	log.Printf("send %s: not on the live list (last pane %q): refused as not running", id, pane)
	return notRunningOn(ctx, proto.EngineNames[h.Kind()])
}

// orcaContinues: Orca can continue session id once its agent is gone, in a new terminal as herdr does: a Claude
// session (its own <id>.jsonl), and since #17044 a Codex thread (its rollout) or a TRAE CLI session. A pi session is its
// runtime's, resumed through the runtime's resume_argv (pi.go); an omp session is not resumed in Orca (ompresume.go).
func (n *Node) orcaContinues(id string) bool {
	return n.claudeTranscript(id, true) != "" || n.codexPath(id) != "" || n.traexPath(id) != ""
}

// notRunningOn is the refusal of a message to a session that is not live in engine (its name), which cannot bring it
// back from here. The hub words it in the request's language by its reason (apierr, rpc-errors.not_running_engine).
func notRunningOn(ctx context.Context, engine string) error {
	return refusal(notRunning, i18n.T(i18n.From(ctx), "rpc-errors.not_running_engine", i18n.Args{"engine": engine}),
		map[string]any{"reason": proto.NotRunningEngine, "engine": engine})
}

// resumeEngineRefusal is a resume's check of the start's engine (resumeOtherWith): one that opens terminals (herdr,
// Orca, Tern) brings the session back in a new one, or in the shell its agent left (stopped.go). The pane the agent was
// last seen in does not stop it as it stops a message on Orca (notRunningRefusal): a stopped agent leaves its shell
// there (stopped.go), and a writer still holding the conversation (a Codex suspended there, holding its rollout) is kept out
// by the conversation's own check before this one (codexHeldNow). An engine that cannot start sessions refuses as
// notRunningRefusal does.
func (n *Node) resumeEngineRefusal(ctx context.Context, id string) error {
	if _, ok := n.hosts.Get(n.startKind(ctx)).(host.Launcher); ok {
		return nil
	}
	return n.notRunningRefusal(ctx, id)
}

func (n *Node) execution() *sessionexec.Directory { return n.assistantExec().Execution() }

func (n *Node) assistantExec() *assistant.Sessions { return n.books().Assistants() }

// Wait outside the input reservation. A start supplies its own first prompt.
func (n *Node) inputTurn(ctx context.Context, id string) (func(), error) {
	return n.execution().Begin(ctx, id, admissionFrom(ctx), func() error {
		if err := n.starts.wait(ctx, id); err != nil {
			return err
		}
		return n.books().Switches().Wait(ctx, id)
	})
}

func (n *Node) ourInput(pane, box string) bool {
	text, ok := n.execution().Input().Recent(pane)
	b := strings.Join(strings.Fields(box), "")
	return ok && b != "" && (strings.HasPrefix(strings.Join(strings.Fields(text), ""), b) || pastePlaceholder.MatchString(box))
}

// steerGate is open for CLIs with no progress gate of their own.
func (plainCLI) steerGate(string) bool { return true }

// steerBeforeEscape has no extra pre-check for CLIs whose shared pane check
// already ran when the message was admitted.
func (plainCLI) steerBeforeEscape(context.Context, string, string, sendOpts) error { return nil }

// claudeSteerGate waits until Claude has written text or used a tool before Escape may steer its turn.
func (c claudeCLI) steerGate(id string) bool { return canSteerClaude(c.n, id) }

// agy/cursor work-agent panes run the shared box check again before Escape,
// as their host prompt check would otherwise only run after the interrupt.
func (c agyCLI) steerBeforeEscape(ctx context.Context, id, pane string, opts sendOpts) error {
	return checkPaneOwner(c.n, ctx, pane, c, opts)
}

func (c cursorCLI) steerBeforeEscape(ctx context.Context, id, pane string, opts sendOpts) error {
	return checkPaneOwner(c.n, ctx, pane, c, opts)
}
