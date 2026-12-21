package assistant

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Policies (docs/assistant/inbox.md "Policies", #5747): the user says, for a chat, a sender or a repository, how its items are
// handled: the tier they get (always Needs you, FYI, noise) and what the AI twin does with them (takes them first, never
// touches them). A policy matches what a mute matches (mutesOf: the same tags, read off the item, the same for every
// source) and is decided here, in code, not by a model: the tier is set after triage (the model's or the rules'), so
// the summary and the title stay; the twin's part is read when the inbox escalates and queues. A mute wins over a
// policy (the item is filed); among policies the most specific tag wins (sender, then chat, then repository).

// inboxPoliciesKey is where the policies are kept.
const inboxPoliciesKey = "inbox_policies"

// What a policy does with the AI twin.
const (
	TwinFirst       = "first" // escalated even when not Needs you, and started before the others
	TwinNever       = "never" // never escalated: the item stays the user's
	AutoAgentAuto   = inboxautoagent.PolicyAutoAgentAuto
	AutoAgentManual = inboxautoagent.PolicyAutoAgentManual
)

// InboxPolicy is a policy the user set: items of Source tagged Tag = Value get Tier (when set), Twin (when set), and AutoAgent (when set).
type InboxPolicy struct {
	ID                 string    `json:"id"`
	Source             string    `json:"source"`
	SourceName         string    `json:"source_name,omitempty"` // listed only
	Tag                string    `json:"tag"`
	Value              string    `json:"value"`
	Name               string    `json:"name"`
	Tier               string    `json:"tier,omitempty"`       // action | fyi | noise; "" leaves the tier to triage
	Twin               string    `json:"twin,omitempty"`       // first | never; "" leaves the twin as configured
	AutoAgent          string    `json:"auto_agent,omitempty"` // auto | manual; "" follows global auto-start setting
	CreatedByExtension string    `json:"created_by_extension,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

var policyTagRank = []string{connector.TagSender, connector.TagChat, connector.TagRepo}

func (b *inboxBook) policyOf(it *InboxItem) *InboxPolicy {
	return inboxautoagent.SelectPolicy(b.policies, mutesOf(it), policyTagRank, it.Source,
		func(p *InboxPolicy) (string, string, string) {
			if p.CreatedByExtension != "" && !inboxExtRuleAllowsLocked(b, it) {
				return "", "", ""
			}
			return p.Source, p.Tag, p.Value
		},
		func(o MuteOption) (string, string) { return o.Tag, o.Value })
}

func (b *inboxBook) policyTwin(it *InboxItem) string { return policyTwinOf(it, b.policyOf(it)) }

// policyTwinOf is its twin under p, its policy (nil for none): a promise its connector made of the owner's keeps it theirs.
func policyTwinOf(it *InboxItem, p *InboxPolicy) string {
	if it.Connector != nil && it.Connector.OwnerPromise != nil {
		return TwinNever
	}
	if p != nil {
		return p.Twin
	}
	return ""
}

func (b *inboxBook) policyAutoAgent(it *InboxItem) string {
	if p := b.policyOf(it); p != nil && policyTwinOf(it, p) != TwinNever {
		return p.AutoAgent
	}
	return ""
}

// applyPolicyTier gives a just triaged item the tier its policy sets: when that changes the tier, the reason says
// which policy did (the model's summary and title stay); a tier that is not Needs you is not urgent. It says whether
// it changed the item; under b.mu.
func (b *inboxBook) applyPolicyTier(it *InboxItem) bool {
	p := tierPolicy(it, b.policyOf(it))
	if p == nil || it.Tier == p.Tier {
		return false
	}
	it.Tier, it.Reason = p.Tier, b.policyReason(p.Name)
	if it.Tier != TierAction {
		it.Urgent, it.ResponseTier = false, ""
	}
	return true
}

// tierPolicy is p, its policy (nil for none), if p sets its tier: never a main-chat handoff's, which is no request.
func tierPolicy(it *InboxItem, p *InboxPolicy) *InboxPolicy {
	if p == nil || p.Tier == "" || it.Source == "larkcli" && it.Kind == "bot_handoff" {
		return nil
	}
	return p
}

// policyReason is an item's reason when policy name set its tier.
func (b *inboxBook) policyReason(name string) string {
	return i18n.T(b.userLang(), "assistant-inbox.by_policy", i18n.Args{"name": name})
}

// applyPolicies gives the open triaged items the policies cover their tier (a policy set or changed now); items an
// event's conversation is handling keep theirs (it decides). Under b.mu. The writes are settled (inbox_rollback.go):
// an item whose row fails gets its old tier back, and setting the policy again gives it the new one.
func (b *inboxBook) applyPolicies(only map[string]bool) []*inboxWrite {
	var changed []*inboxWrite
	for _, it := range b.items {
		if only != nil && !only[it.ID] || !it.open() || it.Tier == "" || it.handled() {
			continue
		}
		if p := tierPolicy(it, b.policyOf(it)); p == nil || it.Tier == p.Tier {
			continue
		}
		w := beginWrite(it) // only the items it changes are snapshot
		b.applyPolicyTier(it)
		b.noteTriaged(it)
		b.settle(w)
		changed = append(changed, w)
	}
	return changed
}

// loadInboxPolicies reads the policies kept, joining any added before; false when the database could not be read.
func (s *Service) loadInboxPolicies(ctx context.Context) bool {
	st := s.store()
	if st == nil {
		return true
	}
	b := &s.inbox
	b.policiesMu.Lock()
	defer b.policiesMu.Unlock()
	var kept []InboxPolicy
	if _, err := st.Setting(ctx, inboxPoliciesKey, &kept); err != nil {
		s.logf("inbox: policies: %v", err)
		return false
	}
	b.mu.Lock()
	for _, p := range b.policies {
		if !slices.ContainsFunc(kept, func(k InboxPolicy) bool { return samePolicyTarget(k, p) }) {
			kept = append(kept, p)
		}
	}
	b.policies = kept
	b.mu.Unlock()
	return true
}

func samePolicyTarget(a, b InboxPolicy) bool {
	return a.Source == b.Source && a.Tag == b.Tag && a.Value == b.Value
}

// putPolicies keeps the given policies snapshot; the caller holds policiesMu. A nil store keeps them in memory only.
func (s *Service) putPolicies(ctx context.Context, policies []InboxPolicy) error {
	st := s.store()
	if st == nil {
		return nil
	}
	return st.PutSetting(ctx, inboxPoliciesKey, policies)
}

// setPolicy adds a policy or, when one for the same target is there (set by id or by target), changes its tier and
// twin to p's; a policy that then sets neither is removed. It persists before memory changes (a failed save changes
// nothing, a retry is idempotent), applies the tiers to the open items and returns the policy and how many it changed.
// When some of those items' rows fail, they keep their old tier and it returns errInboxNotPersisted: the policy stays
// kept, and setting it again (the same target, idempotent) applies it to them.
func (s *Service) setPolicy(ctx context.Context, p InboxPolicy) (InboxPolicy, int, error) {
	b := &s.inbox
	b.policiesMu.Lock()
	defer b.policiesMu.Unlock()
	now := time.Now().UTC()
	b.mu.Lock()
	next, p, found := inboxcontext.UpsertPolicy(b.policies, p,
		func(x InboxPolicy) bool { return x.ID != "" },
		func(x, in InboxPolicy) bool {
			return in.ID != "" && x.ID == in.ID || in.ID == "" && samePolicyTarget(x, in)
		},
		func(x, in InboxPolicy) (InboxPolicy, bool) {
			x.Tier, x.Twin, x.AutoAgent, x.CreatedByExtension, x.UpdatedAt = in.Tier, in.Twin, in.AutoAgent, in.CreatedByExtension, now
			return x, x.Tier == "" && x.Twin == "" && x.AutoAgent == ""
		},
		func(x *InboxPolicy) {
			x.ID, x.CreatedAt, x.UpdatedAt = fmt.Sprintf("p%d", time.Now().UnixNano()), now, now
		})
	b.mu.Unlock()
	if !found {
		return p, 0, errNoPolicy
	}
	if err := s.putPolicies(ctx, next); err != nil {
		return p, 0, err
	}
	b.mu.Lock()
	b.policies = next
	b.mu.Unlock()
	syncExtRuleVis(ctx, s)
	b.mu.Lock()
	changed := b.applyPolicies(inboxVisibleOnlyLocked(b, ctx))
	b.mu.Unlock()
	failed := s.saveWrites(ctx, changed, "its tier by a policy")
	reconcileInboxAutoStarts(ctx, s)
	if p.Twin == TwinFirst {
		s.handInbox(ctx) // what it covers may be the twin's now; the kept policy's twin part holds either way
	}
	if len(failed) > 0 {
		return p, 0, errInboxNotPersisted
	}
	return p, len(changed), nil
}

// removePolicy takes policies drop says yes to away; the items keep the tier they gave them (the next triage decides again).
func (s *Service) removePolicy(ctx context.Context, drop func(InboxPolicy) bool) (bool, error) {
	b := &s.inbox
	b.policiesMu.Lock()
	defer b.policiesMu.Unlock()
	b.mu.Lock()
	next := slices.DeleteFunc(slices.Clone(b.policies), drop)
	removed := len(next) != len(b.policies)
	b.mu.Unlock()
	if !removed {
		return false, nil
	}
	if err := s.putPolicies(ctx, next); err != nil {
		return true, err
	}
	b.mu.Lock()
	b.policies = next
	b.mu.Unlock()
	reconcileInboxAutoStarts(ctx, s)
	return true, nil
}

// listedPolicies are the policies with their source's name.
func (s *Service) listedPolicies() []InboxPolicy {
	b := &s.inbox
	b.mu.Lock()
	policies := slices.Clone(b.policies)
	b.mu.Unlock()
	for i := range policies {
		policies[i].SourceName = b.sourceName(policies[i].Source)
	}
	return policies
}

var errNoPolicyOption, errNoPolicy = i18n.ErrEnglish("inbox-errors.cannot_policy"), i18n.ErrEnglish("inbox-errors.no_policy")

func validatePolicyFields(tier, twin, autoAgent string) error {
	if key := inboxautoagent.ValidatePolicyFields(tier, twin, autoAgent); key != "" {
		return i18n.ErrEnglish(key)
	}
	return nil
}

func (s *Service) inboxPolicyRoutes() {
	savePolicy := func(ctx context.Context, p InboxPolicy) (any, error) {
		saved, applied, err := s.setPolicy(ctx, p)
		if err != nil {
			return nil, err
		}
		saved.SourceName, saved.CreatedByExtension = s.inbox.sourceName(saved.Source), inboxcontext.ShownCreator(ctx, saved.CreatedByExtension)
		return map[string]any{"policy": saved, "applied": applied}, nil
	}
	s.handle("GET /api/v1/inbox/policies", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxRuleList(inboxVisGate(s), w, r, "policies", s.listedPolicies, &s.inbox.mu, s.inbox.visibleGroupChatsLocked,
			func(p *InboxPolicy) (string, string, string) { return p.Source, p.Tag, p.Value },
			func(p *InboxPolicy) *string { return &p.CreatedByExtension })
	})
	s.handle("POST /api/v1/inbox/policies", func(w http.ResponseWriter, r *http.Request) {
		type policyIn struct {
			ItemID    string `json:"item_id"`
			Tag       string `json:"tag"`
			Tier      string `json:"tier"`
			Twin      string `json:"twin"`
			AutoAgent string `json:"auto_agent"`
		}
		inboxcontext.ServeInboxItemRule(inboxVisGate(s), w, r,
			func(in policyIn) string { return in.ItemID },
			func(in policyIn) error { return validatePolicyFields(in.Tier, in.Twin, in.AutoAgent) },
			func(in policyIn) (string, MuteOption, bool, bool) {
				return inboxItemMuteOpt(&s.inbox, in.ItemID, in.Tag)
			},
			func(opt MuteOption) string { return opt.Tag }, errNoPolicyOption,
			func(ctx context.Context, in policyIn, src string, opt MuteOption) (any, error) {
				return savePolicy(ctx, InboxPolicy{
					Source: src, Tag: opt.Tag, Value: opt.Value, Name: opt.Name,
					Tier: in.Tier, Twin: in.Twin, AutoAgent: in.AutoAgent,
					CreatedByExtension: inboxcontext.RuleCreator(ctx),
				})
			})
	})
	s.handle("PATCH /api/v1/inbox/policies/{id}", func(w http.ResponseWriter, r *http.Request) {
		type patchIn struct {
			Tier      string `json:"tier"`
			Twin      string `json:"twin"`
			AutoAgent string `json:"auto_agent"`
		}
		inboxcontext.ServeInboxPolicyPatch(inboxVisGate(s), w, r,
			func(in patchIn) error { return validatePolicyFields(in.Tier, in.Twin, in.AutoAgent) },
			func(id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) bool {
				b := &s.inbox
				b.mu.Lock()
				defer b.mu.Unlock()
				return slices.ContainsFunc(b.policies, func(p InboxPolicy) bool {
					return p.ID == id && (!ext || inboxRuleVisibleLocked(b, p.Source, p.Tag, p.Value, visCfg, allowed))
				})
			},
			errNoPolicy,
			func(ctx context.Context, id string, in patchIn) (any, error) {
				return savePolicy(ctx, InboxPolicy{ID: id, Tier: in.Tier, Twin: in.Twin, AutoAgent: in.AutoAgent, CreatedByExtension: inboxcontext.RuleCreator(ctx)})
			})
	})
	s.handle("DELETE /api/v1/inbox/policies/{id}", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxRuleDelete(inboxVisGate(s), w, r,
			func(ctx context.Context, id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) error {
				_, err := s.removePolicy(ctx, func(p InboxPolicy) bool {
					return p.ID == id && (!ext || inboxRuleVisibleLocked(&s.inbox, p.Source, p.Tag, p.Value, visCfg, allowed))
				})
				return err
			})
	})
}

// applyRuledPolicies gives the round's items its rules triaged (a connector's tier, no model to wait for) their
// policy's tier; the ones the model sorts get it when it answers. Under b.mu.
func (b *inboxBook) applyRuledPolicies(items []*InboxItem) {
	for _, it := range items {
		if it.open() && it.Tier != "" && it.tiered() && !it.handled() {
			b.roundWrite(it)
			b.applyPolicyTier(it)
		}
	}
}

// sortQueued orders the events waiting for the twin: what a policy puts first, then the newest. Under b.mu.
func (b *inboxBook) sortQueued(queued []*InboxItem) {
	sort.SliceStable(queued, func(i, j int) bool {
		if fi, fj := b.policyTwin(queued[i]) == TwinFirst, b.policyTwin(queued[j]) == TwinFirst; fi != fj {
			return fi
		}
		return queued[i].UpdatedAt.After(queued[j].UpdatedAt)
	})
}
