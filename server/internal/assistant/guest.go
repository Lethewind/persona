package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/larkxdm"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Guest conversations (docs/assistant/assistant.md ("Guest conversations"), #5195): a conversation an extension opens to answer someone else
// for the user (the Feishu extension's auto replies) with POST /api/v1/assistant/conversations guest.tools. It runs in
// its own directory (guestDir: no CLAUDE.md, memory or skills of the assistant's), on the node with no built-in tools
// and only Persona's MCP server (node/assistant_guest.go), and here it is listed and may call only the connector tools
// it was given: none of the assistant's own (agents, mail, the knowledge base, conversations…), the phone's, Cua's or
// ego's. It gets no live snapshot either. Which conversations are guests, with their tools, is kept in the resident
// meeting-session service's guest book (settings key assistant.guests); a node's call it cannot tell about (the store
// unreadable) is refused. A group guest (bot_group, bot_guest.go) is a third kind the hub starts itself: one per chat
// and thread, listing the reply tool and the connector tools the owner named.

const guestsKey = "assistant.guests"

// guestDir is where guest conversations run, next to the assistant's directory, spelled as assistantRel is.
var guestDir = compat.StateDir + "/guest"

// maxGuestTools bounds guest.tools.
const maxGuestTools = 8

// GuestSpec is a guest conversation's guest: the connector tools it may use.
type GuestSpec struct {
	Tools []string `json:"tools"`
}

// The historical guest kind literals. They are the frozen meetingsessionwire.GuestKind values and stay named here so
// the root's callers and tests read the domain words; the resident service owns the closed vocabulary.
const (
	// guestKindMeeting is a meeting's room conversation (docs/assistant/meeting-minutes.md "The room conversation").
	guestKindMeeting = string(meetingsessionwire.GuestKindMeeting)
	// guestKindBotHandoff is a proxy reply's guest (bot_handoff.go): one hub-owned tool, kept for guestKeep like any guest.
	guestKindBotHandoff = string(meetingsessionwire.GuestKindBotHandoff)
	// guestKindBotGroup is a non-owner's @bot the group access policy let through (bot_guest.go): the reply tool plus the
	// read-only connector tools the owner listed, kept for guestKeep like any guest.
	guestKindBotGroup = string(meetingsessionwire.GuestKindBotGroup)
	// guestKindLarkxDM is an allowlisted visitor in a one-to-one larkx chat. It offers larkx_guest_reply and, for
	// an authorized workspace research turn, the bounded read-only workspace_* tools.
	guestKindLarkxDM = larkxdm.GuestKind
)

// guestBook keeps only the larkx private-DM component in the root. The guest/room ledger itself lives in the one
// resident meetingsessionapp.Service (assistant.guests), reached through Service.meetingSession; there is no second
// map or lock here.
type guestBook struct {
	dm larkxdm.Service
}

// newGuestSessionID is the id the manager registers before asking the node to start. Claude Code lists the
// conversation's tools while it starts, which can be before assistant.send answers, so a node-generated id would leave
// its first list empty.
func newGuestSessionID() string {
	id := randomHex(16)
	return fmt.Sprintf("%s-%s-%s-%s-%s", id[:8], id[8:12], id[12:16], id[16:20], id[20:])
}

func guestRecord(machine string, tools []string, kind meetingsessionwire.GuestKind) meetingsessionwire.GuestRecord {
	return meetingsessionwire.GuestRecord{
		MachineID: wireids.MachineID(machine),
		Tools:     slices.Clone(tools),
		Kind:      kind,
	}
}

// guestSet notes that a conversation the hub is about to start is a guest with tools.
func (s *Service) guestSet(ctx context.Context, machine, id string, tools []string) error {
	return s.meetingSession().PutGuest(ctx, id, guestRecord(machine, tools, meetingsessionwire.GuestKindPlain))
}

// guestSetRoom notes that conversation id on machine is recording's room (before the node starts it: its first MCP
// calls come before the start answers).
func (s *Service) guestSetRoom(ctx context.Context, machine, id, recording string, tools ...string) error {
	if len(tools) == 0 {
		tools = s.defaultRoomTools()
	}
	rec := guestRecord(machine, tools, meetingsessionwire.GuestKindMeeting)
	rec.DomainID = meetingsessionwire.DomainID(recording)
	return s.meetingSession().PutGuest(ctx, id, rec)
}

