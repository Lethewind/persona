package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/agentexec/modelswitch/claudemodelpick"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
)

// Switching the model of a running Claude Code session from the app (issue #2434): the model picker in the composer
// sends {"model": id} with session.modes, and the node types `/model <id>` into the agent's box like a person would,
// through the same guards as a message (sendsafe.go): a dialog with the keyboard or a draft in the box refuses the
// switch with nothing typed. The screen is read again afterwards, so a rejected or unknown model is reported instead
// of claimed.
//
// Side effect to know: recent Claude Code saves the model a typed `/model <id>` picks as the default for new sessions
// too ("Set model to `Opus 5.5` and saved as your default for new sessions", seen in local transcripts); there is no
// session-only form of the command, and the popover says so.
//
// Only Claude Code's TUI sessions here. A Codex thread on its app-server switches through thread/settings/update
// (codex_effort.go), a Codex in a pane on the terminal route through Codex's own /model with arguments
// (codex_terminal_modes.go), a headless Persona conversation in its own chip; every other agent has no command to type.

func (n *Node) awaitModel(id string, a awaitedModel) {
	n.mu.Lock()
	defer n.mu.Unlock()
	m := n.modes[id]
	m.Awaited = &a
	n.modes[id] = m
}

// takeAwaitedModel notes an awaited switch as made once Claude Code recorded it, and lets go of one too old.
func (n *Node) takeAwaitedModel(id string) {
	n.mu.Lock()
	a := n.modes[id].Awaited
	n.mu.Unlock()
	if a == nil {
		return
	}
	now := time.Now()
	size := a.Checked
	if now.Sub(a.At) <= awaitedModelTTL {
		st, err := os.Stat(a.Path)
		if err != nil || st.Size() == a.Checked {
			return
		}
		recorded, read := modelRecorded(a.Path, a.Offset, a.Model)
		if !read {
			if st.Size()-a.Offset <= modelRecordMost {
				return // not read this time: looked at again
			}
			// Too much written since: its record is not looked for any more.
		}
		size = st.Size()
		decision, checked, pick := modelswitch.AdvanceAwaitedDecision(
			(*modelswitch.AwaitedSwitch)(a), now, size, read, recorded)
		n.mu.Lock()
		defer n.mu.Unlock()
		m := n.modes[id]
		if m.Awaited != a { // another switch since
			return
		}
		switch decision {
		case modelswitch.AwaitedPromote:
			m.Awaited, m.Model = nil, (*pendingModel)(pick)
		case modelswitch.AwaitedDrop:
			m.Awaited = nil
		case modelswitch.AwaitedAdvance:
			next := *a
			next.Checked = checked
			m.Awaited = &next
		default:
			return
		}
		n.modes[id] = m
		return
	}
	// Expired past the TTL.
	n.mu.Lock()
	defer n.mu.Unlock()
	m := n.modes[id]
	if m.Awaited != a {
		return
	}
	m.Awaited = nil
	n.modes[id] = m
}

// shownModel is the model the session list shows: the app's pick while the transcript has not moved on from the model
// it had at the switch.
func (n *Node) shownModel(id, fromTranscript string) string {
	n.takeAwaitedModel(id)
	n.mu.Lock()
	m, ok := n.modes[id]
	n.mu.Unlock()
	if !ok || m.Model == nil {
		return fromTranscript
	}
	return modelswitch.ShownModelDecision((*modelswitch.ModePick)(m.Model), fromTranscript, time.Now(), n.metaOf(id).modelAt)
}

// transcriptModel is the model the session's transcript last shows, "" when there is none.
func (n *Node) transcriptModel(id string) string {
	p := n.transcriptPath(id)
	if p == "" {
		return ""
	}
	st, err := os.Stat(p)
	if err != nil {
		return ""
	}
	return n.meta(p, st).model
}

// pickedModel is the model last picked in the app for session id while this node runs (model_switch.go's /model, a
// launcher switch's model; ranExecution brings a session back on it too), "" when none was.
func (n *Node) pickedModel(id string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if m, ok := n.modes[id]; ok && m.Model != nil {
		return m.Model.Model
	}
	return ""
}

