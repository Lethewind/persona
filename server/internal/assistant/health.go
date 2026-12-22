package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/compat"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/privacy"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The health space (docs/assistant/health.md, #2691): conversations about health run in a directory of their own so
// their instructions, memory, and default privacy categories stay scoped to the space.

// SpaceHealth is the health space's name (Session.Space, StartParams.Space, ?space=).
const SpaceHealth = identity.SpaceHealth

// healthRel is this manager's health space directory on a machine, relative to its home (node assistant.prepare):
// health for the built-in manager, health-<id> for another (identity.HealthDirName), in the state directory, spelled as
// assistantRel is.
func (s *Service) healthRel() string { return path.Join(compat.StateDir, identity.HealthDirName(s.id)) }

// healthCwd is this manager's health space directory on d, or "" while d has not reported its home.
func (s *Service) healthCwd(d Device) string {
	return identity.StateDirOn(d.Home, d.DataDir, identity.HealthDirName(s.id))
}

// spaceCwd is the directory of space ("" the assistant's own) on d: the health space's, or a track's whose template is
// space (spaceTrack, #13472); "" for a space that has none here, so nothing starts in the assistant's directory in
// its stead.
func (s *Service) spaceCwd(ctx context.Context, d Device, space string) string {
	switch space {
	case "":
		return s.assistantCwd(d)
	case SpaceHealth:
		return s.healthCwd(d)
	}
	if e, ok := s.spaceTrack(ctx, space); ok {
		return identity.StateDirOn(d.Home, d.DataDir, e.DirName)
	}
	return ""
}

// healthPrompt is what the health space's CLAUDE.md for machine here is rendered from (prompts/assistant/health_claude_md.md).
func (s *Service) healthPrompt(ctx context.Context, here string) prompts.AssistantHealthClaudeMD {
	hello := s.hello(ctx)
	d := prompts.AssistantHealthClaudeMD{AutoCompact: s.automaticCompactPolicy(ctx, answerLanguage(hello.Locale)), Owner: strings.TrimSpace(hello.Owner), Assistant: hello.AssistantName, Notes: s.notes(ctx), Language: answerLanguage(hello.Locale)}
	if items, present, err := s.healthItems(ctx); err != nil {
		s.logf("health prompt: items unavailable: %v", err)
	} else if present {
		d.ItemsAvailable = true
		d.Water = slices.Contains(items, "water")
		d.Protein = slices.Contains(items, "protein")
		d.Strength = slices.Contains(items, "strength")
	}
	if name := identity.HealthDirName(s.id); name != identity.SpaceHealth {
		d.HealthDir = name // another manager's own space (the built-in's is the template's default)
	}
	devices := s.devices(ctx)
	if i := slices.IndexFunc(devices, func(d Device) bool { return d.ID == here }); i >= 0 {
		if cwd := s.assistantCwd(devices[i]); cwd != "" {
			d.StateDir = path.Dir(cwd)
		}
	}
	return d
}

// spaceOf/runSpace are the state-independent space helpers in spacework, kept as root aliases for the call sites.
func spaceOf(c proto.Session) string  { return spacework.SpaceOf(c) }
func runSpace(c proto.Session) string { return spacework.RunSpace(c) }

// What leaves a conversation (docs/assistant/health.md "Outbound", #3194, "Using information by scene", #13246): the
// user may share their health with anyone they like (a doctor, a coach, family), so nothing is refused for being
// sensitive. What must not happen is it leaving without them knowing: a push or a channel says only that there is
// news, and a hand-off is confirmed on the phone each time. A text on its way out is judged by its own categories
// and its track's default categories (exitPolicy), never by what its conversation said before; a track sensitive by
// default (the health space) asks no model and keeps every switch on.

// selfPolicy is the policy of the space conversation self runs in (the assistant's own, all off, for one that cannot
// be told: as before, the tools that reach other conversations then reach the assistant's only).
func (s *Service) selfPolicy(ctx context.Context, self string) TrackPolicy {
	space, _ := s.selfSpace(ctx, self)
	return s.trackPolicy(ctx, space)
}

// todoPolicy is the policy of the space a task was opened from (its origin conversation's); all off for none.
func (s *Service) todoPolicy(ctx context.Context, t Todo) TrackPolicy {
	if t.Origin == "" {
		return TrackPolicy{}
	}
	return s.selfPolicy(ctx, t.Origin)
}

// ixSpace is the space interaction ix belongs to: its directory's (a directory inside a space counts,
// identity.SpaceAt: this only hides, so a `cd` that left the hook in a subfolder must not show the card, #2368), else
// its conversation's space. spaceOf, which classifies, stays exact.
func (s *Service) ixSpace(ctx context.Context, ix proto.Interaction) string {
	if ix.Cwd != "" {
		return identity.SpaceAt(ix.Cwd)
	}
	if ix.SessionID != "" && ix.MachineID == s.settings(ctx).MachineID {
		space, _ := s.selfSpace(ctx, ix.SessionID)
		return space
	}
	return ""
}

// ixPolicy is the policy of the space interaction ix belongs to (ixSpace).
func (s *Service) ixPolicy(ctx context.Context, ix proto.Interaction) TrackPolicy {
	return s.trackPolicy(ctx, s.ixSpace(ctx, ix))
}

// spaceNotice is what a push or a channel says for a conversation of the health space: that there is news, not the
// news.
func spaceNotice(l i18n.Lang) (title, body string) {
	return i18n.T(l, "assistant-health.notice_title"), i18n.T(l, "assistant-health.notice_body")
}

// redactedNotice is what a push or a channel says for something redacted from track space: the health space's notice
// for a track whose default categories carry health (as it always said there), else only that there is news, not
// even which track.
func (s *Service) redactedNotice(ctx context.Context, l i18n.Lang, space string) (title, body string) {
	if floor, _ := s.trackFloor(ctx, space); slices.Contains(floor, categoryHealth) {
		return spaceNotice(l)
	}
	return i18n.T(l, "assistant-health.sensitive_notice_title"), i18n.T(l, "assistant-health.sensitive_notice_body")
}

// A relay to main must also respect tracks that forbid reading from main.
func (p TrackPolicy) blocksTaskTransfer(toMain ...bool) bool {
	return p.ConfirmOutbound || p.Redact || p.DenyMainRead && slices.Contains(toMain, true)
}

// sessionSpacePolicyBlocked reports whether session sid lives in an isolated/redacting track on
// settings.MachineID, MainMachineID, hintMachine, or any known device.
func (s *Service) sessionSpacePolicyBlocked(ctx context.Context, hintMachine, sid string, toMain ...bool) bool {
	if sid == "" {
		return false
	}
	if s.selfPolicy(ctx, sid).blocksTaskTransfer(toMain...) {
		return true
	}
	seen := map[string]bool{}
	checkMachine := func(mid string) bool {
		mid = s.canonical(mid)
		if mid == "" || seen[mid] {
			return false
		}
		seen[mid] = true
		c, ok := s.session(ctx, mid, sid)
		return ok && s.trackPolicy(ctx, runSpace(c)).blocksTaskTransfer(toMain...)
	}
	cfg := s.settings(ctx)
	if checkMachine(hintMachine) || checkMachine(cfg.MachineID) || checkMachine(cfg.mainRouteMachine()) || checkMachine(s.conversationMachine(ctx, sid, "")) {
		return true
	}
	return slices.ContainsFunc(s.devices(ctx), func(d Device) bool { return checkMachine(d.ID) })
}

// todoPolicyBlocked reports whether task t originates from, links to, or is supervised by an
// isolated/redacting track (by live session space across machines, linked spaces, or noted
// conversation space; store errors fail closed).
func (s *Service) todoPolicyBlocked(ctx context.Context, hintMachine string, t Todo, toMain ...bool) bool {
	if s.todoPolicy(ctx, t).blocksTaskTransfer(toMain...) {
		return true
	}
	for _, sp := range t.Spaces {
		for _, slug := range []string{sp.Space, identity.SpaceAt(sp.Space)} {
			if s.trackPolicy(ctx, slug).blocksTaskTransfer(toMain...) {
				return true
			}
		}
	}
	ids := []string{t.Origin}
	if t.Supervision != nil && t.Supervision.Supervisor != t.Origin {
		ids = append(ids, t.Supervision.Supervisor)
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return id == "" })
	for _, id := range ids {
		if s.sessionSpacePolicyBlocked(ctx, hintMachine, id, toMain...) {
			return true
		}
	}
	if len(ids) == 0 {
		return false
	}
	noted, err := s.readNotedSpaces(ctx, ids)
	return err != nil || slices.ContainsFunc(ids, func(id string) bool {
		return s.trackPolicy(ctx, noted[id]).blocksTaskTransfer(toMain...)
	})
}

