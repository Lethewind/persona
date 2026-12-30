package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundcomposeadapt"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const triageConcurrency = 4

// inboxTriageRev is the revision of the tier criteria (prompts/inbox/tiers.md). Every tiering stamps it on the item
// (TriageRev), the model's or the rules'. Raise it when the criteria change in a way that should reach items already
// sorted: each open "Needs you" item tiered under an older revision is sorted again once by the model (assist.Sorter),
// triagepace.PerPass of them a pass. A rule tier given because the model failed is asked again anyway (record.RuleTierProvisional,
// TestInboxFallbackIsRetried); one given with no model or a held connection stays.
// 1: "Needs you" is only what is aimed at the owner; pushes, alerts, chatter, @all notices and requests to others or to
// bots are FYI (#7986).
// 2: the rule fallback stops over-calling action: a Lark group mention needs an actual @me (not merely @all, and not a
// mention kind with no @me flag at all) to be Needs you, and a doc notice is Needs you only when it is a mention of the
// owner (a reply, a comment or a share falls back to FYI, since the owner may not even be the one being asked).
// 3: tiers.md takes only what names the owner as aimed at them (else FYI), and when unsure needs a specific person
// waiting on a specific thing; a plain card or bot @ in a lark-cli group sorts only through the model, and an event with
// nothing else to go on (source.Directory.EventTier) is FYI.
// 4: in a group that does not @ the owner, a message's "you" is whoever it names; an unset owner name is said to be so.
const inboxTriageRev = record.TierRev

// triageInbox sorts open items whose content changed since they were last looked at into "Needs you" / "FYI" / "Noise"
// with a one-line summary (the small-task model, inbox.triage). It runs in the background; one pass at a time. When and
// whether an item sorted before is asked again is triagepace's: its cooldown, the owner's paths, a group's chatter.
func (s *Service) triageInbox(ctx context.Context) {
	b := &s.inbox
	if !b.triaging.TryLock() {
		return
	}
	v := s.settings(ctx)
	todo, kept := b.sorter.Due(assist.NewCriteria(append([]string{s.hello(ctx).Owner}, v.OwnerAliases...), triagepace.Cooldown(v.InboxPaceSettings),
		strings.TrimSpace(s.inboxConfig(ctx).Rules) != ""), triagepace.Now())
	s.inbox.SaveWrites(ctx, kept, "its triage by rule")
	if len(todo) == 0 {
		b.triaging.Unlock()
		s.fileFoldersSoon(ctx)
		s.handInbox(ctx)
		return
	}
	// The pass outlives the caller: a pull to refresh answers before it is done.
	ctx = context.WithoutCancel(ctx)
	go func() {
		defer b.triaging.Unlock()
		sem := make(chan struct{}, triageConcurrency)
		var wg sync.WaitGroup
		for _, r := range todo {
			wg.Add(1)
			sem <- struct{}{}
			go func(r ledger.Ref) {
				defer wg.Done()
				defer func() { <-sem }()
				if w := s.triage(ctx, r); w != nil {
					// Undone, the item is untriaged again: the next pass asks the model again.
					if failed := s.inbox.SaveWrites(ctx, []*ledger.Write{w}, "its triage"); !failed[r.ID()] {
						s.reconcileItemExternalEntityState(ctx, r)
					}
				}
			}(r)
		}
		wg.Wait()
		s.fileFoldersSoon(ctx) // where the items go (inbox_folders.go), in its own background pass
		s.handInbox(ctx)
	}()
}

// WaitInbox waits for s's background grouping, triage, admission and settle passes started so far: a test that drives
// the Inbox from outside the package (InboxCollected) reads what they did after it.
func WaitInbox(s *Service) {
	s.inbox.grouping.wg.Wait() // the batches being related, which may sort and save items too
	for _, pass := range []*sync.Mutex{&s.inbox.triaging, &s.inbox.admitting, &s.inbox.settling} {
		pass.Lock()
		pass.Unlock() //nolint:staticcheck // waiting for the pass
	}
}

// triage asks the model about an item in the list whose content changed, and gives it what the answer says (assist.Sorter).
// It returns the change, settled (inbox/ledger/rollback.go); nil when the item was left as it was.
func (s *Service) triage(ctx context.Context, r ledger.Ref, onlyLast ...string) *ledger.Write {
	started := time.Now()
	last, v := s.askTriage(ctx, r, 90*time.Second, onlyLast...)
	if ctx.Err() != nil || v.State() == assist.Excluded || (len(onlyLast) > 0 && last != onlyLast[0]) {
		return nil
	}
	s.inbox.SyncRuleVisibility(ctx)
	w := s.inbox.sorter.Sort(r, last, v, started)
	if w != nil && v.Err() != nil && v.State() != assist.Paused {
		s.logf("inbox: triage %s: %v", r.ID(), v.Err())
	}
	return w
}

// askTriage asks the model about one item, under the item's own rules when its source sent some (they replace
// inbox.rules; the default criteria stay underneath). last is the Last it asked about. A new item of a round is not in the
// Inbox yet, so its visibility is read from the item itself.
func (s *Service) askTriage(ctx context.Context, r ledger.Ref, timeout time.Duration, onlyLast ...string) (last string, v assist.Verdict) {
	b := &s.inbox
	last = b.CopyOf(r).Last
	allowed, err := s.inboxRefModelAllowed(ctx, r)
	if err != nil {
		return last, assist.NoVerdict(assist.Failed, i18n.T(s.lang(ctx), "assistant-inbox_triage.failed"), err)
	}
	if !allowed {
		return last, assist.NoVerdict(assist.Excluded, "", nil)
	}
	hello := s.hello(ctx)
	now := b.CopyOf(r)
	if len(onlyLast) > 0 && now.Last != onlyLast[0] {
		return now.Last, v
	}
	input := prompts.RenderInboxItem(b.triagePromptItem(&now, answerLanguage(hello.Locale)))
	return now.Last, s.triageModelIn(ctx, input, strings.TrimSpace(now.Rules), timeout, hello).Shown(triagepace.Saw(now.Context, now.Lark))
}

