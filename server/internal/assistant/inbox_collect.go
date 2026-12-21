package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxage"
	"github.com/nwverse/persona/server/internal/assistant/inboxrun"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// larkRequestAccount sets a Feishu item's OLAccount for the lark.account the hub runs with now.
func (b *inboxBook) larkRequestAccount(it *InboxItem) {
	if it.Lark == nil {
		return
	}
	it.Lark.OLAccount = 0
	if a := larkItemAccount(it); a != max(b.larkAccount, 1) {
		it.Lark.OLAccount = a
	}
}

// larkItemAccount is the gateway account a Feishu item came from; zero in rows from before accounts were recorded
// is account 1.
func larkItemAccount(it *InboxItem) int {
	if it.Lark == nil {
		return 0
	}
	return max(it.Lark.AccountID, 1)
}

// InboxCollected is inbox.collected: what one collection of the hub read. It applies what changed; the items a
// plugin's connector starts enter the list once triaged (admitInbox, in the background): until then nothing lists,
// stores or works on them. A round older than the last one applied of the hub's run is dropped (it was held up on the
// way); while what the inbox keeps can't be read the round is refused (errInboxUnavailable: the hub hands it again).
func (s *Service) InboxCollected(ctx context.Context, r assistantwire.InboxRound) error {
	if err := s.inboxReady(ctx); err != nil {
		return err
	}
	b := &s.inbox
	b.running.Lock()
	defer b.running.Unlock()
	if r.Seq > 0 {
		if r.Epoch == b.epoch && r.Seq <= b.seq {
			s.logf("inbox: round %d is older than %d, which was applied: dropped", r.Seq, b.seq)
			return nil
		}
		b.epoch, b.seq = r.Epoch, r.Seq
	}
	cfg := s.inboxConfig(ctx)
	recon := s.entityReconContext(ctx)
	b.knowExtensions(cfg.Extensions)
	b.srcMu.Lock()
	for id, name := range r.Names {
		b.names[id] = name
	}
	for _, src := range r.Sources {
		b.names[src.ID] = src.Name
		b.builtin[src.ID] = !src.Extension
		if src.Extension {
			b.extensions[src.ID] = true
		}
		for kind, d := range src.Kinds {
			b.kinds[src.ID+"/"+kind] = d
		}
		if src.Via != "" {
			b.vias[src.ID] = inboxVia{connector: src.Via, source: src.ViaSource, chats: src.Chats}
		}
	}
	b.srcMu.Unlock()
	captureExternal := s.externalInboxDB() != nil
	b.mu.Lock()
	b.externalCapture = captureExternal
	b.larkAccount = cfg.LarkAccount
	b.batch = newInboxBatch()
	b.batch.recon = recon
	if r.Replay {
		b.batch.only = map[string]bool{}
	} else {
		for _, src := range r.Sources {
			if src.Off || src.ReadError != "" {
				continue
			}
			if src.Group {
				if !b.settleGrouped[src.ID] {
					if b.settleGrouped == nil {
						b.settleGrouped = map[string]bool{}
					}
					b.settleGrouped[src.ID] = true
					delete(b.settleNoGroup, src.ID)
				}
			} else {
				delete(b.settleGrouped, src.ID)
				if b.settleNoGroup == nil {
					b.settleNoGroup = map[string]bool{}
				}
				b.settleNoGroup[src.ID] = true
			}
		}
	}
	b.mu.Unlock()
	var changed []*InboxItem
	// Mail (the hub's own), then the connectors in the order the hub has them.
	if r.Mail != nil {
		changed = append(changed, s.collectMail(ctx, r.Mail)...)
	}
	for _, src := range r.Sources {
		if src.ReadError != "" && len(src.Things) == 0 {
			continue // not read, and nothing held for it: what it had stays, and so does its held-back count
		}
		// A failed source may still carry what an earlier round read while the manager was away (the hub's held round,
		// mergeRounds): those things are applied; the failure is noted below either way.
		changed = append(changed, s.collectSource(ctx, src)...)
	}
	syncExtRuleVis(ctx, s)
	b.mu.Lock()
	readsChanged := false
	if !r.Replay {
		readsChanged = b.recordReads(r)
	}
	batch := b.batch
	batch.registered = r.Names
	if r.Replay {
		for _, src := range r.Sources {
			for _, thing := range src.Things {
				for _, it := range b.items {
					if it.open() && it.Source == src.ID && it.Connector != nil && it.Connector.Thread == thing.Thread && it.holdsLast(thing.Last) {
						batch.only[it.ID] = true
					}
				}
			}
		}
	}
	// Done past inboxForget leaves memory; its row stays as history until purgeInboxHistory (below) deletes it.
	for id, it := range b.items {
		if !r.Replay && it.DoneAt != nil && time.Since(*it.DoneAt) > inboxForget {
			b.drop(id)
		}
	}
	now := time.Now()
	// The round's last step files and tiers what it changed: those writes are taken up again (roundWrite), and the
	// mutes' filings join them. A row that fails is undone to what it holds, and the sources bring it again (#91).
	for _, it := range changed {
		b.roundWrite(it)
	}
	for it := range batch.silent {
		b.roundWrite(it)
	}
	changed = append(changed, b.roundMuted(b.applyMutes(now, batch.only))...)
	if !r.Replay {
		// Normal merge maintenance may change rows outside an explicit recovery's selection.
		changed = b.correlateReleases(changed, now)
		changed = b.followMerged(append(changed, b.releaseMembers()...), now)
	}
	// Settle alias-only writes before unlocking so rollback preserves owner actions during routing.
	// Rows also in changed can still be updated after routing and settle with the rest of the round.
	if len(batch.silent) > 0 {
		changedItems := make(map[*InboxItem]bool, len(changed))
		for _, it := range changed {
			changedItems[it] = true
		}
		for it := range batch.silent {
			if changedItems[it] {
				continue
			}
			if w := batch.writes[it.ID]; w != nil && w.it == it && w.applied == nil {
				b.settle(w)
			}
		}
	}
	b.mu.Unlock()
	s.prepareExternalInbox(ctx, changed)
	b.mu.Lock()
	changed, todo := b.sortBatch(batch, changed, now)
	if !r.Replay && len(batch.items) > 0 {
		var admitted []*InboxItem
		for _, it := range changed {
			if batch.items[it.ID] != nil {
				admitted = append(admitted, it)
			}
		}
		for _, x := range b.reconcileExternalEntityStateItemsLocked(admitted, nil, now, true, batch.recon) {
			if !containsItem(changed, x) {
				changed = append(changed, x)
			}
		}
	}
	b.applyRuledPolicies(changed)
	b.settleRound()
	ws := b.roundSaved(changed)
	for _, it := range changed {
		delete(batch.silent, it)
	}
	var silent []*InboxItem
	for it := range batch.silent {
		silent = append(silent, it)
	}
	ws = append(ws, b.roundSaved(silent)...)
	var replayIDs []string
	var replayMoves []inboxMove
	for id := range batch.only {
		if it := b.items[id]; it != nil && it.open() { // the mute pass may have filed a selected item
			replayIDs = append(replayIDs, id)
			replayMoves = append(replayMoves, inboxMove{id, it.Last})
		}
	}
	b.batch = nil
	b.mu.Unlock()
	failed := s.saveInboxRows(ctx, changed, silent, nil, s.undoWrites(ws, "what the round changed"), nil, r.Replay, nil)
	if r.Replay && len(failed) > 0 {
		return fmt.Errorf("Inbox replay could not save %d item(s); inspect retained items before retrying", len(failed))
	}
	if r.Replay {
		if len(replayIDs) > 0 {
			s.handoffLarkMentions(ctx, replayIDs...)
			s.handleRecoveredInbox(ctx, replayMoves)
		}
		// Recovery must not wake or maintain any unrelated Inbox item.
		return nil
	}
	// Provider details already fetched for these Inbox moves can refresh task-bound criterion evidence without a
	// model turn, an Agent delivery or another GitHub request. Do this only for newly collected events, not replay.
	saved := s.savedInboxItems(changed, failed)
	s.observeCriterionInboxEvents(ctx, saved)
	var oncallInputs []assistantwire.UrgentCallOncallInput
	var oncallCandidates []connectorwire.OncallSourceCandidate
	for _, it := range saved {
		if it == nil || it.Connector == nil {
			continue
		}
		if it.Connector.OncallCandidate != nil {
			oncallCandidates = append(oncallCandidates, *it.Connector.OncallCandidate)
		}
		if it.Connector.Oncall != nil {
			oncallInputs = append(oncallInputs, urgentcall.NewOncallInput(it.ID, it.Source, it.Title, it.Summary, it.Preview, it.Connector.Oncall,
				it.Connector.OwnerAssigned, it.Connector.Oncall.Mentioned,
				it.DoneAt != nil || it.Read || it.OwnerResponse != nil || it.SettledOf != ""))
		}
	}
	if len(oncallCandidates) > 0 {
		s.urgentcall().RecordOncallCandidates(ctx, oncallCandidates)
	}
	if len(oncallInputs) > 0 {
		s.urgentcall().ObserveOncallInbox(ctx, oncallInputs, now)
	}
	s.ageOutInboxNoise(ctx, now)
	s.handoffLarkMentions(ctx)
	if st := s.inboxDB(); st != nil {
		s.purgeInboxHistory(ctx, st, now)
	}
	if readsChanged && len(changed) == 0 {
		s.inboxChanged(ctx, nil) // nothing came in, but which sources could be read did (saveInbox tells otherwise)
	}
	if s.inboxTodoForwardOn(ctx) {
		s.forwardInboxSoon(ctx)
	}
	s.triageInbox(ctx)
	s.settleInbox(ctx) // "Needs you" events the owner answered in the source, or that were closed there (inbox_settle.go)
	s.translateInbox(ctx)
	s.admitInbox(ctx, batch, todo)
	b.mu.Lock()
	followDue := slices.ContainsFunc(changed, func(it *InboxItem) bool {
		return it.open() && it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetExternalEntity &&
			(it.Follow.Due || it.Follow.CheckAt != nil && !it.Follow.CheckAt.After(now))
	})
	b.mu.Unlock()
	if followDue {
		s.handInbox(ctx)
	}
	return nil
}