func liveAssistant(row proto.Session, manager string) bool {
	return row.Assistant && !row.IsDeleted() && !row.HiddenByDirectory() && (row.Manager == "" || row.Manager == manager)
}

// internalAgentSendSafe enforces the shared hard safety preconditions required before ANY agent_send or
// agent_interrupt follow-up may bypass confirmOutbound:
//   - caller is a live supervisor (main or leader) bound to its home machine
//   - neither caller nor target is an outward reader, guest, private ("Just me") turn, different manager,
//     deleted/hidden, or an external non-Persona runtime
//   - caller and target share the same non-isolated, non-redacting space (checked via live session, selfPolicy,
//     noted conversation spaces, and any open task's todoPolicy)
func (s *Service) internalAgentSendSafe(ctx context.Context, machine, self string, target Device, agent proto.Session) (proto.Session, bool) {
	if !s.supervises(ctx, self) || target.ID == "" || agent.SessionID == "" {
		return proto.Session{}, false
	}
	cfg := s.settings(ctx)
	home := cfg.MachineID
	if s.isMain(ctx, self) {
		home = cfg.mainRouteMachine()
	}
	home = s.canonical(home)
	if home == "" || machine != "" && s.canonical(machine) != home {
		return proto.Session{}, false
	}
	if isOutwardReader(ctx) || s.outwardReader(ctx, home, self) {
		return proto.Session{}, false
	}
	source, known := s.session(ctx, home, self)
	if !known || !liveAssistant(source, s.id) {
		return proto.Session{}, false
	}
	if _, guest, err := s.guestOf(ctx, home, self); err != nil || guest || s.justMeNow(home, self) {
		return proto.Session{}, false
	}
	targetID := s.canonical(target.ID)
	if targetID == "" {
		return proto.Session{}, false
	}
	if _, ok := s.device(ctx, targetID); !ok {
		return proto.Session{}, false
	}
	liveTarget, targetKnown := s.session(ctx, targetID, agent.SessionID)
	if !targetKnown || liveTarget.Assistant || liveTarget.IsDeleted() || liveTarget.HiddenByDirectory() {
		return proto.Session{}, false
	}
	if liveTarget.Manager != "" && liveTarget.Manager != s.id {
		return proto.Session{}, false
	}
	if liveTarget.SourceKind == proto.SourceRuntime && !liveTarget.StartedByPersona {
		return proto.Session{}, false
	}
	if _, guest, err := s.guestOf(ctx, targetID, liveTarget.SessionID); err != nil || guest || s.justMeNow(targetID, liveTarget.SessionID) {
		return proto.Session{}, false
	}
	sourceSpace := runSpace(source)
	targetSpace := runSpace(liveTarget)
	if sourceSpace != targetSpace || spaceOf(source) != spaceOf(liveTarget) {
		return proto.Session{}, false
	}
	if policy := s.trackPolicy(ctx, sourceSpace); policy.ConfirmOutbound || policy.Redact {
		return proto.Session{}, false
	}
	if selfPol := s.selfPolicy(ctx, self); selfPol.ConfirmOutbound || selfPol.Redact {
		return proto.Session{}, false
	}
	noted, err := s.readNotedSpaces(ctx, []string{self, liveTarget.SessionID})
	if err != nil {
		return proto.Session{}, false
	}
	for _, sid := range []string{self, liveTarget.SessionID} {
		if pol := s.trackPolicy(ctx, noted[sid]); pol.ConfirmOutbound || pol.Redact {
			return proto.Session{}, false
		}
	}
	if s.ensureTodosLoaded(ctx) != nil {
		return proto.Session{}, false
	}
	if task, open := s.openTodoOfAgent(targetID, liveTarget.SessionID); open && s.todoPolicyBlocked(ctx, home, task) {
		return proto.Session{}, false
	}
	if target.ID != targetID {
		if task, open := s.openTodoOfAgent(target.ID, liveTarget.SessionID); open && s.todoPolicyBlocked(ctx, home, task) {
			return proto.Session{}, false
		}
	}
	return liveTarget, true
}

