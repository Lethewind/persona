package node

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// How long, and how often, the node looks at the terminal while a plan waits to be decided. Long: a plan approved in
// the terminal with "manually approve" is followed at once by a permission dialog, which hides the footer until it is
// answered.
const (
	planThenWatch = 10 * time.Minute
	planThenEvery = 3 * time.Second
	// planThenSet bounds pressing the session over to its mode (modelpool.DriveTuiMode, whose waits have to fit in it).
	planThenSet = 20 * time.Second
)

// paneGone says that err means the pane, or the program in it, is gone.
func paneGone(err error) bool {
	return herdr.IsPaneNotFound(err) || errors.Is(err, errTerminalFinished) || errors.Is(err, host.ErrNotRunning)
}

// effortKeys is a Claude Code's terminal for its /effort picker, with the host's own errors.
type effortKeys struct{ n *Node }

func (k effortKeys) ReadPane(ctx context.Context, pane string) (string, error) {
	return k.n.readPane(ctx, pane, "visible", 60)
}

func (k effortKeys) SendKeys(ctx context.Context, pane string, keys ...string) error {
	err := k.n.sendKeys(ctx, pane, keys...)
	if err == nil && keys[0] == "esc" {
		k.n.forgetDialog(pane) // the picker its last read showed is closing
	}
	return err
}

func (k effortKeys) SendText(ctx context.Context, pane, text string) error {
	return k.n.sendText(ctx, pane, text)
}

func (k effortKeys) HostPrompt(ctx context.Context, pane, text string) error {
	err := k.n.hostPrompt(ctx, pane, text)
	if r := deliveryRefusal(err); r != nil {
		return r
	}
	return err
}

func (k effortKeys) ReadBox(ctx context.Context, pane string) (modelpool.Box, error) {
	b, err := k.n.claudeBox(ctx, pane, true)
	return b.box(), err
}

func (k effortKeys) AwaitingInput(pane string) bool {
	id := k.n.panes.View().Session(pane)
	return id != "" && k.n.terminalAwaitingInput(id)
}
func (k effortKeys) DialogRefusal(plain string) error { return dialogRefusal(plain) }
func (k effortKeys) Logf(format string, args ...any)  { k.n.logf(format, args...) }

// modeKeys is the terminal for a change of session id's mode: a pane that is gone, or a key the host refused, is the
// change's own refusal.
type modeKeys struct {
	effortKeys
	id string
}

func (k modeKeys) ReadPane(ctx context.Context, pane string) (string, error) {
	s, err := k.effortKeys.ReadPane(ctx, pane)
	if err != nil && paneGone(err) {
		err = k.n.noPaneForModes(k.id)
	}
	return s, err
}

func (k modeKeys) SendKeys(ctx context.Context, pane string, keys ...string) error {
	err := k.effortKeys.SendKeys(ctx, pane, keys...)
	if err != nil && paneGone(err) {
		return k.n.noPaneForModes(k.id)
	}
	if r := deliveryRefusal(err); r != nil {
		return r
	}
	return err
}

func (n *Node) tuiSetEffort(ctx context.Context, pane, effort string) error {
	return modelpool.DriveEffort(ctx, effortKeys{n}, pane, effort, n.canTypeText(pane), time.Sleep)
}

// modeSite is the run of session id in pane as this connection knows it now.
func (n *Node) modeSite(id, pane string) modelpool.ModeSite {
	st, _ := n.state.Get(id)
	pid, process := n.hooks.Process(id)
	return modelpool.NewModeSite(id, pane, n.logical.Generation(), st.PaneRun(), st.StartedAt(), st.Incarnation(), pid, process)
}

// modeHeld says that mode would let a session write that may not: a read-only one, a guest's, a visitor's or a router's.
func (n *Node) modeHeld(id, mode string) bool {
	if runtimeextras.ClearWritableMode(mode) == mode {
		return false
	}
	guest, _, _, _, _ := n.guests(nil).Resolve(id, "")
	return guest || n.isReadonlyProtected(nil, id) || n.sessionFlags().Visitor(id) || n.sessionFlags().Router(id)
}

// drivePermission presses session id's Claude in pane over to mode; the caller holds its modesInput. After a failure
// that pressed a key the session shows the mode last seen there, not the one from before, and correctMode corrects it
// from then on.
func (n *Node) drivePermission(ctx context.Context, id, pane, mode string) (bool, error) {
	site := n.modeSite(id, pane)
	changed, shown, err := modelpool.DriveTuiMode(ctx, modeKeys{effortKeys{n}, id}, pane, mode, time.Sleep)
	if changed && err != nil {
		n.noteModes(id, shown, "")
	}
	n.books().Picks().FinishDrive(site, shown, changed, err)
	return changed, err
}

