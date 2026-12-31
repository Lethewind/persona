package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/echomatch"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/transcript"
)

// pastePlaceholder is Claude's placeholder for a long paste, after the `[Image #n]` chips of the pictures the same
// paste attached.
var pastePlaceholder = lazyre.New(`^\s*(?:\[Image #\d+\]\s*)*\[Pasted text #\d+`)

// claudeSend sends to a Claude Code pane: the steps that need the node's state, in their order. The typing and its
// confirmation are the driver's (claude.Type, claude.Confirm).
type claudeSend struct{ paneSend }

// send puts the message into the running Claude of pane, after the switch it carries out.
func (c claudeSend) send(ctx context.Context, pane string) error {
	n, id, opts := c.n, c.id, c.opts
	ps, handled, err := n.engineSwitchFirst(ctx, id, pane, c.kind, c.msg, opts)
	if handled {
		return err
	}
	if ps != nil {
		n.leaveLimitQuestion(ctx, id, pane) // the switch moves it off its usage limit: Claude Code's question about it goes
	}
	if host.ParsePane(pane).Kind == host.Tmux && ownerDeliveryOf(ctx) != nil {
		opts.readBox = true // never send an outside owner's go-ahead into an unseen dialog (#5965)
	}
	if err := n.enterPane(ctx, id, pane, c.kind, opts); err != nil {
		return err
	}
	switched := false
	if ps != nil {
		// The user's own message carries out the switch to another launcher they picked (sessionexec/switchflow/launcher.go): the
		// agent is quit and resumed there, in the same terminal, and the message goes to it. While the agent is busy
		// the message goes on the launcher it runs on and the switch waits; a failed switch is dropped with nothing
		// typed. The assistant's (switch_now) is refused then instead, and dropped.
		if pane, switched, err = n.switching().Apply(ctx, id, pane, *ps, opts.SwitchNow); err != nil {
			return err
		}
	}
	if !switched && !opts.SwitchNow {
		if switched, err = n.refreshManagedLauncher(ctx, id, pane); err != nil {
			return err
		}
	}
	// A restarted Claude may have come up behind a dialog: the text would answer it.
	if switched {
		if err := n.checkPaneFor(ctx, pane, "claude", sendOpts{}); err != nil {
			return err
		}
	}
	return c.deliver(ctx, pane)
}

