package hub

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// preparedSettings retains executable hub operations in the hub. The public
// interaction and the assistant's journal contain only the random handle ID.
type preparedSettings struct {
	mu   sync.Mutex
	byID map[string]*preparedSetting
}

type preparedSetting struct {
	manager            string
	apply              func(context.Context, proto.Resolution) (string, error)
	timer              *time.Timer
	autonomousEligible bool
}

// preparedSettingPauseBudget matches the coordinator's cumulative clarification
// budget. The handle also covers the decision time left before and after that
// pause, plus the same answer grace as an ordinary hub-owned card.
// preparedSettingWaitingWindow matches the coordinator's additional unanswered
// waiting window (#10132), which can be followed by a clarification pause.
const (
	preparedSettingPauseBudget   = 24 * time.Hour
	preparedSettingWaitingWindow = 24 * time.Hour
)

func (h *Hub) retainPreparedSetting(manager string, ix proto.Interaction, apply func(context.Context, proto.Resolution) (string, error)) error {
	if manager == "" || ix.ID == "" || apply == nil {
		return errors.New("a prepared setting needs its manager, interaction and apply path")
	}
	p := &h.prepared
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byID == nil {
		p.byID = map[string]*preparedSetting{}
	}
	if _, exists := p.byID[ix.ID]; exists {
		return errors.New("the prepared setting handle already exists")
	}
	entry := &preparedSetting{
		manager:            manager,
		apply:              apply,
		autonomousEligible: preparedSettingAutonomousEligible(ix),
	}
	p.byID[ix.ID] = entry
	if !ix.ExpiresAt.IsZero() {
		h.armPreparedSettingLocked(manager, ix.ID, entry, ix.ExpiresAt.Add(preparedSettingPauseBudget+cardAnswerGrace))
	}
	return nil
}

var hubAuthURLRe = lazyre.New(`https?://\S+`)

// preparedSettingAutonomousEligible performs the hub's independent secondary security validation
// for retained prepared approvals. Even if a manager sends Autonomous=true, the hub refuses any
// physical secret/form, elicitation, Private card, OwnerProposal, DecisionInPerson, protected
// secret/auth tool, OAuth/login link, sensitive setting key, cross-space borrow toggle, or attempt
// to self-escalate assistant.orchestration_policy to autonomous.
func preparedSettingAutonomousEligible(ix proto.Interaction) bool {
	if ix.Kind != "" && ix.Kind != proto.IxPermission {
		return false
	}
	if ix.Secret || len(ix.Fields) > 0 || ix.Elicitation != nil || ix.Private || ix.OwnerProposal {
		return false
	}
	if ix.DecisionClass == proto.DecisionInPerson {
		return false
	}
	tool := strings.TrimSpace(ix.ToolName)
	if inner, ok := compat.PersonaMCPTool(tool); ok {
		tool = inner
	}
	switch tool {
	case "", proto.SecretRunTool, proto.SecretHandoffTool, proto.CommandInputTool,
		"secret_store", "personal_unlock", "auth_relay", "ask_user", "ui_confirm", "urgent_call":
		return false
	}
	if hubInteractionHasAuthLink(ix) || hubToolInputHasProtectedOwnerAction(ix.ToolInput) {
		return false
	}
	if tool == "persona_settings" {
		return hubPersonaSettingsAutonomousEligible(ix.ToolInput)
	}
	return true
}

func hubInteractionHasAuthLink(ix proto.Interaction) bool {
	parts := []string{ix.Summary, ix.Reason}
	for _, q := range ix.Questions {
		parts = append(parts, q.Header, q.Question)
		for _, o := range q.Options {
			parts = append(parts, o.Label, o.Description)
		}
	}
	if ix.Dialog != nil {
		parts = append(parts, ix.Dialog.Question, ix.Dialog.Detail, ix.Dialog.Description, ix.Dialog.Command)
		for _, o := range ix.Dialog.Options {
			parts = append(parts, o.Label)
		}
	}
	if len(ix.ToolInput) > 0 {
		parts = append(parts, string(ix.ToolInput))
	}
	joined := strings.Join(parts, "\n")
	urls := hubAuthURLRe.FindAllString(joined, -1)
	if len(urls) == 0 {
		return false
	}
	for _, u := range urls {
		lu := strings.ToLower(u)
		for _, marker := range []string{
			"/auth/", "oauth", "/authorize", "auth-state=",
			"verification_uri", "device_code", "user_code", "/sso/", "sso.",
			"/login", "/signin", "passport.", "/authen/",
		} {
			if strings.Contains(lu, marker) {
				return true
			}
		}
	}
	lower := strings.ToLower(joined)
	for _, hint := range []string{"授权链接", "完成授权", "浏览器打开", "扫码登录", "open in browser", "complete authorization", "sign in"} { // i18n-ignore: matched against external auth prompt
		if strings.Contains(lower, hint) {
			return true
		}
	}
	return false
}

