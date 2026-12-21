package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	outboundApprovalCompositeOneShot = outboundvoice.KindCompositeOneShot
	compositeOneShotTTL              = 30 * time.Minute
	compositeOneShotMaxGrants        = 256
)

// compositeBotMessage declares an exact downstream CLI bot group message previewed
// on a decision option and pre-approved as a single-use, short-TTL one-shot grant
// only when the owner manually chooses that option.
// P0 invariant: strictly channel="larkcli", identity="bot", exact oc_ group target.
type compositeBotMessage struct {
	Channel           string   `json:"channel"`
	Identity          string   `json:"identity"`
	Target            string   `json:"target"`
	Text              string   `json:"text"`
	PlainTextMentions []string `json:"plain_text_mentions,omitempty"`
}

type noCompositeOneShotKey struct{}

// withoutCompositeOneShot marks non-card / non-human decision settlement paths
// (such as AI task_decided, batch confirm, briefing buttons, or chat-text matching)
// so they can never mint a composite one-shot outbound send grant.
func withoutCompositeOneShot(ctx context.Context) context.Context {
	return context.WithValue(ctx, noCompositeOneShotKey{}, true)
}

func compositeOneShotSuppressed(ctx context.Context) bool {
	suppressed, _ := ctx.Value(noCompositeOneShotKey{}).(bool)
	return suppressed
}

func normalizeCompositeMessageText(s string) string {
	return outboundvoice.NormalizeCompositeMessageText(s)
}

func validateCompositeBotMessage(m *compositeBotMessage) (*compositeBotMessage, error) {
	if m == nil {
		return nil, nil
	}
	target, wire, plainLabels, err := outboundvoice.ValidateCompositeBotMessageFields(m.Channel, m.Identity, m.Target, m.Text)
	if err != nil {
		return nil, err
	}
	return &compositeBotMessage{Channel: "larkcli", Identity: "bot", Target: target, Text: wire, PlainTextMentions: plainLabels}, nil
}

func cloneCompositeBotMessages(in []*compositeBotMessage) []*compositeBotMessage {
	if len(in) == 0 {
		return nil
	}
	out := make([]*compositeBotMessage, len(in))
	hasAny := false
	for i, m := range in {
		if m != nil {
			cp := *m
			cp.PlainTextMentions = slices.Clone(m.PlainTextMentions)
			out[i] = &cp
			hasAny = true
		}
	}
	if !hasAny {
		return nil
	}
	return out
}

func optionFollowUpMessage(a *acceptAsk, idx int) *compositeBotMessage {
	if a == nil || idx < 0 || idx >= len(a.OptionFollowUps) {
		return nil
	}
	return a.OptionFollowUps[idx]
}

func hasOptionFollowUps(a *acceptAsk) bool {
	if a == nil {
		return false
	}
	for _, m := range a.OptionFollowUps {
		if m != nil {
			return true
		}
	}
	return false
}

func formatCompositeFollowUpPreview(l i18n.Lang, idx int, label string, m *compositeBotMessage, targetDisplay string, markdown bool) string {
	if m == nil {
		return ""
	}
	var escape func(string) string
	if markdown {
		escape = botcard.EscapeMarkdown
	}
	return outboundvoice.FormatCompositeFollowUpPreview(l, idx, label, m.Channel, m.Identity, m.Target, m.Text, m.PlainTextMentions, targetDisplay, escape)
}

func formatCompositeFollowUpCardNotice(l i18n.Lang, a *acceptAsk, targetDisplay func(*compositeBotMessage) string) string {
	if !hasOptionFollowUps(a) {
		return ""
	}
	var targets []string
	for i := range a.Options {
		m := optionFollowUpMessage(a, i)
		if m == nil {
			continue
		}
		disp := m.Target
		if targetDisplay != nil {
			if resolved := targetDisplay(m); resolved != "" {
				disp = resolved
			}
		}
		if !slices.Contains(targets, disp) {
			targets = append(targets, disp)
		}
	}
	if len(targets) == 0 {
		return ""
	}
	return i18n.T(l, "assistant-reports.decision_follow_up_notice", i18n.Args{
		"targets": strings.Join(targets, ", "),
	})
}

func formatCompositeFollowUpPlainLine(l i18n.Lang, m *compositeBotMessage) string {
	if m == nil {
		return ""
	}
	return outboundvoice.FormatCompositeFollowUpPlainLine(l, m.Channel, m.Identity, m.Target, m.Text, m.PlainTextMentions)
}

