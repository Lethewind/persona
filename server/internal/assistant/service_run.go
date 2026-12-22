package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxrun"
	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/spendcap"
)

// Run runs what the assistant does on its own until ctx ends: the scheduled tasks, closing finished tasks' agents, the
// knowledge base.
func (s *Service) Run(ctx context.Context) {
	stopTelemetry := s.fleet.telemetry.Start()
	defer stopTelemetry()
	runCtx := ctx
	s.running.Store(&runCtx)
	inboxReplayRestoredTaskEvents(s)
	armRestoredCardReminders(s)
	// Everything below is the assistant's own work, not a request: it borrows from the background pool, so a stuck
	// loop cannot take the connections requests need (#18578). s.running stays unmarked for the work requests start.
	ctx = db.Background(ctx)
	migration, cancelMigration := context.WithTimeout(ctx, 30*time.Second)
	s.migrateSupervisors(migration)
	cancelMigration()
	s.retireModelLedPolicy(ctx) // before any loop reads the tier (orchestration_policy.go)
	recovered := make(chan struct{})
	defer s.moduleRuntime.StartJobs(ctx, recovered, s.remindLoop)()
	go s.a2aLoop(ctx)
	go s.externalInboxLoop(ctx)
	go s.resourceLoop(ctx)
	go s.transcriptionReadyLoop(ctx)
	go s.healthReminders(ctx)
	go s.captureLoop(ctx) // optional captures module sort loop; absent without it
	recoverCtx, cancel := context.WithTimeout(ctx, taskFailTimeout)
	if err := s.recoverTaskStarts(recoverCtx, s.tasks.recoverBefore); err != nil {
		s.logf("recover interrupted task starts: %v", err)
	}
	s.recoverSendsOut(recoverCtx) // sends of more for accepted tasks the manager before this one left out (tasks_sends_out.go)
	s.recoverManagerApprovalJournals()
	s.recoverIdleArchiveAudit(recoverCtx)
	s.recoverHeldTodoWork(recoverCtx)
	cancel()
	unsubSendFacts := s.approvalDurable().SubscribeSendFacts(s.handleSettledSendFact)
	defer unsubSendFacts()
	s.fleet.mcpOps.Start(ctx, mcpdedup.StoreOf(s.store()), s.logf)
	s.main.startOps.Start(ctx, startops.StoreOf(s.store()), s.logf)
	if !s.schedule().RestoreDelayedWaits(ctx) {
		go s.schedule().DelayedWaitsRecoveryLoop(ctx) // usage-limit retries, pending dispatches and task receipt rechecks left by the previous manager
	}
	go s.failedStartBatchRecoveryLoop(ctx) // deferred leader failures, including when every failed to-do is closed
	go s.taskCloseLoop(ctx)                // the agents of finished tasks (tasks_close.go)
	go s.projectReviewLoop(ctx)            // owner input and task events to the configured review session (project_review.go)
	go s.runSuperviseLoop(ctx)             // immediate startup sweep, then periodic superviseLoop (supervise_signals.go)
	go s.autopullIdleDirectionsLoop(ctx)   // opt-in idle direction autopull under autonomous (orchestration_autopull.go)
	go s.runWorkLoop(ctx)                  // immediate startup sweep, then periodic workLoop (agents_work_tick.go)
	go s.clubAgentRunLoop(ctx)             // personal Agent runs followed on to-dos (club_agent_runs.go)
	go s.replyLoop(ctx)                    // questions the user looked at and left unanswered (agents_reply.go)
	go s.turnResumeComponent().Loop(ctx)   // owner turns killed with the previous manager/node (turnresume)
	go s.nudgeLoop(ctx)                    // the Lark bot's cards left unanswered (the lark module's nudge.go)
	go s.sourceReportLoop(ctx)             // the reports back to where a todo was asked (todo_source.go)
	close(recovered)                       // the Core reminder loop can now start
	go s.urgentcall().Loop(ctx)            // urgent calls' retries and reminders (urgentcall/urgent_call_loop.go)
	go s.attentionLoop(ctx)                // the attention mode's end (attention.go)
	go s.channelLoop(ctx)                  // the channels' runs that lost their watcher (channels.go)
	go s.memoryDreamLoop(ctx)              // consolidating assistant memory, off by default
	go s.mainAutoRotateLoop(ctx)           // archiving idle main chats with a summary handoff, off by default
	go s.autoFreshSegmentLoop(ctx)         // opt-in idle fresh_segment rotation keeping logical IDs, off by default
	go s.memoryMergeLoop(ctx)              // telling the user what the node merged into the one memory (memory_merge.go)
	go s.viewsComp().ViewActionLoop(ctx)   // durable card reply outbox
	go s.viewsComp().PagesLoop(ctx)        // the taps on pages and the pages' upkeep (views/pages_actions.go)
	go s.acceptLoop(ctx)                   // "Please verify" cards that did not go out, and reminders each morning (acceptance.go)
	go s.admissionQueueLoop(ctx)           // plan tasks the admission gate parked: timed retries until they start or time out (task_queue.go)
	go s.placementFallbackLoop(ctx)        // plan tasks waiting for automatic machine placement (placement_queue.go)
	// The leaders' tasks that got stuck (leader_reports.go).
	go s.leaderReportsLoop(ctx)
	go s.models().UpkeepLoop(ctx) // launchers' health, reference prices (models)
	go s.instructionsLoop(ctx)    // the CLAUDE.md on the assistant's machine (start.go)
	go s.searchIndex().Loop(ctx)  // the chat search index (searchindex)
	go s.historyLoop(ctx)         // durable assistant history, on by default
	go s.machineHandoffsLoop(ctx)
	go s.interactiveTurnsLoop(ctx) // accepted app starts and Inbox handoffs
	go s.keptMessages().Loop(ctx)  // the owner's messages that could not go in (assistant/undelivered)
	go s.healthTell().Loop(ctx)
	go s.schedule().FailureNoticeLoop(ctx) // retrying scheduled failure/recovery notices (schedule_failure_notices.go)
	go s.schedule().WakeOnLoop(ctx)        // follow-ups that wait for a reply in a chat (schedule_wake_on.go)
	go s.commandGate.Run(ctx)
	go inboxrun.NewRunner(inboxRunHost{s}).LoopWithStore(ctx, s.Store()) // opt-in command sources + run-script rules (#32702, off until configured)
	s.kernel.StartLoops(ctx)                                             // the loops the modules registered through the kernel (kernel/seam: knowledge, capture sort, rulebook views)
	s.schedule().ScheduleLoop(ctx)
	shutdown(s, s.shutdownDrainBudget())
}

