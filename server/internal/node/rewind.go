package node

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	claudeexec "github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// session.rewind drives Claude Code's own /rewind for an idle terminal session (#2436). The pane is a TUI with no
// API, so the node types /rewind, walks the list of prompts to the one the app named, picks what to restore and
// confirms; the Claude source owns the key sequence and re-reads the screen before every key. Recorded screens:
// screen/testdata/claude-2.1.318-rewind-*.
//
// Claude Code does not delete the rewound part of the transcript: the file is a tree (parentUuid) and the next prompt
// is written as a child of the one before the target. The rewound turns stay in the file (transcript/branch.go), and a
// session read straight through shows them (docs/lessons/agents.md "Driving Claude Code `/rewind`").

// Restore choices of session.rewind.
const (
	RestoreConversation = "conversation"
	RestoreCodeAndConv  = "code_and_conversation"
)

// Codes of a rewind that did not happen (a dialog_open / input_draft refusal keeps its own).
const (
	rewindBusy        = "rewind_busy"
	rewindUnsupported = "rewind_unsupported"
	rewindNothing     = "rewind_nothing"
	rewindMismatch    = "rewind_mismatch"
	rewindFailed      = "rewind_failed"
)

// rewindTotalLimit bounds the whole rewind call, including the runtime and Codex sources.
const rewindTotalLimit = 90 * time.Second

type rewindOpts struct {
	// Prompt is the user's message to go back to, as the app shows it.
	Prompt string `json:"prompt"`
	// Occurrence: it is the Nth message with this text counting from the end (1 = the last one).
	Occurrence int `json:"occurrence"`
	// PromptsAfter: how many of the user's messages came after it. Optional; when given, the list must agree.
	PromptsAfter *int `json:"prompts_after"`
	// Restore is RestoreConversation or RestoreCodeAndConv.
	Restore string `json:"restore"`
	// TargetItemID is the exact item id of the target user message (preferred on headless Assistant sessions, #18238).
	TargetItemID string `json:"target_item_id,omitempty"`
	// ExpectedHistory is the optimistic concurrency token matching the session's current Span.History (#18238).
	ExpectedHistory string `json:"expected_history,omitempty"`
	// Reason records whether this rewind was triggered directly ("rewind") or for an in-place edit ("edit", #18238).
	Reason proto.RewindReason `json:"reason,omitempty"`
	// Stop asks to stop a running turn first and then rewind (Claude Code Assistant conversations). An older node does
	// not know it and refuses a working session as before.
	Stop bool `json:"stop,omitempty"`
	// ExpectedBoundary is the preview's Boundary: a rewind that would take more than was confirmed is refused.
	ExpectedBoundary string `json:"expected_boundary,omitempty"`
	// ReportCut asks for what went (assistantwire.RewindReport), from which the manager keeps the branch.
	ReportCut bool `json:"report_cut,omitempty"`
}

// runtimeParams is o as a runtime connection takes it.
func (o rewindOpts) runtimeParams(id, restore string) map[string]any {
	params := map[string]any{"session_id": id, "restore": restore}
	if o.Prompt != "" {
		params["prompt"], params["occurrence"] = o.Prompt, o.Occurrence
	}
	if o.PromptsAfter != nil {
		params["prompts_after"] = *o.PromptsAfter
	}
	for key, value := range map[string]string{"target_item_id": o.TargetItemID, "expected_history": o.ExpectedHistory, "reason": string(o.Reason)} {
		if value != "" {
			params[key] = value
		}
	}
	return params
}

