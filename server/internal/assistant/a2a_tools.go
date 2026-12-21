package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/a2adirectory"
	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func a2aSessionCaller(ref a2aRef) a2aCaller {
	return a2aCaller{Ref: ref, Owner: "session:" + ref.Machine + "/" + ref.Session}
}

func (s *Service) a2aTool(ctx context.Context, ref a2aRef, name string, args json.RawMessage) proto.ToolResult {
	cfg := s.a2aConfig(ctx)
	if !s.a2aToolAllowed(ctx, cfg, ref) {
		return proto.TextResult(errA2AUnavailable.Error(), true)
	}
	st, err := s.a2aStore()
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	out, err := s.a2aToolCall(ctx, st, cfg, a2aSessionCaller(ref), name, args)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	if text, ok := out.(string); ok {
		// a2a_read: a conversation to read, as agent_read gives it; it changes no task, so nothing to deliver.
		return proto.TextResult(text, false)
	}
	s.a2aSignal()
	data, err := json.Marshal(out)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return proto.TextResult(string(data), false)
}

type a2aToolArgs struct {
	ReadScopes json.RawMessage `json:"read_scopes"`
	a2aRef
	Task            string `json:"task_id"`
	ID              string `json:"message_id"`
	Context         string `json:"context_id"`
	Text            string `json:"text"`
	State           string `json:"state"`
	Wake            *bool  `json:"wake"`
	Before          string `json:"before"`
	CWD             string `json:"cwd"`
	Launcher        string `json:"launcher"`
	Runtime         string `json:"runtime"`
	Channel         string `json:"channel"`
	Model           string `json:"model"`
	Effort          string `json:"effort"`
	Speed           string `json:"speed"`
	Capability      string `json:"capability"`
	Tier            string `json:"tier"`
	PermissionMode  string `json:"permission_mode"`
	Priority        string `json:"priority"`
	OwnerAuthorized bool   `json:"owner_authorized"`
	Interrupt       bool   `json:"interrupt"`
	Presets         bool   `json:"presets"`
	Scope           string `json:"scope"`
	SessionLimit    int    `json:"session_limit"`
	CatalogOnly     bool   `json:"catalog_only"`
	Turns           int    `json:"turns"`
	transcriptReadOptions
}

type a2aTaskView = assistantwire.A2ATaskView

// The task projection lives with the moved engine as (*a2aTask).View; the
// a2aTask alias is non-local, so root cannot declare another method on it.