// deliver types the message into a pane that is ready for it, a running Claude's or one just started for the message,
// and follows it into the transcript.
func (c claudeSend) deliver(ctx context.Context, pane string) error {
	n, id := c.n, c.id
	// A first send after reconnect must see the recorded pick. A busy Claude
	// still gets the message through its own input queue.
	if n.modelQueuePane(id, pane, "claude") && n.state.Loaded(ctx) == nil {
		if modelErr := n.terminalEdits().ApplyQueuedModelLocked(ctx, id); modelErr != nil {
			// A command whose delivery was uncertain may still be in the box.
			if err := n.checkPaneFor(ctx, pane, "claude", sendOpts{readBox: true}); err != nil {
				return err
			}
		}
		if err := n.terminalEdits().PermissionBarrier(ctx, id); err != nil {
			return err
		}
	}
	// A queued ultracode switch goes in before this message while Claude rests; at work, the message joins Claude's
	// own queue and the switch waits for the turn to end (agentexec/claude/ultracode). Whatever becomes of the switch (its
	// ultracode_note says), the message is sent: only a command that may still sit in the input box is not typed
	// over.
	if typed, err := n.ultraSwitches().Apply(ctx, id, pane); typed && err != nil {
		if err := n.checkPaneFor(ctx, pane, "claude", sendOpts{readBox: true}); err != nil {
			return err
		}
	}
	// A switch to Claude Code whose first message a dialog held back (sessionexec/switchflow/move.go): its handoff goes in front of
	// this message, whoever sends it, and is cleared once the message is in. One the session got a message since (typed
	// at the computer, or one sent with it whose arrival was not confirmed) or that it works without is dropped instead:
	// put in front again, it would come twice or after the conversation went on.
	text := c.msg.Text
	var handoff recordwire.Handoff
	var handoffClaim record.HandoffClaim
	hasHandoff := false
	if held, claim, ok := n.state.PendingHandoff(id); ok {
		handoff, handoffClaim, hasHandoff = held, claim, true
		if a, _ := n.agent(id); a.AgentStatus == proto.StatusWorking || n.promptedSince(id, handoff.At) {
			n.logf("session %s: its pending handoff is dropped: the session got a message since", id)
			n.state.ConsumeHandoff(id, &handoffClaim)
			hasHandoff = false
		} else {
			text = modelswitch.HandoffMessage(handoff.Text, handoff.From, handoff.To, handoff.Model, handoff.Resumed, text)
		}
	}
	text, err := n.withSkillsAndImages(ctx, id, text, c.msg, c.skills)
	if err != nil {
		return err
	}
	text = claude.EscapeMessageText(keepImagePaths(text))
	watch := n.watchPrompt(id, text) // where the transcript ends before the typing: what comes after may be this
	telemetry.NodeSendOf(ctx).Via("terminal").Mark("preflight_done", true)
	typedAt := time.Now()
	err = claude.Type(ctx, pane, text, n.claudePane(watch), n.claudeTiming)
	var dialog *claude.DialogOnScreen
	if errors.As(err, &dialog) {
		err = dialogRefusal(dialog.Plain)
		log.Printf("send %s: the host refused it, nothing typed: %v", id, err)
		return err
	}
	if err := n.promptFailed(id, pane, err); err != nil {
		return err
	}
	n.promptTyped(ctx, id, pane, text, true)
	confirmed, err := n.afterPrompt(ctx, id, pane, text, typedAt, watch)
	if owner := ownerDeliveryOf(ctx); owner != nil && host.ParsePane(pane).Kind == host.Tmux {
		if err == nil && !confirmed {
			err = uncertain(errors.New("消息已经打进电脑上的 tmux，但会话记录里没有看到它：先在电脑上看一眼再决定要不要重发。"))
		}
		if err == nil {
			owner.as, owner.reason = deliveredUserInput, "" // typed and confirmed in the outside Claude's tmux pane (#5965)
		}
	}
	if hasHandoff && err == nil {
		n.state.ConsumeHandoff(id, &handoffClaim) // in with this message (not when that is not known: promptedSince tells then)
	}
	telemetry.NodeSendOf(ctx).Confirmed(confirmed, err)
	return err
}

// claudePane is what the Claude driver may do in a pane, and see of the transcript through watch (nil: none to watch).
func (n *Node) claudePane(watch *promptWatch) claude.PaneSendPorts {
	return claude.PaneSendPorts{
		Prompt: func(ctx context.Context, pane, text string) error {
			if n.typesInto(pane) && n.waitsForInput(n.paneCaller(pane)) { // a question that came up while the screen was read
				return refusal(screen.DialogOpen, dialogMessage, nil)
			}
			return n.prompt(ctx, pane, text)
		},
		ReadPlainScreen: func(ctx context.Context, pane string) (string, error) {
			return n.readPane(ctx, pane, "visible", 60)
		},
		ReadScreen: func(ctx context.Context, pane string) (string, error) {
			s, err := n.readPaneANSI(ctx, pane, "visible", 60)
			if errors.Is(err, herdr.ErrTruncated) {
				// A pane herdr cannot send whole even without colors: its bottom rows, which hold the box (#6308).
				if b, _, readErr := n.bottomRead(ctx, pane); b != "" {
					return b, nil
				} else if errors.Is(readErr, errTerminalFinished) {
					return s, readErr
				}
			}
			return s, err
		},
		SendKeys: n.sendKeys,
		Stuck: func(box, prompted string) bool {
			watch.noteBox(box, prompted)
			return claude.PendingPrompt(box, prompted)
		},
		WatchTook: watch.took, WatchUsable: watch.usable,
		Logf: n.logf,
	}
}