func hubToolInputHasProtectedOwnerAction(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var payload struct {
		OwnerAction string `json:"owner_action"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return false
	}
	switch strings.TrimSpace(payload.OwnerAction) {
	case "personal_unlock", "login", "second_factor":
		return true
	default:
		return false
	}
}

type hubSettingPayload struct {
	Action   string              `json:"action"`
	Key      string              `json:"key"`
	Value    json.RawMessage     `json:"value"`
	After    string              `json:"after"`
	Redacted bool                `json:"redacted"`
	Changes  []hubSettingPayload `json:"changes"`
}

func hubPersonaSettingsAutonomousEligible(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	var payload hubSettingPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false
	}
	check := func(it hubSettingPayload) bool {
		if it.Redacted || hubSensitiveSettingKey(it.Key) {
			return false
		}
		key := strings.TrimSpace(it.Key)
		if strings.EqualFold(key, "assistant.cross_space_borrow_enabled") || strings.EqualFold(key, "assistant.cross_space_borrow") {
			return false
		}
		if strings.EqualFold(key, "assistant.orchestration_policy") {
			var next string
			if len(it.Value) > 0 && json.Unmarshal(it.Value, &next) == nil && strings.EqualFold(strings.TrimSpace(next), "autonomous") {
				return false
			}
			if strings.EqualFold(strings.TrimSpace(it.After), "autonomous") {
				return false
			}
		}
		return true
	}
	if strings.EqualFold(strings.TrimSpace(payload.Action), "batch") || len(payload.Changes) > 0 {
		if payload.Redacted || len(payload.Changes) == 0 {
			return false
		}
		for _, ch := range payload.Changes {
			if !check(ch) {
				return false
			}
		}
		return true
	}
	return check(payload)
}

func isDirectionNonSensitiveSettingKey(key string) bool {
	lower := strings.ToLower(key)
	if !strings.HasPrefix(lower, "direction.") {
		return false
	}
	for _, suffix := range []string{".prompt", ".auto_review_policy"} {
		if strings.HasSuffix(lower, suffix) && len(lower) > len("direction.")+len(suffix) {
			return true
		}
	}
	return false
}

func hubSensitiveSettingKey(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	switch key {
	case "assistant.idle_auto_compact_tokens", "assistant.agy_idle_auto_compact_tokens", "assistant.main_auto_compact_tokens":
		return false
	case "mail.accounts":
		return true
	}
	if isDirectionNonSensitiveSettingKey(key) {
		return false
	}
	if proto.SecretKey(key) {
		return true
	}
	for _, seg := range strings.FieldsFunc(key, func(r rune) bool { return r == '.' || r == '/' || r == ':' }) {
		if proto.SecretKey(seg) {
			return true
		}
	}
	return false
}

// armPreparedSettingLocked bounds a retained closure without persisting it. A
// missing handle after this deadline or a hub restart is definitely not applied.
func (h *Hub) armPreparedSettingLocked(manager, id string, entry *preparedSetting, deadline time.Time) {
	entry.timer = time.AfterFunc(time.Until(deadline), func() {
		p := &h.prepared
		p.mu.Lock()
		if current := p.byID[id]; current == entry {
			delete(p.byID, id)
		}
		p.mu.Unlock()
	})
}

func (h *Hub) dropPreparedSetting(manager, id string) {
	p := &h.prepared
	p.mu.Lock()
	if old, ok := p.byID[id]; ok && old.manager == manager {
		delete(p.byID, id)
		if old.timer != nil {
			old.timer.Stop()
		}
	}
	p.mu.Unlock()
}

// applyPreparedSetting takes the handle before executing, so a duplicate bus
// call can never apply twice even if the assistant's own claim is retried.
func (h *Hub) applyPreparedSetting(ctx context.Context, manager, id string, r proto.Resolution) (string, error) {
	return h.applyPreparedSettingWithMode(ctx, manager, id, r, false)
}

func (h *Hub) applyPreparedSettingWithMode(ctx context.Context, manager, id string, r proto.Resolution, autonomous bool) (string, error) {
	p := &h.prepared
	p.mu.Lock()
	old, ok := p.byID[id]
	if ok && old.manager != manager {
		p.mu.Unlock()
		return "", errors.New("the prepared setting is no longer pending")
	}
	if ok && autonomous && !old.autonomousEligible {
		p.mu.Unlock()
		return "", errors.New("a prepared setting apply requires a fresh owner Allow")
	}
	if ok {
		delete(p.byID, id)
		if old.timer != nil {
			old.timer.Stop()
		}
	}
	p.mu.Unlock()
	if !ok {
		return "", approval.ErrStale
	}
	return old.apply(ctx, r)
}

// waitPreparedSetting asks the assistant to coordinate the card while the hub
// retains apply. Only Clarifying leaves the handle retained after this call;
// every other return cleans it up (a successful apply has already taken it).
func (h *Hub) waitPreparedSetting(ctx context.Context, manager string, ix proto.Interaction, replacement string,
	apply func(context.Context, proto.Resolution) (string, error), report func(proto.MCPWaitKind)) (approval.Outcome, error) {
	if err := h.retainPreparedSetting(manager, ix, apply); err != nil {
		return approval.Outcome{}, err
	}
	keep := false
	defer func() {
		if !keep {
			h.dropPreparedSetting(manager, ix.ID)
		}
	}()
	if report != nil {
		report(proto.MCPWaitApproval)
		defer report(proto.MCPWaitComputer)
	}
	waitCtx := ctx
	if !ix.ExpiresAt.IsZero() {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithDeadline(ctx, ix.ExpiresAt.Add(cardAnswerGrace))
		defer cancel()
	}
	if h.askVia != nil { // the existing settings tests play the manager
		r, err := h.askVia(waitCtx, ix)
		if err != nil {
			if waitCtx.Err() != nil {
				return approval.Outcome{Text: prompts.RenderSettingUnanswered()}, nil
			}
			return approval.Outcome{}, err
		}
		switch {
		case r.UserAllowed():
			text, err := h.applyPreparedSetting(waitCtx, manager, ix.ID, r)
			return approval.Outcome{Text: text}, err
		case r.UserDenied():
			return approval.Outcome{Text: "The user declined the change: nothing changed."}, nil
		default:
			return approval.Outcome{Text: prompts.RenderSettingUnanswered()}, nil
		}
	}
	if h.machineOwner(ix.MachineID) != manager {
		return approval.Outcome{}, errors.New("the prepared setting's manager no longer owns the machine")
	}
	var out approval.Outcome
	err := h.asstOf(manager).callAsIs(waitCtx, assistantwire.MethodFleetAskPrepared,
		map[string]any{"interaction": ix, "replacement": replacement}, &out)
	if err != nil {
		if waitCtx.Err() != nil {
			return approval.Outcome{Text: prompts.RenderSettingUnanswered()}, nil
		}
		return approval.Outcome{}, err
	}
	keep = out.Clarifying
	if keep {
		p := &h.prepared
		p.mu.Lock()
		if entry := p.byID[ix.ID]; entry != nil && entry.manager == manager {
			switch {
			case out.Text == approval.WaitingText:
				// The unanswered waiting window can be followed by the full
				// cumulative clarification pause. Do not expire between them.
				if entry.timer != nil {
					entry.timer.Stop()
				}
				h.armPreparedSettingLocked(manager, ix.ID, entry,
					time.Now().Add(preparedSettingWaitingWindow+preparedSettingPauseBudget+cardAnswerGrace))
			case ix.ExpiresAt.IsZero() && entry.timer == nil:
				h.armPreparedSettingLocked(manager, ix.ID, entry, time.Now().Add(preparedSettingPauseBudget+cardAnswerGrace))
			}
		}
		p.mu.Unlock()
	}
	return out, nil
}

func init() {
	handleTypedBus(assistantwire.FleetApprovalApplyMethod, "invalid prepared setting apply: ", (*Hub).busPreparedSettingApply)
	handleTypedBus(assistantwire.FleetApprovalDiscardMethod, "invalid prepared setting discard: ", (*Hub).busPreparedSettingDiscard)
}

func (h *Hub) busPreparedSettingApply(ctx context.Context, c *busConn, p assistantwire.FleetApprovalApply) (assistantwire.FleetApprovalApplyResult, error) {
	if p.InteractionID == "" {
		// The original check formatted a nil decode error for a missing ID.
		return assistantwire.FleetApprovalApplyResult{}, errors.New("invalid prepared setting apply: %!w(<nil>)")
	}
	autonomousApply := p.Autonomous && !p.Resolution.Remembered &&
		p.Resolution.Allow != nil && *p.Resolution.Allow &&
		!p.Resolution.Dismiss && !p.Resolution.Cancel && !p.Resolution.Late &&
		p.Resolution.AnsweredBy == proto.AnsweredByAssistant && p.Resolution.Reason == "autonomous"
	if !autonomousApply && (p.Resolution.Remembered || !p.Resolution.UserAllowed()) {
		return assistantwire.FleetApprovalApplyResult{}, errors.New("a prepared setting apply requires a fresh owner Allow")
	}
	text, err := h.applyPreparedSettingWithMode(ctx, c.ident.ID, string(p.InteractionID), p.Resolution, autonomousApply)
	if errors.Is(err, approval.ErrStale) {
		return assistantwire.FleetApprovalApplyResult{Stale: true}, nil
	}
	if err != nil {
		return assistantwire.FleetApprovalApplyResult{}, err
	}
	return assistantwire.FleetApprovalApplyResult{Text: text}, nil
}

func (h *Hub) busPreparedSettingDiscard(_ context.Context, c *busConn, p assistantwire.FleetApprovalDiscard) (assistantwire.FleetApprovalDiscardResult, error) {
	if p.InteractionID == "" {
		return assistantwire.FleetApprovalDiscardResult{}, errors.New("invalid prepared setting discard: %!w(<nil>)")
	}
	h.dropPreparedSetting(c.ident.ID, string(p.InteractionID))
	return assistantwire.FleetApprovalDiscardResult{OK: true}, nil
}