// correctMode takes a screen of pane read for something else, r from before that read. When a change of mode had failed
// there, the first other mode it shows is the one the terminal was left in, and the session's.
func (n *Node) correctMode(pane string, r modelpool.ModeRead, text string) {
	id, mode := r.Correction(text)
	if id == "" || n.modeHeld(id, mode) {
		return
	}
	unlock, ok := n.books().Picks().Input().TryTake(id)
	if !ok {
		return // a change is under way, and says itself what it left
	}
	defer unlock()
	// One hold of n.mu: a start writes its record first and notes its mode under n.mu after, so its mode stands.
	n.mu.Lock()
	panes := n.panes.View()
	bound := panes.Session(pane)
	settled := panes.Agent(id).PaneID == pane && (bound == "" || bound == id) &&
		(n.logical == nil || n.logical.Current()) && n.books().Picks().Consume(r, n.modeSite(id, pane))
	if settled {
		n.noteModesLocked(id, mode, "")
	}
	n.mu.Unlock()
	if settled {
		n.notifySessionsSoon()
	}
}

// watchPlan watches the TUI footer while a plan card is open: when the terminal decides the plan it calls decidedHere
// once and moves the session to the recorded PlanThen mode if the terminal picked another. It ends with the run and the
// connection it began on.
func (n *Node) watchPlan(id string, watch, every time.Duration, decidedHere func()) (stop func()) {
	want, run := n.planThen(id), n.modeSite(id, "")
	ctx, cancel := context.WithTimeout(context.Background(), watch)
	go func() {
		defer cancel()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if n.lookAtPlan(ctx, id, want, run, decidedHere) {
				return
			}
		}
	}()
	return cancel
}

// lookAtPlan is one look of watchPlan, which is over once it says so. It reads, decides and presses in one turn of the
// session's modesInput: a change from the app comes whole before the read or whole after the keys.
func (n *Node) lookAtPlan(ctx context.Context, id, want string, run modelpool.ModeSite, decidedHere func()) (over bool) {
	unlock, err := n.books().Picks().Input().Enter(ctx, id)
	if err != nil {
		return true
	}
	moved := false
	defer func() {
		unlock()
		if moved {
			n.notifySessions()
		}
	}()
	same := func() bool {
		return ctx.Err() == nil && (n.logical == nil || n.logical.Current()) && n.modeSite(id, "") == run
	}
	if !same() {
		return true
	}
	pane, err := n.paneFor(ctx, id)
	if err != nil {
		return true
	}
	text, err := n.readPane(ctx, pane, "visible", 60)
	if err != nil {
		return true
	}
	cur := modelpool.TuiMode(text)
	if cur == "" {
		return false
	}
	if decidedHere != nil {
		decidedHere()
	}
	if cur == proto.ModePlan || want == "" || cur == want || n.modeHeld(id, want) || !same() {
		return true
	}
	sctx, done := context.WithTimeout(context.Background(), planThenSet)
	defer done()
	if _, err := n.drivePermission(sctx, id, pane, want); err != nil {
		log.Printf("plan %s: approved in the terminal in %s, could not move to %s: %v", short(id), cur, want, err)
		return true
	}
	n.noteModes(id, want, "")
	moved = true
	log.Printf("plan %s: approved in the terminal in %s, moved to %s as its start said", short(id), cur, want)
	return true
}

// effortPickerNotice is the end of a dialog_open refusal for a /effort picker: Esc closes it with nothing changed, and a
// send that asks to close notices (dismiss_notice) closes it first. The hub matches it to word it (devices/held.go).
const effortPickerNotice = "它是 Claude Code 的思考强度选择框，按 Esc 关掉不会改动任何设置，可以让发送先关掉它再发。"

// closeStrayEffortPicker closes the /effort picker a send that asked to close notices (dismiss_notice) found on pane,
// and returns the screen after it (with colors when ansi, as the send's own check reads it). A picker that does not
// close refuses the send as the dialog it is: nothing was typed.
func (n *Node) closeStrayEffortPicker(ctx context.Context, pane string, ansi bool) (string, error) {
	n.logf("closing a /effort picker in %s before sending (dismiss_notice)", pane)
	if err := modelpool.CloseEffortPicker(ctx, effortKeys{n}, pane); err != nil {
		if s, rerr := n.readPane(ctx, pane, "visible", 60); rerr == nil && modelpool.EffortPickerShown(screen.Plain(s)) {
			return "", dialogRefusal(screen.Plain(s))
		}
		return "", err
	}
	if ansi {
		if s, err := n.readPaneANSI(ctx, pane, "visible", 60); err == nil {
			return s, nil
		}
	}
	return n.readPane(ctx, pane, "visible", 60)
}
