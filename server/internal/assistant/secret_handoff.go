package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/secrets"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The hand-off of secret values to one Agent run (docs/extensions/secret-providers.md "The hand-off to one Agent run",
// #3962): agent_start's secret_env names environment variables and the references their values come from.
//
//   - Before anything is asked (handoffPrepare): the names and references are checked, the hub must say it holds every
//     answer to the card (Hello.SecretHandoffGate), the computer must be one this manager connects whose node announced
//     secret_env, the launcher must be Claude Code's (a Claude-type managed launcher, plain claude, or a launcher
//     script or shell function or alias the computer lists: handoffLauncher), and each reference's provider must be
//     installed and on. Any of these failing is the tool's error: no card, no start.
//   - The card (handoffApprove): a permission card under the reserved tool name proto.SecretHandoffTool, naming each
//     item as its provider describes it, the variable, the Agent and the computer, never a reference or a value. Only
//     an approval the hub relayed with the device it vouched for counts (resolveApproved); a channel, the assistant, a
//     remembered answer or an older hub can only say no. "Always" keeps an Always rule per reference × launcher ×
//     computer (extmgr secret_handoff_rules.go), and a later hand-off they all cover asks nothing.
//   - After the approval (handoffResolve, handoffValues.stage): the values are resolved (purpose agent_run, approved by
//     the device or "rule") and checked before the start's to-do is made, so one that fails leaves nothing behind
//     (#30248); right before the start they are sealed to a one-time key of the node and staged there over the
//     manager's own connection (secret.stage), and the start carries the ticket alone. They are never in the model's
//     context, the tool's answer, a log or an error, and the manager's copies are zeroed once the start is sent.

// handoffSecrets is what a hand-off asks of the provider extensions (extmgr.Manager).
type handoffSecrets interface {
	SecretProviderOf(reference string) (extension.SecretProvider, bool)
	DescribeSecret(ctx context.Context, reference string) (extmgr.SecretDescription, error)
	ResolveSecret(ctx context.Context, reference string, purpose wire.SecretPurpose, approvedBy string) (string, error)
	HandoffRuleCovers(ctx context.Context, reference, launcher, machine string) bool
	FillRuleCovers(ctx context.Context, item, site, machine string) bool // internal/assistant/secretfill
	AddHandoffRules(ctx context.Context, rules []extmgr.HandoffRule) error
}

var _ handoffSecrets = (*extmgr.Manager)(nil)

// nodeAnnouncer is the devices' word on what a computer's node announced (devices.Devices).
type nodeAnnouncer interface {
	NodeAnnounced(id, capability string) bool
}

// errHandoffElsewhere: an approval of a hand-off card that did not come from a device the hub vouched for.
var errHandoffElsewhere = i18n.Err("hub-secret_handoff.approve_elsewhere")

// handoffCardWait is how long a hand-off card waits for its answer.
var handoffCardWait = 10 * time.Minute

// handoffVar is one variable to hand over.
type handoffVar struct {
	Name, Reference string
	Provider        extension.SecretProvider
	Title           string // the item as its provider describes it; "" when it could not say
}

// secretHandoff is one Agent start's hand-off, checked and ready to ask.
type secretHandoff struct {
	machine, machineName string
	launcher             string
	// launcherKind and launcherShown are what the card names the start by (handoffLauncher).
	launcherKind  proto.HandoffLauncherKind
	launcherShown string
	vars          []handoffVar
}

func (s *Service) handoffSecrets() handoffSecrets {
	if h, ok := s.refs.(handoffSecrets); ok {
		return h
	}
	return nil
}