// triageModelIn asks the triage model about one item's prompt input under rules (its source's; "" the Inbox's), with
// the same owner and language snapshot as the input.
func (s *Service) triageModelIn(ctx context.Context, input, rules string, timeout time.Duration, hello Hello) assist.Verdict {
	if rules == "" {
		rules = s.inboxConfig(ctx).Rules
	}
	extContext, _ := s.inboxExtensionContext(ctx)
	extContext = append(extContext, s.inboxMemoryContext(ctx, input)...) // memory_extension_source.go
	system := prompts.RenderInboxTriage(prompts.InboxTriage{Owner: hello.Owner, Aliases: s.settings(ctx).OwnerAliases, Rules: rules, Language: answerLanguage(hello.Locale),
		Context: extContext})
	var out struct {
		Tier         string `json:"tier"`
		ResponseTier string `json:"response_tier"`
		Summary      string `json:"summary"`
		Reason       string `json:"reason"`
		Urgent       bool   `json:"urgent"`
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	err := s.inboxModelJSON(cctx, assistantwire.PurposeInboxTriageItem, system, input, 0, &out)
	slow := errors.Is(cctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	cancel()
	paused, quota := modelPaused(err)
	state, why, tier, summary, reason, urgent := inboxcontext.TriageOutcome(s.lang(ctx), paused, quota, modelUnconfigured(err), slow, out.Tier, out.Summary, out.Reason, out.Urgent, func(s string, n int) string { return clip(oneLine(s), n) })
	if state != "" {
		return assist.NoVerdict(state, why, err).Called(models.IsPurposeDisabled(err))
	}
	var response assistantwire.InboxResponseTier
	if tier == record.TierAction {
		response = inboxautoagent.NormalizeResponseTier(out.ResponseTier)
	}
	return assist.NewVerdict(tier, summary, reason, urgent, response).Called(false)
}

// triagePromptItem separates the newest message from the older conversation
// context the triage model sees. The larkcli DM path keeps its established
// bare-preview boundary (#9124, pinned by goldens); other connector chat items
// (the larkx chat connector, iMessage, …) bundle earlier history in Context while
// Preview/Sender name only the newest message, so they get the same Latest
// boundary with the newest sender prefixed (#25957). Non-chat kinds (bot, doc,
// moment) and items without a bundled history keep the flat rendering.
func (b *inboxBook) triagePromptItem(it *record.InboxItem, language string) prompts.InboxItem {
	p := b.promptItemIn(it, language)
	if it.Connector == nil {
		return p
	}
	if rules, ok := b.sources.Rules(it.Source); ok {
		p.Latest = rules.InboxLatestText(it.Kind, it.Preview, it.Sender, it.Context)
	} else if inboxreconcile.IsConnectorChatKind(it.Kind) && strings.TrimSpace(it.Context) != "" {
		p.Latest = inboxreconcile.TriageConnectorLatestLine(it.Preview, it.Sender, oneLine, clipRunesTo)
	}
	return p
}

func (b *inboxBook) promptItem(it *record.InboxItem) prompts.InboxItem {
	return b.promptItemIn(it, answerLanguage(string(b.UserLang())))
}

var errDraftUngrounded = i18n.Err("assistant-inbox_triage.draft_ungrounded")

func (b *inboxBook) promptItemIn(it *record.InboxItem, language string) prompts.InboxItem {
	return inboxreconcile.BuildInboxPromptItem(language, it.Kind, it.Source, b.sources.KindWords(it.Source, it.Kind), it.Context,
		it.Mail != nil && it.Mail.Direct, it.Connector, it.Doc, it.Lark, it.Moment)
}

// draftModelWait is how long a draft may take (the app waits on it).
const draftModelWait = 2 * time.Minute

// onDemandDraftAuthorization binds a generated draft to the complete item state and policy under which generation began.
// Legacy instruction classification and compiled exact-text snapshots are retained independently for the two schemas.
type onDemandDraftAuthorization struct {
	before         []byte
	policy         *assistantwire.InboxReplyPolicyConfig
	policyState    []byte
	applied        bool
	instruction    string
	conversation   string
	textAuthorized bool
	textPolicy     *record.InboxReplyPolicySnapshot
	card           proto.ToneCardRef // the tone card the draft is written with (#28985)
	compose        *outboundcomposeadapt.FrozenPublishResult
	composeApplied bool
	composeMode    outboundcompose.Mode
	draftSeq       int64
	draftSeqKnown  bool
}

// draftReply writes a reply to an inbox item in the user's voice (optionally following their instruction).
func (s *Service) draftReply(ctx context.Context, id, instruction string) (string, error) {
	return s.draftReplyVersion(ctx, id, instruction, 0)
}

// draftReplyVersion binds Workbench redraft generation to the suggestion version rendered on that card. The version
// and the pre-generation item snapshot are checked under the same lock; finishOnDemandDraft catches later changes.
func (s *Service) draftReplyVersion(ctx context.Context, id, instruction string, expectedVersion int) (string, error) {
	return s.draftReplyVersionMode(ctx, id, instruction, expectedVersion, expectedVersion > 0, nil)
}

// draftReplyVersionMode also lets the Workbench distinguish an old unversioned redraft from an ordinary new draft.
// When policy publication created a mirror, publishedVersion receives its exact version for the rendered card.
func (s *Service) draftReplyVersionMode(ctx context.Context, id, instruction string, expectedVersion int, strictVersion bool, publishedVersion *int) (string, error) {
	hello := s.hello(ctx)
	language := answerLanguage(hello.Locale)
	composeMode := outboundComposeMode(s, ctx)
	initialCfg, policy, err := inboxDraftPolicyInit(s, ctx, id)
	if err != nil {
		return "", err
	}
	policyCfg := initialCfg.ReplyPolicy
	b := &s.inbox
	first, ok := b.ItemCopy(id)
	if !ok {
		return "", ledger.ErrNoItem
	}
	allowed, err := s.inboxVisibilityModelAllowed(ctx, &first)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", record.ErrCannotReply
	}
	preDraftSeq, preDraftSeqErr := s.approvalDurable().CurrentGlobalSeq(ctx)
	current, ok := b.ItemCopy(id)
	if !ok {
		return "", ledger.ErrNoItem
	}
	it := &current
	var item prompts.InboxItem
	var styleTarget ownerstyle.Target
	var draftSnap inboxcontext.ItemSnapshot
	var authorization onDemandDraftAuthorization
	var policyItem record.ReplyPolicySubject
	var existingSnap *record.InboxReplyPolicySnapshot
	var composeSnapBase outboundcomposeadapt.InboxShadowSnapshot
	if expectedVersion > 0 {
		g := record.CurrentSuggestion(it)
		var gv int
		var gk string
		var handback bool
		if g != nil {
			gv, gk, handback = g.Version, g.Kind, g.Handback
		}
		v := inboxsend.CheckDraftVersion(inboxsend.NewDraftVersion(
			g != nil, gv, gk, handback, expectedVersion, false).WithHandbackAllowed())
		if v.Stale() {
			return "", record.ErrSuggestionStale
		}
	}
	authorization.before = record.StateOf(it)
	authorization.draftSeq, authorization.draftSeqKnown = preDraftSeq, preDraftSeqErr == nil
	authorization.composeMode = composeMode
	authorization.policy = cloneReplyPolicyForSend(policyCfg)
	authorization.policyState, _ = json.Marshal(policyCfg)
	authorization.applied = record.ReplyPolicyApplies(policyCfg, it)
	authorization.instruction = strings.TrimSpace(instruction)
	authorization.conversation = it.Context
	if authorization.applied {
		if strictVersion && expectedVersion <= 0 {
			// An old Workbench redraft cannot prove which suggestion it rewrites. Ordinary new drafts remain unversioned,
			// but a policy-scoped replacement must start from the exact current card rather than supersede a newer one.
			return "", record.ErrSuggestionStale
		}
		if inboxsend.IsLegacyReplyPolicyConfig(policyCfg) {
			if err := record.ReplyPolicySuggestionGate(it, record.SuggestReply, policyCfg); err != nil {
				return "", err
			}
		}
	}
	item = b.promptItemIn(it, language)
	styleTarget = b.ownerStyleTargetLocked(it)
	styleTarget.TargetLang = outboundvoice.InferTargetLang(it.Context, it.Summary, it.Title, instruction)
	draftSnap = b.richContextSnapshotLocked(it, styleTarget.KbChat)
	if policy.Enabled() {
		policyItem = record.ReplyPolicySubjectOf(it)
		existingSnap = record.CloneReplyPolicySnapshot(it.ReplyPolicy)
	}
	if composeMode == outboundcompose.ModeEnforce {
		legacySeq := 0
		if record.LegacySuggestion(it) != nil {
			legacySeq = 1
		}
		composeSnapBase = s.snapshotInboxShadow(it, hello.Owner, nil, max(it.SuggestSeq, legacySeq)+1, "draft", strings.TrimSpace(instruction))
	}
	if policy.Enabled() {
		if _, err := s.gateReplyPolicySuggestion(ctx, policy, policyItem, existingSnap, instruction); err != nil {
			return "", record.ErrReplyPolicyBlocked
		}
	}
	trimmedInstruction := strings.TrimSpace(instruction)
	freshCfg, freshErr := s.inboxConfigFresh(ctx)
	if freshErr != nil {
		return "", record.ErrReplyPolicyDenied
	}
	if _, ok := b.ItemCopy(id); !ok {
		return "", ledger.ErrNoItem
	}
	if source, allowed := b.ModelVisibilityFacts(it, freshCfg.Visibility); !allowed || !s.inboxVisibilityProviderAllowed(freshCfg.Visibility, source) {
		s.quarantineInboxVisibility(ctx, freshCfg.Visibility)
		return "", record.ErrCannotReply
	}
	extContext, neverQuote, style, styleSamples, bg := inboxDraftContextBundle(s, ctx, hello.Owner, language, trimmedInstruction, styleTarget, draftSnap, freshCfg.Visibility)
	authorization.card = style.Tone
	// About me as the user last edited it in the app, else the config file's (notes), as the main chat has it.
	d := prompts.InboxDraft{Owner: hello.Owner, Notes: s.notes(ctx), Language: language, Context: extContext, ToneCard: style.Card}
	input, memoryQuery := inboxcontext.RenderDraftInputWithStyle(&d, item, bg, language, trimmedInstruction, styleSamples, style.Profile, ownerstyle.NewTag, ownerstyle.NewProfileTag)
	d.Context = append(d.Context, s.inboxMemoryContext(ctx, memoryQuery)...) // memory_extension_source.go
	cctx, cancel := context.WithTimeout(ctx, draftModelWait)
	defer cancel()
	// A draft that repeats a sentence an extension marked never to quote (what it keeps about people: evaluations,
	// guesses) is written again once, told so; if that one repeats one too, there is no draft (extension_context.go).
	for {
		text, err := inboxcontext.CompleteOrFallbackDraft(ctx, trimmedInstruction, d.Rewrite, func() (string, error) {
			return s.inboxModelComplete(cctx, purposeDraft, prompts.RenderInboxDraft(d), input, 4096)
		}, modelUnconfigured)
		if err != nil {
			return "", err
		}
		text = strings.TrimSpace(text)
		hit := inboxcontext.QuotesAny(text, neverQuote)
		if hit == "" {
			defer func() { s.outboundComposers().RecordFrozenRenderAborted(authorization.compose) }()
			if composeMode == outboundcompose.ModeEnforce {
				if res, ran := s.enforceComposeInboxReply(cctx, composeSnapBase.WithDraft(text)); ran {
					if res.PendingActionID() != "" || res.EventID() != "" {
						authorization.compose = &res
					}
					if res.Composed() && strings.TrimSpace(res.FinalText()) != "" && res.FinalText() != text && inboxcontext.QuotesAny(res.FinalText(), neverQuote) == "" {
						text, authorization.composeApplied = res.FinalText(), true
					}
				}
			}
			if inboxsend.IsLegacyReplyPolicyConfig(authorization.policy) && authorization.applied && authorization.instruction != "" {
				// An instruction is owner-introduced text just like an edit on a suggestion card. Classify the generated
				// result with that instruction and the original conversation; the item's old category alone cannot authorize it.
				category, err := s.classifyReplyPolicyInput(cctx, authorization.policy, prompts.InboxReplyPolicyInput{
					Text: text, Original: authorization.conversation + "\n\nOwner draft instruction:\n" + authorization.instruction, Edit: true,
				})
				if err != nil || record.ReplyRoute(category, authorization.policy) != record.ReplyRouteOwnerDraft {
					return "", record.ErrReplyPolicyDenied
				}
				authorization.textAuthorized = true
			}
			liveCfg, liveErr := s.inboxConfigFresh(cctx)
			if liveErr != nil {
				return "", record.ErrReplyPolicyDenied
			}
			if livePolicy := record.CompileReplyPolicy(liveCfg.ReplyPolicy); livePolicy.Enabled() {
				live, ok := b.ItemCopy(id)
				if !ok {
					return "", ledger.ErrNoItem
				}
				if _, allowed := b.ModelVisibilityFacts(&live, liveCfg.Visibility); !allowed {
					return "", record.ErrCannotReply
				}
				unchanged := bytes.Equal(authorization.before, record.StateOf(&live))
				currentApplies := livePolicy.AppliesTo(&live)
				liveCV := record.ReplyPolicyContentVersion(&live)
				// Compiled policies reject a transition before spending another classifier call. Legacy policies use the
				// raw-configuration comparison in finishOnDemandDraft, which also catches cross-schema transitions.
				policyChanged := policy.Enabled() && (authorization.applied != currentApplies ||
					authorization.applied && !reflect.DeepEqual(policyCfg, liveCfg.ReplyPolicy))
				if unchanged && (authorization.applied || currentApplies) && policyChanged {
					return "", record.ErrReplyPolicyBlocked
				}
				if policy.Enabled() && liveCV == policyItem.ContentVersion() {
					classifierItem := policyItem
					if instruction = strings.TrimSpace(instruction); instruction != "" {
						classifierItem = classifierItem.WithInstruction(&record.InboxChainEntry{Detail: instruction})
					}
					snap, err := s.gateReplyPolicySend(ctx, policy, classifierItem, text)
					if err != nil {
						return "", record.ErrReplyPolicyBlocked
					}
					authorization.textPolicy = snap
				}
			}
			out, fErr := s.finishOnDemandDraft(cctx, id, text, authorization, publishedVersion)
			if fErr == nil {
				s.outboundComposers().RecordFrozenRendered(authorization.compose, out)
			}
			return out, fErr
		}
		if d.Rewrite {
			s.logf("inbox: draft for %s withheld: the rewrite still repeats a sentence an extension marked never to quote", id)
			return "", errDraftWithheld
		}
		s.logf("inbox: draft for %s repeats a sentence an extension marked never to quote; writing it again", id)
		d.Rewrite = true
	}
}

// sentDraft is the model's draft a reply sends: its message card's, else one POST /draft handed (ReplyDraft, #28305),
// with the tone card it was written with: a card's draft is the item's reply suggestion's while it is the same text.
func (s *Service) sentDraft(ctx context.Context, id, card, text string) *outboundvoice.SentDraft {
	var body MessageCard
	if card != "" {
		if c, err := s.feedItem(ctx, card); err != nil || c == nil || c.Ref != id || json.Unmarshal(c.Body, &body) != nil {
			return nil
		}
	}
	return outboundvoice.ReplyDraft(card != "", body.Draft, s.inbox.ModelDrafts(id), text)
}

// finishOnDemandDraft keeps the legacy transient result only while the item remains outside reply-policy scope. Inside
// scope, the exact same text becomes a normal reply suggestion and old-App mirror; direct /reply and workbench sends then
// traverse edit veto, snapshot authorization and send-once instead of mistaking model output for owner-authored text.
func (s *Service) finishOnDemandDraft(ctx context.Context, id, text string, authorization onDemandDraftAuthorization, publishedVersion *int) (string, error) {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return "", record.ErrReplyPolicyDenied
	}
	b, l := &s.inbox, s.inbox.UserLang()
	publish, _, publishedBy := inboxcontext.DraftPublish(ctx)
	name, owner := inboxExtensionName(s, publishedBy, l), s.hello(ctx).Owner
	basis := ledger.NewDraftBasis(authorization.before, authorization.policy, authorization.applied, authorization.instruction != "", authorization.textAuthorized, authorization.textPolicy)
	for {
		was, ok := b.ItemCopy(id)
		if !ok {
			return "", ledger.ErrNoItem
		}
		g := &record.InboxSuggestion{Kind: record.SuggestReply, Text: text}
		g.SetDraftAttribution(publish, publishedBy, name)
		chain := inboxcontext.SuggestedReplyChainText(l, publishedBy, name)
		downgraded, hText, hNote, hLinks, coverage, reason, ungrounded := cardpolicy.EvaluateInboxReplyGrounding(l, was.Connector, was.Title, was.Preview, was.Context, text, authorization.instruction, nil)
		if downgraded {
			g.Text, g.Note, g.Links, g.Handback = hText, hNote, hLinks, true
			chain = i18n.T(l, "assistant-inbox_chain.suggested_handback")
		} else {
			g.ToneCard, g.DraftSeq, g.DraftSeqKnown = authorization.card, authorization.draftSeq, authorization.draftSeqKnown
			g.LintReport, g.TelemetryLintReport = outboundvoice.LintInboxReplyReports(outboundVoiceGateMode(s, ctx), text, was.Context, authorization.instruction)
			if c := authorization.compose; c != nil {
				missing, dialect := c.EffectiveAnnotations(authorization.composeApplied)
				g.LintReport, g.Note = outboundvoice.AttachComposeInboxAnnotations(l, g.LintReport, "", authorization.composeApplied, text, c.BaselineText(), missing, dialect)
				g.ComposeAnnotated = authorization.composeApplied || missing || dialect
			}
		}
		p, err := b.OfferDraft(ctx, id, ledger.NewDraftOffer(g, was, basis, s.inboxVisibilityProviderAllowed(cfg.Visibility, was.Source), publish, chain, clip(g.Text, 600)),
			ledger.NewReplyRules(cfg.ReplyPolicy, cfg.Visibility))
		if errors.Is(err, ledger.ErrDraftMoved) {
			continue // checked against text the item no longer has
		}
		if errors.Is(err, ledger.ErrDraftHidden) {
			s.quarantineInboxVisibility(ctx, cfg.Visibility)
			return "", record.ErrCannotReply
		}
		if downgraded {
			s.logf("inbox: grounding_downgrade item=%s coverage=%s reason=%s ungrounded=%d", id, coverage, reason, ungrounded)
		}
		if errors.Is(err, ledger.ErrDraftUngrounded) {
			return "", errDraftUngrounded
		}
		if err != nil {
			return "", err
		}
		if p.Pending() {
			if hook := b.onDemandDraftSaveHook; hook != nil {
				hook()
			}
			if err := p.Commit(ctx); err != nil {
				return "", err
			}
			if authorization.composeMode == outboundcompose.ModeShadow {
				if snap := s.snapshotInboxShadow(&was, owner, nil, p.Version(), text, authorization.instruction); snap.Valid() {
					s.shadowComposeInboxReply(ctx, snap)
				}
			}
		}
		if v := p.Version(); v != 0 && publishedVersion != nil {
			*publishedVersion = v
		}
		return g.Text, nil
	}
}