func (s *Service) a2aToolCall(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, name string, args json.RawMessage) (any, error) {
	var a a2aToolArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, errA2AInvalid
	}
	a.a2aRef = s.a2aResolve(ctx, cfg, a.a2aRef) // an id the session's conversation went by: its row now (a2a_resolve.go)
	var t *a2aTask
	var err error
	switch name {
	case "a2a_sessions":
		callerSpace := s.a2aSpaceOf(ctx, c.Ref)
		scope, scopeErr := a2adirectory.ResolveScope(callerSpace, a.Scope)
		if scopeErr != nil {
			return nil, scopeErr
		}
		peers := s.a2aDiscover(ctx, cfg, c.Ref, a.Machine)
		kept, total, truncated := a2adirectory.Select(peers, callerSpace, scope, a.SessionLimit, a2adirectory.MaxPeerJSONBytes)
		limit, basis := s.dispatchLimit(ctx)
		return a2adirectory.SessionsResponse(a.CatalogOnly, a.Presets, scope, kept, total, len(kept), truncated,
			s.models().A2AComputers(ctx, cfg, a.Machine, s.a2aMachineAllowed), limit, basis), nil
	case "a2a_read":
		return s.a2aRead(ctx, cfg, c.Ref, a.a2aRef, a.Turns, a.transcriptReadOptions)
	case "a2a_get":
		if a.Task == "" {
			return s.a2aInbox(ctx, st, cfg, c, a.Before)
		}
		t, err = s.a2aGet(ctx, st, cfg, c, a.Task)
	case "a2a_send":
		if len(a.ReadScopes) > 0 && (a.Task != "" || a.CWD == "" || a.Session != "") {
			return nil, fmt.Errorf("%w: read_scopes requires a new session", errA2AInvalid)
		}
		if a.Task == "" {
			if a.CWD == "" && (a.a2aRef.Machine == "" || a.a2aRef.Session == "") {
				return nil, fmt.Errorf("%w: sending to an existing session needs machine_id and session_id; a session_id alone cannot identify its computer", errA2AInvalid)
			}
			var launch *a2aLaunch
			if a.CWD != "" {
				if err := s.guardRefusal(ctx, c.Ref.Machine, c.Ref.Session, "agent_start"); err != nil {
					return nil, err
				}
				if err := s.dispatchToolGuard(ctx, c.Ref.Machine, c.Ref.Session, "agent_start"); err != nil {
					return nil, err
				}
				if err := s.workerRefusal(ctx, c.Ref.Machine, c.Ref.Session); err != nil {
					return nil, err
				}
				launch = &a2aLaunch{ReadRequest: a.ReadScopes,
					CWD: a.CWD, Launcher: a.Launcher, Runtime: strings.TrimSpace(a.Runtime), Channel: strings.TrimSpace(a.Channel),
					Model: strings.TrimSpace(a.Model), Effort: strings.TrimSpace(a.Effort), Speed: strings.TrimSpace(a.Speed),
					Capability: strings.TrimSpace(a.Capability), Tier: strings.TrimSpace(a.Tier), PermissionMode: strings.TrimSpace(a.PermissionMode), Pending: true, Subagent: true,
				}
			} else if err := s.a2aCanSendMessage(ctx, c.Ref, a.a2aRef, a.Text); err != nil {
				return nil, err
			}
			var opts a2aSendOpts
			if opts, err = s.a2aValidateSendOpts(ctx, c, a2aSendOpts{Priority: a.Priority, OwnerAuthorized: a.OwnerAuthorized, Interrupt: a.Interrupt}); err != nil {
				return nil, err
			}
			if old, err := decodeA2A(st.A2ARequest(ctx, c.Owner, a.ID)); err == nil && old == nil && relaypriority.ValidA2AID(a.ID) && relaypriority.ValidA2AText(a.Text) &&
				(a.Context == "" || relaypriority.ValidA2AID(a.Context)) && a.a2aRef != c.Ref && (launch != nil || !s.a2aTargetHiddenByPrivacy(ctx, c.Ref, a.a2aRef) && s.a2aAllowed(ctx, cfg, a.a2aRef)) {
				// A new hand-off, not a retry of one already made (a2aStart answers those). Resolve ONCE via
				// DraftFromA2ASend -> launch.Resolve before confirmation and persistence so a2aLaunch reuses it.
				where := a.CWD
				if launch != nil {
					if err := s.resolveA2ALaunch(ctx, cfg, c.Ref, a.a2aRef, a.Context, launch); err != nil {
						return nil, err
					}
					launch.Resolved.DelegatedReadScopes, err = readAccess(s).Grant(ctx, c.Ref.Machine, c.Ref.Session, toolscope.AssistantCaller(ctx), a.ReadScopes)
					if err != nil {
						return nil, err
					}
					where = models.LaunchWhere(s.lang(ctx), launch.CWD, launch.Tier, launch.Resolved)
				}
				if err := s.a2aConfirm(ctx, c.Ref, a.a2aRef, launch != nil, where, a.Text, args); err != nil {
					return nil, err
				}
			}
			t, err = s.a2aStart(ctx, st, cfg, c, a.a2aRef, a.ID, a.Context, a.Text, a.Wake == nil || *a.Wake, launch, opts)
			break
		}
		if v, card, err := s.answerChainCardOnA2A(ctx, st, cfg, c, a.Task, a.ID, a.Text); card {
			return v, err // its answer to a card of the agent it started (card_route.go)
		}
		if t, err := s.a2aGet(ctx, st, cfg, c, a.Task); err == nil && t.Owner == c.Owner && t.State == a2aInput &&
			relaypriority.ValidA2AID(a.ID) && relaypriority.ValidA2AText(a.Text) && !slices.ContainsFunc(t.Events, func(e a2aEvent) bool { return e.ID == a.ID }) {
			// An answer that would be sent, not a retry of one already sent (a2aContinue).
			if err := s.a2aCanSendMessage(ctx, c.Ref, t.Target(), a.Text); err != nil {
				return nil, err
			}
			if err := s.a2aConfirm(ctx, c.Ref, t.Target(), false, "", a.Text, args); err != nil {
				return nil, err
			}
		}
		t, err = s.a2aMutate(ctx, st, cfg, c, a.Task, func(t *a2aTask) (bool, error) {
			if t.Owner != c.Owner {
				return false, errA2ANotFound
			}
			if err := s.a2aCanSendMessage(ctx, c.Ref, t.Target(), a.Text); err != nil {
				return false, err
			}
			return s.a2aContinueWithPlan(ctx, t, a.ID, a.Text)
		})
	case "a2a_report":
		t, err = s.a2aMutate(ctx, st, cfg, c, a.Task, func(t *a2aTask) (bool, error) {
			return a2aReport(t, c.Ref, a.ID, a.State, a.Text)
		})
	case "a2a_cancel":
		t, err = s.a2aCancelTool(ctx, st, cfg, c, a.Task, args)
	default:
		return nil, errA2AInvalid
	}
	if err != nil {
		if name == "a2a_send" && t != nil && t.Launch != nil && t.Owner == c.Owner && relaypriority.A2ATerminal(t.State) {
			to := t.Target()
			return nil, errors.New(relaypriority.Terminal(t.State, to.Machine, to.Session))
		}
		if name == "a2a_send" && a.Task == "" && a.CWD == "" && errors.Is(err, errA2AUnavailable) {
			if link, ok := s.lookupSubagentLink(ctx, a.a2aRef.Machine, a.a2aRef.Session); ok && link.A2ATaskID != "" {
				if lt, getErr := s.a2aGet(ctx, st, cfg, c, link.A2ATaskID); getErr == nil && lt.Owner == c.Owner &&
					lt.Launch != nil && lt.Target() == a.a2aRef {
					return nil, errors.New(relaypriority.Unavailable(a.a2aRef.Machine, a.a2aRef.Session))
				}
			}
		}
		return nil, err
	}
	view := t.View()
	if t != nil && t.Launch != nil && t.Launch.Resolved != nil {
		view.LaunchNote = models.FormatLaunchNotices(*t.Launch.Resolved, s.lang(ctx))
	}
	return view, nil
}