// handoffPrepare checks a start's secret_env before anything is asked: env (variable → reference) to launcher on
// machine, as the start's params have them once its model and computer are settled.
func (s *Service) handoffPrepare(ctx context.Context, machine, machineName string, params map[string]any, env map[string]string) (*secretHandoff, error) {
	names, refs, err := sharedelegation.ParseSecretEnvVars(env, func(ref string) bool {
		_, ok := extension.ReferenceScheme(ref)
		return ok
	})
	if err != nil {
		return nil, err
	}
	h := &secretHandoff{machine: machine, machineName: machineName, vars: make([]handoffVar, len(names))}
	for i := range names {
		h.vars[i] = handoffVar{Name: names[i], Reference: refs[i]}
	}
	if !s.hello(ctx).SecretHandoffGate {
		return nil, errors.New("the hub is older than secret hand-offs (it does not check who approves them): update the hub first")
	}
	nodes, _ := s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	if s.devs == nil || !s.devs.Has(machine) || nodes == nil {
		return nil, fmt.Errorf("%s is not connected by this manager: secrets can be handed only to an Agent on one of its own computers", machineName)
	}
	if !nodes.NodeAnnounced(machine, nodeproto.SecretEnv) {
		return nil, s.secretNodeMissing(ctx, machine, nodes, "handed to an Agent")
	}
	launcher, _ := params["launcher"].(string)
	launcher = s.models().StartLauncher(ctx, launcher)
	kind, shown, err := s.handoffLauncher(ctx, machine, machineName, launcher, nodes)
	if err != nil {
		return nil, err
	}
	h.launcher, h.launcherKind, h.launcherShown = launcher, kind, shown
	hs := s.handoffSecrets()
	if hs == nil {
		return nil, errors.New("this manager has no secret providers")
	}
	for i := range h.vars {
		v := &h.vars[i]
		prov, ok := hs.SecretProviderOf(v.Reference)
		if !ok {
			scheme, _ := extension.ReferenceScheme(v.Reference)
			return nil, fmt.Errorf("secret_env %s: no secret provider for %s:// is installed and on", v.Name, scheme)
		}
		v.Provider = prov
		if d, err := hs.DescribeSecret(ctx, v.Reference); err == nil {
			// Words only: a provider that names nothing gets the reference itself as its title, which the card never shows.
			v.Title = clip(oneLine(strings.TrimSpace(strings.Join(handoffWords(d.Title, d.Detail), " › "))), 120)
			if strings.Contains(v.Title, "://") || strings.Contains(v.Title, v.Reference) {
				v.Title = ""
			}
		}
	}
	return h, nil
}

// handoffLauncher is what a hand-off's Agent starts through on machine, as its card names it: a Claude provider Persona
// manages, plain claude, or a Claude Code launcher the computer lists as a script on its PATH or a function or alias
// of its login shell (owner decision 2026-12-02, #20563: any launcher script, and shell functions and aliases; the
// card shows which, as information, not a restriction). The last three only to a node that takes them
// (nodeproto.SecretEnvLaunchers); another agent's launcher, a runtime's or one the computer does not list, never.
func (s *Service) handoffLauncher(ctx context.Context, machine, machineName, launcher string, nodes nodeAnnouncer) (proto.HandoffLauncherKind, string, error) {
	refuse := fmt.Errorf("secrets can be handed only to Claude Code started by a provider Persona manages, plain claude, "+
		"a launcher script or a function or alias of the computer's shell, not %q", launcher)
	if l, managed := s.models().ManagedNamed(ctx, launcher); managed {
		if l.AgentType() != "claude" {
			return "", "", refuse
		}
		return proto.HandoffLauncherProvider, launcher, nil
	}
	if launcher == "claude" {
		return proto.HandoffLauncherClaude, launcher, nil
	}
	list, err := s.models().MachineLaunchers(ctx, machine)
	if err != nil {
		return "", "", fmt.Errorf("%v (the launchers of %s could not be read: %v)", refuse, machineName, err)
	}
	i := slices.IndexFunc(list, func(l proto.Launcher) bool { return l.Name == launcher })
	if i < 0 || list[i].Agent != "" || list[i].External != nil {
		return "", "", refuse
	}
	kind, shown, ok := sharedelegation.ClassifyMachineLauncher(list[i])
	if !ok {
		return "", "", refuse
	}
	if !nodes.NodeAnnounced(machine, nodeproto.SecretEnvLaunchers) {
		return "", "", fmt.Errorf("%s's Persona Link is older than secrets for launcher scripts and shell launchers: update it there, "+
			"or start with a provider Persona manages or plain claude", machineName)
	}
	return kind, shown, nil
}