// savedInboxItems excludes items still held for model triage: they are not in b.items or durable storage yet and
// must be observed only after admission saves them. Failed writes are excluded as well.
func (s *Service) savedInboxItems(items []*InboxItem, failed map[string]bool) []*InboxItem {
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	out := make([]*InboxItem, 0, len(items))
	for _, it := range items {
		if !failed[it.ID] && s.inbox.items[it.ID] == it {
			out = append(out, it)
		}
	}
	return out
}

func (s *Service) inboxItemHandled(itemKey string) bool {
	if itemKey == "" {
		return false
	}
	s.inbox.mu.Lock()
	it := s.inbox.items[itemKey]
	s.inbox.mu.Unlock()
	return it == nil || it.DoneAt != nil || it.Read || it.OwnerResponse != nil || it.SettledOf != ""
}

func (it *InboxItem) noiseCanAgeOut(cutoff time.Time) bool {
	if !inboxage.PastCutoff(it.UpdatedAt, cutoff) {
		return false
	}
	noise := it.status() == StatusNoise
	folded := noise && it.nowKey() == NowFolded
	// Reopening clears the done fields but keeps the filing event in the chain.
	agedOutBefore := folded && slices.ContainsFunc(it.Chain, func(e InboxChainEntry) bool {
		return e.Kind == ChainDone && e.By == inboxage.Reason
	})
	return inboxage.NewCandidate(it.UpdatedAt, noise, folded,
		it.Folder != "" && it.FolderBy != FolderByModel, len(it.Handoffs) > 0, it.Follow != nil, it.handled(),
		it.TodoForward != nil, it.Parent != nil && it.Parent.Kind == ParentTodo,
		it.Agent != nil && it.Agent.TodoID != "", it.Agent != nil && it.Agent.DeferredAt != nil, agedOutBefore,
	).Eligible(cutoff)
}