// ownedAgentFollowUp relies on the active task and live source, not the proposed message or a caller snapshot.
func (s *Service) ownedAgentFollowUp(ctx context.Context, machine, self string, target Device, agent proto.Session) bool {
	liveTarget, ok := s.internalAgentSendSafe(ctx, machine, self, target, agent)
	if !ok {
		return false
	}
	targetID := s.canonical(target.ID)
	task, open := s.openTodoOfAgent(targetID, liveTarget.SessionID)
	if !open && target.ID != targetID {
		task, open = s.openTodoOfAgent(target.ID, liveTarget.SessionID)
	}
	if !open || task.Origin == "" {
		return false
	}
	return cmp.Or(supervisorOf(task), task.Origin) == self
}

// sameOwnerInternalAgentSend reports whether an agent_send from (machine, self) to (target, agent)
// stays strictly inside the owner's own managed workspace on a non-isolated, non-redacting track.
func (s *Service) sameOwnerInternalAgentSend(ctx context.Context, machine, self string, target Device, agent proto.Session) bool {
	_, ok := s.internalAgentSendSafe(ctx, machine, self, target, agent)
	return ok
}

func (s *Service) confirmAgentSend(ctx context.Context, internalDelegation bool, machine, self string, target Device, agent proto.Session, text, summary string, input json.RawMessage) (bool, string, error) {
	if internalDelegation {
		return true, "", nil
	}
	return s.confirmOutboundTo(ctx, machine, self, target.ID, agent.SessionID, false, "agent_send", text, summary, input)
}

