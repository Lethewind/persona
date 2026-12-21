package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/subscriptions"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type extConnectorDurableMeta struct {
	ConnectorID         string `json:"connector_id"`
	ConfirmEach         bool   `json:"confirm_each,omitempty"`
	PrivacyReview       bool   `json:"privacy_review,omitempty"`
	CanFollow           bool   `json:"can_follow,omitempty"`
	ThroughSummary      string `json:"through_summary,omitempty"`
	ExpectedMoveSummary string `json:"expected_move_summary,omitempty"`
	CardSummary         string `json:"card_summary,omitempty"`
	PayloadHashVersion  int    `json:"payload_hash_version,omitempty"`
	ApprovedPayloadHash string `json:"approved_payload_hash,omitempty"`
	// AutoAllowOptions are the "always allow" choices the card offered (auto_allow.go), checked again on a replay.
	AutoAllowOptions []proto.AutoAllowOption `json:"auto_allow_options,omitempty"`
	// The original call's connector context and owner mark (connector_call_origin.go), restored for actions.do.
	connectorCallOriginMeta
}

type extSettingDurableArgs struct {
	Action string          `json:"action"`
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value,omitempty"`
	ID     string          `json:"id,omitempty"`
}

type extSettingDurableMeta struct {
	Proposal       string `json:"proposal"`
	ExpectedDigest string `json:"expected_digest"`
}

type extSubscriptionExpected struct {
	Label           string               `json:"label"`
	SourceName      string               `json:"source_name,omitempty"`
	IntervalSeconds int                  `json:"interval_seconds,omitempty"`
	DailyAt         string               `json:"daily_at,omitempty"`
	ToInbox         bool                 `json:"to_inbox,omitempty"`
	ToKB            bool                 `json:"to_kb,omitempty"`
	TriageRules     string               `json:"triage_rules,omitempty"`
	FallbackTier    string               `json:"fallback_tier,omitempty"`
	Recipe          subscriptions.Recipe `json:"recipe"`
}

type extSubscriptionDurableMeta struct {
	TargetID         string                  `json:"target_id,omitempty"`
	ExpectedRevision int64                   `json:"expected_revision,omitempty"`
	BeforeIDs        []string                `json:"before_ids,omitempty"`
	ResolvedRecipe   *subscriptions.Recipe   `json:"resolved_recipe,omitempty"`
	PatchRecipe      *subscriptions.Recipe   `json:"patch_recipe,omitempty"`
	ExpectedAfter    extSubscriptionExpected `json:"expected_after"`
	HasDryRun        bool                    `json:"has_dry_run,omitempty"`
	Warnings         json.RawMessage         `json:"warnings,omitempty"`
	DeleteData       bool                    `json:"delete_data,omitempty"`
}

func buildConnectorDurable(
	by asker,
	name string,
	prep *connector.PreparedAction,
	origin connectorCallOrigin,
	class proto.DecisionClass,
	confirmEach, privacyReview, canFollow bool,
	cardSummary, moveSummary string,
	ix proto.Interaction,
	denied, unanswered string,
) *approval.Durable {
	if prep == nil {
		return nil
	}
	d, err := approval.NewDurable(approval.FamilyExtConnector, name, prep.Input())
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(extConnectorDurableMeta{
		ConnectorID:             prep.ConnectorID(),
		ConfirmEach:             confirmEach,
		PrivacyReview:           privacyReview,
		CanFollow:               canFollow,
		ThroughSummary:          prep.ThroughSummary(),
		ExpectedMoveSummary:     moveSummary,
		CardSummary:             cardSummary,
		PayloadHashVersion:      1,
		ApprovedPayloadHash:     prep.ApprovedPayloadHash(),
		AutoAllowOptions:        ix.AutoAllowOptions,
		connectorCallOriginMeta: origin.meta(),
	})
	if err != nil {
		return nil
	}
	d = d.WithOrigin(by.machine, by.session).
		WithPolicy(class, privacyReview, false).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithOutcomeText("", denied, unanswered)
	return &d
}