// defaultRoomTools is the tool list a new meeting room starts with: the recording module's meeting tools plus the
// host's extra work tools; none of the meeting tools when the module is absent. The meetingbook.Port callback uses the
// same expression so the module's room registration and the root's stay equivalent.
func (s *Service) defaultRoomTools() []string {
	return append(s.meetingRoomToolNames(), meetingtools.WorkToolNames()...)
}

// guestSetHandoff notes that conversation id on machine answers handoff (before the node starts it).
func (s *Service) guestSetHandoff(ctx context.Context, machine, id, handoff string, tools []string) error {
	rec := guestRecord(machine, tools, meetingsessionwire.GuestKindBotHandoff)
	rec.Handoff = handoff
	return s.meetingSession().PutGuest(ctx, id, rec)
}

// guestSetGroup notes that conversation id on machine answers group, the module's chat and thread key.
func (s *Service) guestSetGroup(ctx context.Context, machine, id, group string, tools []string) error {
	rec := guestRecord(machine, tools, meetingsessionwire.GuestKindBotGroup)
	rec.Group = group
	return s.meetingSession().PutGuest(ctx, id, rec)
}

// guestSetLarkxDM registers a private-DM visitor before the node discovers its tools (reply + granted reads).
func guestSetLarkxDM(s *Service, ctx context.Context, machine, id, key string, tools []string) error {
	if len(tools) == 0 {
		tools = []string{larkxdm.ReplyTool}
	}
	rec := guestRecord(machine, tools, meetingsessionwire.GuestKindLarkXDM)
	rec.LarkxDM = key
	return s.meetingSession().PutGuest(ctx, id, rec)
}

// guestAdoptRuntime mirrors the pre-registered placeholder guest record onto the live runtime session ID
// returned by a verified guest-isolated runtime, and records RuntimeSession on the placeholder so subsequent MCP
// callbacks carrying the placeholder ID resolve to the live runtime session ID.
func (s *Service) guestAdoptRuntime(ctx context.Context, machine, placeholderID, runtimeID string) error {
	return s.meetingSession().AdoptGuestRuntime(ctx, machine, placeholderID, runtimeID)
}

// guestEffectiveSession resolves a pre-registered placeholder guest session ID to its adopted runtime session ID
// on machine, returning session unchanged when it is already active or has no runtime adoption.
func (s *Service) guestEffectiveSession(ctx context.Context, machine, session string) string {
	return s.meetingSession().EffectiveGuestSession(ctx, machine, session)
}

// guestDrop forgets guest id along with any linked placeholder or adopted runtime mirror.
func (s *Service) guestDrop(ctx context.Context, id string) error {
	return s.meetingSession().DropGuest(ctx, id)
}

// roomOf is the recording whose room machine's conversation session is; false when it is no room; an error when that
// cannot be told.
func (s *Service) roomOf(ctx context.Context, machine, session string) (string, bool, error) {
	return s.meetingSession().RoomOf(ctx, machine, session)
}

// isRoom: session is a meeting's room on any machine (what does not know cannot tell is no room).
func (s *Service) isRoom(session string) bool {
	return s.meetingSession().IsRoom(session)
}

// guestOf says whether machine's conversation session is a guest, and its tools; an error when that cannot be told.
func (s *Service) guestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	return s.meetingSession().GuestOf(ctx, machine, session)
}

// guestKindOf returns the guest record's Kind ("" for a plain extension-opened guest conversation) for machine's
// session; false when the session is not a guest on that machine or the book cannot be read. The call authorization
// uses it to apply the connector-only rule to plain guests while leaving group/handoff/room guests to their own
// dispatchers.
func (s *Service) guestKindOf(ctx context.Context, machine, session string) (string, bool) {
	kind, ok := s.meetingSession().GuestKindOf(ctx, machine, session)
	return string(kind), ok
}

// isGuest is guestOf's answer alone, for what the node enforces for a guest by itself (no snapshot, the launcher and
// model it started on): a conversation that cannot be told about counts as an ordinary one, so the user's own
// conversations keep their snapshot and picks while the store is unreadable. Tools are refused instead
// (sessionMCPTools, guestRefuses).
func (s *Service) isGuest(ctx context.Context, machine, session string) bool {
	_, guest, err := s.guestOf(ctx, machine, session)
	if err != nil {
		s.logf("assistant: %v", err)
	}
	return guest
}