// handoffApprove has the hand-off approved: by Always rules that cover every variable, else on its card. approvedBy is
// "rule" or "device:<id>"; "" when it was not approved, with the tool's answer saying why.
func (s *Service) handoffApprove(ctx context.Context, convMachine, self string, h *secretHandoff, agent, cwd, prompt string) (approvedBy, answer string, err error) {
	hs := s.handoffSecrets()
	covered := s.handoffUserTurn(ctx, convMachine, self) // rules only for what the user asked themselves
	for _, v := range h.vars {
		if !covered {
			break
		}
		if !hs.HandoffRuleCovers(ctx, v.Reference, h.launcher, h.machine) {
			covered = false
			break
		}
	}
	if covered {
		return "rule", "", nil
	}
	l := s.lang(ctx)
	input := proto.SecretHandoffInput{}
	var names []string
	for _, v := range h.vars {
		input.Variables = append(input.Variables, proto.SecretHandoffVariable{Name: v.Name, Provider: v.Provider.Extension,
			ProviderName: v.Provider.Name, Title: v.Title})
		names = append(names, v.Name)
	}
	// Where it runs and what it is asked, for the card itself: never in the summary, which is also the push's text.
	input.Agent, input.MachineName, input.Cwd, input.Prompt = agent, h.machineName, cwd, clip(oneLine(prompt), 200)
	input.Launcher, input.LauncherKind = h.launcherShown, h.launcherKind
	summary := sharedelegation.HandoffSummary(l, len(names), agent, h.machineName)
	if starts := sharedelegation.HandoffStarts(l, h.launcherKind, h.launcherShown); starts != "" {
		sep := ""
		if l == i18n.En {
			sep = " "
		}
		summary += sep + starts
	}
	raw, _ := json.Marshal(input)
	now := time.Now().UTC()
	expires := now.Add(ownerCardMaxWait)
	ix := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: convMachine, SessionID: self, SessionTitle: "Persona",
		Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool, ToolInput: raw, ToolTitle: i18n.T(l, "assistant-secret_handoff.title"),
		Summary:     summary,
		AlwaysLabel: i18n.T(l, "assistant-secret_handoff.always", i18n.Args{"launcher": h.launcher, "machine": h.machineName}),
		CreatedAt:   now, ExpiresAt: expires, SeenTTLSeconds: secondsCeil(handoffCardWait)}
	r, err := s.ask(withCard(ctx, cardSecretForm), ix)
	claim, vouched := s.takeHandoffClaim(ix.ID)
	push, pushed := s.takeHandoffPush(ix.ID)
	if err != nil {
		return "", "", err
	}
	if !vouched {
		expired := r.Dismiss && (r.Outcome() == proto.OutcomeExpired || !time.Now().Before(expires.Add(-time.Second)))
		return "", sharedelegation.HandoffUnapprovedAnswer(names, expired, proto.SecretHandoffApproves(r), time.Since(now), push.err, push.res.Held, push.res.Reason, push.res.Devices, pushed), nil
	}
	approvedBy = "device:" + claim.approver.DeviceID
	if claim.r.Always {
		rules := make([]extmgr.HandoffRule, 0, len(h.vars))
		for _, v := range h.vars {
			rules = append(rules, extmgr.HandoffRule{Reference: v.Reference, Launcher: h.launcher, Machine: h.machine,
				Provider: v.Provider.Extension, By: approvedBy, At: now})
		}
		if err := hs.AddHandoffRules(context.WithoutCancel(ctx), rules); err != nil {
			s.logf("assistant: hand-off card %s: its Always was not kept: %v", ix.ID, err)
		}
	}
	return approvedBy, "", nil
}

func (s *Service) handoffUserTurn(ctx context.Context, machine, self string) bool {
	if !s.userOpened(ctx, self) {
		return false
	}
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": self, "turns": 1, "lazy_images": true}, &res); err != nil {
		return false
	}
	return sharedelegation.IsHumanTurn(res.Items, func(id, words string, picture bool, line string) bool {
		return s.humanSent.has(self, id, words, picture, line)
	})
}

const handoffTurnMost = sharedelegation.HandoffTurnMost