func (n *Node) noteModel(id, model, from string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	m := n.modes[id]
	m.Model, m.Awaited = &pendingModel{Model: model, From: from, At: time.Now()}, nil
	n.modes[id] = m
}

// setModel switches a running Claude Code session to model.
func (n *Node) setModel(ctx context.Context, id, model string, queued *queuedModel) error {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return err
	}
	if isGuest, _, _, _, _ := n.guestSessionInfo(id, ""); isGuest {
		return fmt.Errorf("guest sessions cannot switch models")
	}
	rawModel := strings.TrimSpace(model)
	if n.state != nil {
		if st, ok := n.state.get(id); ok && rawModel != "" {
			// A tier alias on a gateway provider is its model for that tier (#10365); one it names none for is left out as a
			// start leaves out its --model: `/model default` puts the session back on the provider's default, and no alias
			// reaches the gateway as a model's name.
			model = cmp.Or(n.claudeModelArg(st.Launcher, rawModel), "default")
		}
	}
	cmd, err := modelCommand(model)
	if err != nil {
		return err
	}
	model = strings.TrimSpace(model)
	if n.isAssistantSession(id) {
		return fmt.Errorf("Persona 对话的模型在对话上方的芯片里换")
	}
	if n.externalCodex(id) || n.codexPath(id) != "" || n.traexPath(id) != "" {
		return fmt.Errorf("Codex / TRAE CLI 的会话不支持在手机上切换模型")
	}
	if err := n.switchingRefusal(id); err != nil { // a launcher switch, maybe on the last connection's Node
		return err
	}
	// Outside / Claude Desktop sessions without a terminal pane switch session-only model via Persona's Claude plugin.
	if queued == nil {
		if handled, err := n.ccPluginSetSettings(ctx, id, model, ""); handled {
			if err != nil {
				return err
			}
			n.noteModel(id, model, n.transcriptModel(id))
			n.notifySessions()
			return nil
		}
		// One at a time with the messages: a send in flight is typing into the same box.
		defer n.execution().Writes().Take(id)()
	}
	pane, err := n.paneFor(ctx, id)
	if err != nil || n.paneProcessStopped(ctx, id, pane) {
		if queued != nil {
			return errQueuedModelGone // the terminal the pick was made for is gone (queued_model.go)
		}
		if saved, _, saveErr := n.saveStoppedClaudeSettings(ctx, id, rawModel, "", ""); saveErr != nil {
			return saveErr
		} else if saved {
			return nil
		}
		if err != nil {
			return n.noPaneForModes(id)
		}
	}
	if queued == nil {
		if a, ok := n.agent(id); ok {
			if a.Agent != "" && a.Agent != "claude" {
				return fmt.Errorf("这个 Agent 不支持在手机上切换模型")
			}
			if a.AgentStatus == proto.StatusWorking || a.AgentStatus == proto.StatusBlocked {
				return fmt.Errorf("Agent 正在工作，这一轮结束后再切换模型")
			}
		}
		if c, ok := n.outsideClaude(id); ok && (c.Status == "busy" || c.Status == "waiting") {
			return fmt.Errorf("Agent 正在工作，这一轮结束后再切换模型")
		}
	}
	// The same checks as a message: a dialog with the keyboard or a draft in the box refuses, nothing typed. On a
	// plain screen (Orca) text in the box is probed: Claude's grey suggestion lets the command in (#17042, #19340).
	if err := n.checkPaneFor(ctx, pane, "claude", sendOpts{readBox: queued != nil}); err != nil {
		return err
	}
	// The transcript as it is now: its model, and where it ends. What Claude Code writes after this is its record of
	// the command typed below.
	record, from, recordFrom := n.transcriptPath(id), "", int64(0)
	if st, err := os.Stat(record); record != "" && err == nil {
		from, recordFrom = n.meta(record, st).model, st.Size()
	} else {
		record = ""
	}
	var before string
	if queued != nil {
		if before, err = n.queuedModelInputReady(ctx, id, pane, queued); err != nil {
			return err
		}
	}
	if err := n.prompt(ctx, pane, cmd); err != nil {
		if r := deliveryRefusal(err); r != nil {
			return r
		}
		return uncertain(err)
	}
	n.execution().Input().Typed(pane, cmd)
	var last string
	recorded, confirmed := false, false
	for range 15 {
		if ctx.Err() != nil {
			break
		}
		if !sleepCtx(ctx, modelLook) {
			break
		}
		if recorded, _ = modelRecorded(record, recordFrom, model); recorded {
			break // Claude Code's own word, whatever the screen shows by now
		}
		s, err := n.readPane(ctx, pane, "visible", 60)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			continue
		}
		switch modelswitch.ClassifyModelScreen(s, model, cmd, before, queued != nil, false) {
		case modelswitch.PollPicker:
			_ = n.sendKeys(ctx, pane, "esc")
			return fmt.Errorf("Claude Code 打开了模型选择器而没有直接切换，已取消")
		case modelswitch.PollConfirmed:
			last, confirmed = s, true
		case modelswitch.PollContinue:
			last = s
			if queued != nil {
				continue
			}
		}
		if confirmed {
			break
		}
	}
	if !recorded && !confirmed && ctx.Err() != nil {
		if recorded, _ = modelRecorded(record, recordFrom, model); !recorded {
			if record != "" {
				// Typed, and Claude Code may yet run it: its record, when it comes, is taken up (takeAwaitedModel).
				n.awaitModel(id, awaitedModel{Model: model, From: from, Path: record, Offset: recordFrom, Checked: recordFrom, At: time.Now()})
			}
			return ctx.Err()
		}
	}
	if !recorded && !confirmed {
		if err := modelOutcome(last, model); err != nil {
			if errors.As(err, &modelUnconfirmed{}) && record != "" {
				// Typed, and Claude Code may yet run it: its record, when it comes, is taken up (takeAwaitedModel).
				n.awaitModel(id, awaitedModel{Model: model, From: from, Path: record, Offset: recordFrom, Checked: recordFrom, At: time.Now()})
			}
			return err
		}
	}
	n.noteModel(id, model, from)
	if queued == nil {
		n.notifySessions()
	}
	return nil
}