// checkGuest validates guest.tools: one to maxGuestTools names, each a connector's tool (an extension's), none of the
// assistant's own, the phone's, Cua's or ego's.
func (s *Service) checkGuest(ctx context.Context, g *GuestSpec) error {
	if g == nil {
		return nil
	}
	if len(g.Tools) == 0 || len(g.Tools) > maxGuestTools {
		return fmt.Errorf("guest.tools: 1 to %d connector tools", maxGuestTools)
	}
	seen := map[string]bool{}
	for i, name := range g.Tools {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			return fmt.Errorf("guest.tools[%d]: empty or repeated", i)
		}
		seen[name] = true
		if s.ext == nil || !s.ext.ConnectorTool(name) || s.isOwnTool(ctx, name) {
			return fmt.Errorf("guest.tools[%d]: %q is not a connector's tool", i, name)
		}
		g.Tools[i] = name
	}
	return nil
}

// guestPrepare makes a guest conversation's directory on machine and says where it is. A node that does not know
// guest conversations refuses: nothing starts there. workspace marks a scoped research guest that has read tools.
func (s *Service) guestPrepare(ctx context.Context, machine string, workspace bool) (string, error) {
	hello := s.hello(ctx)
	md := prompts.RenderAssistantGuestClaudeMD(prompts.AssistantGuestClaudeMD{Owner: strings.TrimSpace(hello.Owner), Assistant: hello.AssistantName, Language: answerLanguage(hello.Locale), Workspace: workspace})
	var prep struct {
		Cwd string `json:"cwd"`
	}
	if err := s.call(ctx, machine, DeviceAssistantGuestPrepare, map[string]any{"dir": guestDir, "claude_md": md}, &prep); err != nil {
		if strings.Contains(err.Error(), "unknown method") {
			return "", badRequest(i18n.Err("assistant-start.guest_node_too_old"), s.lang(ctx))
		}
		return "", err
	}
	if prep.Cwd == "" {
		return "", errors.New("the node prepared no guest directory")
	}
	return prep.Cwd, nil
}

// handoffOf is the proxy reply machine's conversation session answers; false when it is none; an error when that
// cannot be told.
func (s *Service) handoffOf(ctx context.Context, machine, session string) (string, bool, error) {
	return s.meetingSession().GuestTargetOf(ctx, machine, session, meetingsessionwire.GuestKindBotHandoff)
}

// larkxDMGuestOf returns the visitor key for this session.
func larkxDMGuestOf(s *Service, ctx context.Context, machine, session string) (string, bool, error) {
	return s.meetingSession().GuestTargetOf(ctx, machine, session, meetingsessionwire.GuestKindLarkXDM)
}

func larkxComponent(s *Service) *larkxdm.Service {
	s.guests.dm.Bind(larkxDMHost{s: s})
	return &s.guests.dm
}

// groupGuestOf is the chat and thread machine's conversation session answers; false when it is none; an error when
// that cannot be told.
func (s *Service) groupGuestOf(ctx context.Context, machine, session string) (string, bool, error) {
	return s.meetingSession().GuestTargetOf(ctx, machine, session, meetingsessionwire.GuestKindBotGroup)
}

// larkxDMHost is the root-side adapter the larkxdm component needs from Service. It stays in the root package
// because it reaches private Service wiring (store, Start, appCall, device call, guest book).
type larkxDMHost struct{ s *Service }

func (h larkxDMHost) Store() larkxdm.Store                 { return h.s.store() }
func (h larkxDMHost) MachineID(ctx context.Context) string { return h.s.settings(ctx).MachineID }
func (h larkxDMHost) KnowledgeDir() string                 { return h.s.knowledge.Dir() }
func (h larkxDMHost) Owner(ctx context.Context) string     { return h.s.owner(ctx) }
func (h larkxDMHost) Locale(ctx context.Context) string    { return h.s.hello(ctx).Locale }
func (h larkxDMHost) Lang(ctx context.Context) i18n.Lang   { return h.s.lang(ctx) }
func (h larkxDMHost) Logf(f string, a ...any)              { h.s.logf(f, a...) }
func (h larkxDMHost) SendOnce(ctx context.Context, m, s, text, id string) error {
	return h.s.sendOnce(ctx, m, map[string]any{"session_id": s, "text": text, "client_msg_id": id})
}
func (h larkxDMHost) AppCall(ctx context.Context, app, method string, p, out any) error {
	return h.s.appCall(ctx, app, method, p, out)
}