func rewindError(code, format string, args ...any) error {
	return &rpc.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// rewind runs session.rewind for the session id (see the comment at the top of this file).
func (n *Node) rewind(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	hasTargetID := strings.TrimSpace(o.TargetItemID) != ""
	if (!hasTargetID && (strings.TrimSpace(o.Prompt) == "" || o.Occurrence < 1)) || (o.PromptsAfter != nil && *o.PromptsAfter < 0) {
		return nil, fmt.Errorf("bad params: rewind needs target_item_id or prompt and occurrence")
	}
	if o.Restore != RestoreConversation && o.Restore != RestoreCodeAndConv {
		return nil, fmt.Errorf("bad params: restore is %q or %q", RestoreConversation, RestoreCodeAndConv)
	}
	if !o.Reason.Valid() {
		return nil, fmt.Errorf("bad params: invalid rewind reason %q", o.Reason)
	}
	if err := n.switching().Refusal(id); err != nil { // a launcher switch, maybe on the last connection's Node
		return nil, err
	}
	if o.Stop && n.isAssistantSession(id) {
		n.cancelAssistantRecovery(id) // as Stop does: a resend that waits for the lock gives up instead of going first
	}
	// Typing into the pane: one thing at a time (a message sent meanwhile would land in the panel).
	defer n.execution().Writes().Take(id)()
	if err := n.awaitStateLoaded(ctx); err != nil {
		return nil, err
	}
	if isGuest, _, _, _, _ := n.guests(nil).Resolve(id, ""); isGuest {
		return nil, rewindError(rewindUnsupported, "Guest conversations cannot be rewound.")
	}
	if n.isAssistantSession(id) {
		return n.rewindAssistant(ctx, id, o)
	}
	if s, h, ok := n.runtimes.rowOf(id); ok {
		h.mu.Lock()
		supported := h.hello.Caps.Rewind
		h.mu.Unlock()
		// Files only where the row offers them (capabilities.rewind_code, from what the runtime's agent can do).
		code := s.Capabilities != nil && s.Capabilities.RewindCode != nil && *s.Capabilities.RewindCode
		if !supported || s.IsSubagent || strings.Contains(id, subagentSep) || o.Restore != RestoreConversation && !code ||
			s.Capabilities != nil && s.Capabilities.Rewind != nil && !*s.Capabilities.Rewind {
			return nil, rewindError(rewindUnsupported, "This session does not support the requested rewind.")
		}
		if s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked || s.Status == proto.StatusOffline {
			return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
		}
		if n.runtimes.activeCompaction(id) != nil {
			return nil, rewindError(rewindBusy, "Wait for compaction to finish before rewinding.")
		}
		cctx, cancel := context.WithTimeout(ctx, rewindTotalLimit)
		defer cancel()
		roGen, roCapGen := h.currentProfileGen(), h.currentCapGen()
		rewindRO, roErr := n.readonlyActionGate(cctx, h, id, roGen, roCapGen, false, false, nil, "", false)
		if roErr != nil {
			return nil, roErr
		}
		if rewindRO && o.Restore != RestoreConversation {
			return nil, readonlyStartUnsupported()
		}
		launcher := ""
		if n.state != nil {
			if st, ok := n.state.Get(id); ok {
				launcher = st.Launcher()
			}
		}
		params := o.runtimeParams(id, o.Restore)
		if rewindRO {
			if _, err := n.readonlyActionGate(cctx, h, id, roGen, roCapGen, true, false, params, launcher, true); err != nil {
				return nil, err
			}
		} else if err := n.limitTurnParams(cctx, h, id, launcher, params, false, true); err != nil {
			return nil, err
		}
		n.invalidateRuntimeReadFlights(id)
		defer n.invalidateRuntimeReadFlights(id)
		if _, lateErr := n.readonlyActionGate(cctx, h, id, roGen, roCapGen, rewindRO, true, nil, launcher, false); lateErr != nil {
			return nil, lateErr
		}
		var res map[string]any
		finishAgy := n.runtimes.agyWorkBegin(h, "session.rewind", id)
		err := h.peer.Call(cctx, "session.rewind", params, &res)
		finishAgy(err, false)
		return res, err
	}
	if n.enforcedReadonlyRuntimeOf(id) != "" || n.runtimes.isPendingReadonly(n.readonlySessionIDs(nil, id)...) {
		return nil, readonlyStartUnsupported()
	}
	if _, known := n.codexSource(id); known {
		return n.rewindCodex(ctx, id, o)
	}
	pane, err := n.paneFor(ctx, id)
	if err != nil {
		return nil, rewindError(rewindUnsupported, "这个会话没有在终端里运行，不能回退。")
	}
	a, _ := n.agent(id)
	rewinder, ok := n.cli(a.Agent).(paneRewinder)
	if !ok {
		return nil, rewindError(rewindUnsupported, "只有 Claude 会话能回退。")
	}
	if !n.canTypeText(pane) {
		return nil, rewindError(rewindUnsupported, "这台电脑的终端不能输入文字，没法打开回退界面。")
	}
	switch a.AgentStatus {
	case proto.StatusWorking, proto.StatusBlocked, proto.StatusOffline:
		return nil, rewindError(rewindBusy, "Claude 正在工作或在等你回答，等它停下来再回退。")
	}
	return rewinder.rewindPane(ctx, id, pane, a, o)
}

// paneRewinder is the terminal source that can drive its own /rewind panel. Only Claude Code has one.
type paneRewinder interface {
	rewindPane(ctx context.Context, id, pane string, a host.Agent, o rewindOpts) (map[string]any, error)
}

// rewindPane delegates the key sequence to the Claude owner package over the node's narrow host.
func (c claudeCLI) rewindPane(ctx context.Context, id, pane string, _ host.Agent, o rewindOpts) (map[string]any, error) {
	prompt, restore, codeRestored, inputCleared, err := claudeexec.Rewind(ctx, rewindHost{n: c.n}, id, pane,
		o.Prompt, o.Occurrence, o.PromptsAfter, o.Restore, o.TargetItemID, o.ExpectedHistory)
	if err != nil {
		return nil, err
	}
	res := map[string]any{"prompt": prompt, "restore": RestoreConversation, "code_restored": codeRestored, "input_cleared": inputCleared}
	if restore == RestoreCodeAndConv {
		res["restore"] = RestoreCodeAndConv
	}
	return res, nil
}

// rewindHost adapts the Node operations the Claude rewind sequence needs.
type rewindHost struct{ n *Node }

func (h rewindHost) ReadPane(ctx context.Context, pane string) (string, error) {
	return h.n.readPane(ctx, pane, "visible", 60)
}

func (h rewindHost) ReadInput(ctx context.Context, pane string) (string, error) {
	if !h.n.plainScreen(pane) {
		if s, err := h.n.readPaneANSI(ctx, pane, "visible", 60); err == nil {
			return s, nil
		}
	}
	return h.n.readPane(ctx, pane, "visible", 60)
}

func (h rewindHost) SendKeys(ctx context.Context, pane string, keys ...string) error {
	return h.n.sendKeys(ctx, pane, keys...)
}

func (h rewindHost) SendText(ctx context.Context, pane, text string) error {
	return h.n.sendText(ctx, pane, text)
}

func (h rewindHost) Refusal(code, message, draft string) error {
	data := map[string]any{}
	if draft != "" {
		data["draft"] = draft
	}
	return refusal(code, message, data)
}

func (h rewindHost) RewindFile(id string) (*transcript.File, error) {
	return h.n.file(id)
}

func (h rewindHost) AsListed(id, prompt string, occurrence int, promptsAfter *int) (int, *int) {
	got := h.n.asListed(id, rewindOpts{Prompt: prompt, Occurrence: occurrence, PromptsAfter: promptsAfter})
	return got.Occurrence, got.PromptsAfter
}

func (h rewindHost) ForgetRewound(id, prompt string, occurrence int, targetUUID string) {
	h.n.forgetRewoundAt(id, rewindOpts{Prompt: prompt, Occurrence: occurrence}, targetUUID)
}

// asListed is where the app's prompt sits in Claude's /rewind list (#5397): the app counts every message of the user's
// it shows, and Claude leaves out a local slash command such as /rename (transcript.File.AsListed). The app's numbers
// stand when the transcript cannot say (not read, or the prompt not where the app saw it): the list on the screen is
// checked against them all the same.
func (n *Node) asListed(id string, o rewindOpts) rewindOpts {
	if o.PromptsAfter == nil {
		return o
	}
	f, err := n.file(id)
	if err != nil {
		return o
	}
	n.refresh(id, f)
	if occ, after, ok := f.AsListed(o.Prompt, o.Occurrence, *o.PromptsAfter); ok {
		o.Occurrence, o.PromptsAfter = occ, &after
	}
	return o
}

// forgetRewound leaves the rewound turns out of the session's transcript from now on. Claude writes nothing to its file
// for a rewind until the next message, and keeps the turns in it even then (transcript/branch.go): the file is told
// here, and the clients watching the session get a batch with a new history token, which makes them read it again.
func (n *Node) forgetRewound(id string, o rewindOpts) {
	n.forgetRewoundAt(id, o, "")
}

func (n *Node) forgetRewoundAt(id string, o rewindOpts, targetUUID string) {
	f, err := n.file(id)
	if err != nil {
		return
	}
	n.refresh(id, f) // the lines written up to now are known to the tree, and pushed first
	mu := n.pushLock(id)
	mu.Lock()
	defer mu.Unlock()
	var (
		span transcript.Span
		ok   bool
	)
	if targetUUID != "" {
		span, ok = f.RewoundAt(targetUUID)
	} else {
		span, ok = f.Rewound(o.Prompt, o.Occurrence)
	}
	if ok {
		n.applyRewound(id, f, span)
	}
}

// applyRewound passes on that the file left a rewound turn out (span: where it stands now, with its new token). The
// caller holds the session's push lock.
func (n *Node) applyRewound(id string, f *transcript.File, span transcript.Span) {
	n.mu.Lock()
	_, watched := n.watchBook.Active(id)
	// The session list's quick read is told too, and reads the file again at once: its last words, and an API error
	// in them, may be the rewound turn's.
	path := f.Where()
	m := n.transcriptMetaCache.Metas().Value(path)
	m.rewound, m.mtime, m.readAt = f.RewoundLines(), time.Time{}, time.Time{}
	n.transcriptMetaCache.Metas().Put(path, m)
	n.mu.Unlock()
	if watched {
		n.pushItems(id, nil, span)
	}
}