// stuckPromptMessage: the prompt stayed in Claude's input box, Enter pressed (claude.Confirm).
const stuckPromptMessage = "消息已经打进电脑上 Claude 的输入框，但按了回车还停在框里，没进对话：在电脑上按回车发出去，或者清掉它再重发。"

// A guide of Claude Code's own (screen.Guide) can open the moment a message is submitted: 2.1.318's "Teach auto mode
// about your environment?" took the typed text and its Enter, the transcript never got the message, and the send still
// answered 200 (#5504). The check before typing cannot see it (it was not there yet), so afterPrompt looks at the
// screen claude.Confirm reads once the prompt has had its grace (no extra read): a guide at the bottom is declined
// with Esc (never Enter, which would start what it offers), and the message counts as delivered only once the
// transcript has it. Otherwise it is typed again into the emptied box, once; still not in, or no transcript to tell
// (typing again could run it twice), the send fails with delivered "unknown" instead of succeeding.

// guideTries is how many times a message a guide took is typed in all.
const guideTries = 2

// afterPrompt follows a prompt typed into Claude in pane at typedAt: claude.Confirm, then the guide check above.
// watch reads the transcript from where it ended before the typing (nil: nothing to watch). The result reports whether
// the final watch, including a guide retry's, saw the prompt. A missing pane requires an echo, as do routes that
// require proof of user input (#5965).
func (n *Node) afterPrompt(ctx context.Context, id, pane, text string, typedAt time.Time, watch *promptWatch) (bool, error) {
	// A partial echo can confirm delivery. Only this watch's enqueue, still live
	// in the same transcript, earns a queue receipt.
	confirmed := func(w *promptWatch) bool {
		if !w.took() {
			return false
		}
		if !w.lost && w.enqueued != "" && n.transcriptPath(id) == w.path {
			anchor := peer.TranscriptAnchor{Path: w.path, Offset: w.start, Identity: w.identity}
			obs := peer.ObserveTranscriptFileContext(ctx, anchor, func(offset int64, content string) bool {
				return offset == w.enqueueOff && content == w.enqueueRaw
			}, nil)
			if claude.VerifyTerminalEnqueueLive(obs, text, w.ownedBox.Box()) {
				markSendQueued(ctx)
			}
		}
		return true
	}
	finished := func(err error) (bool, error) {
		n.refreshFinishedHerdrPane(pane)
		if confirmed(watch) {
			return true, nil
		}
		return false, uncertain(err)
	}
	for try := 1; ; try++ {
		s, err := claude.Confirm(ctx, pane, text, typedAt, n.claudePane(watch), n.claudeTiming)
		if errors.Is(err, errTerminalFinished) {
			return finished(err)
		}
		if errors.Is(err, claude.ErrStuckInBox) {
			return false, uncertain(errors.New(stuckPromptMessage))
		}
		if err != nil {
			return false, err
		}
		plain := screen.Plain(s) // no screen: as before, nothing says it was lost
		guide := screen.Guide(plain)
		if guide == "" {
			return confirmed(watch), nil
		}
		head := screen.DialogHead(plain)
		if n.logger != nil {
			n.logger.Printf("a guide opened in %s as a message was submitted, declining it: %s", pane, head)
		}
		if err := n.declineGuide(ctx, pane); err != nil {
			if errors.Is(err, errTerminalFinished) {
				return finished(err)
			}
			return false, uncertain(fmt.Errorf(guideStuckMessage, clipDialog(head, 120)))
		}
		if confirmed(watch) {
			return true, nil // it went in before the guide opened
		}
		if n.transcriptPath(id) == "" || try == guideTries {
			return false, uncertain(fmt.Errorf(guideLostMessage, clipDialog(head, 120)))
		}
		s, err = n.readPaneANSI(ctx, pane, "visible", 60)
		if errors.Is(err, errTerminalFinished) {
			return finished(err)
		}
		if err != nil {
			return false, uncertain(fmt.Errorf(guideLostMessage, clipDialog(head, 120)))
		}
		if code, _ := screen.CheckClaude(s); code != "" {
			return false, uncertain(fmt.Errorf(guideLostMessage, clipDialog(head, 120))) // the box is not empty: not typed again
		}
		if n.logger != nil {
			n.logger.Printf("the message did not reach the transcript of %s, typing it again", id)
		}
		priorWatch := watch
		watch = n.watchPrompt(id, text)
		typedAt = time.Now()
		if err := n.promptClaude(ctx, pane, text); err != nil {
			n.reconcilePromptFailure(pane, err)
			// Attempt 1 was already typed into the pane, so never return delivered=none on a retry failure. Only when
			// the retry is proven to have typed nothing (deliveryRefusal) can a late transcript record on the original
			// watch confirm delivery without hiding a possible duplicate paste from the retry.
			if r := deliveryRefusal(err); r != nil {
				if confirmed(priorWatch) {
					return true, nil
				}
				dialog := clipDialog(head, 120)
				retryCode := rpcCode(r)
				data, _ := json.Marshal(map[string]any{
					"delivered":  deliveredUnknown,
					"reason":     "guide_retry_refused",
					"dialog":     dialog,
					"retry_code": retryCode,
				})
				return false, &rpc.Error{
					Code:    "delivery_unknown",
					Message: i18n.T(i18n.Default, "rpc-errors.guide_retry_refused", i18n.Args{"dialog": dialog, "retry_code": retryCode}),
					Data:    data,
				}
			}
			return false, uncertain(err)
		}
		n.execution().Input().Typed(pane, text)
	}
}

