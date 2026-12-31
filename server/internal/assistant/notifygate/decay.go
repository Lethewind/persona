package notifygate

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/attentiondecay"
	"github.com/nwverse/persona/server/internal/assistant/attentiondecaypolicy"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
)

const decayAuditPrefix = attentiondecaypolicy.AuditSettingPrefix

type decayConfigContextKey struct{}

func decayConfigFile(ctx context.Context) string {
	if file, _ := ctx.Value(decayConfigContextKey{}).(string); file != "" {
		return file
	}
	return managerconf.DefaultFile(identity.HomeDir())
}

// withDecayConfigFile isolates the gate's tests from the manager's real config.
func withDecayConfigFile(ctx context.Context, file string) context.Context {
	return context.WithValue(ctx, decayConfigContextKey{}, file)
}

type decayAuditStore struct{ store platform.Store }

func decayRestoreKey(source assistantwire.AttentionDecaySourceKey, kind assistantwire.NotificationKind) string {
	return attentiondecaypolicy.RestoreKey(source, kind)
}

func (s decayAuditStore) Append(ctx context.Context, audit assistantwire.AttentionDecayAudit) error {
	if s.store == nil {
		return errors.New("attention decay audit store is unavailable")
	}
	return s.store.PutSetting(ctx, decayAuditPrefix+string(audit.ID), audit)
}

func (s decayAuditStore) Restored(ctx context.Context, source assistantwire.AttentionDecaySourceKey, kind assistantwire.NotificationKind) (bool, error) {
	if s.store == nil {
		return false, errors.New("attention decay audit store is unavailable")
	}
	var restore assistantwire.AttentionDecayRestore
	found, err := s.store.Setting(ctx, decayRestoreKey(source, kind), &restore)
	return found, err
}

func (s decayAuditStore) Restore(ctx context.Context, id assistantwire.AttentionDecayAuditID, at time.Time) (assistantwire.AttentionDecayRestore, error) {
	if s.store == nil {
		return assistantwire.AttentionDecayRestore{}, errors.New("attention decay audit store is unavailable")
	}
	var audit assistantwire.AttentionDecayAudit
	found, err := s.store.Setting(ctx, decayAuditPrefix+string(id), &audit)
	if err != nil {
		return assistantwire.AttentionDecayRestore{}, err
	}
	if !found {
		return assistantwire.AttentionDecayRestore{}, errors.New("attention decay audit not found")
	}
	restore := assistantwire.AttentionDecayRestore{
		AuditID: id, SourceKey: audit.SourceKey, Kind: audit.Kind, OriginalLevel: audit.OriginalLevel, RestoredAt: at.UTC(),
	}
	if err := s.store.PutSetting(ctx, decayRestoreKey(audit.SourceKey, audit.Kind), restore); err != nil {
		return assistantwire.AttentionDecayRestore{}, err
	}
	return restore, nil
}

func (c *Component) decayApplier(configFile string, now time.Time) (attentiondecaypolicy.Applier, error) {
	store := c.host.Store()
	stats := attentiondecaypolicy.StatsFunc(func(ctx context.Context) ([]assistantwire.AttentionDecayStats, error) {
		recorder, err := attentiondecay.Open(configFile, attentiondecay.NewSettingsStore(store), func() time.Time { return now })
		if err != nil {
			return nil, err
		}
		return recorder.Stats(ctx)
	})
	return attentiondecaypolicy.Open(configFile, stats, decayAuditStore{store}, func() time.Time { return now })
}

func (c *Component) applyAttentionDecay(ctx context.Context, rawLevel string, now time.Time, allow bool, heldReason string, decision Decision) (bool, string, Decision) {
	applier, err := c.decayApplier(decayConfigFile(ctx), now)
	if err != nil {
		c.host.Logf("assistant: open attention decay policy: %v", err)
		return allow, heldReason, decision
	}
	// An apply-mode downgrade is meaningful only when the baseline would ring.
	// Suggest mode still attaches advice to an already-held baseline decision.
	if !allow && applier.CanChangeDelivery() {
		return allow, heldReason, decision
	}
	level := decision.CappedLevel
	if level == "" && decision.GateClass == assistantwire.PushGateSubscribed {
		// Level-less subscribed reminders default to P0; never reinterpret them as ordinary P1.
		level = assistantwire.LevelP0
	}
	source, kind := assistantwire.AttentionDecaySourceAssistant, assistantwire.NotificationKindNotifyUser
	if decision.CardSource == c.scheduledCard {
		source, kind = assistantwire.AttentionDecaySourceSchedule, assistantwire.NotificationKindRoutinePush
	}
	result, err := applier.Evaluate(ctx, assistantwire.AttentionDecayNotice{
		SourceKey: source, Kind: kind, Level: level,
		Urgent: rawLevel == assistantwire.LevelP0 || rawLevel == "urgent" || decision.GateClass == assistantwire.PushGateUrgent,
	})
	if err != nil {
		c.host.Logf("assistant: evaluate attention decay policy: %v", err)
		return allow, heldReason, decision
	}
	if result.Action == assistantwire.AttentionDecayPolicyNone {
		return allow, heldReason, decision
	}
	decision.Decay = &result
	switch result.Action {
	case assistantwire.AttentionDecayPolicyActionSuggest:
		return allow, heldReason, decision
	case assistantwire.AttentionDecayPolicyHeld, assistantwire.AttentionDecayPolicySilent:
		if result.Audit == nil {
			// Delivery must never change without its restore handle.
			c.host.Logf("assistant: attention decay policy returned an unaudited downgrade")
			decision.Decay = nil
			return allow, heldReason, decision
		}
		allow = false
		if result.Action == assistantwire.AttentionDecayPolicyHeld {
			heldReason = assistantwire.AttentionDecayHeldReason
			decision.HeldReason = heldReason
			return allow, heldReason, decision
		}
		heldReason = assistantwire.AttentionReasonSilent
		decision.HeldReason = heldReason
		decision.CappedLevel = assistantwire.LevelP2
		decision.Hush = true
		return allow, heldReason, decision
	default:
		decision.Decay = nil
		c.host.Logf("assistant: unknown attention decay action %q", result.Action)
		return allow, heldReason, decision
	}
}

// RestoreAttentionDecay restores the fixed category of one audit in one call.
// It does not depend on the policy switch, so an earlier downgrade stays
// reversible after the feature is disabled.
func (c *Component) RestoreAttentionDecay(ctx context.Context, id assistantwire.AttentionDecayAuditID, now time.Time) (assistantwire.AttentionDecayRestore, error) {
	if now.IsZero() {
		now = time.Now()
	}
	if id == "" {
		return assistantwire.AttentionDecayRestore{}, fmt.Errorf("attention decay audit id is required")
	}
	return (decayAuditStore{c.host.Store()}).Restore(ctx, id, now.UTC())
}
