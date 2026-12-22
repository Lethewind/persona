package a2ahop

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// These thin methods let the moved delivery/wake/inturn bodies keep their
// original lowercase call shape while every capability crosses the Deps port.

func (s *Engine) settings(ctx context.Context) SettingsView { return s.d.Settings(ctx) }

func (s *Engine) trackPolicy(ctx context.Context, space string) TrackPolicyView {
	return s.d.TrackPolicy(ctx, space)
}

func (s *Engine) spaceTrack(ctx context.Context, slug string) (TrackInfo, bool) {
	return s.d.SpaceTrack(ctx, slug)
}

type computerState struct{ state string }

func (s *Engine) computerState(machine string) computerState {
	return computerState{state: s.d.ComputerState(machine).State}
}

type sessionPresence struct{ absent bool }

func (s *Engine) probeUnlistedSession(ctx context.Context, machine, id string, matchPrefix bool) sessionPresence {
	return sessionPresence{absent: s.d.ProbeUnlistedSession(ctx, machine, id, matchPrefix).Absent}
}

func (s *Engine) models() *models.Component { return s.d.Models() }

func (s *Engine) store() platform.Store { return s.d.Store() }

func (s *Engine) lang(ctx context.Context) i18n.Lang { return s.d.Lang(ctx) }

func (s *Engine) hello(ctx context.Context) assistantwire.Hello { return s.d.Hello(ctx) }

func (s *Engine) call(ctx context.Context, device, method string, params, out any) error {
	return s.d.Call(ctx, device, method, params, out)
}

func (s *Engine) logf(format string, args ...any) { s.d.Logf(format, args...) }

func (s *Engine) publish(ctx context.Context) { s.d.Publish(ctx) }

func (s *Engine) runCtx() context.Context { return s.d.RunCtx() }

func (s *Engine) nodeSession(machine, id string) (proto.Session, bool) {
	return s.d.NodeSession(machine, id)
}

func (s *Engine) session(ctx context.Context, machine, id string) (proto.Session, bool) {
	return s.d.Session(ctx, machine, id)
}

func (s *Engine) sessions(ctx context.Context, machine string) ([]proto.Session, error) {
	return s.d.Sessions(ctx, machine)
}

func (s *Engine) machineByName(ctx context.Context, id string) (Device, bool) {
	return s.d.MachineByName(ctx, id)
}

func (s *Engine) machineKnown(ctx context.Context, machine string) bool {
	return s.d.MachineKnown(ctx, machine)
}

func (s *Engine) logicalExecutionMachine(ctx context.Context, machine, session string) string {
	return s.d.LogicalExecutionMachine(ctx, machine, session)
}

func (s *Engine) fleetOn() bool { return s.d.FleetOn() }

func (s *Engine) sessionNow(ctx context.Context, machine, session string) (proto.Session, bool, error) {
	return s.d.SessionNow(ctx, machine, session)
}

func (s *Engine) logicalPickConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	return s.d.LogicalPickConversation(ctx, machine, session)
}

func (s *Engine) physicalDevices() any { return s.d.PhysicalDevices() }

func (s *Engine) guestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	return s.d.GuestOf(ctx, machine, session)
}

func (s *Engine) selfSpace(ctx context.Context, self string) (string, bool) {
	return s.d.SelfSpace(ctx, self)
}

func (s *Engine) nodeExecutable(ctx context.Context, machine string) string {
	return s.d.NodeExecutable(ctx, machine)
}

func (s *Engine) isA2ASubagent(ctx context.Context, ref Ref) bool {
	return s.d.IsA2ASubagent(ctx, ref)
}

func (s *Engine) archivedRow(ctx context.Context, machine, sid string) (proto.Session, bool, error) {
	return s.d.ArchivedRow(ctx, machine, sid)
}

func (s *Engine) deletedConversation(ctx context.Context, machine, id string) (DeletedConvView, bool, error) {
	return s.d.DeletedConversation(ctx, machine, id)
}

func (s *Engine) conversationAvailable(ctx context.Context, machine, id string) error {
	return s.d.ConversationAvailable(ctx, machine, id)
}

func (s *Engine) hiddenByDirectory(machine string, sess proto.Session) bool {
	return s.d.HiddenByDirectory(machine, sess)
}

func (s *Engine) isArchived(id string) bool { return s.d.IsArchived(id) }

func (s *Engine) isBackground(ctx context.Context, id string) bool {
	return s.d.IsBackground(ctx, id)
}

func (s *Engine) conversationModelPurpose(ctx context.Context, machine, sid string) string {
	return s.d.ConversationModelPurpose(ctx, machine, sid)
}

func (s *Engine) pendingInteractionsForSession(machine, session string) []proto.Interaction {
	return s.d.PendingInteractionsForSession(machine, session)
}

func (s *Engine) machinePending(ctx context.Context, machine string) bool {
	return s.d.MachinePending(ctx, machine)
}

func (s *Engine) justMeNow(machine, session string) bool {
	return s.d.JustMeNow(machine, session)
}

func (s *Engine) isAssistantRow(c proto.Session) bool { return s.d.IsAssistantRow(c) }

func (s *Engine) isAside(ctx context.Context, id string) bool { return s.d.IsAside(ctx, id) }

func (s *Engine) outwardReader(ctx context.Context, machine, session string) bool {
	return s.d.OutwardReader(ctx, machine, session)
}

func (s *Engine) assistantCaller(ctx context.Context, machine, session string) bool {
	return s.d.AssistantCaller(ctx, machine, session)
}

func (s *Engine) listedAssistant(machine, session string) bool {
	return s.d.ListedAssistant(machine, session)
}