// setModelAndModes applies a request of session.modes: the model first (the efforts a model takes depend on it),
// then the mode and effort.
func (n *Node) setModelAndModes(ctx context.Context, id, model, mode, effort string, queueEffort bool, queued *queuedModel) (pending, changed bool, applied string, err error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return false, false, "", err
	}
	isGuest, _, _, _, _ := n.guestSessionInfo(id, "")
	if isGuest && strings.TrimSpace(model) != "" {
		return false, false, "", fmt.Errorf("guest sessions cannot switch models")
	}
	if queued == nil && !n.isAssistantSession(id) && !isGuest {
		if c, t, ok := n.codexEffortThread(id); ok {
			if err := n.switchingRefusal(id); err != nil {
				return false, false, "", err
			}
			if mode != "" {
				return false, false, "", refusal(proto.CodeModesUnsupported, "Codex 的会话在手机上只能改思考强度和模型，权限模式要在电脑上改", map[string]any{"delivered": "none"})
			}
			if err := n.setCodexSettings(ctx, id, c, t, model, effort); err != nil {
				return false, false, "", err
			}
			return false, strings.TrimSpace(model) != "" || strings.TrimSpace(effort) != "", "", nil
		}
		if src, found := n.codexSource(id); found && codexDesktopChat(src) {
			if err := n.switchingRefusal(id); err != nil {
				return false, false, "", err
			}
			if err := n.codexDesktopModes(ctx, id, src, model, mode, effort); err != nil {
				return false, false, "", err
			}
			return false, strings.TrimSpace(model) != "" || strings.TrimSpace(effort) != "", "", nil
		}
		// A Codex in a pane on the terminal route: Codex's own /model, typed into its box (codex_terminal_modes.go).
		if t, why, ok := n.codexOnTerminalCtx(ctx, id, true); ok {
			if err := n.switchingRefusal(id); err != nil {
				return false, false, "", err
			}
			if mode != "" {
				return false, false, "", refusal(proto.CodeModesUnsupported, "Codex 的会话在手机上只能改思考强度和模型，权限模式要在电脑上改", map[string]any{"delivered": "none"})
			}
			if strings.TrimSpace(model) == "" && strings.TrimSpace(effort) == "" {
				return false, false, "", nil
			}
			if why != nil {
				return false, false, "", why
			}
			changed, err := n.setCodexTerminalSettings(ctx, id, t, model, effort)
			return false, changed, "", err
		}
		if mode == "" && (model != "" || effort != "") {
			m := strings.TrimSpace(model)
			if m != "" {
				if n.state != nil {
					if st, ok := n.state.get(id); ok {
						m = cmp.Or(n.claudeModelArg(st.Launcher, m), "default")
					}
				}
				if _, err := modelCommand(m); err != nil {
					return false, false, "", err
				}
			}
			if err := validModes("", effort); err != nil {
				return false, false, "", err
			}
			if err := n.switchingRefusal(id); err != nil {
				return false, false, "", err
			}
			if handled, err := n.ccPluginSetSettings(ctx, id, m, effort); handled {
				if err != nil {
					return false, false, "", err
				}
				if m != "" {
					n.noteModel(id, m, n.transcriptModel(id))
				}
				if effort != "" {
					n.noteModes(id, "", effort)
				}
				n.notifySessions()
				return false, true, "", nil
			}
		}
	}
	if model != "" {
		if queued == nil && !n.isAssistantSession(id) && !isGuest && !n.externalCodex(id) && n.codexPath(id) == "" && n.traexPath(id) == "" {
			if pane, pErr := n.paneFor(ctx, id); pErr != nil || n.paneProcessStopped(ctx, id, pane) {
				if saved, changedAny, saveErr := n.saveStoppedClaudeSettings(ctx, id, model, mode, effort); saveErr != nil {
					return false, false, "", saveErr
				} else if saved {
					return false, changedAny, "resume", nil
				}
			}
		}
		if err := n.setModel(ctx, id, model, queued); err != nil {
			return false, false, "", err
		}
		changed = true
	}
	if mode == "" && effort == "" {
		return false, changed, "", nil
	}
	var pendingPtr *bool
	if queueEffort {
		pendingPtr = &pending
	}
	var modesChanged bool
	err = n.updateModesWithInput(ctx, id, mode, effort, pendingPtr, &modesChanged, &applied, queued)
	if err != nil && changed {
		return pending, true, applied, partialModesErr(err)
	}
	return pending, changed || modesChanged, applied, err
}