// inboxReply is the per-item send coordinator. Its mutex and repeat/ledger state
// live in inboxsend.Lease (I2b); this alias keeps the root registry, request and
// white-box tests on one strongly typed coordinator without a second state model.
type inboxReply = inboxsend.Lease

// newInboxReply builds a coordinator with an optional test synchronization hook.
func newInboxReply(beforeLock func()) *inboxReply { return inboxsend.NewLease(beforeLock) }

// inboxReplyReq is one reply: the item as it is in the inbox (live, under b.mu) and a copy taken for the reply, the
// text, the documents' status moves, and the item's replies (held for the whole reply).
type inboxReplyReq struct {
	id   string
	live ledger.Ref
	item record.InboxItem
	text string
	// clientID: the app's id for the send (POST …/reply client_id); empty for one derived from the item and the text.
	clientID string
	mentions []InboxMention
	changes  []DocChange
	once     *inboxReply
	// sendID names the send for the hub, which sends it once however often it is asked (InboxSent): a retry after
	// the answer was lost (the link dropping, the manager restarting) does not go out twice (replySendID).
	sendID string
}

// replySendID names one reply: the app's id for the send when it gave one, else the item, the text and the status
// moves (the same reply asked again is the same send). Not the message it answers: a retry after new messages came
// into the item (it stayed open, replyInboxFrom) would go out again (#1828), as the derived Feishu clientId is.
func replySendID(id, text, clientID string, changes []DocChange, mentions ...InboxMention) string {
	var moves, ms []byte
	if !validClientID(clientID) {
		moves, _ = json.Marshal(changes)
		if len(mentions) > 0 {
			ms, _ = json.Marshal(mentions)
		}
	}
	return namedClientID(inboxcontext.ReplySendIDSeed(id, text, clientID, validClientID(clientID), moves, ms))
}