func (s *Engine) isShadowedAssistant(ctx context.Context, machine, sid string) bool {
	return s.d.IsShadowedAssistant(ctx, machine, sid)
}

func (s *Engine) sessionSpacePolicyBlocked(ctx context.Context, hintMachine, sid string) bool {
	return s.d.SessionSpacePolicyBlocked(ctx, hintMachine, sid)
}

func (s *Engine) assistantConversation(ctx context.Context, id string) (proto.Session, error) {
	return s.d.AssistantConversation(ctx, id)
}

func (s *Engine) quoteWords(ctx context.Context, quote any) any {
	return s.d.QuoteWords(ctx, quote)
}

func (s *Engine) relayText(m relayMsg, words any) string {
	return s.d.RelayText(m, words)
}

func (s *Engine) cardShownInTurnWithPrev(to, id string, at time.Time, forWake bool) (time.Time, time.Time, bool) {
	return s.d.CardShownInTurnWithPrev(to, id, at, forWake)
}

func (s *Engine) commitCardShownInTurnWake(to, id string, at time.Time) {
	s.d.CommitCardShownInTurnWake(to, id, at)
}

func (s *Engine) undoCardShownInTurn(to, id string, at, prevSince, prevInTurn time.Time) bool {
	return s.d.UndoCardShownInTurn(to, id, at, prevSince, prevInTurn)
}

func (s *Engine) relayCanExpandEvent(ctx context.Context, machine, session string) bool {
	return s.d.RelayCanExpandEvent(ctx, machine, session)
}

func (s *Engine) budgetSystemEvent(ctx context.Context, machine, session string, e systemEvent) (string, error) {
	return s.d.BudgetSystemEvent(ctx, machine, session, SystemEventView{
		Budget: e.budget, Key: e.key, Title: e.title, Source: e.source, Status: e.status,
		Link: e.link, Payload: e.payload, Excerpt: e.excerpt, ExcerptBytes: e.excerptBytes,
	})
}

func (s *Engine) adoptedTaskEntry(ctx context.Context, machine string, c proto.Session) prompts.TaskHandoff {
	return s.d.AdoptedTaskEntry(ctx, machine, c)
}

func (s *Engine) startResolved(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, custody launchCustodyMeta) (proto.Session, error) {
	return s.d.StartResolved(ctx, r, params, CustodyMeta(custody))
}

func (s *Engine) prepareSpace(ctx context.Context, machine, space string) (string, error) {
	return s.d.PrepareSpace(ctx, machine, space)
}

func (s *Engine) agentWorkdirBlocked(ctx context.Context, m Device, cwd string) bool {
	return s.d.AgentWorkdirBlocked(ctx, m, cwd)
}

func (s *Engine) callerCwd(ctx context.Context, machine, session string) string {
	return s.d.CallerCwd(ctx, machine, session)
}

func (s *Engine) callerCapabilityCeiling(ctx context.Context, machine, sessionID string, assistantEntry ...bool) (string, string) {
	return s.d.CallerCapabilityCeiling(ctx, machine, sessionID, assistantEntry...)
}

func (s *Engine) checkDispatchCapacity(ctx context.Context, from Ref, now time.Time, surface string) error {
	return s.d.CheckDispatchCapacity(ctx, from, now, surface)
}

func (s *Engine) publishSessions(machine string) { s.d.PublishSessions(machine) }

func (s *Engine) putConversationCategories(ctx context.Context, machine, sid string, params map[string]any) {
	s.d.PutConversationCategories(ctx, machine, sid, params)
}

func (s *Engine) dismissAgentSendReplyTarget(self string, ref SessionRef, at time.Time) {
	s.d.DismissAgentSendReplyTarget(self, ref, at)
}

func (s *Engine) notifyMCPChanges() { s.d.NotifyMCPChanges() }

func (s *Engine) credentialRevoked(ctx context.Context, id string) (bool, error) {
	return s.d.CredentialRevoked(ctx, id)
}

func (s *Engine) managerID() string { return s.d.ManagerID() }

func (s *Engine) recordA2ASubagent(t *Task) { s.d.RecordA2ASubagent(t) }

func (s *Engine) forgetA2ASubagent(taskID string) { s.d.ForgetA2ASubagent(taskID) }

func (s *Engine) a2aCanSendMessage(ctx context.Context, from, to Ref, text string) error {
	return s.d.A2ACanSendMessage(ctx, from, to, text)
}

func (s *Engine) startResultUnknown(err error) bool { return s.d.StartResultUnknown(err) }

func (s *Engine) sendUnknown(err error) bool { return s.d.SendUnknown(err) }

func (s *Engine) agentStartListTimeout() time.Duration { return s.d.AgentStartListTimeout() }

func (s *Engine) workdirCatalog(ctx context.Context, dev Device) spaceprofileadapt.Catalog {
	return s.d.WorkdirCatalog(ctx, dev)
}

// Relay queue/book wrappers map the engine's Conv projection to the root port.

func (s *Engine) takeQueued(conversation string, durable, reserve bool, drop func(relayMsg) bool) []relayMsg {
	return s.d.TakeQueued(conversation, durable, reserve, func(c Conv) bool { return drop(c) })
}

func (s *Engine) restoreQueued(conversation string, msgs []relayMsg) bool {
	return s.d.RestoreQueued(conversation, msgs)
}

func (s *Engine) queuedFor(id string) int { return s.d.QueuedFor(id) }

func (s *Engine) relayDelivered(ctx context.Context, to string, m relayMsg) {
	s.d.RelayDelivered(ctx, to, m)
}

func (s *Engine) queueFind(id string, pred func(relayMsg) bool) (relayMsg, bool) {
	return s.d.QueueFind(id, func(c Conv) bool { return pred(c) })
}