// errA2ADeclined: the user themselves declined a hand-off on the phone. A card nobody answered is not that
// (a2aUnanswered).
var errA2ADeclined = errors.New("the user declined on the phone: nothing was sent")

// a2aUnanswered is a2aConfirm's error for a hand-off whose card ended without the user's own answer (outcome: it
// expired, was withdrawn or cleared, someone else answered it): nothing was sent, and the user did not decline it.
func a2aUnanswered(outcome string) error {
	return errors.New(outboundNotDone(outcome, errA2ADeclined.Error(), "nothing was sent"))
}

// a2aCancelTool translates a2a_cancel into custody.Release(stop) (design section 3.3.4 / G2): queued or input-waiting
// tasks still cancel without touching the target session; running or confirmation-blocked tasks whose target is covered
// by the caller's custody chain (custody ancestor, space lead, or main) stop the target turn via custodyRelease(stop)
// and transition the task to canceled.
func (s *Service) a2aCancelTool(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, taskID string, args json.RawMessage) (*a2aTask, error) {
	t, err := s.a2aMutate(ctx, st, cfg, c, taskID, func(t *a2aTask) (bool, error) {
		if t.Owner != c.Owner {
			return false, errA2ANotFound
		}
		return a2aCancel(t)
	})
	if err == nil || (!errors.Is(err, errA2ACancel) && !errors.Is(err, errA2ANotFound)) {
		return t, err
	}
	existing, loadErr := decodeA2A(st.A2AGet(ctx, taskID))
	if loadErr != nil || existing == nil || a2ahop.GroupOwner(existing.Owner) {
		return nil, err
	}
	if existing.State == a2aCanceled {
		return existing, nil
	}
	if relaypriority.A2ATerminal(existing.State) {
		return nil, errA2ACancel
	}
	target := existing.Target()
	if target.Machine == "" || target.Session == "" {
		return nil, err
	}
	row, hasRow := s.a2aSessionRow(ctx, target)
	targetSpace := ""
	if hasRow {
		targetSpace = runSpace(row)
	}
	authorized := s.custodyAuthorize(ctx, c.Ref.Machine, c.Ref.Session, target.Machine, target.Session, targetSpace, custody.ActionInterrupt()).Allows()
	if existing.Owner != c.Owner && !authorized {
		return nil, errA2ANotFound
	}
	if !authorized && (existing.Launch == nil || !existing.Launch.Subagent) {
		return nil, errA2ACancel
	}
	if hasRow && !row.Assistant {
		dev, ok := s.device(ctx, target.Machine)
		if !ok {
			dev = Device{ID: target.Machine, Name: target.Machine}
		}
		if _, relErr := s.custodyRelease(ctx, custodyReleaseRequest{
			CallerMachine: c.Ref.Machine,
			CallerSession: c.Ref.Session,
			Target:        dev,
			Session:       row,
			Mode:          custody.ReleaseStop(),
			Tool:          "a2a_cancel",
			Args:          args,
		}); relErr != nil {
			return nil, relErr
		}
	}
	// Persist canceled state through the task's owner caller when a space lead or main canceled on behalf of a member.
	mutCaller := c
	if existing.Owner != c.Owner {
		mutCaller = a2aCaller{Ref: existing.Source(), Owner: existing.Owner}
	}
	return s.a2aMutate(ctx, st, cfg, mutCaller, taskID, a2aCancelReleased)
}