func inboxDraftPolicyInit(s *Service, ctx context.Context, id string) (assistantwire.InboxConfig, record.ReplyPolicySpec, error) {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return assistantwire.InboxConfig{}, record.ReplyPolicySpec{}, record.ErrReplyPolicyDenied
	}
	if inboxsend.IsLegacyReplyPolicyConfig(cfg.ReplyPolicy) {
		if err := s.classifyInboxReplyPolicyItem(ctx, cfg.ReplyPolicy, id); err != nil {
			return assistantwire.InboxConfig{}, record.ReplyPolicySpec{}, record.ErrReplyPolicyDenied
		}
	}
	return cfg, record.CompileReplyPolicy(cfg.ReplyPolicy), nil
}

func inboxDraftContextBundle(s *Service, ctx context.Context, owner, language, instruction string, styleTarget ownerstyle.Target, snap inboxcontext.ItemSnapshot, vis *assistantwire.InboxVisibilityConfig) ([]prompts.ExtensionContext, []string, ownerstyle.Guidance, []string, *prompts.InboxDraftContext) {
	extContext, neverQuote := s.inboxExtensionContext(ctx)
	style := s.ownerstyle().GuidanceWithVisibility(ctx, styleTarget, vis)
	styleSamples := inboxcontext.FilterOwnerStyleSamples(style.Samples)
	bg := inboxDraftContext(ctx, s, snap, styleTarget, owner, language, instruction, s.location(ctx), time.Now(), false, len(styleSamples) == 0)
	return extContext, neverQuote, style, styleSamples, bg
}