func (s *Service) ageOutInboxNoise(ctx context.Context, now time.Time) {
	b := &s.inbox
	// Folded noise gets the short 24-hour owner review window (#25965), not the
	// 7-day activity window used for older chats/mail history. Auto-filed rows
	// stay in the 90-day done history and remain undoable.
	cutoff := inboxage.NoiseCutoff(now)
	var candidates []string
	b.mu.Lock()
	for id, it := range b.items {
		if it.noiseCanAgeOut(cutoff) {
			candidates = append(candidates, id)
		}
	}
	b.mu.Unlock()
	if len(candidates) == 0 {
		return
	}
	// To-do backlinks and task links may live outside the Inbox row.
	linked := map[string]bool{}
	if read := s.inboxTodoLinkReader(); read != nil {
		links, err := read(ctx, candidates)
		if err != nil {
			s.logf("inbox: read task links before aging out noise: %v", err)
			return
		}
		linked = inboxview.ActiveLinkedInboxItems(links)
	}
	var writes []*inboxFiling
	b.mu.Lock()
	for _, id := range candidates {
		it := b.items[id]
		if linked[id] || it == nil || !it.noiseCanAgeOut(cutoff) || b.filing[id] != nil {
			continue
		}
		w := b.beginFiling(it, now, inboxage.Reason)
		b.file(it, now, w.why)
		w.close = true
		b.settleFiling(w)
		writes = append(writes, w)
	}
	b.mu.Unlock()
	s.saveInboxFilings(ctx, writes)
}