func formatCompositeFollowUpsSection(l i18n.Lang, a *acceptAsk, targetDisplay func(*compositeBotMessage) string, markdown bool) string {
	if !hasOptionFollowUps(a) {
		return ""
	}
	var blocks []string
	for i, o := range a.Options {
		m := optionFollowUpMessage(a, i)
		if m == nil {
			continue
		}
		disp := m.Target
		if targetDisplay != nil {
			if resolved := targetDisplay(m); resolved != "" {
				disp = resolved
			}
		}
		blocks = append(blocks, formatCompositeFollowUpPreview(l, i, o.Label, m, disp, markdown))
	}
	if len(blocks) == 0 {
		return ""
	}
	heading := i18n.T(l, "assistant-reports.decision_detail_follow_up_heading")
	if !markdown {
		heading = strings.Trim(heading, "*")
	}
	return heading + "\n" + strings.Join(blocks, "\n\n")
}

// compositeOneShotGrant is a single-use, short-TTL, exact-parameter authorization
// issued when the human owner manually selects a decision option carrying a previewed
// larkcli bot group follow_up_message.
type compositeOneShotGrant struct {
	ID                string
	TodoID            string
	DecisionID        string
	AskedAt           time.Time
	HubMachine        string
	OriginSession     string
	SupervisorSession string
	Channel           string
	Identity          string
	Target            string
	NormalizedText    string
	IssuedAt          time.Time
	ExpiresAt         time.Time
}

type compositeOneShotBook struct {
	mu     sync.Mutex
	grants map[string]*compositeOneShotGrant
	clock  func() time.Time // nil: time.Now().UTC(); tests override for TTL expiry
}

func (s *Service) oneShotNow() time.Time {
	if s.oneShot.clock != nil {
		return s.oneShot.clock().UTC()
	}
	return time.Now().UTC()
}

func (b *compositeOneShotBook) pruneLocked(now time.Time) {
	for id, g := range b.grants {
		if g == nil || !now.Before(g.ExpiresAt) {
			delete(b.grants, id)
		}
	}
}

// issueCompositeOneShot mints a single-use, short-TTL, exact-parameter grant for an
// option's previewed bot group message. Never issues on auto-take defaults, outside
// decisions, suppressed non-card paths, or anything outside larkcli/bot/oc_ group.
func (s *Service) issueCompositeOneShot(ctx context.Context, t Todo, a *acceptAsk, optionIdx int, decisionID string) *compositeOneShotGrant {
	if compositeOneShotSuppressed(ctx) || a == nil || a.ByDefault || a.OutsideID != "" || t.ID == "" {
		return nil
	}
	raw := optionFollowUpMessage(a, optionIdx)
	if raw == nil {
		return nil
	}
	valid, err := validateCompositeBotMessage(raw)
	if err != nil || valid == nil {
		if err != nil {
			s.logf("task %s: composite one-shot skipped: %v", t.ID, err)
		}
		return nil
	}
	normText := normalizeCompositeMessageText(valid.Text)
	if normText == "" {
		return nil
	}
	hubMachine := strings.TrimSpace(s.settings(ctx).MachineID)
	originSession := strings.TrimSpace(t.Origin)
	supervisorSession := ""
	if t.Supervision != nil {
		supervisorSession = strings.TrimSpace(t.Supervision.Supervisor)
	}
	now := s.oneShotNow()
	grant := &compositeOneShotGrant{
		ID:                "cos_" + randomHex(8),
		TodoID:            t.ID,
		DecisionID:        decisionID,
		AskedAt:           a.AskedAt,
		HubMachine:        hubMachine,
		OriginSession:     originSession,
		SupervisorSession: supervisorSession,
		Channel:           "larkcli",
		Identity:          "bot",
		Target:            valid.Target,
		NormalizedText:    normText,
		IssuedAt:          now,
		ExpiresAt:         now.Add(compositeOneShotTTL),
	}
	b := &s.oneShot
	b.mu.Lock()
	if b.grants == nil {
		b.grants = map[string]*compositeOneShotGrant{}
	}
	b.pruneLocked(now)
	// Replace any older unused grant for the same task so stale rounds cannot linger.
	for id, old := range b.grants {
		if old.TodoID == t.ID {
			delete(b.grants, id)
		}
	}
	for len(b.grants) >= compositeOneShotMaxGrants {
		var oldestID string
		var oldestExp time.Time
		for id, cur := range b.grants {
			if oldestExp.IsZero() || cur.ExpiresAt.Before(oldestExp) {
				oldestID, oldestExp = id, cur.ExpiresAt
			}
		}
		if oldestID == "" {
			break
		}
		delete(b.grants, oldestID)
	}
	b.grants[grant.ID] = grant
	cp := *grant
	b.mu.Unlock()
	return &cp
}