// replyInDoubt: the reply may have gone out though no answer said so: the link to the hub dropped while it was out,
// the time ran out, or the hub says a send under its id was cut off before (assistantwire.CodeAssistantInDoubt). The
// classification lives in inboxsend; this root helper keeps the many existing call sites and tests.
func replyInDoubt(err error) bool { return inboxsend.Doubt(err) }

// replyInboxFrom sends text as the user's reply to the item's source — in the Feishu chat, a document's comments, a
// Moments (company feed) post (the plugin that took Feishu over), a reply to the newest mail of the thread, a GitHub
// comment… (the hub sends it) — and files the item as done, unless something new came into it while the reply was
// out. clientID is the app's own id for the send (client_id): a retry of the same request is sent once; empty, one is
// derived from the item and the text. fromCard: it is "Send" on a message card (sendFromCard), which does not reply to an
// item filed since (record.ErrItemDone). Checked with the copy for the reply, so an item filed after sendFromCard
// looked is not answered and keeps its mark (#4871).
func (s *Service) replyInboxFrom(ctx context.Context, id, text, clientID string, fromCard bool, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxFromVersion(ctx, id, text, clientID, fromCard, 0, changes...)
}

// replyInboxFromVersion carries the suggestion version rendered on a Workbench card. Zero is an old unversioned card;
// it remains valid only outside reply-policy scope.
func (s *Service) replyInboxFromVersion(ctx context.Context, id, text, clientID string, fromCard bool, expectedVersion int, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxDoModeVersion(ctx, id, text, clientID, fromCard, true, false, expectedVersion, changes...)
}