// inboxMove identifies one activity even if ordinary polling advances its row.
type inboxMove struct{ id, last string }

// An explicit recovery may name an older request than the twin's normal age
// limit. Queue only the selected activities, retaining their actual source time
// and the user's existing twin enablement, policy and concurrency limits.
func (s *Service) handleRecoveredInbox(ctx context.Context, moves []inboxMove) {
	if len(moves) == 0 {
		return
	}
	go func() {
		ctx := context.WithoutCancel(ctx)
		b := &s.inbox
		// Built-in recoveries are already admitted, but unruled messages still
		// need normal triage before escalation. Do not run the global pass.
		b.triaging.Lock()
		var ready []inboxMove
		for _, move := range moves {
			b.mu.Lock()
			it := b.items[move.id]
			needsTriage := it != nil && it.Last == move.last && it.open() && !it.handlesNewMessages() &&
				it.TriagedAt != it.Last && it.Context != ""
			b.mu.Unlock()
			if needsTriage {
				if w := s.triage(ctx, it, move.last); w != nil {
					s.saveWrites(ctx, []*inboxWrite{w}, "its recovered triage")
				}
			}
			b.mu.Lock()
			it = b.items[move.id]
			// Legacy queued records also need a saved model or rule tier before the start pass can take them.
			if it != nil && it.Last == move.last && it.open() && (it.handlesNewMessages() || it.tiered()) {
				ready = append(ready, move)
			}
			b.mu.Unlock()
		}
		b.triaging.Unlock()
		if len(ready) == 0 {
			return // An empty selection would make the helpers below operate globally.
		}
		inboxCfg := s.inboxConfig(ctx)
		cfg := inboxCfg.Agent
		if !cfg.Enabled {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, inboxAgentStartWait)
		defer cancel()
		policy := compileReplyPolicy(inboxCfg.ReplyPolicy)
		s.gateReplyPolicyQueue(ctx, policy, time.Time{}, ready...)
		s.saveWrites(ctx, b.escalateWithPolicy(time.Time{}, time.Now(), policy, ready...), "the recovered items' escalation")
		if !b.handing.TryLock() {
			return // an ordinary pass, or the next round, can start the selected queued work
		}
		s.startInboxAgents(ctx, cfg, ready...)
		b.handing.Unlock()
		if b.handAgain.Load() {
			s.handInbox(ctx) // a normal event arrived while the recovery held the start lock
		}
	}()
}

// recordReads keeps which of a round's sources could not be read, under b.mu: a source read now (or off) is cleared,
// one that failed is marked, one the hub no longer has goes, the others keep theirs. The mail accounts are a mail
// round's (those it names as failed; a round without mail keeps them, and they go with mail itself). It says whether
// that changed.
func (b *inboxBook) recordReads(r assistantwire.InboxRound) bool {
	next, changed := inboxview.ReadErrorsAfterRound(b.readErrs, r)
	b.readErrs = next
	mailChanged := b.recordMailReads(r)
	return changed || mailChanged
}

// ---- the connectors' ----