// custodyBoundaryInside says whether handing outbound text from conversation (callerMachine, self) to target stays
// inside the caller's custody privacy boundary: caller must not be in a private ("Just me") turn, guest, or outward
// reader; target must be a custody descendant of caller (or a newly launched descendant when newDescendant is set)
// and must not belong to an isolated/redacting space or another manager.
// Only conversation_send from a known unrestricted Space to the live main conversation may go up instead.
// Non-tool callers omit the tool and can only use the descendant path.
func (s *Service) custodyBoundaryInside(ctx context.Context, callerMachine, self, targetMachine, targetSession string, newDescendant bool, tool ...string) bool {
	if self == "" || isOutwardReader(ctx) {
		return false
	}
	cfg := s.settings(ctx)
	upwardMainRelay := !newDescendant && len(tool) == 1 && tool[0] == "conversation_send" && targetSession != "" && targetSession == cfg.Main
	home := s.canonical(callerMachine)
	if upwardMainRelay {
		home = s.canonical(s.directionMachine(ctx, cfg, self))
	} else if home == "" {
		home = s.canonical(cfg.MachineID)
	}
	if home != "" {
		if s.outwardReader(ctx, home, self) || s.justMeNow(home, self) {
			return false
		}
		if _, guest, err := s.guestOf(ctx, home, self); err != nil || guest {
			return false
		}
	}
	if newDescendant {
		return true
	}
	if targetMachine == "" || targetSession == "" {
		return false
	}
	targetID := s.canonical(targetMachine)
	if upwardMainRelay {
		if home == "" || targetID == "" || targetID != s.canonical(cfg.mainRouteMachine()) {
			return false
		}
	} else {
		targetID = cmp.Or(targetID, targetMachine)
		if !s.custodyIsDescendant(ctx, "", self, targetID, targetSession) {
			return false
		}
	}
	if _, guest, err := s.guestOf(ctx, targetID, targetSession); err != nil || guest || s.justMeNow(targetID, targetSession) {
		return false
	}
	liveTarget, ok := s.session(ctx, targetID, targetSession)
	if upwardMainRelay {
		// Both live and recorded destinations must be in the main space, excluding even read-only restrictions.
		if !ok || !liveAssistant(liveTarget, s.id) || runSpace(liveTarget) != "" || s.outwardReader(ctx, targetID, targetSession) {
			return false
		}
		selfSpace, known := s.selfSpace(ctx, self)
		pol := s.trackPolicy(ctx, selfSpace)
		if !known || selfSpace == "" || pol.ConfirmOutbound || pol.Redact || pol.DenyMainRead {
			return false
		}
		src, found := s.session(ctx, home, self)
		if !found || !liveAssistant(src, s.id) || runSpace(src) != selfSpace {
			return false
		}
		noted, err := s.readNotedSpaces(ctx, []string{self, targetSession})
		if err != nil || noted[targetSession] != "" || noted[self] != "" && noted[self] != selfSpace {
			return false
		}
	} else {
		if ok {
			pol := s.trackPolicy(ctx, runSpace(liveTarget))
			if liveTarget.Manager != "" && liveTarget.Manager != s.id || pol.ConfirmOutbound || pol.Redact {
				return false
			}
		}
		noted, err := s.readNotedSpaces(ctx, []string{targetSession})
		if err != nil {
			return false
		}
		if pol := s.trackPolicy(ctx, noted[targetSession]); pol.ConfirmOutbound || pol.Redact {
			return false
		}
	}
	if s.ensureTodosLoaded(ctx) != nil {
		return !upwardMainRelay
	}
	if upwardMainRelay {
		if srcTask, open := s.openTodoOfAgent(home, self); open && s.todoPolicyBlocked(ctx, home, srcTask, true) {
			return false
		}
	}
	task, open := s.openTodoOfAgent(targetID, targetSession)
	return !open || !s.todoPolicyBlocked(ctx, home, task, upwardMainRelay)
}