// replyInboxDo is replyInboxFrom; file false keeps the item open (a confirmed suggestion's reply: the event waits for
// the other side), a repeat of the reply still being answered as sent.
func (s *Service) replyInboxDo(ctx context.Context, id, text, clientID string, fromCard, file bool, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxDoFull(ctx, id, text, clientID, fromCard, file, false, 0, nil, changes...)
}

// replyInboxDoMentions is replyInboxDo with explicit bound mentions forwarded to the connector.
func (s *Service) replyInboxDoMentions(ctx context.Context, id, text, clientID string, fromCard, file bool, mentions []InboxMention, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxDoFull(ctx, id, text, clientID, fromCard, file, false, 0, mentions, changes...)
}

// replyInboxDoMode adds the direct /reply route's waiting mode without changing the shared send-once path used by
// handed-off suggestions. followDirect is true only for POST /api/v1/inbox/{id}/reply.
func (s *Service) replyInboxDoMode(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxDoModeVersion(ctx, id, text, clientID, fromCard, file, followDirect, 0, changes...)
}

func (s *Service) replyInboxDoModeVersion(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, expectedVersion int, changes ...DocChange) (record.InboxItem, error) {
	if out, rerouted, err := s.routeLegacyReplyConfirmation(ctx, id, text, clientID, fromCard, followDirect, true, nil, nil, expectedVersion, changes); rerouted {
		return out, err
	}
	return s.replyInboxDoModeDirect(ctx, id, text, clientID, fromCard, file, followDirect, expectedVersion, changes...)
}

// guardReply is g's verdict on the live item, with the item as listed.
func guardReply(ctx context.Context, s *Service, g *inboxcontext.ReplyGuard, id string) (record.InboxItem, error) {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return record.InboxItem{}, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
	}
	return s.inbox.GuardReply(id, g, cfg.Visibility, s.inboxVisibilityProviders(cfg.Visibility))
}

// routeLegacyReplyConfirmation recognizes a visible old-App AI mirror and a current suggestion whose durable attempt
// survived a restart. It runs before collection or per-item send locks, so the nested suggestion send cannot self-deadlock
// or lose its AI identity while waiting.
func (s *Service) routeLegacyReplyConfirmation(ctx context.Context, id, text, clientID string, fromCard, followDirect, full bool, mailUID *uint32, mailVersion *string, expectedVersion int, changes []DocChange) (record.InboxItem, bool, error) {
	if suggestionSendOnly(ctx) || !followDirect && !fromCard {
		return record.InboxItem{}, false, nil
	}
	b := &s.inbox
	guard := inboxcontext.ReplyGuardFrom(ctx)
	old := b.OldReply(id, text, changes, guard.Binds)
	g := old.Draft()
	if old.InDoubt() {
		return old.Item(), true, record.ErrReplyInDoubt()
	}
	if target, sent := old.Sent(); sent {
		// A checked retry is the same completed operation only when its expectations match the original proposal.
		if (mailUID != nil || mailVersion != nil) &&
			(target == nil || mailUID != nil && *mailUID != target.UID || mailVersion != nil && *mailVersion != target.Version) {
			return old.Item(), true, record.ErrMailReplyTargetChanged
		}
		return old.Item(), true, nil
	}
	if guard != nil {
		if now, refused := guardReply(ctx, s, guard, id); refused != nil {
			if r, ok := b.replies.Load(id); ok && guard.DeliveredAfterWait(r.(*inboxReply), clientID, text, changes) {
				return now, true, nil
			}
			return now, true, refused
		}
	}
	workbench := fromCard && strings.HasPrefix(clientID, "feishu-workbench-")
	if g == nil && !workbench && !old.AnyRejected() {
		return record.InboxItem{}, false, nil
	}
	var selectedSenderKey proto.SenderKey
	if sel := inboxSelectedSenderFromCtx(ctx); sel != nil {
		selectedSenderKey = sel.key
	}
	if g != nil && (g.ReplyPublicationFailed || g.ReplyPublicationPending) {
		// This mirror never completed publication. Keep it on the suggestion denial path even if policy scope later
		// changes; falling through would reclassify its model text as an owner-authored direct reply.
		out, err := s.actOnSuggestion(ctx, id, suggestionReq{Version: g.Version, Action: suggestConfirm, Text: &text, ClientID: clientID, Changes: &changes, SelectedSender: selectedSenderKey}, full)
		return out, true, err
	}
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return record.InboxItem{}, true, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
	}
	if !record.ReplyPolicySourcesApply(cfg.ReplyPolicy, old.Sources()) {
		return record.InboxItem{}, false, nil
	}
	if g == nil && old.Rejected(text) {
		// Rejection on another device removed the mirror, not its model provenance. Only different owner-authored text
		// may use the direct legacy path; no exact rejected on-demand draft can be revived as one.
		return record.InboxItem{}, true, record.ErrReplyPolicyDenied
	}
	if g != nil && (mailUID != nil || mailVersion != nil) {
		target := g.MailTarget
		if target == nil {
			return record.InboxItem{}, true, record.ErrMailReplyTargetChanged
		}
		mailOK := inboxsend.NewMailTarget(&target.UID, &target.Version).Matches(mailUID, mailVersion)
		if !mailOK {
			return record.InboxItem{}, true, record.ErrMailReplyTargetChanged
		}
	}
	if workbench {
		switch {
		case g == nil:
			return record.InboxItem{}, true, record.ErrSuggestionStale
		case expectedVersion == 0:
			if !old.ReadBack(text) {
				return record.InboxItem{}, true, record.ErrSuggestionStale
			}
		case g.Version != expectedVersion:
			return record.InboxItem{}, true, record.ErrSuggestionStale
		}
	}
	if g == nil {
		return record.InboxItem{}, false, nil
	}
	out, err := s.actOnSuggestion(ctx, id, suggestionReq{Version: g.Version, Action: suggestConfirm, Text: &text, ClientID: clientID, Changes: &changes, SelectedSender: selectedSenderKey}, full)
	return out, true, err
}

