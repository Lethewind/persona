package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type channelDelivery struct {
	store      channelAdmissionStore
	sequence   int64
	key        channelpace.BindingKey
	row        db.ChannelAdmission
	checkpoint channelDeliveryCheckpoint
	result     *channelDeliveryResult
	notice     string
}

type channelDeliveryCheckpoint struct {
	RouteChanged bool                 `json:"route_changed,omitempty"`
	SingleUse    bool                 `json:"single_use,omitempty"`
	Turn         *preparedChannelTurn `json:"turn,omitempty"`
}

type channelDeliveryResult struct {
	state  assistantwire.ChannelAdmissionState
	notice string
	run    *channel.Run
}

type channelDeliveryRetry struct{ error }

var errChannelExecutionUnconfirmed = errors.New("channel delivery could not be confirmed")

func (s *Service) deliverChannelAdmission(ctx context.Context, d *channelDelivery) error {
	read, cancel := context.WithTimeout(ctx, 10*time.Second)
	row, err := d.store.ChannelAdmission(read, d.sequence)
	cancel()
	if err != nil {
		return err
	}
	if row.State != assistantwire.ChannelAccepted {
		// A lost COMMIT and failed receipt read can leave the books fenced. A terminal
		// receipt needs no dispatch, but must still restore its durable reply owner.
		c := &s.chans
		c.mu.Lock()
		defer c.mu.Unlock()
		s.loadChannelsLocked(ctx)
		if !c.loaded || c.settlement != nil {
			return errChannelsUnread
		}
		return nil
	}
	// Keep an already executed run on retry, but not the old checkpoint's default tags:
	// a group rename can advance the receipt while its node call or COMMIT is in flight.
	if d.result == nil || row.Revision != d.row.Revision {
		d.checkpoint = channelDeliveryCheckpoint{}
		if len(row.Checkpoint) > 0 {
			if err := json.Unmarshal(row.Checkpoint, &d.checkpoint); err != nil {
				return err
			}
		}
	}
	d.row = row
	c := &s.chans
	c.mu.Lock()
	s.loadChannelsLocked(ctx)
	s.loadChannelStateLocked(ctx)
	binding := threadBindingRef{
		channel: d.key.Channel(), channelGeneration: d.key.Generation(), topic: d.key.Topic(),
		generation: row.Generation, idleTTL: row.IdleTTL,
	}
	if !c.loaded || !c.stLoaded {
		c.mu.Unlock()
		return errChannelsUnread
	}
	// A queued /new is itself an ordered barrier. Inputs behind it take the
	// generation at their head until they have pinned an execution checkpoint.
	topic, exists := c.threadTopic(binding)
	if len(row.Checkpoint) == 0 && exists && topic.Generation >= binding.generation {
		binding.generation = topic.Generation
	}
	current := c.bindingCurrent(binding)
	channelCurrent := c.bindings.Generation(binding.channel) == binding.channelGeneration
	c.mu.Unlock()
	if !current {
		d.result = &channelDeliveryResult{state: assistantwire.ChannelFailed}
		if channelCurrent {
			d.result.notice = i18n.T(s.botLang(ctx), "http-status.unavailable")
		}
	}
	if d.result == nil {
		call, cancel := context.WithTimeout(ctx, 3*time.Minute)
		run, err := s.executeChannelAdmission(call, binding, d)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err() // shutdown leaves the last committed checkpoint for the next process
		}
		var retry channelDeliveryRetry
		if errors.As(err, &retry) {
			return retry.error
		}
		if errors.Is(err, errChannelAdmissionChanged) {
			return err
		}
		d.result = &channelDeliveryResult{state: assistantwire.ChannelDelivered, run: run, notice: d.notice}
		if err != nil {
			s.logf("channels: admission %d: %v", d.sequence, err)
			d.result.state = assistantwire.ChannelFailed
			if d.result.notice == "" {
				if errors.Is(err, errChannelExecutionUnconfirmed) {
					d.result.notice = i18n.T(s.botLang(ctx), "hub-assistant_channels.send_in_doubt")
				} else {
					d.result.notice = channelFailureNotice(s.botLang(ctx), err)
				}
			}
		}
		// /new can have advanced the generation while executing this receipt.
		binding.generation = max(binding.generation, d.row.Generation)
	}
	return s.finishChannelAdmission(ctx, binding, d)
}