// adoptClaudeTerminalModel stores a /model <id> Claude Code confirmed in a Persona-started terminal's running claude as
// its pick, as a stopped session's is: requested_model and the next resume use it (#34074, claudemodelpick).
func (n *Node) adoptClaudeTerminalModel(s *proto.Session, m quickMeta, pass *codexListPass) {
	id := s.SessionID
	st, ok := n.state.personaStart(id)
	if !ok || st.Launcher == "" || m.claudeModelSetAt.IsZero() || s.Assistant || n.isAssistantSessionIn(id, pass) || n.runtimeAssistantIn(id, pass) {
		return
	}
	if guest, _, _, _, _ := n.guestSessionInfo(id, ""); guest {
		return
	}
	model := "" // "default": the launcher's
	if !isDefaultAlias(m.claudeModelSet) {
		model = n.claudeModelArg(st.Launcher, m.claudeModelSet)
	}
	pending, pendingAt := "", time.Time{}
	n.mu.Lock()
	if p := n.modes[id].Model; p != nil {
		pending, pendingAt = p.Model, p.At
	}
	n.mu.Unlock()
	if !claudemodelpick.Needed(model, m.claudeModelSetAt, st.Model, st.ModelFingerprint, pending, pendingAt) {
		return
	}
	pid, _ := n.agentProcessIn(id, pass)
	if started, _ := procinfo.StartTime(pid); !claudemodelpick.Current(m.claudeModelSetAt, started) {
		return // pid 0 (no running claude) has no start time
	}
	n.state.update(id, func(v *sessionState) bool {
		changed := v.Model != model || v.ModelFingerprint != ""
		v.Model, v.ModelFingerprint = model, ""
		return changed
	})
	n.noteSwitchedModel(id, proto.PendingSwitch{Model: model}) // the app's pick in memory is this one, or none
	s.RequestedModel = &model
}