func (s *Service) replyInboxDoModeDirect(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, expectedVersion int, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxDoFull(ctx, id, text, clientID, fromCard, file, followDirect, expectedVersion, nil, changes...)
}

func (s *Service) replyInboxDoFull(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, expectedVersion int, mentions []InboxMention, changes ...DocChange) (record.InboxItem, error) {
	b := &s.inbox
	confirmation, _ := ctx.Value(suggestionReplyOnly{}).(*ledger.Confirmation)
	var attempt *record.InboxSuggestionAttempt
	if confirmation != nil {
		attempt = confirmation.Attempt()
	}
	reply, err := b.BeginReply(id, confirmation, fromCard, confirmation == nil && fromCard && strings.HasPrefix(clientID, "feishu-workbench-"), expectedVersion)
	if err != nil {
		return record.InboxItem{}, err
	}
	c := reply.Source()
	ref := reply.Ref()
	var before *ledger.ReplyRules
	if attempt != nil {
		if policy, known := ctx.Value(suggestionReplyPolicyBeforeSend{}).(*assistantwire.InboxReplyPolicyConfig); known {
			rules := ledger.NewReplyRules(policy, nil)
			before = &rules
		}
	} else if (followDirect || fromCard) && reply.Judged() {
		// Keep the authorization seen before the per-item wait.
		cfg, err := s.inboxConfigFresh(ctx)
		if err != nil {
			return record.InboxItem{}, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
		}
		rules := ledger.NewReplyRules(cfg.ReplyPolicy, nil)
		before = &rules
	}
	// Phone and watch can both press send, and a timed-out request gets retried: one reply of an item at a time,
	// held until the item is filed (the check for "already sent" relies on it). The coordinator (mutex + repeat
	// ledger) is inboxsend.Lease; the registry stays on the book.
	r, _ := b.replies.LoadOrStore(id, inboxsend.NewLease(nil))
	once := r.(*inboxReply)
	once.Acquire()
	defer once.Release()
	guard := inboxcontext.ReplyGuardFrom(ctx)
	if attempt == nil && guard.Delivered(once, clientID, text, changes) {
		if once.Unsaved() {
			s.saveReplied(ctx, ref, once)
		}
		return b.ListedFor(ref), nil
	}
	if reply.Judged() {
		// The per-item send mutex and an edit veto may both wait. Reauthorize both schemas and visibility against fresh
		// configuration immediately before the outward call; a display-cache or pre-wait snapshot is not sufficient.
		asked, err := s.inboxConfigFresh(ctx)
		if err != nil {
			return record.InboxItem{}, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
		}
		if _, hidden := b.Excluded(id, asked.Visibility); hidden {
			return record.InboxItem{}, record.ErrCannotReply
		}
		if inboxsend.IsLegacyReplyPolicyConfig(asked.ReplyPolicy) {
			words, version := reply.Words(text)
			if err := s.vetoEditedReply(ctx, id, suggestionReq{Version: version, Action: suggestConfirm, Text: &words}, asked.ReplyPolicy); err != nil {
				return record.InboxItem{}, err
			}
		}
		fresh, err := s.inboxConfigFresh(ctx)
		if err != nil {
			return record.InboxItem{}, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
		}
		out, err := reply.Allowed(before, ledger.NewReplyRules(asked.ReplyPolicy, asked.Visibility), ledger.NewReplyRules(fresh.ReplyPolicy, fresh.Visibility))
		if err != nil {
			return out, err
		}
		if attempt != nil {
			var selKey proto.SenderKey
			if sel := inboxSelectedSenderFromCtx(ctx); sel != nil {
				selKey = sel.key
			}
			approved, _ := attempt.Approved()
			if err := outboundvoice.VerifyApprovedPayloadHash(approved, record.DispatchPayloadHash(&c, selKey, text, mentions, changes)); err != nil {
				return out, err
			}
		}
	}
	if fromCard {
		// Another reply of the item may have been out (the phone's, a repeat): filed while this one waited for it, the
		// item is not answered again from a card either (#5117).
		if !reply.Open() {
			return record.InboxItem{}, record.ErrItemDone
		}
	}
	if guard != nil {
		// Last, under the send lock: a rejection, a new version, a filing, a new message or a visibility change may have
		// landed while this send waited.
		if out, refused := guardReply(ctx, s, guard, id); refused != nil {
			return out, guard.ForAttempt(attempt != nil, refused)
		}
	}
	req := inboxReplyReq{id: id, live: ref, item: c, text: text, clientID: clientID, mentions: slices.Clone(mentions), changes: changes, once: once,
		sendID: replySendID(id, text, clientID, changes, mentions...)}
	var already bool
	if sel := inboxSelectedSenderFromCtx(ctx); sel != nil {
		already, err = s.replyInboxSelectedSender(ctx, req, sel)
	} else {
		switch {
		case c.Connector == nil && record.MigratedThread(&c) != "": // a plugin took Feishu over (inbox_migrate.go)
			already, err = s.replyMigrated(ctx, req)
		case len(changes) > 0:
			err = i18n.ErrEnglish("inbox-errors.document_only")
		case c.Connector != nil:
			already, err = s.replyConnectorItem(ctx, req)
		case c.Mail != nil:
			already, err = s.replyMail(ctx, req)
		default:
			err = record.ErrCannotReply
		}
	}
	if err != nil {
		return record.InboxItem{}, err
	}
	if suggestionSendOnly(ctx) {
		// A confirmed suggestion commits under its version/attempt/source fence after this send returns. The
		// direct reply path must not file, mark cards sent or move a replacement suggestion in the meantime.
		return b.ListedFor(ref), nil
	}
	guard.Remember(once, clientID, text, changes)
	now := time.Now()
	if already {
		if once.Unsaved() { // the reply's item was not written: a repeat writes it (#4627)
			s.saveReplied(ctx, ref, once)
		}
		out := b.ListedFor(ref)
		s.markCardsSent(ctx, id, now, text, true)
		settleInboxSpawnedTodos(ctx, s, id, inboxcontext.TriggerReplied)
		return out, nil
	}
	var loc *time.Location
	if followDirect {
		loc = s.location(ctx)
	}
	// Old-App card sends keep filing.
	sent := reply.Sent(text, file, followDirect && !fromCard, now, loc)
	once.SetKeptOpen(sent.KeptOpen())
	if c.Mail != nil {
		once.SetClientID(text)
	}
	if !sent.KeptOpen() || sent.Waits() {
		s.saveReplied(ctx, ref, once)
	} else if !file {
		s.inbox.Save(ctx, []ledger.Ref{ref})
	}
	if sent.Tell() {
		s.tellSoon(ctx, ref)
	}
	// The item's cards in the assistant's conversations show it sent, wherever it was sent from.
	s.markCardsSent(ctx, id, now, text, true)
	settleInboxSpawnedTodos(ctx, s, id, inboxcontext.TriggerReplied)
	return sent.Item(), nil
}