type humanSends struct {
	mu         sync.Mutex
	m          map[string]map[string]humanSend
	share      sharedelegation.Book
	planGrants sharedelegation.PlanGrantBook
}

type humanSend struct {
	words      string
	at         time.Time
	line       string
	void       bool
	replyAsked bool
	replyOnly  bool
}

func withoutContext(text string) string       { return sharedelegation.WithoutContext(text) }
func handoffLine(id string) string            { return sharedelegation.HandoffLine(id) }
func humanWords(text string, most int) string { return sharedelegation.HumanWords(text, most) }

const (
	humanWordsMost = sharedelegation.HumanWordsMost
	humanSendsMost = sharedelegation.HumanSendsMost
	humanSendsKeep = sharedelegation.HumanSendsKeep
)

func (h *humanSends) noteShareTurn(session, id string, tok sharedelegation.TurnToken) {
	h.share.Set(session, id, tok)
}
func (h *humanSends) matchShareTurn(session, id, text string, picture bool, line string) (sharedelegation.TurnToken, bool) {
	if !h.has(session, id, text, picture, line) {
		return sharedelegation.TurnToken{}, false
	}
	return h.share.Get(session, id)
}
func (h *humanSends) matchFirstShareTurn(session, text, line string) (sharedelegation.TurnToken, bool) {
	if !h.hasFirst(session, text, line) {
		return sharedelegation.TurnToken{}, false
	}
	return h.share.Get(session, firstReplySendID)
}

type taskPlanShareOriginStore interface {
	PutTaskPlanShareOrigin(ctx context.Context, planID, issuer, ownerSubject string) error
}

type shareTurnHost struct{ s *Service }

func (h shareTurnHost) Unattended(ctx context.Context, machine, session string) bool {
	return h.s.isBackgroundRound(session) || h.s.schedule().IsUnattended(ctx, machine, session)
}
func (h shareTurnHost) UserOpened(ctx context.Context, session string) bool {
	return h.s.userOpened(ctx, session)
}
func (h shareTurnHost) FetchLastTurnItems(ctx context.Context, machine, session string) ([]proto.Item, error) {
	var res struct {
		Items []proto.Item `json:"items"`
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return res.Items, h.s.call(cctx, machine, DeviceSessionItems, map[string]any{"session_id": session, "turns": 1, "lazy_images": true}, &res)
}
func (h shareTurnHost) MatchHumanSend(session, id, text string, picture bool, line string) (sharedelegation.TurnToken, bool) {
	return h.s.humanSent.matchShareTurn(session, id, text, picture, line)
}
func (h shareTurnHost) MatchFirstHumanSend(session, text, line string) (sharedelegation.TurnToken, bool) {
	return h.s.humanSent.matchFirstShareTurn(session, text, line)
}
func (shareTurnHost) FirstReplySendID() string { return firstReplySendID }
func (s *Service) verifiedShareTurn(ctx context.Context, machine, session string) (sharedelegation.VerifiedTurn, bool) {
	return sharedelegation.VerifyTurn(ctx, shareTurnHost{s}, machine, session)
}
func (s *Service) bindConversationShareTurn(ctx context.Context, machine, session string) {
	if b, ok := s.hub.(sharedelegation.TurnBinder); ok {
		sharedelegation.BindConversationTurn(ctx, b, &s.humanSent.share, machine, session, firstReplySendID)
	}
}
func (s *Service) recordTaskPlanShareOrigin(ctx context.Context, planID, issuer, subject string) {
	if st, ok := s.store().(taskPlanShareOriginStore); ok && planID != "" && issuer != "" && subject != "" {
		_ = st.PutTaskPlanShareOrigin(ctx, planID, issuer, subject)
	}
}
func (s *Service) issuePlanShareGrants(ctx context.Context, p *TaskPlan, ownerClicked bool, excluded map[int]bool) {
	if !ownerClicked || p == nil || p.ID == "" || assistantwire.SharePlanStartProofOf(ctx) == "" {
		return
	}
	issuer, ok := s.hub.(sharedelegation.PlanGrantIssuer)
	origins, ok2 := s.store().(sharedelegation.PlanOriginReader)
	if !ok || !ok2 {
		return
	}
	var items []assistantwire.SharePlanStartItem
	for i, task := range p.Tasks {
		if !excluded[i] && !task.Skipped && task.TodoID != "" && task.Error == "" && task.Continues == "" && task.ReuseTodo == "" {
			items = append(items, assistantwire.SharePlanStartItem{TaskIndex: i, TodoID: wireids.TodoID(task.TodoID)})
		}
	}
	if reason := sharedelegation.IssuePlanGrants(ctx, issuer, origins, &s.humanSent.planGrants, p.ID, items); reason != "" {
		s.logf("plan %s: share direct grant skipped: %s", p.ID, reason)
	}
}

func (h *humanSends) note(session, id, text string)         { h.record(session, id, text, false) }
func (h *humanSends) noteForReply(session, id, text string) { h.record(session, id, text, true) }

func (h *humanSends) markReplyOnly(session, id string) {
	if session == "" || id == "" {
		return
	}
	h.share.Clear(session, id)
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := h.m[session]
	sent, ok := ids[id]
	if !ok || sent.void {
		return
	}
	sent.replyOnly = true
	ids[id] = sent
}

func (h *humanSends) record(session, id, text string, replyOnly bool) {
	if session == "" || id == "" {
		return
	}
	words := humanWords(withoutContext(text), humanWordsMost)
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := h.sessionLocked(session)
	if sent, ok := ids[id]; ok { // the same id again: the same message (the node sends it once), else nothing
		if sent.words != words {
			sent.void = true
		}
		sent.replyOnly = sent.replyOnly || replyOnly
		ids[id] = sent
		return
	}
	makeRoomLocked(ids, true)
	ids[id] = humanSend{words: words, at: time.Now(), replyOnly: replyOnly}
}

func (h *humanSends) voidSend(session, id string) {
	if session == "" || id == "" {
		return
	}
	h.share.Clear(session, id)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.m[session]) == 0 {
		return
	}
	ids := h.sessionLocked(session)
	sent, ok := ids[id]
	if !ok {
		if len(ids) == 0 || !makeRoomLocked(ids, false) {
			return
		}
		sent.at = time.Now()
	}
	sent.void = true
	ids[id] = sent
}