// revokeCompositeOneShotsForTodo drops any unused composite one-shot grants bound to todoID.
func (s *Service) revokeCompositeOneShotsForTodo(todoID string) {
	if todoID == "" {
		return
	}
	b := &s.oneShot
	b.mu.Lock()
	for id, g := range b.grants {
		if g == nil || g.TodoID == todoID {
			delete(b.grants, id)
		}
	}
	b.mu.Unlock()
}

func (s *Service) compositeOneShotScopeMatches(machine, session, activeTodo string, g *compositeOneShotGrant, cur Todo) bool {
	if session == "" || g == nil || g.TodoID == "" {
		return false
	}
	if activeTodo != "" {
		if activeTodo != g.TodoID {
			return false
		}
		for _, ag := range cur.Agents {
			if ag.SessionID == session && (ag.MachineID == machine || s.sameMachine(machine, ag.MachineID)) {
				return ag.active()
			}
		}
		return true
	}
	isSupervisor := g.SupervisorSession != "" && session == g.SupervisorSession ||
		g.OriginSession != "" && session == g.OriginSession
	if isSupervisor {
		if g.HubMachine != "" {
			return machine != "" && s.sameMachine(machine, g.HubMachine)
		}
		return true
	}
	return false
}

func compositeOneShotTodoActive(cur Todo, ok bool) bool {
	return ok && !cur.Cancelled() && cur.Supervision.state(cur) != reviewCancelled
}

func compositeOneShotParamMatches(channel, identity, target, normText string, g *compositeOneShotGrant) bool {
	if g == nil || channel != "larkcli" || identity != "bot" || !validMessageChat(target) || normText == "" {
		return false
	}
	return g.Channel == "larkcli" &&
		g.Identity == "bot" &&
		validMessageChat(g.Target) &&
		g.Target == target &&
		g.NormalizedText == normText
}