// saveReplied writes the item after its reply, filed or waiting. The reply went out, so a failed write keeps the item's
// resulting state in memory (rolling it back would let a repeat send the reply again) and is remembered on the item's
// replies: a repeat writes it then, instead of the item returning to its pre-reply state after a restart. With once.mu held.
func (s *Service) saveReplied(ctx context.Context, r ledger.Ref, once *inboxReply) {
	failed := s.inbox.Save(ctx, []ledger.Ref{r})
	once.SetUnsaved(failed[r.ID()])
	if once.Unsaved() {
		s.logf("inbox: %s was replied to but its resulting state could not be saved", r.ID())
	}
}

// repeatedReply reports whether a direct reply named name already went out for the item as it is.
func (s *Service) repeatedReply(ctx context.Context, r inboxReplyReq, name string) bool {
	replied, open := s.inbox.ReplyState(r.live)
	return !suggestionSendOnly(ctx) && r.once.Repeated(name, replied, open)
}

// replyMail answers the newest mail of the thread from the account that received it (the hub sends it).
func (s *Service) replyMail(ctx context.Context, r inboxReplyReq) (bool, error) {
	m := r.item.Mail
	if m == nil || len(m.UIDs) == 0 {
		return false, record.ErrCannotReply
	}
	if s.repeatedReply(ctx, r, r.text) {
		return true, nil
	}
	var sent assistantwire.InboxSent
	err := s.deliverInboxReply(ctx, r, func(ctx context.Context) error {
		err := s.appCall(ctx, AppInbox, inboxReplyMail, map[string]any{"account_id": m.AccountID, "uid": m.UIDs[len(m.UIDs)-1],
			"mailbox": m.Mailbox, "text": r.text, "send_id": r.sendID, "draft": inboxDraftSent(ctx),
			"outbound_event_id": outboundvoice.NewOutboundEventID(), "inbox_item_id": r.id}, &sent)
		noteOutboundReadback(ctx, sent.Already)
		return err
	})
	s.inboxSent(sent, r.sendID)
	// A hub "already" can be the first answer this manager got after an in-doubt send: this manager still writes the
	// resulting item state. Only the local repeat check above may skip that write.
	return false, err
}

// inboxPromptOwner keeps the legacy default while naming the owner in new prompt languages.
func inboxPromptOwner(hello Hello) string {
	return inboxcontext.PromptOwner(hello.Owner, answerLanguage(hello.Locale))
}

// Trying triage on a subscription's dry run (#5278, docs/extensions/subscriptions.md "Pages"): the user asks on the
// pages how the triage model would sort what a pull brought; each thing is made an item only to write its prompt, as a
// round's would be, and asked about once. Nothing is kept: no item, no triage state, no log of what it says.

// triagePreviewMost is the most things one try asks about; triagePreviewWait how long each may take.
const (
	triagePreviewMost = 3
	triagePreviewWait = 45 * time.Second
)

// InboxTriagePreview is inbox.triage_preview: one verdict a thing, in order.
func (s *Service) InboxTriagePreview(ctx context.Context, p assistantwire.InboxTriagePreview) []assistantwire.InboxTriageVerdict {
	things := p.Things
	if len(things) > triagePreviewMost {
		things = things[:triagePreviewMost]
	}
	from := p.Source
	if from == "" {
		from = "-preview" // no source has it: its kinds come with the request
	}
	hello := s.hello(ctx)
	language := answerLanguage(hello.Locale)
	b := &s.inbox
	out := make([]assistantwire.InboxTriageVerdict, len(things))
	var wg sync.WaitGroup
	for i, t := range things {
		it := &record.InboxItem{ID: "preview", Source: from}
		source.FillConnector(it, t)
		allowed, err := s.inboxVisibilityModelAllowed(ctx, it)
		if err != nil || !allowed {
			why := "This chat is excluded from AI reads."
			if err != nil {
				why = "Chat visibility could not be verified."
			}
			out[i] = assistantwire.InboxTriageVerdict{State: "error", Why: why}
			continue
		}
		item := b.triagePromptItem(it, language)
		if item.Described == "" {
			item.Described = p.Kinds[it.Kind]
		}
		input := prompts.RenderInboxItem(item)
		wg.Go(func() {
			v := s.triageModelIn(ctx, input, it.Rules, triagePreviewWait, hello)
			out[i] = assistantwire.InboxTriageVerdict{Tier: v.Tier(), Summary: v.Summary(), Reason: v.Reason(), Urgent: v.Urgent(),
				State: v.State(), Why: v.Why()}
		})
	}
	wg.Wait()
	return out
}