// confirmOutbound asks the phone before conversation self hands text (said as summary) to somewhere outside its
// privacy boundary (privacy.Decide): true when allowed, at once when privacy.Decide allows it. outcome is how the card
// ended (proto.Resolution.Outcome; "" when none was asked): a refusal is the user's decline only when it is
// proto.OutcomeDeclined, and nobody answering otherwise (expired, withdrawn, cleared, answered for the user), which
// the tool must not report as a decline (outboundNotDone).
func (s *Service) confirmOutbound(ctx context.Context, machine, self, tool, text, summary string, input json.RawMessage) (allowed bool, outcome string, err error) {
	return s.confirmOutboundTo(ctx, machine, self, "", "", false, tool, text, summary, input)
}

// confirmOutboundTo is confirmOutbound with an optional destination (an existing target session, or a new custody
// descendant being launched when newDescendant is true). Handing work to one's own custody descendant stays inside the
// boundary; a source space whose default categories require confirmation (such as health) still confirms every time.
func (s *Service) confirmOutboundTo(ctx context.Context, machine, self, targetMachine, targetSession string, newDescendant bool, tool, text, summary string, input json.RawMessage) (allowed bool, outcome string, err error) {
	space, known := s.selfSpace(ctx, self)
	if _, ok := ctx.Value(ownerConfirmedKey{}).(bool); ok && known && !s.trackPolicy(ctx, space).ConfirmOutbound {
		return true, "", nil // fresh confirmation covers these words, never an isolated track boundary
	}
	boundary := privacy.BoundaryOutside()
	// Empty targets are outside by default. Only local task storage and a verified
	// managed workspace have an implicit destination on the same machine.
	local := (tool == "task_create" && targetMachine == "" || (tool == "agent_start" || tool == "todo_create") && targetMachine == machine) && targetSession == "" && space == "" && known && machine != "" && s.isAssistantConversation(ctx, machine, self)
	if tool == "a2a_send" && targetMachine != "" && targetSession != "" && !newDescendant {
		local = s.sameOwnerInternalAgentSend(ctx, machine, self, Device{ID: targetMachine}, proto.Session{SessionID: targetSession})
	}
	if local && !s.sessionSpacePolicyBlocked(ctx, machine, self) && s.custodyBoundaryInside(ctx, machine, self, "", "", true, tool) {
		cats, _, ok := infoTagOf(s).CategoryStateIn(ctx, self, space, known)
		if ok && len(cats) == 0 && !s.infoTagWaiting.Has(self) {
			boundary = privacy.BoundaryInside()
		}
	}
	if s.custodyBoundaryInside(ctx, machine, self, targetMachine, targetSession, newDescendant, tool) {
		boundary = privacy.BoundaryInside()
	}
	verdict, _ := s.privacyDecide(ctx, text, self, space, boundary)
	unverifiedMainRelay := !known && tool == "conversation_send" && s.isMain(ctx, targetSession)
	if verdict.Allows() && !unverifiedMainRelay {
		return true, "", nil
	}
	home := machine
	if home == "" && self != "" {
		home = s.directionMachine(ctx, s.settings(ctx), self)
	}
	wasPresent := false
	if self != "" && home != "" {
		_, wasPresent = s.session(ctx, home, self)
	}
	source := cardSecretForm
	// Approval belongs to this exact proposal, track and decision authority, including cache hits.
	key := outboundonce.Key(self, tool, text, summary, space, source, string(input))
	allowed, outcome, err = s.outbound.Confirm(ctx, key, func() (bool, string, error) {
		l := s.lang(ctx)
		now := time.Now().UTC()
		ix := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: home, SessionID: self, Kind: proto.IxPermission, ToolName: tool,
			Summary: s.outboundSummary(ctx, l, space, summary), ToolInput: input, SessionTitle: "Persona",
			OwnerProposal: true, Reason: "only_owner_knows: authorize sensitive information across this data boundary",
			CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute)}
		if c, ok := s.session(ctx, home, self); ok {
			ix.Cwd = c.Cwd
		}
		r, err := s.ask(withCard(ctx, source), ix)
		if err != nil {
			return false, "", err
		}
		if !validInternalAnswer(ix, r) {
			return false, r.Outcome(), nil
		}
		if self != "" && home != "" {
			// Re-check live source membership before caching the approval, not a caller snapshot captured before the wait.
			if row, present := s.session(ctx, home, self); present {
				if spaceOf(row) != space {
					return false, proto.OutcomeUnanswered, nil
				}
			} else if wasPresent || known {
				return false, proto.OutcomeUnanswered, nil
			}
		}
		return true, r.Outcome(), nil
	})
	return allowed, outcome, err
}