const (
	guideLostMessage  = "电脑上的 Claude Code 在收这条消息时弹出了它自己的引导对话框（「%s」），消息被它吞掉了，已经按 Esc 关掉，但没能确认消息进了对话：看看电脑上的终端，需要的话再发一次。"
	guideStuckMessage = "电脑上的 Claude Code 在收这条消息时弹出了它自己的引导对话框（「%s」），按 Esc 没有关掉，消息可能没进对话：在电脑上关掉它再发。"
)

// promptWatch reads what a session's transcript gets after a prompt is typed: from where the file ended just before
// the typing, so nothing written earlier counts (the previous message, a notification), and with no tail limit (a
// prompt with images is megabytes of base64 on one line: the tail a quick read takes never holds it whole, #6428).
type promptWatch struct {
	path       string
	off        int64
	start      int64
	identity   os.FileInfo
	rest       []byte // the start of a line not written whole yet
	want       []rune // the prompt's words (echoWords)
	prompt     string
	seen       bool
	enqueued   string // projected text of the matching enqueue, empty for a user line
	enqueueRaw string
	enqueueOff int64
	ownedBox   claude.FoldedDraftOwner
	// after filters rows when startup must attach after the transcript file appears; older matching prompts are not delivery.
	after time.Time
	lost  bool // the file shrank or was replaced: its lines are no longer what came after the typing
}

// usable: the watch can still tell (not nil, its file not written anew).
func (w *promptWatch) usable() bool { return w != nil && !w.lost }

// watchPrompt starts watching id's transcript for text, nil when there is none to watch or the text is local input.
func (n *Node) watchPrompt(id, text string) *promptWatch {
	if claude.IsLocalInput(text) {
		return nil
	}
	p := n.transcriptPath(id)
	if p == "" {
		return nil
	}
	st, err := os.Stat(p)
	if err != nil {
		return nil
	}
	return &promptWatch{path: p, off: st.Size(), start: st.Size(), identity: st, want: echomatch.Words(text), prompt: text}
}

// noteBox pins a draft observed for this send before a recovery Enter. A later
// folded enqueue must carry the same placeholder identities to use this proof.
func (w *promptWatch) noteBox(box, prompted string) {
	if w != nil && w.prompt == prompted {
		w.ownedBox.Note(box, prompted)
	}
}