// sessionLocked is session's sends, the stale ones dropped; a conversation not known yet first drops the
// conversations all of whose sends are stale. h.mu held.
func (h *humanSends) sessionLocked(session string) map[string]humanSend {
	now := time.Now()
	if h.m == nil {
		h.m = map[string]map[string]humanSend{}
	}
	ids := h.m[session]
	if ids == nil {
		for k, other := range h.m {
			fresh := false
			for _, sent := range other {
				if now.Sub(sent.at) <= humanSendsKeep {
					fresh = true
					break
				}
			}
			if !fresh {
				delete(h.m, k)
			}
		}
		ids = map[string]humanSend{}
		h.m[session] = ids
	}
	for k, sent := range ids {
		if now.Sub(sent.at) > humanSendsKeep {
			delete(ids, k)
		}
	}
	return ids
}

// makeRoomLocked makes room for one more in ids, which holds at most humanSendsMost: the oldest void id goes first,
// then, when vouched ones may (vouched), the oldest of all; false when there is no room. h.mu held.
func makeRoomLocked(ids map[string]humanSend, vouched bool) bool {
	if len(ids) < humanSendsMost {
		return true
	}
	oldest, oldestAt := "", time.Time{}
	for _, voidOnly := range []bool{true, false} {
		if !voidOnly && !vouched {
			break
		}
		for k, sent := range ids {
			if voidOnly && !sent.void {
				continue
			}
			if oldest == "" || sent.at.Before(oldestAt) {
				oldest, oldestAt = k, sent.at
			}
		}
		if oldest != "" {
			delete(ids, oldest)
			return true
		}
	}
	return false
}