func (s *Service) executeChannelAdmission(ctx context.Context, binding threadBindingRef, d *channelDelivery) (*channel.Run, error) {
	if turn := d.checkpoint.Turn; turn != nil {
		return s.dispatchChannelTurn(ctx, binding, turn, true)
	}
	if d.checkpoint.SingleUse {
		// An old node or a single-use owner action has no replayable receipt.
		return nil, errChannelExecutionUnconfirmed
	}
	var payload channelAdmissionPayload
	if err := json.Unmarshal(d.row.Payload, &payload); err != nil {
		return nil, err
	}
	return s.receiveChannelMessage(ctx, binding, payload.Message, payload.Action, d)
}

func (s *Service) checkpointChannelDelivery(ctx context.Context, binding threadBindingRef, d *channelDelivery, checkpoint channelDeliveryCheckpoint) error {
	s.chans.mu.Lock()
	defer s.chans.mu.Unlock()
	if !s.chans.bindingCurrent(binding) {
		return errChannelAdmissionChanged
	}
	return s.writeChannelCheckpointLocked(ctx, d, binding.generation, checkpoint, nil)
}

func (s *Service) writeChannelCheckpointLocked(ctx context.Context, d *channelDelivery, generation uint64, checkpoint channelDeliveryCheckpoint, settings map[string]any) error {
	raw, err := json.Marshal(checkpoint)
	if err != nil {
		return err
	}
	next := d.row
	next.Generation, next.Checkpoint = generation, raw
	if _, err := writeChannelAdmission(ctx, d, next, settings, nil); err != nil {
		return err
	}
	d.checkpoint = checkpoint
	return nil
}

// The bool says the store acknowledged the outcome (including a refused CAS or a known rollback).
// After a lost reply, nil error means the receipt confirms delivery, not that a tag proposal is still current.
func writeChannelAdmission(ctx context.Context, d *channelDelivery, next db.ChannelAdmission, settings map[string]any, expected map[string]int64) (bool, error) {
	saved, err := d.store.UpdateChannelAdmission(ctx, next, settings, expected)
	acknowledged := err == nil
	if err != nil {
		if _, rollback := errors.AsType[*db.SettingsRollbackError](err); rollback {
			return true, channelDeliveryRetry{err}
		}
		// Check a lost COMMIT response before applying another transition or
		// letting the in-memory projection fall behind its committed generation.
		check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		row, readErr := d.store.ChannelAdmission(check, next.Seq)
		cancel()
		if readErr != nil || row.Revision != next.Revision+1 || row.State != next.State ||
			row.Generation != next.Generation || !bytes.Equal(row.Checkpoint, next.Checkpoint) {
			return false, channelDeliveryRetry{err}
		}
		saved = true
	}
	if !saved {
		return true, errChannelAdmissionChanged
	}
	next.Revision++
	d.row = next
	return acknowledged, nil
}