// collectSource applies one connector's things: its batches go to be related to events (in the background), a
// migrated connector's things with extra keep the items' own blocks, the others become generic items; then the open
// items its rules now leave out are filed.
func (s *Service) collectSource(ctx context.Context, src assistantwire.InboxSource) []*InboxItem {
	b := &s.inbox
	b.readSource(src.ID, src.Name)
	if len(src.Things) == 0 && !src.Settles {
		return nil
	}
	// The conversations that wrote into a batch's chat as the user hear of it (chat_reply.go); the batch goes on as it is.
	s.tellChatWriters(ctx, src)
	// Follow-ups waiting for a reply in one of these chats look at it now (schedule_wake_on.go); the things go on as they are.
	s.schedule().NoteWakeOnThings(src)
	// State reports update their existing events; batches of new messages go to the model, not the list.
	things, changed := s.applyGroupStates(ctx, src, s.prepareOwnerPromises(ctx, src))
	things = s.relateBatches(ctx, src, things)
	var own []connector.InboxThing // a migrated connector's things that keep the inbox's own item shape
	if src.Migrated {
		generic := things[:0:0]
		for _, t := range things {
			if t.Extra.HasBlock() { // only rule_tier (GitHub's, #2830): a generic item like any connector's
				own = append(own, t)
			} else {
				generic = append(generic, t)
			}
		}
		things = generic
	}
	if !src.Counts {
		things = inboxview.WithoutCounts(things)
	}
	b.mu.Lock()
	changed = append(changed, b.applyConnector(src.ID, src.Name, things, time.Now())...)
	changed = append(changed, b.applyMigrated(src.ID, own, time.Now())...)
	b.settleRound()
	b.mu.Unlock()
	if src.Settles {
		changed = append(changed, s.settleConnector(ctx, src.ID)...)
	}
	return changed
}

type inboxRunHost struct{ s *Service }

func (h inboxRunHost) Store() inboxrun.KV      { return h.s.Store() }
func (h inboxRunHost) Logf(f string, a ...any) { h.s.logf(f, a...) }
func (h inboxRunHost) ApplyRound(ctx context.Context, r assistantwire.InboxRound) error {
	return h.s.InboxCollected(ctx, r)
}
func (h inboxRunHost) Exists(source, thread, last string) bool {
	h.s.inbox.mu.Lock()
	defer h.s.inbox.mu.Unlock()
	return h.s.inbox.items[connectorInboxItemID(source, thread, last)] != nil
}
func (h inboxRunHost) Done(ctx context.Context, id string) error {
	_, err := h.s.setInboxDone(ctx, id, true, false)
	return err
}

func (s *Service) inboxRunSettings() []ownSetting {
	cfg := ownSetting{Setting: inboxrun.AutomationEntry(inboxrun.ConfigKey, []string{"get", "set"}),
		get: func(ctx context.Context) (string, error) { return inboxrun.ConfigJSON(ctx, s.Store()) },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			c, err := inboxrun.PrepareConfig(raw)
			if err != nil {
				return nil, err
			}
			return &ownChange{decisionClass: proto.DecisionInPerson, cardText: func(l i18n.Lang) string {
				return i18n.T(l, "assistant-settings_tool.inbox_run_change", i18n.Args{"summary": inboxrun.CardSummary(c)})
			}, apply: func(ctx context.Context) (string, error) {
				if err := inboxrun.SavePrepared(ctx, s.Store(), c); err != nil {
					return "", err
				}
				s.settingsChanged(ctx)
				return "Inbox automation registration saved.", nil
			}}, nil
		}}
	audit := ownSetting{Setting: inboxrun.AutomationEntry(inboxrun.AuditKey, []string{"get"}),
		get: func(ctx context.Context) (string, error) { return inboxrun.AuditJSON(ctx, s.Store(), 50) }}
	return []ownSetting{cfg, audit}
}

func (s *Service) CreateAutomationCard(ctx context.Context, raw json.RawMessage) (string, error) {
	o, _, err := s.lookupManagedOwnSetting(ctx, inboxrun.ConfigKey)
	if err != nil {
		return "", err
	}
	ch, err := s.prepareOwnSettingAction(ctx, o, "set", raw)
	if err != nil {
		return "", err
	}
	l := s.lang(ctx)
	p := ch.card(l)
	card, op := s.buildOwnSettingCardOp(ctx, ToolCall{}, o, "set", raw, ch, l, p, ch.effectiveDigest(o.Key, "set", p), false, p, settingCardTitle(o, l), ch.decisionClass, inboxrun.CardPrefix+randomHex(8))
	return card.ID, s.publishDetachedPreparedCard(ctx, card, op, card.CreatedAt)
}
func (s *Service) AutomationCardOutcome(ctx context.Context, id string) (string, *proto.Resolution, error) {
	return s.fleetStore().InteractionOutcome(ctx, id)
}