func buildSettingDurable(
	machineID, sessionID string,
	action, key, id string,
	value json.RawMessage,
	proposal, expectedDigest string,
	sensitive bool,
	ix proto.Interaction,
	replacement, denied, unanswered string,
) *approval.Durable {
	// Never persist secret setting values. mail.accounts add collects its password
	// interactively on confirmation (r.Values), never in value, and still passes
	// the credential scanner below as defense in depth.
	if sensitive && key != "mail.accounts" {
		return nil
	}
	rawArgs, err := json.Marshal(extSettingDurableArgs{Action: action, Key: key, Value: value, ID: id})
	if err != nil {
		return nil
	}
	d, err := approval.NewDurable(approval.FamilyExtSetting, "persona_settings", rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(extSettingDurableMeta{
		Proposal:       proposal,
		ExpectedDigest: expectedDigest,
	})
	if err != nil {
		return nil
	}
	d = d.WithOrigin(machineID, sessionID).
		WithPolicy(ix.DecisionClass, ix.Private, sensitive).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

func buildSubscriptionDurable(
	by asker,
	a saveArgs,
	meta extSubscriptionDurableMeta,
	ix proto.Interaction,
	replacement, denied, unanswered string,
) *approval.Durable {
	sort.Strings(meta.BeforeIDs)
	rawArgs, err := json.Marshal(a)
	if err != nil {
		return nil
	}
	d, err := approval.NewDurable(approval.FamilyExtSubscription, "subscription_save", rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(meta)
	if err != nil {
		return nil
	}
	d = d.WithOrigin(by.machine, by.session).
		WithPolicy(ix.DecisionClass, ix.Private, false).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

// ExecuteDurableApproval runs a persisted extension-owned prepared approval after
// a manager restart, re-verifying expiry, privacy, policy, and current state
// before executing at most once.
func (h *Manager) ExecuteDurableApproval(ctx context.Context, d approval.Durable, r proto.Resolution) (string, error) {
	if h.drQuarantined() {
		return "", fmt.Errorf("%w: %s", approval.ErrNotApplied, assistantwire.CodeDRQuarantined)
	}
	if err := d.Validate(); err != nil {
		return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
	}
	if !d.ExpiresAt().IsZero() && !d.ExpiresAt().After(time.Now()) {
		return "", fmt.Errorf("%w: approval expired before execution", approval.ErrNotApplied)
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
	}
	switch d.Family() {
	case approval.FamilyExtConnector:
		return h.executeDurableConnector(ctx, d, r)
	case approval.FamilyExtSetting:
		return h.executeDurableSetting(ctx, d, r)
	case approval.FamilyExtSubscription:
		return h.executeDurableSubscription(ctx, d, r)
	default:
		return "", fmt.Errorf("%w: unsupported durable approval family %q", approval.ErrNotApplied, d.Family())
	}
}

func (h *Manager) executeDurableConnector(ctx context.Context, d approval.Durable, r proto.Resolution) (string, error) {
	var meta extConnectorDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil || meta.ConnectorID == "" {
		return "", fmt.Errorf("%w: invalid durable connector metadata", approval.ErrNotApplied)
	}
	by := asker{machine: d.MachineID(), session: d.SessionID()}
	inPrivacySpace := inSpace(h.askerCwd(by))
	ix := proto.Interaction{
		ID:            d.InteractionID(),
		MachineID:     d.MachineID(),
		SessionID:     d.SessionID(),
		Kind:          proto.IxPermission,
		ToolName:      d.ToolName(),
		ToolInput:     d.CanonicalArgs(),
		DecisionClass: d.DecisionClass(),
		OutwardWrite:  d.DecisionClass() == proto.DecisionOutward,
		Private:       d.Private() || meta.PrivacyReview || meta.ConfirmEach || inPrivacySpace,
	}
	if !r.UserAllowed() && !proto.MaintenanceAllowed(ix, r, time.Now()) && !(!meta.PrivacyReview && !meta.ConfirmEach && !d.Private() && !inPrivacySpace && proto.AutonomousAllowed(ix, r, time.Now())) {
		return "", fmt.Errorf("%w: owner confirmation is required", approval.ErrNotApplied)
	}
	if (meta.PrivacyReview || d.Private()) && r.Remembered {
		return "", fmt.Errorf("%w: outbound privacy review requires a fresh owner decision", approval.ErrNotApplied)
	}
	if h.connectors == nil {
		return "", fmt.Errorf("%w: connector registry is unavailable", approval.ErrNotApplied)
	}
	applyCtx := i18n.With(ctx, h.userLang())
	// Run as the original call (its CallContext and owner mark), not as the replaying request. A descriptor from
	// before these fields decodes to no CallContext and no owner mark: nothing is invented.
	applyCtx = meta.origin().restore(applyCtx)
	if meta.ConfirmEach || inSpace(h.askerCwd(by)) {
		applyCtx = connector.ConfirmEach(applyCtx)
	}
	canonicalArgs := d.CanonicalArgs()
	sentPayloadHash := connector.PayloadHash(meta.ConnectorID, d.ToolName(), canonicalArgs)
	legacyNoHash := meta.PayloadHashVersion == 0 && meta.ApprovedPayloadHash == ""
	if legacyNoHash {
		h.logf("extmgr: legacy durable connector %s (%s) has no payload hash commitment", d.ToolName(), d.InteractionID())
	} else {
		if err := visiblewrite.VerifyPayloadHash(meta.ApprovedPayloadHash, sentPayloadHash); err != nil {
			return "", fmt.Errorf("%w: %w", approval.ErrNotApplied, err)
		}
	}
	applyTrace := &sentTrace{by: by, card: d.InteractionID(), answeredBy: r.AnsweredBy}
	applyCtx = context.WithValue(applyCtx, sentTraceKey{}, applyTrace)

	switch d.ToolName() {
	case mailwire.ToolMove:
		if h.mail == nil {
			return "", fmt.Errorf("%w: mail is not available", approval.ErrNotApplied)
		}
		freshSummary, freshMove, err := h.mail.PrepareMove(applyCtx, d.CanonicalArgs())
		if err != nil {
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, mailMoveError(applyCtx, err))
		}
		if meta.ExpectedMoveSummary == "" || freshSummary != meta.ExpectedMoveSummary {
			return "", fmt.Errorf("%w: mail_move target changed since the approval card was prepared", approval.ErrStale)
		}
		applyCtx = context.WithValue(applyCtx, mailMoveKey{}, &mailMoveCall{apply: freshMove, summary: freshSummary})
	case mailwire.ToolSend:
		if mailHasAttachments(d.ToolName(), d.CanonicalArgs()) && (!meta.ConfirmEach || !r.UserAllowed() || r.Remembered) {
			return "", fmt.Errorf("%w: fresh approval required for attachments", approval.ErrNotApplied)
		}
		if h.mail == nil {
			return "", fmt.Errorf("%w: mail is not available", approval.ErrNotApplied)
		}
		if _, err := h.mail.SendSummary(d.CanonicalArgs()); err != nil {
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
		}
	}

	pick, picked := autoAllowPick(r, meta.AutoAllowOptions)
	picked = picked && !meta.PrivacyReview && !d.Private() && connector.WorkspaceOperation(d.ToolName()) == ""
	var (
		res      proto.ToolResult
		applyErr error
		handled  bool
	)
	if picked {
		res, handled, applyErr = h.applyDelegatedPick(applyCtx, meta.ConnectorID, d.ToolName(), d.CanonicalArgs(), meta.ApprovedPayloadHash, !legacyNoHash, pick)
	}
	if !handled {
		args := d.CanonicalArgs()
		if connector.WorkspaceOperation(d.ToolName()) == wire.WorkspaceOperationProposeUpdate {
			var err error
			args, err = restoreWorkspaceChange(args)
			if err != nil {
				return "", approval.ErrNotApplied
			}
		}
		res, applyErr = h.applyConnector(applyCtx, by, d.ToolName(), args, d.ExpiresAt(), r, func(checked context.Context) (proto.ToolResult, error) {
			through := connector.LetThrough{Kind: connector.ThroughCard, Summary: meta.ThroughSummary}
			if !legacyNoHash {
				return h.connectors.ApplyApprovedVerified(checked, meta.ConnectorID, d.ToolName(), args, meta.ApprovedPayloadHash, through)
			}
			return h.connectors.ApplyApproved(checked, meta.ConnectorID, d.ToolName(), args, through)
		})
	}
	if applyErr != nil {
		if errors.Is(applyErr, connector.ErrPrecheckFailed) || errors.Is(applyErr, connector.ErrAlreadyApplied) {
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, applyErr)
		}
		return "", applyErr
	}
	if picked {
		h.grantAutoAllow(applyCtx, meta.ConnectorID, d.ToolName(), d.CanonicalArgs(), d.InteractionID(), cmpOr(meta.CardSummary, meta.ThroughSummary), pick)
	}
	if meta.CanFollow && r.Always && r.AnsweredBy == "" && !r.Remembered && !r.Late && !meta.PrivacyReview && !d.Private() {
		if freshRule, ok := h.clubFollowCardRule(applyCtx, by, d.ToolName(), d.CanonicalArgs()); ok {
			h.grantClubFollowCardRule(applyCtx, freshRule, cmpOr(meta.CardSummary, meta.ThroughSummary))
		} else {
			h.logf("user rules: club follow-up rule no longer eligible for %s", d.ToolName())
		}
	}
	text, _ := toolText(res)
	return text, nil
}

func (h *Manager) executeDurableSetting(ctx context.Context, d approval.Durable, r proto.Resolution) (string, error) {
	ix := proto.Interaction{
		ID:            d.InteractionID(),
		MachineID:     d.MachineID(),
		SessionID:     d.SessionID(),
		Kind:          proto.IxPermission,
		ToolName:      d.ToolName(),
		ToolInput:     d.CanonicalArgs(),
		DecisionClass: d.DecisionClass(),
		Private:       d.Private(),
	}
	if (!r.UserAllowed() && !(!d.Private() && proto.AutonomousAllowed(ix, r, time.Now()))) || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approval.ErrNotApplied)
	}
	var a extSettingDurableArgs
	if err := json.Unmarshal(d.CanonicalArgs(), &a); err != nil {
		return "", fmt.Errorf("%w: invalid durable setting arguments: %v", approval.ErrNotApplied, err)
	}
	var meta extSettingDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil || meta.Proposal == "" {
		return "", fmt.Errorf("%w: invalid durable setting metadata", approval.ErrNotApplied)
	}
	var current *selfSetting
	for _, candidate := range h.selfSettings(ctx) {
		if candidate.key == a.Key {
			candidate := candidate
			current = &candidate
			break
		}
	}
	if current == nil {
		return "", approval.ErrStale
	}
	var fresh *selfChange
	var err error
	switch {
	case a.Action == "set" && current.set != nil:
		fresh, err = current.set(ctx, a.Value)
	case a.Action == "add" && current.add != nil:
		fresh, err = current.add(ctx, a.Value)
	case a.Action == "remove" && current.remove != nil:
		fresh, err = current.remove(ctx, a.ID)
	default:
		return "", approval.ErrStale
	}
	if err != nil {
		return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
	}
	if fresh == nil || fresh.apply == nil || fresh.summary != meta.Proposal ||
		fresh.effectiveDigest(a.Key, a.Action, fresh.summary) != meta.ExpectedDigest {
		return "", fmt.Errorf("%s changed since the card was shown; nothing saved: get it again (%w)", a.Key, approval.ErrStale)
	}
	if !r.UserAllowed() && (len(fresh.fields) > 0 || (fresh.preview != nil && fresh.preview.redacted) || proto.SecretKey(a.Key) || a.Key == "mail.accounts") {
		return "", fmt.Errorf("%w: owner confirmation is required", approval.ErrNotApplied)
	}
	for _, f := range fresh.fields {
		if !f.Optional && strings.TrimSpace(r.Values[f.Key]) == "" {
			return "", fmt.Errorf("%w: %s was left empty on the phone: nothing changed", approval.ErrNotApplied, f.Label)
		}
	}
	out, err := fresh.apply(ctx, r.Values)
	if err == nil && a.Key == "extension."+iphoneExtensionID && !h.iphoneSomeAllowed() {
		out += "\n" + iphoneSetupHint
	}
	return out, err
}

