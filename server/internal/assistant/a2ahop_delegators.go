package assistant

// Service-facing delegators for the stateful A2A engine in internal/assistant/a2ahop.
// Each preserves the historical root method signature and forwards to the
// engine's exported method, so staying adapters and tests keep their call sites.

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) a2aConfig(ctx context.Context) assistantwire.A2AConfig {
	return s.a2aHop.A2AConfig(ctx)
}
func (s *Service) a2aStore() (a2aStore, error) { return s.a2aHop.A2AStore() }
func (s *Service) a2aMachineAllowed(ctx context.Context, cfg assistantwire.A2AConfig, machine string) bool {
	return s.a2aHop.A2AMachineAllowed(ctx, cfg, machine)
}
func (s *Service) dispatchRetry(ctx context.Context, from a2aRef, messageID string) bool {
	return s.a2aHop.DispatchRetry(ctx, from, messageID)
}
func (s *Service) a2aAllowed(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef) bool {
	return s.a2aHop.A2AAllowed(ctx, cfg, ref)
}
func (s *Service) a2aEndpointAllowed(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef, allowSubagent bool) bool {
	return s.a2aHop.A2AEndpointAllowed(ctx, cfg, ref, allowSubagent)
}
func (s *Service) a2aTaskEndpointAllowed(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef, t *a2aTask) bool {
	return s.a2aHop.A2ATaskEndpointAllowed(ctx, cfg, ref, t)
}
func (s *Service) a2aToolAllowed(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef) bool {
	return s.a2aHop.A2AToolAllowed(ctx, cfg, ref)
}
func (s *Service) a2aSessionRow(ctx context.Context, ref a2aRef) (proto.Session, bool) {
	return s.a2aHop.A2ASessionRow(ctx, ref)
}
func (s *Service) a2aDecorated(row proto.Session) proto.Session { return s.a2aHop.A2ADecorated(row) }
func (s *Service) a2aSpaceOf(ctx context.Context, ref a2aRef) string {
	return s.a2aHop.A2ASpaceOf(ctx, ref)
}
func (s *Service) a2aTargetHiddenByPrivacy(ctx context.Context, from a2aRef, to a2aRef) bool {
	return s.a2aHop.A2ATargetHiddenByPrivacy(ctx, from, to)
}
func (s *Service) a2aSession(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef) (proto.Session, error) {
	return s.a2aHop.A2ASession(ctx, cfg, ref)
}
func (s *Service) a2aSessionsOn(ctx context.Context, machine string) []proto.Session {
	return s.a2aHop.A2ASessionsOn(ctx, machine)
}
func (s *Service) a2aSave(ctx context.Context, st a2aStore, t *a2aTask) error {
	return s.a2aHop.A2ASave(ctx, st, t)
}
func (s *Service) a2aValidateSendOpts(ctx context.Context, c a2aCaller, opts a2aSendOpts) (a2aSendOpts, error) {
	return s.a2aHop.A2AValidateSendOpts(ctx, c, opts)
}
func (s *Service) ensureSpaceWorkdir(ctx context.Context, dev Device, space string, cwd string) error {
	return s.a2aHop.EnsureSpaceWorkdir(ctx, dev, space, cwd)
}
func (s *Service) a2aStart(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, to a2aRef, id string, contextID string, text string, wake bool, launch *a2aLaunch, sendOpts ...a2aSendOpts) (*a2aTask, error) {
	return s.a2aHop.A2AStart(ctx, st, cfg, c, to, id, contextID, text, wake, launch, sendOpts...)
}
func (s *Service) a2aLaunchPermissionMode(ctx context.Context, caller a2aRef, requested string) (string, error) {
	return s.a2aHop.A2ALaunchPermissionMode(ctx, caller, requested)
}
func (s *Service) a2aGet(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, id string) (*a2aTask, error) {
	return s.a2aHop.A2AGet(ctx, st, cfg, c, id)
}
func (s *Service) a2aTaskVisible(ctx context.Context, cfg assistantwire.A2AConfig, c a2aCaller, t *a2aTask) bool {
	return s.a2aHop.A2ATaskVisible(ctx, cfg, c, t)
}
func (s *Service) a2aMutate(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, id string, change func(*a2aTask) (bool, error)) (*a2aTask, error) {
	return s.a2aHop.A2AMutate(ctx, st, cfg, c, id, change)
}
func (s *Service) a2aContinueWithPlan(ctx context.Context, t *a2aTask, id string, text string) (bool, error) {
	return s.a2aHop.A2AContinueWithPlan(ctx, t, id, text)
}
func (s *Service) DispatchCollabTurn(ctx context.Context, req collabwire.TurnDispatchRequest, live func(context.Context) error) (collabwire.TurnDispatchOutput, error) {
	return s.a2aHop.DispatchCollabTurn(ctx, req, live)
}
func (s *Service) a2aLoop(ctx context.Context) { s.a2aHop.A2ALoop(ctx) }
func (s *Service) a2aSignal()                  { s.a2aHop.A2ASignal() }
func (s *Service) a2aRecipientIdle(ctx context.Context, ref a2aRef) {
	s.a2aHop.A2ARecipientIdle(ctx, ref)
}
func (s *Service) a2aProcess(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, t *a2aTask) error {
	return s.a2aHop.A2AProcess(ctx, st, cfg, t)
}
func (s *Service) a2aDeliver(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, t *a2aTask, i int, to a2aRef, from a2aRef) (bool, error) {
	return s.a2aHop.A2ADeliver(ctx, st, cfg, t, i, to, from)
}
func (s *Service) budgetA2AReceipt(ctx context.Context, t *a2aTask, e *a2aEvent, to a2aRef, from a2aRef) (string, error) {
	return s.a2aHop.BudgetA2AReceipt(ctx, t, e, to, from)
}
func (s *Service) a2aLaunchExecutable(ctx context.Context, dev Device, params map[string]any) string {
	return s.a2aHop.A2ALaunchExecutable(ctx, dev, params)
}
func (s *Service) a2aLaunch(ctx context.Context, st a2aStore, t *a2aTask) error {
	return s.a2aHop.A2ALaunch(ctx, st, t)
}
func (s *Service) a2aLaunched(ctx context.Context, st a2aStore, t *a2aTask, session proto.Session, failed bool, why string) error {
	return s.a2aHop.A2ALaunched(ctx, st, t, session, failed, why)
}
func (s *Service) a2aReceipt(ctx context.Context, st a2aStore, id string, seq int, receipt string, reasons ...string) error {
	return s.a2aHop.A2AReceipt(ctx, st, id, seq, receipt, reasons...)
}
func (s *Service) a2aTargetMachineOffline(ctx context.Context, to a2aRef) bool {
	return s.a2aHop.A2ATargetMachineOffline(ctx, to)
}
func (s *Service) a2aPlanDelivery(ctx context.Context, t *a2aTask, sess proto.Session, now time.Time) (string, bool, error) {
	return s.a2aHop.A2APlanDelivery(ctx, t, sess, now)
}
func (s *Service) a2aOwnerTurnActive(sessionID string, now time.Time) bool {
	return s.a2aHop.A2AOwnerTurnActive(sessionID, now)
}
func (s *Service) a2aCheckHop(ctx context.Context, from a2aRef, to a2aRef) (int, bool, error) {
	return s.a2aHop.A2ACheckHop(ctx, from, to)
}
func (s *Service) a2aAssistantWakeModel(ctx context.Context, machine string, sid string, params map[string]any) error {
	return s.a2aHop.A2AAssistantWakeModel(ctx, machine, sid, params)
}
func (s *Service) a2aHoldInTurn(ctx context.Context, t *a2aTask, i int, to a2aRef, from a2aRef, sess proto.Session) {
	s.a2aHop.A2AHoldInTurn(ctx, t, i, to, from, sess)
}
func (s *Service) signalInTurn(ctx context.Context, machine string, id string) {
	s.a2aHop.SignalInTurn(ctx, machine, id)
}
func (s *Service) pullInTurn(ctx context.Context, machine string, q assistantwire.InTurnQuery) (assistantwire.InTurnReply, error) {
	return s.a2aHop.PullInTurn(ctx, machine, q)
}
func (s *Service) a2aAttachInTurn(ctx context.Context, session string, res proto.ToolResult, machine ...string) proto.ToolResult {
	return s.a2aHop.A2AAttachInTurn(ctx, session, res, machine...)
}
func (s *Service) inTurnBlock(ctx context.Context, session string, includeConv bool, maxBytes int) string {
	return s.a2aHop.InTurnBlock(ctx, session, includeConv, maxBytes)
}
func (s *Service) takeInTurnForWake(ctx context.Context, st a2aStore, session string) (string, wakeInTurnClaim) {
	return s.a2aHop.TakeInTurnForWake(ctx, st, session)
}