// Close stops background timers and drains in-flight work for callers/tests that did not drive Run: the supervision
// of tasks stops for good first, and the drain waits with a timeout for receipt rechecks, settle timers and reports.
func (s *Service) Close() {
	stopTasks(s)
	shutdown(s, 2*time.Second)
	_ = spendcap.Default().FlushWithTimeout(2 * time.Second)
}

// stopTasks stops the supervision of tasks for good, at once and waiting for nothing: turn judgments, recoveries,
// receipt rechecks and settle timers. None starts after it, and the contexts of those under way end with it, so that
// what they would still write or ask a model fails (roundbind.Judging); the drain waits for them. Close calls it, and
// BusHub.Run (the manager) as its Run ends: a Run's own end does not, as a test runs its service again.
func stopTasks(s *Service) {
	s.tasks.turns.judging.Stop()
	s.tasks.turns.recover.Stop()
	stopTaskTimers(s)
}

// shutdown is the end of Run and of Close alike: the To-dos view's timers (todo_view_push.go), the idle archive
// audit's retry, and the drain of the work under way.
func shutdown(s *Service, budget time.Duration) {
	s.todoViewsStop()
	s.directionsStop()
	s.directionTreeStop()
	s.stopIdleArchiveAuditRetry()
	s.drainInflight(budget)
}

// runSuperviseLoop executes one catch-up sweep immediately on startup so a newly promoted slot does not wait a full
// superviseTick (30 s) before checking pending signals, parked watches, and held relays, then enters superviseLoop.
func (s *Service) runSuperviseLoop(ctx context.Context) {
	s.turnOf(ctx, "")
	if ctx.Err() == nil && !s.hello(ctx).Assistant.Standby {
		now := time.Now()
		s.pruneExpiredAgentSendWaits(now)
		s.sweepAgentSendReplyWaits(now)
		s.rehomeLeaderlessWorkers(ctx)
		s.handOverFormerMainTasks(ctx)
		s.backgroundStranded(ctx)
		s.superviseWatch(ctx, now)
		s.drainHeldRelays(ctx, now)
		s.RunConversationPatrol(ctx, now)
	}
	s.superviseLoop(ctx)
}

// runWorkLoop runs one catch-up tick immediately on startup when active before entering the periodic workLoop.
func (s *Service) runWorkLoop(ctx context.Context) {
	if ctx.Err() == nil && !s.hello(ctx).Assistant.Standby {
		s.checkToolLoops(ctx)
		if s.workActive(ctx) {
			s.workTick(ctx, time.Now())
		}
	}
	s.workLoop(ctx)
}