func (s *Service) compositeOneShotCandidates(now time.Time, channel, identity, target, normText string) []compositeOneShotGrant {
	b := &s.oneShot
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked(now)
	var out []compositeOneShotGrant
	for _, g := range b.grants {
		if !compositeOneShotParamMatches(channel, identity, target, normText, g) {
			continue
		}
		out = append(out, *g)
	}
	slices.SortFunc(out, func(a, b compositeOneShotGrant) int {
		if a.IssuedAt.Before(b.IssuedAt) {
			return -1
		}
		if a.IssuedAt.After(b.IssuedAt) {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// hasCompositeOneShot reports whether an unexpired, scope- and parameter-matched
// composite one-shot grant exists without consuming it.
func (s *Service) hasCompositeOneShot(machine, session, channel, identity, target, wireText string) (string, bool) {
	if session == "" || channel != "larkcli" || identity != "bot" || !validMessageChat(target) {
		return "", false
	}
	normText := normalizeCompositeMessageText(wireText)
	if normText == "" {
		return "", false
	}
	activeTodo := s.activeTodoOf(machine, session)
	now := s.oneShotNow()
	for _, cand := range s.compositeOneShotCandidates(now, channel, identity, target, normText) {
		cur, ok := s.todoNow(cand.TodoID)
		if !compositeOneShotTodoActive(cur, ok) {
			s.revokeCompositeOneShotsForTodo(cand.TodoID)
			continue
		}
		if s.compositeOneShotScopeMatches(machine, session, activeTodo, &cand, cur) {
			return cand.TodoID, true
		}
	}
	return "", false
}

// consumeCompositeOneShot atomically matches and deletes a single-use composite
// one-shot grant so concurrent or repeated sends can never reuse it.
func (s *Service) consumeCompositeOneShot(machine, session, channel, identity, target, wireText string) (compositeOneShotGrant, bool) {
	if session == "" || channel != "larkcli" || identity != "bot" || !validMessageChat(target) {
		return compositeOneShotGrant{}, false
	}
	normText := normalizeCompositeMessageText(wireText)
	if normText == "" {
		return compositeOneShotGrant{}, false
	}
	activeTodo := s.activeTodoOf(machine, session)
	now := s.oneShotNow()
	for _, cand := range s.compositeOneShotCandidates(now, channel, identity, target, normText) {
		cur, ok := s.todoNow(cand.TodoID)
		if !compositeOneShotTodoActive(cur, ok) {
			s.revokeCompositeOneShotsForTodo(cand.TodoID)
			continue
		}
		if !s.compositeOneShotScopeMatches(machine, session, activeTodo, &cand, cur) {
			continue
		}
		b := &s.oneShot
		b.mu.Lock()
		g, exists := b.grants[cand.ID]
		if !exists || g == nil || !now.Before(g.ExpiresAt) || !compositeOneShotParamMatches(channel, identity, target, normText, g) {
			if exists && (g == nil || !now.Before(g.ExpiresAt)) {
				delete(b.grants, cand.ID)
			}
			b.mu.Unlock()
			continue
		}
		cp := *g
		delete(b.grants, cand.ID)
		b.mu.Unlock()
		if curNow, okNow := s.todoNow(cp.TodoID); !compositeOneShotTodoActive(curNow, okNow) {
			s.revokeCompositeOneShotsForTodo(cp.TodoID)
			return compositeOneShotGrant{}, false
		}
		return cp, true
	}
	return compositeOneShotGrant{}, false
}

func compositeBotOption(options []assistantwire.InboxOutboundOption, target string) (*assistantwire.InboxOutboundOption, bool) {
	return outboundvoice.CompositeBotOption(options, target)
}

// waitOneShotPreparedCard preserves the pre-clarification contract for an
// operation without a live origin conversation. The original caller is the only
// terminal recipient: no clarification journal or conversation delivery starts.
func (s *Service) waitOneShotPreparedCard(ctx context.Context, ix proto.Interaction, op approvalops.Operation) (approvalops.Outcome, error) {
	var sourceFacts string
	if op.Durable != nil {
		sourceFacts = outboundvoice.DurableSourceFacts(op.Durable.Meta())
	}
	r, err := s.ask(outboundvoice.WithSourceFacts(ctx, sourceFacts), ix)
	if err != nil {
		return approvalops.Outcome{}, fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}
	switch {
	case r.UserAllowed() && (!proto.InternalMaintenanceApproval(ix) || !r.Remembered && time.Now().Before(ix.ExpiresAt)) || proto.MaintenanceAllowed(ix, r, time.Now()):
		if err := outboundvoice.ValidateVoiceGateResolution(ix, r, sourceFacts); err != nil {
			return approvalops.Outcome{}, fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
		}
		if err := ctx.Err(); err != nil {
			return approvalops.Outcome{Text: fmt.Sprintf("The change was approved after its caller stopped waiting: nothing changed (%v).", err)}, nil
		}
		text, err := op.Apply(ctx, r)
		switch {
		case errors.Is(err, approvalops.ErrStale):
			return approvalops.Outcome{Text: fmt.Sprintf("The setting or resource changed after this card was prepared. Nothing was applied; a fresh approval card is required. (%v)", err)}, nil
		case errors.Is(err, approvalops.ErrNotApplied):
			return approvalops.Outcome{Text: fmt.Sprintf("The approved change was not started: %v. Nothing was applied; correct the request or ask for a fresh approval before retrying.", err)}, nil
		case err != nil:
			return approvalops.Outcome{}, fmt.Errorf("the approved change's execution outcome is uncertain: %w; check the current state before retrying; do not assume it applied or that nothing changed", err)
		default:
			return approvalops.Outcome{Text: text}, nil
		}
	case r.UserDenied():
		text := op.Denied
		if text == "" {
			text = "The user declined the change: nothing changed."
		}
		if note := sanitizeOwnerDenyNote(r.Message); note != "" {
			text += " Owner note: " + note
		}
		return approvalops.Outcome{Text: text}, nil
	default:
		text := op.Unanswered
		if text == "" {
			text = prompts.RenderSettingUnanswered()
		}
		return approvalops.Outcome{Text: text}, nil
	}
}