// outboundNotDone is what a tool tells the model when confirmOutbound did not let it go (outcome: how its card ended):
// declined only when the user themselves declined it on a device; otherwise nobody answered it (it expired, was
// withdrawn or cleared, or someone else answered for the user), which is never told as the user declining.
// nothing says what did not happen ("nothing was sent to that agent").
func outboundNotDone(outcome, declined, nothing string) string {
	if outcome == proto.OutcomeDeclined {
		return declined
	}
	return prompts.RenderOutboundUnanswered(prompts.OutboundUnanswered{Outcome: outcome, Nothing: nothing})
}

// ownerConfirmedKey marks a tool call carrying words the owner confirmed on the phone just before (an Inbox
// suggestion's instruction): confirmOutbound does not ask about them again by what they say.
type ownerConfirmedKey struct{}

// ownerConfirmed is ctx for a tool call whose words the owner just confirmed.
func ownerConfirmed(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerConfirmedKey{}, true)
}

// outboundSummary is what the phone is asked before a hand-off of what (said as summary) from track space: as the
// health space always asked for a track whose default categories carry health, else as for any sensitive content.
func (s *Service) outboundSummary(ctx context.Context, l i18n.Lang, space, what string) string {
	if floor, _ := s.trackFloor(ctx, space); slices.Contains(floor, categoryHealth) {
		return i18n.T(l, "assistant-health.outbound", i18n.Args{"what": what})
	}
	return i18n.T(l, "assistant-health.sensitive_outbound", i18n.Args{"what": what})
}