func (h *Manager) executeDurableSubscription(ctx context.Context, d approval.Durable, r proto.Resolution) (string, error) {
	ix := proto.Interaction{
		ID:            d.InteractionID(),
		MachineID:     d.MachineID(),
		SessionID:     d.SessionID(),
		Kind:          proto.IxPermission,
		ToolName:      d.ToolName(),
		ToolInput:     d.CanonicalArgs(),
		DecisionClass: d.DecisionClass(),
		Private:       d.Private(),
	}
	if (!r.UserAllowed() && !(!d.Private() && proto.AutonomousAllowed(ix, r, time.Now()))) || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approval.ErrNotApplied)
	}
	if h.subs == nil {
		return "", fmt.Errorf("%w: subscriptions are not running", approval.ErrNotApplied)
	}
	var a saveArgs
	if err := json.Unmarshal(d.CanonicalArgs(), &a); err != nil {
		return "", fmt.Errorf("%w: invalid subscription arguments: %v", approval.ErrNotApplied, err)
	}
	var meta extSubscriptionDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil {
		return "", fmt.Errorf("%w: invalid subscription metadata: %v", approval.ErrNotApplied, err)
	}
	switch a.Action {
	case "create":
		if meta.ResolvedRecipe == nil {
			return "", fmt.Errorf("%w: missing subscription recipe", approval.ErrNotApplied)
		}
		p, err := a.patch(1, nil)
		if err != nil {
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
		}
		currentSource := h.cachedSource(ctx, a.Connector, a.Source)
		if currentSource == nil {
			return "", approval.ErrStale
		}
		currentMin := 0
		if currentSource.MinIntervalSeconds != nil {
			currentMin = *currentSource.MinIntervalSeconds
		}
		currentBase := subscriptions.Subscription{
			Connector: a.Connector, Source: a.Source, SourceName: currentSource.Name,
			Label: currentSource.Name, Recipe: *meta.ResolvedRecipe,
			IntervalSeconds: subscriptions.DefaultInterval(meta.ResolvedRecipe.Mode, currentMin), SourceMin: currentMin,
		}
		if meta.ResolvedRecipe.Mode == wire.ConnectorSubscriptionModeSnapshot {
			currentBase.DailyAt = "08:00"
		}
		currentAfter := subscriptions.Patched(currentBase, p)
		if currentAfter.Label != meta.ExpectedAfter.Label || currentAfter.SourceName != meta.ExpectedAfter.SourceName ||
			currentAfter.IntervalSeconds != meta.ExpectedAfter.IntervalSeconds || currentAfter.DailyAt != meta.ExpectedAfter.DailyAt ||
			!subscriptions.SameRecipe(currentAfter.Recipe, meta.ExpectedAfter.Recipe) {
			return "", approval.ErrStale
		}
		beforeSet := make(map[string]bool, len(meta.BeforeIDs))
		for _, id := range meta.BeforeIDs {
			beforeSet[id] = true
		}
		existing, _, err := h.subs.List(ctx, subscriptions.Filter{Connector: a.Connector})
		if err != nil {
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
		}
		for _, candidate := range existing {
			if candidate.Source == a.Source && candidate.Label == meta.ExpectedAfter.Label && !beforeSet[candidate.ID] {
				return "", approval.ErrStale
			}
		}
		created, err := h.subs.Create(ctx, subscriptions.CreateRequest{
			Connector: a.Connector, Source: a.Source, Recipe: meta.PatchRecipe, Label: deref(a.Label),
		}, subscriptionActor)
		if err != nil {
			return "", err
		}
		p.Label = nil
		if !emptyPatch(created, p) {
			p.Revision = created.Revision
			if created, err = h.subs.Update(ctx, created.ID, p, subscriptionActor); err != nil {
				return subscriptionApplyJSON(map[string]any{"saved": true, "subscription": nil,
					"warning": "made with both destinations off; its other settings failed: " + err.Error()})
			}
		}
		out := map[string]any{"saved": true, "subscription": subscriptionLine(created),
			"undo": "subscription_save with action delete (the user confirms again)"}
		if len(meta.Warnings) > 0 {
			out["warnings"] = meta.Warnings
		}
		return subscriptionApplyJSON(out)

	case "update":
		p, err := a.patch(meta.ExpectedRevision, meta.PatchRecipe)
		if err != nil {
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
		}
		current, _, err := h.subs.Get(ctx, meta.TargetID)
		if err != nil {
			if subscriptionConflict(err) {
				return "", approval.ErrStale
			}
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
		}
		if current.Revision != meta.ExpectedRevision {
			return "", approval.ErrStale
		}
		currentAfter := subscriptions.Patched(current, p)
		if currentAfter.Label != meta.ExpectedAfter.Label || currentAfter.IntervalSeconds != meta.ExpectedAfter.IntervalSeconds ||
			currentAfter.DailyAt != meta.ExpectedAfter.DailyAt || currentAfter.ToInbox != meta.ExpectedAfter.ToInbox ||
			currentAfter.ToKB != meta.ExpectedAfter.ToKB || currentAfter.TriageRules != meta.ExpectedAfter.TriageRules ||
			currentAfter.FallbackTier != meta.ExpectedAfter.FallbackTier || !subscriptions.SameRecipe(currentAfter.Recipe, meta.ExpectedAfter.Recipe) {
			return "", approval.ErrStale
		}
		p.Revision = current.Revision
		saved, err := h.subs.Update(ctx, current.ID, p, subscriptionActor)
		if subscriptionConflict(err) {
			return "", approval.ErrStale
		}
		if err != nil {
			return "", err
		}
		out := map[string]any{"saved": true, "subscription": subscriptionLine(saved), "previous": previousOf(current, p),
			"undo": "subscription_save update with previous and the new revision puts it back (the user confirms again)"}
		if meta.HasDryRun {
			if len(meta.Warnings) > 0 {
				out["warnings"] = meta.Warnings
			}
			out["existing"] = cmpOr(p.Existing, subscriptions.ExistingDigest)
		}
		return subscriptionApplyJSON(out)

	case "delete":
		current, _, err := h.subs.Get(ctx, meta.TargetID)
		if err != nil {
			if subscriptionConflict(err) {
				return "", approval.ErrStale
			}
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
		}
		if current.Revision != meta.ExpectedRevision {
			return "", approval.ErrStale
		}
		if err := h.subs.DeleteAt(ctx, current.ID, current.Revision, meta.DeleteData, subscriptionActor); err != nil {
			if subscriptionConflict(err) {
				return "", approval.ErrStale
			}
			return "", err
		}
		return subscriptionApplyJSON(map[string]any{"saved": true, "deleted": current.ID, "deleted_data": meta.DeleteData})

	default:
		return "", fmt.Errorf("%w: unsupported subscription action %q", approval.ErrNotApplied, a.Action)
	}
}