// has: id is a send the hub vouched for into session, text (the line the node tied to it) holds its words, and line is
// the transcript line it counts for: the first one it was read on (a picture of it, picture, is tied by the id alone,
// on the same line).
func (h *humanSends) has(session, id, text string, picture bool, line string) bool {
	if session == "" || id == "" || id == firstReplySendID {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	sent, ok := h.m[session][id]
	if !ok || sent.replyOnly || !sent.matches(text, picture, line) {
		return false
	}
	if sent.line == "" {
		sent.line = line
		h.m[session][id] = sent
	}
	return true
}

// hasFirst verifies the very first human message of a brand-new user-opened
// conversation (recorded by Start under firstReplySendID because the first
// transcript line has no client_msg_id; #5200). It succeeds only while no
// subsequent SendParams has been recorded for the session, so a later turn can
// never reuse the first message.
func (h *humanSends) hasFirst(session, text, line string) bool {
	if session == "" || line == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := h.m[session]
	if len(ids) != 1 {
		return false
	}
	sent, ok := ids[firstReplySendID]
	if !ok || sent.words == "" || !sent.matches(text, false, line) {
		return false
	}
	if sent.line == "" {
		sent.line = line
		ids[firstReplySendID] = sent
	}
	return true
}

func (sent humanSend) matches(text string, picture bool, line string) bool {
	return line != "" && !sent.void && time.Since(sent.at) <= humanSendsKeep &&
		(sent.line == "" || sent.line == line) &&
		(picture || strings.Contains(humanWords(withoutContext(text), 1<<20), sent.words))
}

// claimReply checks the input and records the attempt together, independently of other chats.
// The caller accepts an ID-less input only on the conversation's first transcript page.
func (h *humanSends) claimReply(session string, owner proto.Item) bool {
	id := owner.ClientMsgID
	if id == firstReplySendID {
		return false
	}
	if id == "" {
		id = firstReplySendID
	}
	line := handoffLine(owner.ID)
	h.mu.Lock()
	defer h.mu.Unlock()
	sent, ok := h.m[session][id]
	if !ok || sent.replyAsked || !sent.matches(owner.Text, false, line) {
		return false
	}
	sent.line, sent.replyAsked = line, true
	h.m[session][id] = sent
	return true
}

// userOpened: conversation id is one the user opened, as noted when it was started (never a backfill's guess), and no
// extension's token opened it.
func (s *Service) userOpened(ctx context.Context, id string) bool {
	o, _ := s.originOf(ctx, id)
	return o != nil && o.Origin == OriginUser && o.By == originByStart && o.Ext == ""
}

// handoffClaim is the approval that claimed a hand-off card, with the device the hub vouched for: the answer the
// card's tool goes by, whatever else reaches its question.
type handoffClaim struct {
	approver assistantwire.HandoffApprover
	r        proto.Resolution
	at       time.Time
}

// claimHandoffLocked records, under s.fleet.mu as hand-off card id is claimed with r, whether r is an approval from a
// device the hub vouched for. Claims left behind by a tool that stopped waiting go after an hour.
func (s *Service) claimHandoffLocked(id string, r proto.Resolution, approver *assistantwire.HandoffApprover) {
	if !approver.AllowsHandoff() || !proto.SecretHandoffApproves(r) || r.AnsweredBy != "" || r.Remembered {
		delete(s.fleet.handoffBy, id)
		return
	}
	now := time.Now()
	if s.fleet.handoffBy == nil {
		s.fleet.handoffBy = map[string]handoffClaim{}
	}
	for k, c := range s.fleet.handoffBy {
		if now.Sub(c.at) > time.Hour {
			delete(s.fleet.handoffBy, k)
		}
	}
	s.fleet.handoffBy[id] = handoffClaim{approver: *approver, r: r, at: now}
}

// takeHandoffClaim is the approval that claimed hand-off card id, and forgets it.
func (s *Service) takeHandoffClaim(id string) (handoffClaim, bool) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	c, ok := s.fleet.handoffBy[id]
	delete(s.fleet.handoffBy, id)
	return c, ok
}

// handoffPushOutcome is what the hub answered to a hand-off card's push (notify.request), kept until the hand-off
// ends so an expired card can say whether any device could have alerted the user.
type handoffPushOutcome struct {
	res NotifyResult
	err error
	at  time.Time
}