// convergeInterruptedA2ATask cancels the A2A task of a child stopped by a plain agent_interrupt (no `then`), reusing
// the a2a_cancel two-step path; best effort, so a convergence failure is logged and never changes the interrupt reply.
func (s *Service) convergeInterruptedA2ATask(ctx context.Context, targetMachine, targetSession, callerMachine, callerSession string) {
	link, ok := s.lookupSubagentLink(ctx, targetMachine, targetSession)
	if !ok || link.A2ATaskID == "" {
		return
	}
	st, err := s.a2aStore()
	if err != nil {
		s.logf("agent_interrupt: converge A2A task %s: %v", link.A2ATaskID, err)
		return
	}
	caller := a2aSessionCaller(a2aRef{Machine: callerMachine, Session: callerSession})
	if _, err := s.a2aCancelTool(ctx, st, s.a2aConfig(ctx), caller, link.A2ATaskID, nil); err != nil {
		s.logf("agent_interrupt: converge A2A task %s: %v", link.A2ATaskID, err)
	}
}

// a2aConfirm asks the phone before an assistant conversation hands text to another session, or to a new one in
// folder where, through A2A (health.go confirmOutboundTo / privacy.Decide: at once when the text stays inside the
// caller's custody boundary or needs no confirming). Other senders are not asked.
func (s *Service) a2aConfirm(ctx context.Context, from, to a2aRef, newDescendant bool, where, text string, args json.RawMessage) error {
	if !s.isAssistantConversation(ctx, from.Machine, from.Session) {
		return nil
	}
	label := to.Machine
	if m, ok := s.device(ctx, to.Machine); ok && m.Name != "" {
		label = m.Name
	}
	if where != "" {
		label += " · " + where
	}
	ok, outcome, err := s.confirmOutboundTo(ctx, from.Machine, from.Session, to.Machine, to.Session, newDescendant, "a2a_send", text, label+"\n\n"+text, args)
	if err != nil || ok {
		return err
	}
	if outcome == proto.OutcomeDeclined {
		return errA2ADeclined
	}
	return a2aUnanswered(outcome)
}

func (s *Service) a2aCanSendMessage(ctx context.Context, from, to a2aRef, text string) error {
	if err := s.guardRefusal(ctx, from.Machine, from.Session, "conversation_send"); err != nil {
		return err
	}
	return s.dispatchSendGuard(withToolCaller(ctx, from.Machine, from.Session), from.Session, to.Machine, to.Session, text)
}

func a2aReport(t *a2aTask, sender a2aRef, id, state, text string) (bool, error) {
	if sender != t.Target() {
		return false, errA2ANotFound
	}
	if !relaypriority.ValidA2AID(id) || !relaypriority.ValidA2AText(text) {
		return false, errA2AInvalid
	}
	kind := "status"
	switch state {
	case "progress":
		kind, state = "progress", ""
	case a2aInput, a2aComplete, a2aFailed:
	default:
		return false, fmt.Errorf("%w: state must be progress, input_required, completed or failed", errA2AInvalid)
	}
	ev := a2aReturn(t, a2aEvent{ID: id, Kind: kind, State: state, Text: text})
	if !slices.ContainsFunc(t.Events, func(e a2aEvent) bool { return e.ID == id }) {
		for i := len(t.Events) - 1; i >= 0; i-- {
			e := &t.Events[i]
			if e.Kind != "message" {
				continue
			}
			// A report from the verified recipient can arrive ahead of the send's acknowledgment.
			if e.Delivery == a2aSending || e.Delivery == a2aUncertain {
				e.Delivery = a2aDelivered
				t.DiscardStaleQueueAlert()
			}
			if e.Delivery == a2aQueued && relaypriority.A2ATerminal(state) {
				// A verified recipient may clear undelivered work. Do not
				// fabricate a receipt or leave its input eligible for delivery.
				e.Delivery = a2aDiscarded
			} else if e.Delivery != a2aDelivered {
				return false, fmt.Errorf("%w: request is still queued; report failed or completed to clear it", errA2AInvalid)
			}
			if t.State == a2aSubmitted && kind == "progress" {
				t.Append(a2aEvent{ID: randomHex(16), Kind: "status", State: a2aWorking})
			}
			break
		}
	}
	return a2aAppendOnce(t, ev)
}