// took reports whether a line written since the watch began is the prompt: a message to the agent, or input queued
// while Claude works, whose words start as the prompt's do (a prompt of pictures only: a message of the user's with a
// picture, not one a tool's result carries). Once seen, it stays so; a file that shrank is not read again (lost).
func (w *promptWatch) took() bool {
	if w == nil || w.lost {
		return w != nil && w.seen
	}
	f, err := os.Open(w.path)
	if err != nil {
		return w.seen
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return w.seen
	}
	if w.identity != nil && !os.SameFile(w.identity, st) || st.Size() < w.off {
		w.lost = true // replaced or written anew: its lines may predate the typing
		return w.seen
	}
	if w.seen {
		return true
	}
	if st.Size() == w.off {
		return false
	}
	buf := make([]byte, st.Size()-w.off)
	got, _ := f.ReadAt(buf, w.off)
	w.off += int64(got)
	lines := bytes.Split(append(w.rest, buf[:got]...), []byte("\n"))
	lineOff := w.off - int64(got) - int64(len(w.rest))
	w.rest = append([]byte(nil), lines[len(lines)-1]...)
	for _, line := range lines[:len(lines)-1] {
		if w.isPrompt(line, lineOff) {
			w.seen = true
			return true
		}
		lineOff += int64(len(line) + 1)
	}
	return false
}

// promptWords is how many of the prompt's first words a line must have: enough to tell it from another message,
// few enough for the line's own form of a long one.
const promptWords = 24

func (w *promptWatch) isPrompt(line []byte, lineOff int64) bool {
	var e struct {
		Type      string          `json:"type"`
		Timestamp json.RawMessage `json:"timestamp"`
		Operation string          `json:"operation"`
		Content   json.RawMessage `json:"content"`
	}
	if json.Unmarshal(line, &e) != nil {
		return false
	}
	if !w.after.IsZero() {
		var at time.Time
		if json.Unmarshal(e.Timestamp, &at) != nil || at.Before(w.after.Add(-time.Second)) {
			return false
		}
	}
	var words []rune
	image := false
	raw := ""
	switch e.Type {
	case "queue-operation":
		var content string
		if e.Operation != "enqueue" || json.Unmarshal(e.Content, &content) != nil {
			return false
		}
		words, image = echomatch.Words(content), imageChip.MatchString(content)
		raw = content
	case "user":
		var meta transcript.Meta
		for _, it := range transcript.ParseLine(0, line, &meta) {
			switch {
			case it.Role == "user" && it.Kind == proto.KindText && it.From == "":
				words = append(words, echomatch.Words(it.Text)...)
			case it.Role == "user" && it.Kind == proto.KindImage && it.ToolUseID == "": // not a tool result's picture
				image = true
			}
		}
	default:
		return false
	}
	k := min(len(w.want), promptWords)
	match := k == 0 && image || k > 0 && len(words) >= k && string(words[:k]) == string(w.want[:k])
	if !match && e.Type == "queue-operation" {
		match = claude.FoldedPromptOwned(raw, w.prompt, w.ownedBox.Box())
	}
	if match && e.Type == "queue-operation" {
		var meta transcript.Meta
		transcript.ParseLine(0, line, &meta)
		if len(meta.Queue) == 1 {
			w.enqueued, w.enqueueRaw, w.enqueueOff = meta.Queue[0], raw, lineOff
		}
	}
	return match
}

// declineGuide presses Esc once on the guide at the bottom of pane and waits up to noticeSettle for it to go; an
// error when it is still there (Esc is not pressed again) or the screen cannot be read.
func (n *Node) declineGuide(ctx context.Context, pane string) error {
	if err := n.sendKeys(ctx, pane, screen.GuideKeys...); err != nil {
		return err
	}
	n.forgetDialog(pane)
	for end := time.Now().Add(noticeSettle); ; {
		time.Sleep(noticeSettle / 10)
		s, err := n.dialogScreen(ctx, pane)
		if err != nil {
			return err
		}
		if screen.Guide(s) == "" {
			return nil
		}
		if time.Now().After(end) {
			return errors.New("the guide is still open")
		}
	}
}

var (
	imageChip    = lazyre.New(`\[Image #\d+\]`)
	attachedNote = lazyre.New(`(?s)<attached_images>.*?</attached_images>`)
)