// noteHandoffPush records the hub's answer to hand-off card id's push. Answers left behind by a hand-off that never
// took its own go after an hour.
func (s *Service) noteHandoffPush(id string, res NotifyResult, err error) {
	if id == "" {
		return
	}
	now := time.Now()
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if s.fleet.handoffPush == nil {
		s.fleet.handoffPush = map[string]handoffPushOutcome{}
	}
	for k, o := range s.fleet.handoffPush {
		if now.Sub(o.at) > time.Hour {
			delete(s.fleet.handoffPush, k)
		}
	}
	s.fleet.handoffPush[id] = handoffPushOutcome{res: res, err: err, at: now}
}

// takeHandoffPush is the hub's answer to hand-off card id's push, and forgets it; false when none came.
func (s *Service) takeHandoffPush(id string) (handoffPushOutcome, bool) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	o, ok := s.fleet.handoffPush[id]
	delete(s.fleet.handoffPush, id)
	return o, ok
}

// handoffValues are a hand-off's resolved values, in memory until the start is sent: stage seals them for one start,
// wipe zeroes them.
type handoffValues struct {
	s       *Service
	machine string
	env     []proto.SecretEnvVar
}

// handoffResolve resolves and checks h's values, approved by approvedBy. A variable that fails stops the start: the
// answer (secrets.HandoffCheck) names each one with its cause in words and its code, and marks the others not_handed
// (nothing was handed over), never with a value.
func (s *Service) handoffResolve(ctx context.Context, h *secretHandoff, approvedBy string) (*handoffValues, string) {
	hs := s.handoffSecrets()
	out := &handoffValues{s: s, machine: h.machine}
	var check secrets.HandoffCheck
	for _, v := range h.vars {
		code := ""
		if p, ok := hs.SecretProviderOf(v.Reference); !ok || p.Extension != v.Provider.Extension {
			// The provider the card named was switched off or another claims the scheme now: not the one approved.
			code = "provider_changed"
		} else {
			val, err := hs.ResolveSecret(ctx, v.Reference, wire.SecretPurpose{Kind: "agent_run", ID: h.launcher, Machine: h.machine}, approvedBy)
			if code = secrets.HandoffValueCode(val, err); code == "" {
				out.env = append(out.env, proto.SecretEnvVar{Name: v.Name, Value: []byte(val)})
			}
		}
		check.Note(v.Name, code, v.Provider.Name)
	}
	if answer := check.Answer(); answer != "" {
		out.wipe()
		return nil, answer
	}
	return out, ""
}

// stage seals the values to a one-time key of the computer's node and stages them there, over the manager's own
// connection: the ticket a start carries.
func (v *handoffValues) stage(ctx context.Context) (string, error) {
	var key proto.SecretStageResult
	if err := v.s.nodeCall(ctx, v.machine, proto.MethodSecretStage, proto.SecretStageParams{Check: true}, &key); err != nil {
		return "", err
	}
	sealed, err := proto.SealSecretEnv(key.Key, key.KeyID, v.env)
	if err != nil {
		return "", err
	}
	var staged proto.SecretStageResult
	if err := v.s.nodeCall(ctx, v.machine, proto.MethodSecretStage, proto.SecretStageParams{KeyID: key.KeyID, Sealed: sealed}, &staged); err != nil {
		return "", err
	}
	if staged.Ticket == "" {
		return "", errors.New("the node gave no ticket")
	}
	return staged.Ticket, nil
}

// wipe zeroes the values.
func (v *handoffValues) wipe() {
	if v == nil {
		return
	}
	for i := range v.env {
		clear(v.env[i].Value)
	}
	v.env = nil
}

func (h *secretHandoff) granted(approvedBy string) string {
	names := make([]string, 0, len(h.vars))
	for _, v := range h.vars {
		names = append(names, v.Name)
	}
	return secrets.HandoffGranted(names, approvedBy)
}

func checkSecretEnvArg(args json.RawMessage) error { return sharedelegation.CheckSecretEnvArg(args) }
func refusedWith(err error, code string) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == code
}
func handoffWords(parts ...string) []string { return sharedelegation.HandoffWords(parts...) }