func (s *Service) a2aInbox(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, before string) (any, error) {
	out := []a2aTaskView{}
	all, err := st.A2AList(ctx, c.Owner, c.Ref.Machine, c.Ref.Session, "", "", before, true, nil, 21)
	if err != nil {
		return nil, err
	}
	next := ""
	for i, row := range all {
		if i == 20 {
			next = all[i-1].ID
			break
		}
		t, err := decodeA2A(&row, nil)
		if err != nil {
			return nil, err
		}
		if s.a2aTaskVisible(ctx, cfg, c, t) {
			v := t.View()
			// The full history is available when the caller selects one task.
			v.Events = v.Events[len(v.Events)-1:]
			out = append(out, v)
		}
	}
	return map[string]any{"tasks": out, "next": next}, nil
}

func (s *Service) a2aDiscover(ctx context.Context, cfg assistantwire.A2AConfig, self a2aRef, machine string) []assistantwire.A2ASessionPeer {
	out, machines, offline := []assistantwire.A2ASessionPeer{}, cfg.Machines, map[string]bool{}
	for _, d := range s.devices(ctx) {
		offline[d.ID] = !d.Online
		if cfg.Machines == nil {
			machines = append(machines, d.ID)
		}
	}
	for _, mid := range machines {
		if machine != "" && mid != machine {
			continue
		}
		for _, sess := range s.a2aSessionsOn(ctx, mid) {
			ref := a2aRef{mid, sess.SessionID}
			if ref != self && relaypriority.A2ASendable(sess) && !s.a2aTargetHiddenByPrivacy(ctx, self, ref) && s.a2aAllowed(ctx, cfg, ref) {
				out = append(out, assistantwire.A2ASessionPeer{
					MachineID: ref.Machine, SessionID: ref.Session, Title: sess.Title, Agent: sess.Agent,
					Status: assistantwire.A2ASessionStatus(sess.Status), Assistant: sess.Assistant, Space: runSpace(sess),
					UpdatedAt: sess.UpdatedAt, MachineOffline: offline[mid],
				})
			}
		}
	}
	return out
}

func (s *Service) resolveA2ALaunch(ctx context.Context, cfg assistantwire.A2AConfig, caller, to a2aRef, contextID string, launch *a2aLaunch) error {
	dev, err := validateA2ALaunchTarget(s, ctx, cfg, caller, to, contextID, launch)
	if err != nil {
		return err
	}
	if !cfg.LaunchAllowed() {
		return errA2ALaunchDisabled
	}
	ceiling, ceilingSource := s.callerCapabilityCeiling(ctx, caller.Machine, caller.Session)
	launch.CallerCeiling, launch.CallerCeilingSource = ceiling, ceilingSource
	if launch.PermissionMode != "" {
		if launch.PermissionMode, err = s.a2aLaunchPermissionMode(ctx, caller, launch.PermissionMode); err != nil {
			return err
		}
	}
	callerSpace := ""
	if row, ok := s.a2aSessionRow(ctx, caller); ok {
		callerSpace = runSpace(row)
	}
	resolved, _, err := s.models().ResolveLaunch(ctx, models.LaunchResolveReq{
		Draft:   assistantwire.LaunchDraftInput{Machine: to.Machine, Workdir: launch.CWD, Branch: launch.Branch, Preset: launch.Tier, Runtime: launch.Runtime, Channel: launch.Channel, Launcher: launch.Launcher, Model: launch.Model, Effort: launch.Effort, Speed: launch.Speed, Capability: launch.Capability, LegacyPermissionMode: launch.PermissionMode},
		DraftFn: launchadapt.DraftFromA2ASend, EntryPoint: "a2a_send", Space: callerSpace, Target: &dev, IgnorePresetPermission: true, AllowUnlistedExplicitLauncher: true, AllowManagedAgyReadonly: true, FailClosedReadonly: true, Caller: assistantwire.LaunchCallerInput{Ceiling: ceiling, CeilingSource: ceilingSource, ParentMachine: caller.Machine, ParentSession: caller.Session, Outbound: "allowed"},
	})
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == "readonly_unsupported" {
			return err
		}
		return fmt.Errorf("%w; nothing was started", err)
	}
	launch.Resolved = &resolved
	return nil
}