// applyChannelRouteCommand commits the preference and the consumed command
// together. The same input can resume its trailing text after a crash.
func (s *Service) applyChannelRouteCommand(ctx context.Context, r *threadBindingRef, d *channelDelivery, target string) error {
	if d.checkpoint.RouteChanged {
		return nil
	}
	c := &s.chans
	if !r.isThread() || target != channel.TargetNew {
		c.routingMu.Lock()
		defer c.routingMu.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s.loadChannelsLocked(ctx)
	if !c.loaded {
		return channelDeliveryRetry{errChannelsUnread}
	}
	if !c.bindingCurrent(*r) {
		return errChannelAdmissionChanged
	}
	p, generation := c.prefsForUpdate(r.channel), r.generation
	if r.isThread() && target == channel.TargetNew {
		var ok bool
		p, generation, ok = c.resetThreadPrefs(*r)
		if !ok {
			return errChannelAdmissionChanged
		}
	} else {
		p.Target = &channel.Target{Kind: target}
	}
	prefs := c.prefsWith(r.channel, p)
	checkpoint := d.checkpoint
	checkpoint.RouteChanged = true
	if err := s.writeChannelCheckpointLocked(ctx, d, generation, checkpoint, map[string]any{channelsKey: prefs}); err != nil {
		// A lost COMMIT response can leave the in-memory generation behind.
		c.loaded = false
		return err
	}
	c.prefs = prefs
	r.generation = generation
	return nil
}

func (s *Service) finishChannelAdmission(ctx context.Context, binding threadBindingRef, d *channelDelivery) error {
	run, folded, gone, err := s.commitChannelAdmission(ctx, binding, d)
	if err != nil {
		// The old watchers were detached under the book lock. Stop them outside it:
		// a progress write can hold its own lock while calling back into the book.
		for _, p := range gone {
			p.stop()
		}
		return err
	}
	if run != nil {
		s.followChannelRun(run, folded, gone)
		if turn := d.checkpoint.Turn; turn != nil && turn.Start != nil && len(turn.Start.DefaultTags) > 0 {
			s.publish(ctx)
		}
	}
	if d.result.notice != "" {
		// A failed outbound notice remains retriable with the same provider ref.
		noticeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		s.sweepChannelAdmissionNotices(noticeCtx, d.store)
	}
	return nil
}

func (s *Service) commitChannelAdmission(ctx context.Context, binding threadBindingRef, d *channelDelivery) (*channel.Run, []*channel.Run, map[string]*chanLive, error) {
	c := &s.chans
	turn := d.checkpoint.Turn
	delivered := d.result.state == assistantwire.ChannelDelivered && d.result.run != nil
	saveTarget := !binding.isThread() && turn != nil && turn.Start != nil && !turn.Start.Main
	if saveTarget && delivered {
		c.routingMu.Lock()
		defer c.routingMu.Unlock()
	}
	var tagDefaults []string
	if delivered && turn != nil && turn.Start != nil && !turn.Start.Main && len(turn.Start.DefaultTags) > 0 {
		tagDefaults = turn.Start.DefaultTags
		s.prefs.change.Lock()
		defer s.prefs.change.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loaded || !c.stLoaded {
		return nil, nil, nil, errChannelsUnread
	}
	next := d.row
	next.Generation = binding.generation
	next.State, next.Notice, next.Checkpoint = d.result.state, d.result.notice, nil
	if !c.bindingCurrent(binding) {
		next.State = assistantwire.ChannelFailed
		if c.bindings.Generation(binding.channel) != binding.channelGeneration {
			next.Notice = ""
		}
	}
	var values map[string]any
	var prefs map[string]*channelPrefs
	var folded []*channel.Run
	var gone map[string]*chanLive
	var run *channel.Run
	var state channelsState
	if next.State == assistantwire.ChannelDelivered && d.result.run != nil {
		// Folding changes the staged run. Keep the dispatch result for a retry.
		stagedRun := *d.result.run
		run = &stagedRun
		state = c.st
		state.Runs, folded = c.foldChannelRun(run)
		if turn != nil {
			state.ChannelAnchor = state.ChannelAnchor.With(s.canonical(run.MachineID), run.SessionID, assistantwire.ChannelAnchor{
				Contribution: run.Channel, ReplyTo: turn.Run.ReplyTo, ChatID: assistantwire.ChannelChatID(turn.Run.Ext["chat_id"]),
				TopicID: assistantwire.ChannelTopicID(turn.Run.Ext["topic_id"]), Sequence: next.Seq,
			})
		}
		values = map[string]any{channelsStateKey: state}
		if binding.isThread() {
			p, _ := c.refreshedThreadPrefs(binding, run.MachineID, run.SessionID)
			prefs = c.prefsWith(binding.channel, p)
		} else if saveTarget {
			p := c.prefsForUpdate(binding.channel)
			p.Target = &channel.Target{Kind: channel.TargetConversation, MachineID: run.MachineID, SessionID: run.SessionID}
			prefs = c.prefsWith(binding.channel, p)
		}
		if prefs != nil {
			values[channelsKey] = prefs
		}
	}
	write, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	save := func(expected map[string]int64, records convtags.Records) (bool, error) {
		if records != nil {
			values[convtags.BookKey] = records
		}
		// Keep the pre-write revision so a recovery read can wait even for a COMMIT
		// still in flight. Every delivered run writes this row, with or without tags.
		before := int64(-1)
		if rs, ok := d.store.(settings.RevisionStore); ok && run != nil {
			var err error
			before, _, err = rs.SettingWithRevision(write, channelsStateKey, new(struct{}))
			if err != nil {
				return true, err // no write attempted
			}
		}
		ack, err := writeChannelAdmission(write, d, next, values, expected)
		if !ack && err != nil && run != nil {
			// Neither the old owners nor the staged replacement can answer before storage
			// decides. Keep unrelated live pointers; never union folded owners back in.
			owners := map[string]struct{}{run.ID: {}}
			for _, old := range folded {
				owners[old.ID] = struct{}{}
			}
			c.settlement = &channelSettlementFence{before: before, owners: owners}
			c.loaded, c.stLoaded = false, false
			c.st.Runs = state.Runs[:len(state.Runs)-1] // unchanged owners, without the proposed run
			gone = c.detachFoldedChannelRuns(folded)
		}
		return ack, err
	}
	var err error
	if run != nil && len(tagDefaults) > 0 {
		err = s.stageConversationDefaultTagsLocked(write, d.store, run, tagDefaults, save)
		if refusal, ok := errors.AsType[*rpc.Error](err); ok && refusal.Code == "conversation_deleted" {
			// A tombstone is permanent. Retire only the receipt; none of the proposed
			// tags, channel binding or reply ownership may escape this path, even on retry.
			d.result = &channelDeliveryResult{state: assistantwire.ChannelFailed, notice: refusal.Message}
			next.State, next.Notice = d.result.state, d.result.notice
			_, err = writeChannelAdmission(write, d, next, nil, nil)
			return nil, nil, nil, err
		}
	} else {
		_, err = save(nil, nil)
	}
	if err != nil {
		return nil, nil, gone, err
	}
	if run != nil {
		newConversation := len(state.ChannelAnchor) > len(c.st.ChannelAnchor)
		c.st = state
		if newConversation {
			s.mcpChanges.Notify()
		}
		gone = c.detachFoldedChannelRuns(folded)
	}
	if prefs != nil {
		c.prefs = prefs
	}
	return run, folded, gone, nil
}

type preparedChannelTurn struct {
	Run   channel.Run       `json:"run"`
	Start *channelFirstTurn `json:"start,omitempty"`
	Send  map[string]any    `json:"send,omitempty"`
}

type channelFirstTurn struct {
	Text        string                `json:"text"`
	Images      []proto.Image         `json:"images,omitempty"`
	Main        bool                  `json:"main,omitempty"`
	Public      bool                  `json:"public,omitempty"`
	Purpose     string                `json:"purpose,omitempty"`
	DefaultTags []string              `json:"default_tags,omitempty"`
	Pick        *models.TierCandidate `json:"pick,omitempty"`
	// Epoch is the connected node's receipt lifetime. An older node can be
	// called once, but its lost reply cannot authorize another start.
	Epoch string                       `json:"epoch,omitempty"`
	ID    assistantwire.ChannelStartID `json:"id,omitempty"`
}

type channelStartKey struct{}

type channelStartAttempt struct {
	machine, epoch string
	id             assistantwire.ChannelStartID
	issued         bool
}

func (s *Service) channelStartModel(ctx context.Context, channelID, machine, tier string) *models.TierCandidate {
	if tier == "" {
		return nil
	}
	pick, err := s.models().PickTierCandidate(ctx, tier, models.TierFacts{Machine: machine})
	if err == nil && !pick.Bypass && !pick.QuotaBlocked {
		candidate := pick.Tier.First()
		if candidate.Launcher != "" && candidate.Orchestrator.Empty() && !proto.IsOrchestratorModelID(candidate.Model) {
			if _, found := s.models().TargetMachineLauncher(ctx, machine, candidate.Launcher); found || candidate.Launcher == "claude" {
				return &candidate
			}
		}
	}
	s.logf("channels: %s: requested tier is unavailable for a channel conversation; using the default model", channelID)
	return nil
}

func (s *Service) startChannelConversation(ctx context.Context, channelID, machine string, start *channelFirstTurn) (proto.Session, error) {
	attempt := &channelStartAttempt{machine: machine, epoch: start.Epoch, id: start.ID}
	ctx = context.WithValue(ctx, channelStartKey{}, attempt)
	params := StartParams{Text: start.Text, Images: start.Images, Main: start.Main, MachineID: machine,
		Purpose: start.Purpose, Origin: OriginChannel, OriginRef: channelID, Public: start.Public}
	if pick := start.Pick; pick != nil && !start.Main {
		selected := params
		selected.Launcher, selected.Model, selected.Effort = pick.Launcher, pick.Model, pick.Effort
		selected.Runtime, selected.Channel = pick.Runtime, pick.Channel
		selected.RequireLauncher = true
		sess, err := s.Start(ctx, selected)
		if err == nil && sess.SessionID != "" {
			if _, saved, readErr := s.models().ReadModelPick(ctx, sess.MachineID, sess.SessionID); !saved && readErr == nil {
				s.models().KeepStartPick(ctx, &sess, pick.Launcher, pick.Model, pick.Effort, "", "", false)
			}
		}
		if err == nil || attempt.issued || ctx.Err() != nil {
			return sess, err
		}
		s.logf("channels: %s: requested tier failed start validation; using the default model", channelID)
	}
	return s.Start(ctx, params)
}

func (s *Service) prepareChannelFirstTurn(ctx context.Context, machine string, turn *channelFirstTurn) error {
	var res assistantwire.ChannelStartResult
	err := s.call(ctx, machine, assistantwire.DeviceChannelStart, map[string]any{}, &res)
	var re *rpc.Error
	if err != nil && (errors.As(err, &re) && re.Code == "unknown_method" ||
		err.Error() == "unknown method "+assistantwire.DeviceChannelStart) {
		turn.ID = assistantwire.ChannelStartID(newGuestSessionID())
		return nil
	}
	if err != nil {
		return err
	}
	if res.Epoch == "" {
		return errors.New("the node returned no channel start epoch")
	}
	turn.Epoch, turn.ID = res.Epoch, assistantwire.ChannelStartID(newGuestSessionID())
	return nil
}

func (s *Service) dispatchChannelTurn(ctx context.Context, binding threadBindingRef, turn *preparedChannelTurn, replay bool) (*channel.Run, error) {
	run := turn.Run
	if !s.threadBindingCurrent(binding) {
		return nil, errChannelAdmissionChanged
	}
	if start := turn.Start; start != nil {
		if replay && start.Epoch == "" {
			return nil, errChannelExecutionUnconfirmed
		}
		sess, err := s.startChannelConversation(ctx, binding.channel, run.MachineID, start)
		if err != nil {
			if start.Epoch != "" && startResultUnknown(err) && time.Since(run.Started) < channel.QueuedMost {
				return nil, channelDeliveryRetry{err}
			}
			if channelDispatchUncertain(err) {
				return nil, fmt.Errorf("%w: %w", errChannelExecutionUnconfirmed, err)
			}
			return nil, fmt.Errorf("%s%w", i18n.T(s.botLang(ctx), "assistant-channels_plugin.not_started"), err)
		}
		if sess.SessionID == "" {
			return nil, errChannelExecutionUnconfirmed
		}
		run.MachineID, run.SessionID, run.Probe, run.Head = s.turnResumeComponent().AdoptChannelStart(sess.MachineID, sess.SessionID, run.Channel, run.ReplyTo, start.Text)
	} else {
		err := s.sendOnce(ctx, run.MachineID, turn.Send)
		if err != nil {
			uncertain := channelDispatchUncertain(err)
			if !uncertain && !replay {
				return nil, err
			}
			var receipt proto.SessionEchoStatus
			echo := proto.SessionEchoParams{SessionID: wireids.SessionID(run.SessionID), ClientMsgID: wireids.ClientMsgID(run.MsgIDs[0])}
			if probe := s.call(ctx, run.MachineID, proto.MethodSessionEchoStatus, echo, &receipt); probe != nil || receipt.State != proto.EchoSeen {
				if uncertain && time.Since(run.Started) < channel.QueuedMost {
					return nil, channelDeliveryRetry{err}
				}
				if uncertain {
					return nil, fmt.Errorf("%w: %w", errChannelExecutionUnconfirmed, err)
				}
				return nil, err
			}
		}
	}
	return &run, nil
}

func channelDispatchUncertain(err error) bool {
	var re *rpc.Error
	return sendUnknown(err) || startResultUnknown(err) ||
		errors.As(err, &re) && (re.Code == assistantwire.CodeChannelStartEpoch || re.Code == assistantwire.CodeChannelSendInDoubt)
}