func (h larkxDMHost) SessionReusable(ctx context.Context, machine, session string) bool {
	s, eff := h.s, h.s.guestEffectiveSession(ctx, machine, session)
	if s.isArchived(session) || eff != session && s.isArchived(eff) {
		return false
	}
	if arch, ok, _ := s.archivedRow(ctx, machine, eff); ok && arch.Archived {
		return false
	}
	if _, deleted, _ := s.deletedConversation(ctx, machine, eff); deleted {
		return false
	}
	sess, p, err := s.sessionState(ctx, machine, eff)
	return larkxdm.SessionLiveReusable(err != nil, p == sessionPresenceMissing, p == sessionPresencePresent, sess.Archived, sess.IsDeleted())
}
func (h larkxDMHost) MemoryContents(ctx context.Context, names []string) (map[string]string, error) {
	return larkxdm.DecodeMemoryList(func(out any) error { return h.s.memory(ctx, map[string]any{"op": "list", "names": names}, out) })
}
func (h larkxDMHost) StartGuest(ctx context.Context, machine, id, key, prompt string, tools []string, purpose string, fullSession bool) (string, error) {
	s := h.s
	if fullSession {
		sess, err := s.Start(ctx, StartParams{Text: prompt, MachineID: machine, NewSessionID: id, Origin: OriginChannel, OriginRef: "larkx", Visitor: true, Purpose: purpose, DMVisitor: id})
		return sess.SessionID, err
	}
	if len(tools) == 0 {
		tools = []string{larkxdm.ReplyTool}
	}
	if err := guestSetLarkxDM(s, ctx, machine, id, key, tools); err != nil {
		return "", err
	}
	sess, err := s.Start(ctx, StartParams{Text: prompt, MachineID: machine, GuestTools: tools,
		GuestLarkxDM: key, NewSessionID: id, Origin: OriginChannel, OriginRef: "larkx", Purpose: purpose})
	if err != nil {
		_ = s.guestDrop(context.WithoutCancel(ctx), id)
		return "", err
	}
	if sess.SessionID != id {
		return "", errors.New("guest session id changed")
	}
	return sess.SessionID, nil
}

func (h larkxDMHost) KnowsSession(ctx context.Context, key, requestSession, session string) bool {
	if session == requestSession {
		return true
	}
	rec, ok, err := h.s.meetingSession().GuestRecord(ctx, requestSession)
	if err != nil || !ok {
		return false
	}
	return larkxdm.SessionMatches(key, requestSession, session, string(rec.Kind), rec.LarkxDM, rec.RuntimeSession)
}

func (h larkxDMHost) Audit(ctx context.Context, a, reason string, turn assistantwire.LarkxDMGuestTurn, session string) {
	_ = h.s.appCall(ctx, AppPlugins, assistantwire.PluginsLarkxDMAudit, larkxdm.AuditPayload(a, reason, turn, session), nil)
}
func (h larkxDMHost) SendAnswer(ctx context.Context, chatID, requestID, text, class string) error {
	return h.s.appCall(ctx, AppChannels, ChannelsSend, larkxdm.SendPayload(chatID, requestID, text, class), nil)
}
func (h larkxDMHost) caller() *outsideCaller {
	key, kind := larkxdm.DecisionCaller()
	return &outsideCaller{key: key, kind: kind}
}
func (h larkxDMHost) RaiseDecision(ctx context.Context, req assistantwire.OutsideDecisionRequest) (string, error) {
	d, _, err := h.s.raiseOutsideDecision(ctx, h.caller(), req)
	if err != nil {
		return "", err
	}
	return d.ID, nil
}
func (h larkxDMHost) WithdrawDecision(ctx context.Context, id string) error {
	_, err := h.s.withdrawOutsideDecision(ctx, h.caller(), id)
	return err
}

func (h larkxDMHost) ReviewModel(ctx context.Context, system, question, answer string) (string, string, error) {
	return larkxdm.RunReviewModel(question, answer, func(u string, out any) error {
		return h.s.models().PurposeModel("inbox.triage").JSONMaxNoThinking(ctx, system, u, 300, out)
	})
}

// StopGuestSession stops a revoked research guest; a retired/missing session is success, a transport failure is retried.
func (h larkxDMHost) StopGuestSession(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" {
		return true
	}
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := h.s.call(stopCtx, machine, deviceSessionStop, map[string]any{"session_id": session}, nil)
	if larkxdm.StopOutcome(err, retirementPaneMissing(err)) {
		return true
	}
	h.s.logf("larkx dm: stop revoked guest %s on %s failed (revision checks still fail closed): %v", session, machine, err)
	return false
}

var (
	_ larkxdm.Host          = larkxDMHost{}
	_ larkxdm.WorkspaceHost = larkxDMHost{}
)
