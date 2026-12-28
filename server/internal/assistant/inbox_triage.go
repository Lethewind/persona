package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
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
// sorted: each open "Needs you" item tiered under an older revision is sorted again once by the model (retriageStale),
// triagepace.PerPass of them a pass. A rule tier given because the model failed is asked again anyway (retryRuled,
// TestInboxFallbackIsRetried); one given with no model or a held connection stays.
// 1: "Needs you" is only what is aimed at the owner; pushes, alerts, chatter, @all notices and requests to others or to
// bots are FYI (#7986).
// 2: the rule fallback stops over-calling action: a Lark group mention needs an actual @me (not merely @all, and not a
// mention kind with no @me flag at all) to be Needs you, and a doc notice is Needs you only when it is a mention of the
// owner (a reply, a comment or a share falls back to FYI, since the owner may not even be the one being asked).
// 3: tiers.md narrows "continuing a conversation" and "an @ in the body" to what actually names the owner (absent that,
// default FYI), and narrows the "when unsure" default itself to needing a specific person waiting on a specific thing;
// a plain card @ or bot @ in a lark-cli group (not a role-labeled card) now only sorts through the model, and an event
// with nothing else to go on (fallbackEventTier) defaults to FYI instead of Needs you.
const inboxTriageRev = 3

// triageInbox sorts open items whose content changed since they were last looked at into "Needs you" / "FYI" / "Noise"
// with a one-line summary (the small-task model, inbox.triage). It runs in the background; one pass at a time. When and
// whether an item sorted before is asked again is triagepace's: its cooldown, the owner's paths, a group's chatter.
func (s *Service) triageInbox(ctx context.Context) {
	b := &s.inbox
	if !b.triaging.TryLock() {
		return
	}
	now, cooldown, owner, rules := triagepace.Now(), triagepace.Cooldown(s.settings(ctx).InboxPaceSettings), append([]string{s.hello(ctx).Owner}, s.settings(ctx).OwnerAliases...), strings.TrimSpace(s.inboxConfig(ctx).Rules) != ""
	b.Hold()
	var todo, stale, ruled []*InboxItem
	var kept []*ledger.Write
	for _, it := range b.Held().Items() {
		if it.VisibilityExcluded || it.ExternallyRouted() {
			continue
		}
		if it.Open() && it.TriagedAt != it.Last && it.Context != "" {
			if it.HandlesNewMessages() { // its processing conversation decides (inbox_handle.go)
				it.TriagedAt, it.RuleOf, it.GroupSummaryPending = it.Last, "", false
				continue
			}
			if it.RuleOf == it.Last { // provisional rule tier: retried below, a few at a time
				if b.retryRuled(it) {
					ruled = append(ruled, it)
				}
				continue
			}
			q := b.policyOf(it) // a policy of the owner's has the last word: the model sorts a tier it would change, and at once Needs you
			p := tierPolicy(it, q)
			move := triagepace.NewMove(it.Kind, it.Preview, it.Context, it.Last, it.TriagedAt).Lark(it.Lark).MailDirect(it.Mail != nil && it.Mail.Direct).Graded(it.Tier, rules || strings.TrimSpace(it.Rules) != "" || p != nil && p.Tier != it.Tier || policyTwinOf(it, q) == TwinFirst).Policy(p != nil && p.Tier == TierAction)
			if step := b.pace.Triage(it.ID, move.Rule(b.ruleTier(it), it.Connector != nil && it.Connector.RuleTier == "").Pending(it.RuleOf != ""), owner, cooldown, now); step.Keeps() {
				w := ledger.BeginWrite(it) // a group's FYI or noise: the grade stands by rule, saved as a sort is, with no model
				it.TriagedAt, it.RuleOf = it.Last, ""
				b.Settle(w)
				w.WhenSaved(b.pace.Keep(it.ID, move)) // the pacing counts it then
				kept = append(kept, w)
			} else if step.Asks() { // else it waits out its cooldown: a pass after that asks
				todo = append(todo, it)
			}
		} else if b.retriageStale(it, false) {
			stale = append(stale, it)
		}
	}
	todo = append(todo, triagepace.RuledDue(&b.pace, ruled, now, func(it *InboxItem) time.Time { return it.UpdatedAt })...)
	// The oldest criteria's items go first, the newest activity first among them; each is tried once a run.
	slices.SortFunc(stale, func(x, y *InboxItem) int { return y.UpdatedAt.Compare(x.UpdatedAt) })
	for _, it := range stale[:min(len(stale), triagepace.PerPass)] {
		b.retriaged[it.ID] = true
		todo = append(todo, it)
	}
	b.Release()
	s.saveWrites(ctx, kept, "its triage by rule")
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
		for _, it := range todo {
			wg.Add(1)
			sem <- struct{}{}
			go func(it *InboxItem) {
				defer wg.Done()
				defer func() { <-sem }()
				if w := s.triage(ctx, it); w != nil {
					// Undone, the item is untriaged again: the next pass asks the model again.
					if failed := s.saveWrites(ctx, []*ledger.Write{w}, "its triage"); !failed[it.ID] {
						s.reconcileItemExternalEntityState(ctx, it)
					}
				}
			}(it)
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

// triage asks the model about an item in the list whose content changed; when the model fails the item gets its
// fallback tier (and no summary). When its connection is held the item stays untriaged. An item without a fallback
// (a connector's thing its rules leave to the model) keeps what it shows until a pass gets an answer. It returns the
// change, settled (inbox/ledger/rollback.go); nil when the item was left as it was.
func (s *Service) triage(ctx context.Context, it *InboxItem, onlyLast ...string) *ledger.Write {
	started := time.Now()
	last, v := s.askTriage(ctx, it, 90*time.Second, onlyLast...)
	if ctx.Err() != nil || v.state == triageExcluded || (len(onlyLast) > 0 && last != onlyLast[0]) {
		return nil
	}
	syncExtRuleVis(ctx, s)
	b := &s.inbox
	b.Hold()
	defer b.Release()
	if it.Last != last || it.HandlesNewMessages() || it.ExternallyRouted() { // the item moved on while the model answered
		return nil
	}
	ruled := it.RuleOf == last
	if v.state == "" {
		b.pace.RuledAnswered()
	}
	if ruled && (v.state != "" || !b.retryRuled(it)) {
		return nil // still no answer (it keeps its rule tier, a later pass asks again), or the item moved on meanwhile
	}
	if it.TriagedAt == last { // sorted again under new criteria (retriageStale)
		if v.state == triagePaused || v.state == triageUnconfigured || v.state == triageTimeout {
			delete(b.retriaged, it.ID) // the model wasn't there: a later pass tries again
			return nil
		}
		if !b.retriageStale(it, true) { // filed, handled or re-sorted meanwhile
			return nil
		}
	}
	w := ledger.BeginWrite(it)
	settled := func() *ledger.Write { b.Settle(w); return w }
	fallback := b.ruleTier(it)
	switch {
	case v.state == triagePaused:
		// The model's connection is held (quota used up, busy): not triaged, so a pass after it is back asks again.
		// Meanwhile an untriaged item sits in its rule tier rather than in "Needs you".
		if it.Tier == "" && fallback != "" {
			it.Tier, it.Reason, it.TriageRev, it.ResponseTier = fallback, b.byRules(), inboxTriageRev, ""
			b.applyPolicyTier(it)
			return settled()
		}
		return nil
	case v.state == "":
		w.WhenSaved(b.pace.Sort(it.ID, v.seen)) // the cooldown counts from then, and what the model was shown is seen
		if !keepsWords(it) && (it.TitleBy != TitleByAssistant || it.TriagedAt != last) {
			it.Summary = v.summary
		}
		if ruled && it.GroupSummaryPending { // the append already applied the rule floor and user policy
			it.TriagedAt, it.TriageRev = last, inboxTriageRev
			it.RuleOf, it.GroupSummaryPending = "", false
			return settled()
		}
		it.Tier, it.Reason = v.tier, v.reason
		it.Urgent = v.urgent && v.tier == TierAction
		it.ResponseTier = inboxautoagent.ResolveTriageResponseTier(it.Tier, string(v.responseTier), it.Title, it.Summary, it.Preview, it.Context, it.Doc != nil, it.Mail != nil, it.Moment != nil)
		if it.Group != nil { // an event sorted again: its tier is the model's now, not its connector's rule
			it.TriagedBy = "model"
		}
	case fallback == "" || it.TriagedAt == last:
		// No fallback, or sorted before (retriageStale): what it shows stays.
		return nil
	default:
		if v.err != nil {
			s.logf("inbox: triage %s: %v", it.ID, v.err)
		}
		it.Tier, it.Reason, it.ResponseTier = fallback, b.byRules(), ""
	}
	b.applyPolicyTier(it) // the user's policy has the last word on the tier (inbox_policies.go)
	b.liftMerged(it)      // a merged row stays at its rows' highest tier (inbox_merge.go, #7230)
	it.TriageRev, it.RuleOf, it.GroupSummaryPending = inboxTriageRev, "", false
	if v.state == triageFailed || v.state == triageTimeout {
		// The model was asked and did not answer: the rule tier stands in until it does (retryRuled). Not "no model"
		// (nothing to wait for), and not a held connection (handled above). The rule-tiered items are not asked again
		// right after a failure: new items asking it in the meantime find out first whether it is back.
		it.RuleOf = last
		b.pace.DeferRuled(triagepace.Now())
	} else {
		it.TriagedAt = last
	}
	it.Timing().Triaged(last, started)
	b.noteTriaged(it)
	// Triage can settle an item read elsewhere while it was still untriaged (not one filed while the model thought).
	if it.Read && it.Tier != TierAction && it.Open() && record.CurrentSuggestion(it) == nil {
		b.File(it, time.Now(), "read")
	}
	return settled()
}

// retryRuled allows retries of a provisional rule decision until processing or a follow-up owns that activity. Under b.mu.
func (b *inboxBook) retryRuled(it *InboxItem) bool {
	return it.Open() && it.RuleOf == it.Last && it.TriagedAt != it.Last && it.Context != "" && !it.HandlesNewMessages() &&
		it.Follow == nil && (it.Agent == nil || it.Agent.SessionID == "" || it.Agent.Of != it.Last)
}

// retriageStale: an open "Needs you" item whose tier was given under older criteria (inboxTriageRev), not yet sorted
// again this run (asked: it is being, so that is not checked). Only Lark and mail items and connectors' events (a
// connector's other items carry its rules' tier). Left out: anything the AI twin or a follow-up touched (handling, a
// suggestion, a due check, its agent record: their Needs you is theirs), a tier a policy sets (it would set it again),
// and items without text. Under b.mu.
func (b *inboxBook) retriageStale(it *InboxItem, asked bool) bool {
	p := b.policyOf(it)
	return inboxcontext.ShouldRetriageStale(it.Open(), it.Tier, it.TriageRev, inboxTriageRev, it.Context, it.TriagedAt, it.Last,
		it.Handled(), record.CurrentSuggestion(it) != nil, it.Handling != nil, it.Follow != nil, it.Agent != nil,
		!asked && b.retriaged[it.ID], it.Connector != nil, it.Group != nil, p != nil && p.Tier != "")
}

// Why the model gave no tier (a triage verdict's state, GET /api/v1/inbox triage.state), the most telling first.
const (
	triageUnconfigured = inboxcontext.TriageUnconfigured // the model's outcomes are TriageOutcome's (one definition)
	triagePaused       = inboxcontext.TriagePaused
	triageFailed       = inboxcontext.TriageFailed
	triageTimeout      = inboxcontext.TriageTimeout
	triageBehind       = "behind"   // not asked: the round had more new items than it triages (admitInbox)
	triageExcluded     = "excluded" // not asked: the source-privacy boundary leaves the item for the owner
)

var triageStates = []string{triageUnconfigured, triagePaused, triageFailed, triageTimeout, triageBehind}

// triageVerdict is the model's answer about one item, or (state) why there is none.
type triageVerdict struct {
	tier, summary, reason string
	responseTier          assistantwire.InboxResponseTier
	urgent                bool   // someone waits, a deadline is near (action only)
	state                 string // "" when answered
	asked                 bool   // the model was called; seen is what it was shown of the item (askTriage)
	seen                  triagepace.Seen
	why                   string // the state for people: "model out of quota"
	err                   error
}

// askTriage asks the model about one item, under the item's own rules when its source sent some (they replace
// inbox.rules; the default criteria stay underneath). last is the Last it asked about.
func (s *Service) askTriage(ctx context.Context, it *InboxItem, timeout time.Duration, onlyLast ...string) (last string, v triageVerdict) {
	b := &s.inbox
	b.Hold()
	last = it.Last
	b.Release()
	allowed, err := s.inboxVisibilityModelAllowed(ctx, it)
	if err != nil {
		return last, triageVerdict{state: triageFailed, why: i18n.T(s.lang(ctx), "assistant-inbox_triage.failed"), err: err}
	}
	if !allowed {
		return last, triageVerdict{state: triageExcluded}
	}
	hello := s.hello(ctx)
	language := answerLanguage(hello.Locale)
	b.Hold()
	last = it.Last
	if len(onlyLast) > 0 && last != onlyLast[0] {
		b.Release()
		return last, v
	}
	input, rules, seen := prompts.RenderInboxItem(b.triagePromptItem(it, language)), strings.TrimSpace(it.Rules), triagepace.Saw(it.Context, it.Lark)
	b.Release()
	v = s.triageModelIn(ctx, input, rules, timeout, hello)
	v.seen = seen
	return last, v
}

// triageModelIn asks the triage model about one item's prompt input under rules (its source's; "" the Inbox's), with
// the same owner and language snapshot as the input.
func (s *Service) triageModelIn(ctx context.Context, input, rules string, timeout time.Duration, hello Hello) (v triageVerdict) {
	if rules == "" {
		rules = s.inboxConfig(ctx).Rules
	}
	extContext, _ := s.inboxExtensionContext(ctx)
	extContext = append(extContext, s.inboxMemoryContext(ctx, input)...) // memory_extension_source.go
	system := prompts.RenderInboxTriage(prompts.InboxTriage{Owner: hello.Owner, Rules: rules, Language: answerLanguage(hello.Locale),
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
	v.state, v.why, v.tier, v.summary, v.reason, v.urgent = inboxcontext.TriageOutcome(s.lang(ctx), paused, quota, modelUnconfigured(err), slow, out.Tier, out.Summary, out.Reason, out.Urgent, func(s string, n int) string { return clip(oneLine(s), n) })
	if v.tier == TierAction {
		v.responseTier = inboxautoagent.NormalizeResponseTier(out.ResponseTier)
	}
	v.err, v.asked = err, true
	return v
}

// ruleTier is the fallback tier, without a model: people talking to me need me, groups are FYI, bots and lists are
// noise; a connector's item has the tier its rules gave, else noise; a plugin's connector's none ("": only the model
// sorts it, inbox_admit.go), nor one's whose source is not known yet to be built in (the manager just started).
func (b *inboxBook) ruleTier(it *InboxItem) string {
	connRule := cmp.Or(it.Connector, &InboxConnector{}).RuleTier
	docNotice, momentNotice := cmp.Or(it.Doc, &InboxDoc{}).Notice, cmp.Or(it.Moment, &InboxMoment{}).Notice
	return inboxcontext.RuleTier(it.Connector != nil, connRule, b.fromExtension(it.Source), b.builtinSource(it.Source),
		it.Kind, it.Lark != nil && it.Lark.AtMe, docNotice, momentNotice, it.Mail != nil && it.Mail.Direct)
}

// A routing decision names a recipient. The source rules still decide the
// provisional tier while that recipient checks whether the owner needs to act.
func (b *inboxBook) screenExternalInbox(it *InboxItem, now time.Time) {
	tier := b.ruleTier(it)
	switch {
	case it.Urgent || it.OwnerOK():
		tier = TierAction
	case tier == "" || tier == TierNoise:
		tier = TierFYI
	}
	it.Tier = tier
	if tier == TierAction {
		b.explainExternalAction(it)
	}
	it.Handling = &InboxHandling{Owner: HandlingOwner, State: HandlingLooking, Since: &now}
}

func (b *inboxBook) explainExternalAction(it *InboxItem) {
	if strings.TrimSpace(it.Reason) == "" {
		it.Reason = clip(oneLine(firstNonEmpty(strings.TrimSpace(it.Summary), strings.TrimSpace(it.Preview),
			strings.TrimSpace(it.Title), inboxcontext.TierWord(b.UserLang(), TierAction))), 160)
	}
	b.sanitizeExternalCommandTitle(it, it.Reason)
}

// triagePromptItem separates the newest message from the older conversation
// context the triage model sees. The larkcli DM path keeps its established
// bare-preview boundary (#9124, pinned by goldens); other connector chat items
// (the larkx chat connector, iMessage, …) bundle earlier history in Context while
// Preview/Sender name only the newest message, so they get the same Latest
// boundary with the newest sender prefixed (#25957). Non-chat kinds (bot, doc,
// moment) and items without a bundled history keep the flat rendering.
func (b *inboxBook) triagePromptItem(it *InboxItem, language string) prompts.InboxItem {
	p := b.promptItemIn(it, language)
	if it.Connector == nil {
		return p
	}
	switch {
	case it.Source == "larkcli" && it.Kind == KindDM:
		p.Latest = it.Preview
	case it.Source != "larkcli" && inboxreconcile.IsConnectorChatKind(it.Kind) && strings.TrimSpace(it.Context) != "":
		p.Latest = inboxreconcile.TriageConnectorLatestLine(it.Preview, it.Sender, oneLine, clipRunesTo)
	}
	return p
}

func (b *inboxBook) promptItem(it *InboxItem) prompts.InboxItem {
	return b.promptItemIn(it, answerLanguage(string(b.UserLang())))
}

var errDraftUngrounded = i18n.Err("assistant-inbox_triage.draft_ungrounded")

func (b *inboxBook) promptItemIn(it *InboxItem, language string) prompts.InboxItem {
	return inboxreconcile.BuildInboxPromptItem(language, it.Kind, it.Source, b.kindWords(it.Source, it.Kind), it.Context,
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
	textPolicy     *InboxReplyPolicySnapshot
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
	b.Hold()
	it, ok := b.Held().Items()[id]
	b.Release()
	if !ok {
		return "", ledger.ErrNoItem
	}
	allowed, err := s.inboxVisibilityModelAllowed(ctx, it)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", errCannotReply
	}
	preDraftSeq, preDraftSeqErr := s.approvalDurable().CurrentGlobalSeq(ctx)
	b.Hold()
	it, ok = b.Held().Items()[id]
	var item prompts.InboxItem
	var styleTarget ownerstyle.Target
	var draftSnap inboxcontext.ItemSnapshot
	var authorization onDemandDraftAuthorization
	var policyItem replyPolicyItemData
	var existingSnap *InboxReplyPolicySnapshot
	var composeSnapBase outboundcomposeadapt.InboxShadowSnapshot
	if ok {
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
				b.Release()
				return "", errSuggestionStale
			}
		}
		authorization.before = record.StateOf(it)
		authorization.draftSeq, authorization.draftSeqKnown = preDraftSeq, preDraftSeqErr == nil
		authorization.composeMode = composeMode
		authorization.policy = cloneReplyPolicyForSend(policyCfg)
		authorization.policyState, _ = json.Marshal(policyCfg)
		authorization.applied = replyPolicyItemApplies(policyCfg, it)
		authorization.instruction = strings.TrimSpace(instruction)
		authorization.conversation = it.Context
		if authorization.applied {
			if strictVersion && expectedVersion <= 0 {
				// An old Workbench redraft cannot prove which suggestion it rewrites. Ordinary new drafts remain unversioned,
				// but a policy-scoped replacement must start from the exact current card rather than supersede a newer one.
				b.Release()
				return "", errSuggestionStale
			}
			if legacyReplyPolicyConfig(policyCfg) {
				if err := replyPolicySuggestionGate(it, SuggestReply, policyCfg); err != nil {
					b.Release()
					return "", err
				}
			}
		}
		item = b.promptItemIn(it, language)
		styleTarget = b.ownerStyleTargetLocked(it)
		styleTarget.TargetLang = outboundvoice.InferTargetLang(it.Context, it.Summary, it.Title, instruction)
		draftSnap = b.richContextSnapshotLocked(it, styleTarget.KbChat)
		if policy.enabled {
			policyItem = snapshotItemForReplyPolicyLocked(it)
			existingSnap = cloneReplyPolicySnapshot(it.ReplyPolicy)
		}
		if composeMode == outboundcompose.ModeEnforce {
			legacySeq := 0
			if record.LegacySuggestion(it) != nil {
				legacySeq = 1
			}
			composeSnapBase = s.snapshotInboxShadowLocked(it, hello.Owner, nil, max(it.SuggestSeq, legacySeq)+1, "draft", strings.TrimSpace(instruction))
		}
	}
	b.Release()
	if !ok {
		return "", ledger.ErrNoItem
	}
	if policy.enabled {
		if _, err := s.gateReplyPolicySuggestion(ctx, policy, policyItem, existingSnap, instruction); err != nil {
			return "", errReplyPolicyBlocked
		}
	}
	trimmedInstruction := strings.TrimSpace(instruction)
	freshCfg, freshErr := s.inboxConfigFresh(ctx)
	if freshErr != nil {
		return "", errReplyPolicyDenied
	}
	b.Hold()
	live := b.Held().Items()[id]
	visExcluded := live != nil && (!inboxVisibilityAllowedLocked(b, live, freshCfg.Visibility, nil) || !s.inboxVisibilityProviderAllowed(freshCfg.Visibility, live.Source))
	b.Release()
	if live == nil {
		return "", ledger.ErrNoItem
	}
	if visExcluded {
		s.quarantineInboxVisibility(ctx, freshCfg.Visibility)
		return "", errCannotReply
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
			if legacyReplyPolicyConfig(authorization.policy) && authorization.applied && authorization.instruction != "" {
				// An instruction is owner-introduced text just like an edit on a suggestion card. Classify the generated
				// result with that instruction and the original conversation; the item's old category alone cannot authorize it.
				category, err := s.classifyReplyPolicyInput(cctx, authorization.policy, prompts.InboxReplyPolicyInput{
					Text: text, Original: authorization.conversation + "\n\nOwner draft instruction:\n" + authorization.instruction, Edit: true,
				})
				if err != nil || replyRoute(category, authorization.policy) != ReplyRouteOwnerDraft {
					return "", errReplyPolicyDenied
				}
				authorization.textAuthorized = true
			}
			liveCfg, liveErr := s.inboxConfigFresh(cctx)
			if liveErr != nil {
				return "", errReplyPolicyDenied
			}
			if livePolicy := compileReplyPolicy(liveCfg.ReplyPolicy); livePolicy.enabled {
				b.Hold()
				live := b.Held().Items()[id]
				if live == nil {
					b.Release()
					return "", ledger.ErrNoItem
				}
				if inboxVisibilityWithMembersExcludedLocked(b, live, liveCfg.Visibility) {
					b.Release()
					return "", errCannotReply
				}
				unchanged := bytes.Equal(authorization.before, record.StateOf(live))
				currentApplies := livePolicy.appliesToItem(live)
				liveCV := record.ReplyPolicyContentVersion(live)
				b.Release()
				// Compiled policies reject a transition before spending another classifier call. Legacy policies use the
				// raw-configuration comparison in finishOnDemandDraft, which also catches cross-schema transitions.
				policyChanged := policy.enabled && (authorization.applied != currentApplies ||
					authorization.applied && !reflect.DeepEqual(policyCfg, liveCfg.ReplyPolicy))
				if unchanged && (authorization.applied || currentApplies) && policyChanged {
					return "", errReplyPolicyBlocked
				}
				if policy.enabled && liveCV == policyItem.contentVersion {
					classifierItem := policyItem
					if instruction = strings.TrimSpace(instruction); instruction != "" {
						classifierItem = replyPolicyItemWithInstruction(classifierItem, &InboxChainEntry{Detail: instruction})
					}
					snap, err := s.gateReplyPolicySend(ctx, policy, classifierItem, text)
					if err != nil {
						return "", errReplyPolicyBlocked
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
	var drafts []outboundvoice.ModelDraft
	s.inbox.Hold()
	if it := s.inbox.Held().Items()[id]; it != nil {
		drafts = replyModelDrafts(it)
	}
	s.inbox.Release()
	return outboundvoice.ReplyDraft(card != "", body.Draft, drafts, text)
}

// replyModelDrafts are the model's texts a plain reply to it may send (#28305): its reply suggestion as the reply box
// shows it (old clients' agent.draft too), then the drafts POST /draft handed the composer. Under b.mu.
func replyModelDrafts(it *InboxItem) []outboundvoice.ModelDraft {
	if g := record.CurrentSuggestion(it); g != nil && g.Kind == SuggestReply && !g.Handback && g.PublishedByExtension == "" {
		return outboundvoice.ReplyBoxDrafts(g.Text, g.Owner, g.ToneCard, it.HandedDrafts, it.HandedCards)
	}
	return outboundvoice.ReplyBoxDrafts("", nil, proto.ToneCardRef{}, it.HandedDrafts, it.HandedCards)
}

// finishOnDemandDraft keeps the legacy transient result only while the item remains outside reply-policy scope. Inside
// scope, the exact same text becomes a normal reply suggestion and old-App mirror; direct /reply and workbench sends then
// traverse edit veto, snapshot authorization and send-once instead of mistaking model output for owner-authored text.
func (s *Service) finishOnDemandDraft(ctx context.Context, id, text string, authorization onDemandDraftAuthorization, publishedVersion *int) (string, error) {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return "", errReplyPolicyDenied
	}
	b := &s.inbox
	owner := s.hello(ctx).Owner
	b.Hold()
	unlockErr := func(e error) (string, error) { b.Release(); return "", e }
	it := b.Held().Items()[id]
	if it == nil {
		return unlockErr(ledger.ErrNoItem)
	}
	if !inboxVisibilityAllowedLocked(b, it, cfg.Visibility, nil) || !s.inboxVisibilityProviderAllowed(cfg.Visibility, it.Source) {
		b.Release()
		s.quarantineInboxVisibility(ctx, cfg.Visibility)
		return "", errCannotReply
	}
	applies := replyPolicyItemApplies(cfg.ReplyPolicy, it)
	publish, _, publishedBy := inboxcontext.DraftPublish(ctx)
	dg, hText, hNote, hLinks, cov, reason, dgCount := cardpolicy.EvaluateInboxReplyGrounding(b.UserLang(), it.Connector, it.Title, it.Preview, it.Context, text, authorization.instruction, nil)
	if dg {
		s.logf("inbox: grounding_downgrade item=%s coverage=%s reason=%s ungrounded=%d", it.ID, cov, reason, dgCount)
		if !publish {
			return unlockErr(errDraftUngrounded)
		}
	}
	returnTransient := func() (string, error) {
		it.HandedDrafts, it.HandedCards = outboundvoice.HandDraftWith(it.HandedDrafts, it.HandedCards, text, authorization.card) // a "Send" of it is the model's in the ledger (#28305)
		b.Release()
		s.saveInbox(ctx, []*InboxItem{it})
		return text, nil
	}
	if !applies && !authorization.applied && !publish {
		return returnTransient()
	}
	if !bytes.Equal(authorization.before, record.StateOf(it)) {
		return unlockErr(errSuggestionStale)
	}
	if authorization.applied && !applies {
		return unlockErr(errReplyPolicyDenied)
	}
	if !applies && !publish {
		return returnTransient()
	}
	legacyPolicy := applies && legacyReplyPolicyConfig(cfg.ReplyPolicy)
	if legacyPolicy && authorization.instruction != "" && !authorization.textAuthorized {
		return unlockErr(errReplyPolicyDenied)
	}
	compiledPolicy := compileReplyPolicy(cfg.ReplyPolicy)
	if applies && !legacyPolicy && compiledPolicy.enabled &&
		(authorization.textPolicy == nil || compiledPolicy.allowsOwnerDraft(authorization.textPolicy, record.ReplyPolicyContentVersion(it)) != nil) {
		return unlockErr(errReplyPolicyBlocked)
	}
	if !it.Open() {
		return unlockErr(errInboxItemDone)
	}
	if authorization.applied && !reflect.DeepEqual(authorization.policy, cfg.ReplyPolicy) {
		return unlockErr(errReplyPolicyDenied)
	}
	if legacyPolicy {
		if err := replyPolicySuggestionGate(it, SuggestReply, cfg.ReplyPolicy); err != nil {
			return unlockErr(err)
		}
	}
	if !dg && uncertainLegacyReplyAttempt(it, text, nil) != nil {
		return unlockErr(errSuggestionStale)
	}
	nextSeq := it.SuggestSeq
	if record.LegacySuggestion(it) != nil {
		nextSeq = max(nextSeq, 1)
	}
	now := time.Now().UTC()
	publishedByName := inboxExtensionName(s, publishedBy, b.UserLang())
	if dg {
		g := &InboxSuggestion{Version: nextSeq + 1, Kind: SuggestReply, Text: hText, Note: hNote, Handback: true, Links: hLinks, At: now,
			SourceOf: record.SuggestionReplyTarget(it), OnDemand: publishedBy == "", PublishedByExtension: publishedBy, PublishedByExtensionName: publishedByName}
		if it.Agent != nil {
			g.Owner = &SessionRef{MachineID: it.Agent.MachineID, SessionID: it.Agent.SessionID}
		}
		w := ledger.BeginWrite(it)
		if it.Agent == nil {
			it.Agent = &InboxAgent{State: AgentSkipped}
		}
		it.SuggestSeq, it.Suggestion, it.Agent.Wake, it.Agent.Back = g.Version, g, false, ""
		it.SetHandling(HandlingDone, "", now)
		b.ChainAdd(it, InboxChainEntry{Kind: ChainHandling, At: now, Text: i18n.T(b.UserLang(), "assistant-inbox_chain.suggested_handback"), Detail: clip(hText, 600)})
		b.Settle(w)
		b.Release()
		if failed := s.saveWrites(ctx, []*ledger.Write{w}, "its grounded handback suggestion"); failed[id] || w.Undone() {
			return "", errInboxNotPersisted
		}
		if publishedVersion != nil {
			*publishedVersion = g.Version
		}
		return hText, nil
	}
	wireLint, rawLint := outboundvoice.LintInboxReplyReports(outboundVoiceGateMode(s, ctx), text, it.Context, authorization.instruction)
	composeNote, composeAnnotated := "", false
	if authorization.compose != nil {
		missingDec, dialectRes := authorization.compose.EffectiveAnnotations(authorization.composeApplied)
		wireLint, composeNote = outboundvoice.AttachComposeInboxAnnotations(b.UserLang(), wireLint, "", authorization.composeApplied, text, authorization.compose.BaselineText(), missingDec, dialectRes)
		composeAnnotated = authorization.composeApplied || missingDec || dialectRes
	}
	g := &InboxSuggestion{Version: nextSeq + 1, Kind: SuggestReply, Text: text, Note: composeNote, At: now,
		SourceOf: record.SuggestionReplyTarget(it), MailTarget: record.MailTargetOf(it.Mail), OnDemand: publishedBy == "",
		PublishedByExtension: publishedBy, PublishedByExtensionName: publishedByName,
		ReplyPublicationPending: true, LintReport: wireLint, TelemetryLintReport: rawLint, ComposeAnnotated: composeAnnotated, ToneCard: authorization.card,
		DraftSeq: authorization.draftSeq, DraftSeqKnown: authorization.draftSeqKnown}
	if it.Agent != nil {
		g.Owner = &SessionRef{MachineID: it.Agent.MachineID, SessionID: it.Agent.SessionID}
	}
	if legacyPolicy {
		snapshotReplyPolicy(g, it, cfg.ReplyPolicy)
	} else if applies {
		g.ReplyPolicy = cloneReplyPolicySnapshot(authorization.textPolicy)
		it.ReplyPolicy = cloneReplyPolicySnapshot(authorization.textPolicy)
	}
	if uncertainReplyOperation(it, g, text, true) != nil {
		// This endpoint has no attempt outcome to return. Keep an unresolved physical send on its existing card instead
		// of returning the same text as though it were safe for an old client to send again.
		b.Release()
		return "", errSuggestionStale
	}
	w := ledger.BeginWrite(it)
	if it.Agent == nil {
		it.Agent = &InboxAgent{State: AgentSkipped}
	}
	it.SuggestSeq, it.Suggestion = g.Version, g
	it.Agent.Wake, it.Agent.Back = false, ""
	it.SetHandling(HandlingDone, "", now)
	var link *InboxChainLink
	if it.Agent.MachineID != "" || it.Agent.SessionID != "" {
		link = &InboxChainLink{Type: LinkSession, MachineID: it.Agent.MachineID, SessionID: it.Agent.SessionID}
	}
	b.ChainAdd(it, InboxChainEntry{Kind: ChainHandling, At: now, Text: inboxcontext.SuggestedReplyChainText(b.UserLang(), publishedBy, publishedByName), Detail: clip(text, 600), Link: link})
	if mirroredLegacyReply(it) == nil {
		b.Restore(w)
		b.Release()
		return "", errSuggestionStale
	}
	var shadowSnap outboundcomposeadapt.InboxShadowSnapshot
	if authorization.composeMode == outboundcompose.ModeShadow {
		shadowSnap = s.snapshotInboxShadowLocked(it, owner, nil, g.Version, text, authorization.instruction)
	}
	b.Settle(w)
	b.Release()
	failed := s.saveWrites(ctx, []*ledger.Write{w}, "its on-demand reply suggestion")
	if hook := s.inbox.onDemandDraftSaveHook; hook != nil {
		hook()
	}
	b.Hold()
	undone := w.Undone()
	tombstone := false
	if failed[id] && !undone && b.IsCurrent(it) && record.CurrentSuggestion(it) == g {
		// A concurrent mutation can make the generic rollback unsafe even though this exact mirror was never saved.
		// Keep its AI provenance as a fail-closed tombstone instead of letting a later old-client /reply treat the
		// unpublished model text as an owner-authored direct reply.
		g.ReplyPublicationFailed = true
		b.Touched(it.ID)
		tombstone = true
	}
	current := b.IsCurrent(it) && mirroredLegacyReply(it) == g && w.Unchanged()
	b.Release()
	if tombstone {
		// The first failed save can be followed by a successful metadata write that still carries the false marker. Persist
		// the tombstone as its own change, without SaveWrites' automatic rollback of the mirror it is meant to quarantine.
		s.saveInbox(ctx, []*InboxItem{it})
	}
	if failed[id] || undone {
		return "", errInboxNotPersisted
	}
	if !current {
		// A newer device state can prevent rollback of a failed write, or can replace the mirror just after a successful
		// one. In either case this request must not return obsolete text as though its own mirror were still sendable.
		return "", errSuggestionStale
	}
	if g.ReplyPublicationPending {
		// Publication is a two-phase durable change. The first row is deliberately pending; only a separate successful
		// commit makes the model text confirmable. A restart between them therefore retains a fail-closed marker.
		b.Hold()
		stillCurrent := b.IsCurrent(it) && record.CurrentSuggestion(it) == g && mirroredLegacyReply(it) == g
		var committedState []byte
		if stillCurrent {
			g.ReplyPublicationPending = false
			b.Touched(it.ID)
			committedState = record.StateOf(it)
		}
		b.Release()
		if !stillCurrent {
			return "", errSuggestionStale
		}
		if commitFailed := s.saveInbox(ctx, []*InboxItem{it}); commitFailed[id] {
			b.Hold()
			if record.CurrentSuggestion(it) == g {
				g.ReplyPublicationPending = true
				b.Touched(it.ID)
			}
			b.Release()
			return "", errInboxNotPersisted
		}
		b.Hold()
		committed := b.IsCurrent(it) && record.CurrentSuggestion(it) == g && mirroredLegacyReply(it) == g &&
			!g.ReplyPublicationPending && bytes.Equal(record.StateOf(it), committedState)
		b.Release()
		if !committed {
			// The second save may have persisted a concurrent replacement. Never return this request's superseded text as
			// though the exact suggestion it published were still the live, confirmable mirror.
			return "", errSuggestionStale
		}
	}
	if publishedVersion != nil {
		*publishedVersion = g.Version
	}
	if shadowSnap.Valid() {
		s.shadowComposeInboxReply(ctx, shadowSnap)
	}
	return text, nil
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
	live *InboxItem
	item InboxItem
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

func inboxDraftPolicyInit(s *Service, ctx context.Context, id string) (assistantwire.InboxConfig, replyPolicySpec, error) {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return assistantwire.InboxConfig{}, replyPolicySpec{}, errReplyPolicyDenied
	}
	if legacyReplyPolicyConfig(cfg.ReplyPolicy) {
		if err := s.classifyInboxReplyPolicyForDraft(ctx, id, cfg.ReplyPolicy); err != nil {
			return assistantwire.InboxConfig{}, replyPolicySpec{}, errReplyPolicyDenied
		}
	}
	return cfg, compileReplyPolicy(cfg.ReplyPolicy), nil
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
// item filed since (errInboxItemDone). Checked with the copy for the reply, so an item filed after sendFromCard
// looked is not answered and keeps its mark (#4871).
func (s *Service) replyInboxFrom(ctx context.Context, id, text, clientID string, fromCard bool, changes ...DocChange) (InboxItem, error) {
	return s.replyInboxFromVersion(ctx, id, text, clientID, fromCard, 0, changes...)
}

// replyInboxFromVersion carries the suggestion version rendered on a Workbench card. Zero is an old unversioned card;
// it remains valid only outside reply-policy scope.
func (s *Service) replyInboxFromVersion(ctx context.Context, id, text, clientID string, fromCard bool, expectedVersion int, changes ...DocChange) (InboxItem, error) {
	return s.replyInboxDoModeVersion(ctx, id, text, clientID, fromCard, true, false, expectedVersion, changes...)
}

// replyInboxDo is replyInboxFrom; file false keeps the item open (a confirmed suggestion's reply: the event waits for
// the other side), a repeat of the reply still being answered as sent.
func (s *Service) replyInboxDo(ctx context.Context, id, text, clientID string, fromCard, file bool, changes ...DocChange) (InboxItem, error) {
	return s.replyInboxDoFull(ctx, id, text, clientID, fromCard, file, false, 0, nil, changes...)
}

// replyInboxDoMentions is replyInboxDo with explicit bound mentions forwarded to the connector.
func (s *Service) replyInboxDoMentions(ctx context.Context, id, text, clientID string, fromCard, file bool, mentions []InboxMention, changes ...DocChange) (InboxItem, error) {
	return s.replyInboxDoFull(ctx, id, text, clientID, fromCard, file, false, 0, mentions, changes...)
}

// replyInboxDoMode adds the direct /reply route's waiting mode without changing the shared send-once path used by
// handed-off suggestions. followDirect is true only for POST /api/v1/inbox/{id}/reply.
func (s *Service) replyInboxDoMode(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, changes ...DocChange) (InboxItem, error) {
	return s.replyInboxDoModeVersion(ctx, id, text, clientID, fromCard, file, followDirect, 0, changes...)
}

func (s *Service) replyInboxDoModeVersion(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, expectedVersion int, changes ...DocChange) (InboxItem, error) {
	if out, rerouted, err := s.routeLegacyReplyConfirmation(ctx, id, text, clientID, fromCard, followDirect, true, nil, nil, expectedVersion, changes); rerouted {
		return out, err
	}
	return s.replyInboxDoModeDirect(ctx, id, text, clientID, fromCard, file, followDirect, expectedVersion, changes...)
}

// uncertainLegacyReplyAttempt finds the same unresolved physical action even after its mirror was rejected, replaced,
// or left policy scope. A fresh caller UUID is not evidence that the previous external reply is known not to exist.
// The caller holds inbox.mu.
func uncertainLegacyReplyAttempt(it *InboxItem, text string, changes []DocChange) *InboxSuggestionAttempt {
	return matchingLegacyReplyAttempt(it, text, changes, false)
}

func completedLegacyReplyAttempt(it *InboxItem, text string, changes []DocChange) *InboxSuggestionAttempt {
	return matchingLegacyReplyAttempt(it, text, changes, true)
}

func matchingLegacyReplyAttempt(it *InboxItem, text string, changes []DocChange, completed bool) *InboxSuggestionAttempt {
	if it == nil {
		return nil
	}
	text, target := strings.TrimSpace(text), record.SuggestionReplyTarget(it)
	for _, a := range it.SuggestionAttempts {
		if a == nil || a.Target != target || (completed && a.Status != suggestionSent) || (!completed && a.Status != suggestionUnknown && a.Status != suggestionSending) {
			continue
		}
		if actual := actualReply(a); actual == nil {
			if a.Text == text && len(changes) == 0 {
				return a
			}
		} else if actual.Text == text && slices.Equal(actual.Changes, changes) {
			return a
		}
	}
	return nil
}

// guardReply is g's verdict on the live item, with the item as listed.
func guardReply(ctx context.Context, s *Service, g *inboxcontext.ReplyGuard, id string) (InboxItem, error) {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return InboxItem{}, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
	}
	b, providers := &s.inbox, s.inboxVisibilityProviders(cfg.Visibility)
	return b.Judge(id, func(it *InboxItem) error {
		return g.Check(record.ReplyGuardState(it), it != nil && (inboxVisibilityWithMembersExcludedLocked(b, it, cfg.Visibility) ||
			g.Extension() && !inboxVisibilityAllowedLocked(b, it, cfg.Visibility, providers)))
	})
}

// routeLegacyReplyConfirmation recognizes a visible old-App AI mirror and a current suggestion whose durable attempt
// survived a restart. It runs before collection or per-item send locks, so the nested suggestion send cannot self-deadlock
// or lose its AI identity while waiting.
func (s *Service) routeLegacyReplyConfirmation(ctx context.Context, id, text, clientID string, fromCard, followDirect, full bool, mailUID *uint32, mailVersion *string, expectedVersion int, changes []DocChange) (InboxItem, bool, error) {
	if suggestionSendOnly(ctx) || !followDirect && !fromCard {
		return InboxItem{}, false, nil
	}
	b := &s.inbox
	guard := inboxcontext.ReplyGuardFrom(ctx)
	b.Hold()
	it := b.Held().Items()[id]
	var g *InboxSuggestion
	var durable, uncertain, completed *InboxSuggestionAttempt
	var sources, rejectedDrafts []string
	var out InboxItem
	if it != nil {
		if g = mirroredLegacyReply(it); g == nil {
			if candidate := record.CurrentSuggestion(it); candidate != nil && candidate.Kind == SuggestReply && !candidate.Handback && record.SuggestionAttempt(it, candidate.Version) != nil {
				g, durable = candidate, record.SuggestionAttempt(it, candidate.Version)
			}
		}
		sources = record.ReplyPolicySourceSet(it)
		uncertain, completed = uncertainLegacyReplyAttempt(it, text, changes), completedLegacyReplyAttempt(it, text, changes)
		if completed != nil && !guard.Binds(completed.Version) {
			completed = nil // a receipt of another suggestion version does not answer this request
		}
		if uncertain != nil || completed != nil {
			out = it.Listed()
		}
		if g != nil {
			durable = record.SuggestionAttempt(it, g.Version)
		} else {
			rejectedDrafts = append([]string(nil), it.RejectedReplyDrafts...)
			if it.RejectedReplyDraft != "" {
				rejectedDrafts = append(rejectedDrafts, it.RejectedReplyDraft)
			}
		}
	}
	if g != nil {
		// The suggestion belongs to the live item. Keep the failure tombstone and version checks on the same locked snapshot
		// instead of reading a marker that a concurrent publication can change after b.mu is released.
		snapshot := *g
		g = &snapshot
	}
	b.Release()
	if uncertain != nil {
		return out, true, unknownSuggestionReply()
	}
	if completed != nil {
		if mailUID == nil && mailVersion == nil {
			// The successful response may have been lost after its mirror was cleared. The durable sent receipt is the reply;
			// repeating the old request must not mint a fresh direct-send identity.
			return out, true, nil
		}
		var target *inboxMailTarget
		if actual := actualReply(completed); actual != nil {
			target = actual.MailTarget
		}
		if target == nil || mailUID != nil && *mailUID != target.UID || mailVersion != nil && *mailVersion != target.Version {
			return out, true, errMailReplyTargetChanged
		}
		// A checked retry is the same completed operation only when its expectations match the original proposal.
		return out, true, nil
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
	if g == nil && !workbench && len(rejectedDrafts) == 0 {
		return InboxItem{}, false, nil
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
		return InboxItem{}, true, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
	}
	if !replyPolicySourcesApply(cfg.ReplyPolicy, sources) {
		return InboxItem{}, false, nil
	}
	if g == nil && slices.Contains(rejectedDrafts, strings.TrimSpace(text)) {
		// Rejection on another device removed the mirror, not its model provenance. Only different owner-authored text
		// may use the direct legacy path; no exact rejected on-demand draft can be revived as one.
		return InboxItem{}, true, errReplyPolicyDenied
	}
	if g != nil && (mailUID != nil || mailVersion != nil) {
		target := g.MailTarget
		if target == nil {
			return InboxItem{}, true, errMailReplyTargetChanged
		}
		mailOK := inboxsend.NewMailTarget(&target.UID, &target.Version).Matches(mailUID, mailVersion)
		if !mailOK {
			return InboxItem{}, true, errMailReplyTargetChanged
		}
	}
	if workbench {
		switch {
		case g == nil:
			return InboxItem{}, true, errSuggestionStale
		case expectedVersion == 0:
			// An old unversioned retry may read back an uncertain or completed outcome, but cannot retry a known-none
			// failed attempt belonging to a versioned replacement card.
			if durable == nil || durable.Text != text || durable.Status == suggestionFailed {
				return InboxItem{}, true, errSuggestionStale
			}
		case g.Version != expectedVersion:
			return InboxItem{}, true, errSuggestionStale
		}
	}
	if g == nil {
		return InboxItem{}, false, nil
	}
	out, err = s.actOnSuggestion(ctx, id, suggestionReq{Version: g.Version, Action: suggestConfirm, Text: &text, ClientID: clientID, Changes: &changes, SelectedSender: selectedSenderKey}, full)
	return out, true, err
}

func (s *Service) replyInboxDoModeDirect(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, expectedVersion int, changes ...DocChange) (InboxItem, error) {
	return s.replyInboxDoFull(ctx, id, text, clientID, fromCard, file, followDirect, expectedVersion, nil, changes...)
}

func (s *Service) replyInboxDoFull(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, expectedVersion int, mentions []InboxMention, changes ...DocChange) (InboxItem, error) {
	b := &s.inbox
	b.Hold()
	it, ok := b.Held().Items()[id]
	if ok && fromCard && !it.Open() {
		b.Release()
		return InboxItem{}, errInboxItemDone
	}
	var c InboxItem
	legacyMirrorVersion := 0
	legacyMirrorText := ""
	if ok {
		if !suggestionSendOnly(ctx) {
			if g := mirroredLegacyReply(it); g != nil {
				legacyMirrorVersion, legacyMirrorText = g.Version, g.Text
			}
		}
		c = it.SourceCopy() // collection rewrites the source fields while the reply is out
	}
	b.Release()
	if !ok {
		return InboxItem{}, ledger.ErrNoItem
	}
	attempt, _ := ctx.Value(suggestionReplyOnly{}).(*InboxSuggestionAttempt)
	workbenchSend := attempt == nil && fromCard && strings.HasPrefix(clientID, "feishu-workbench-")
	var beforePolicy *assistantwire.InboxReplyPolicyConfig
	beforePolicyRead := false
	if attempt != nil {
		beforePolicy, beforePolicyRead = ctx.Value(suggestionReplyPolicyBeforeSend{}).(*assistantwire.InboxReplyPolicyConfig)
	} else if (followDirect || fromCard) && (legacyMirrorVersion != 0 || workbenchSend) {
		// Preserve the authorization seen before the per-item wait; two post-wait reads could otherwise agree on an
		// already-changed source list or route and authorize the queued physical action.
		beforeCfg, err := s.inboxConfigFresh(ctx)
		if err != nil {
			return InboxItem{}, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
		}
		beforePolicy, beforePolicyRead = beforeCfg.ReplyPolicy, true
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
			s.saveReplied(ctx, it, once)
		}
		return b.SnapshotListedOf(it), nil
	}
	if attempt != nil || legacyMirrorVersion != 0 || workbenchSend {
		// The per-item send mutex and an edit veto may both wait. Reauthorize both schemas and visibility against fresh
		// configuration immediately before the outward call; a display-cache or pre-wait snapshot is not sufficient.
		vetoCfg, err := s.inboxConfigFresh(ctx)
		if err != nil {
			return InboxItem{}, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
		}
		sendText, version := text, legacyMirrorVersion
		if attempt != nil {
			sendText, version = attempt.Text, attempt.Version
		}
		b.Hold()
		live := b.Held().Items()[id]
		visibilityDenied := live != nil && inboxVisibilityWithMembersExcludedLocked(b, live, vetoCfg.Visibility)
		b.Release()
		if visibilityDenied {
			return InboxItem{}, errCannotReply
		}
		if legacyReplyPolicyConfig(vetoCfg.ReplyPolicy) {
			if err := s.vetoEditedReply(ctx, id, suggestionReq{Version: version, Action: suggestConfirm, Text: &sendText}, vetoCfg.ReplyPolicy); err != nil {
				return InboxItem{}, err
			}
		}
		freshCfg, err := s.inboxConfigFresh(ctx)
		if err != nil {
			return InboxItem{}, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
		}
		b.Hold()
		live = b.Held().Items()[id]
		freshPolicy := compileReplyPolicy(freshCfg.ReplyPolicy)
		vetoApplies := live != nil && replyPolicyItemApplies(vetoCfg.ReplyPolicy, live)
		freshApplies := live != nil && replyPolicyItemApplies(freshCfg.ReplyPolicy, live)
		// Only a change into or within the scope that authorized this reply rejects it; an inert disabled-config edit does not.
		configChanged := freshApplies && (!vetoApplies || !reflect.DeepEqual(vetoCfg.ReplyPolicy, freshCfg.ReplyPolicy))
		if beforePolicyRead && freshApplies {
			// Compare with the authorization seen before the per-item mutex too. Two post-wait reads could otherwise agree
			// on an already-changed source list or route and authorize the queued physical action.
			configChanged = configChanged || !replyPolicyItemApplies(beforePolicy, live) || !reflect.DeepEqual(beforePolicy, freshCfg.ReplyPolicy)
		}
		current := false
		var attemptErr, policyErr error
		var approvedHash string
		var out InboxItem
		if live != nil {
			out = live.Listed()
		}
		switch {
		case attempt != nil:
			approvedHash, _ = attempt.Approved()
			if live == it && !configChanged {
				attemptErr = b.replyAttemptConflict(it, attempt)
				current = attemptErr == nil && replyPolicySendGate(it, attempt.Proposal, freshCfg.ReplyPolicy) == nil &&
					!inboxVisibilityWithMembersExcludedLocked(b, it, freshCfg.Visibility)
				if current {
					policyErr = verifyReplyPolicySendAttemptLocked(it, attempt, freshPolicy)
				}
			}
		case live != nil:
			g := mirroredLegacyReply(live)
			if g != nil {
				current = live == it && !configChanged && g.Version == legacyMirrorVersion && g.Text == legacyMirrorText &&
					(!workbenchSend || expectedVersion == 0 || g.Version == expectedVersion) &&
					replyPolicySendGate(live, g, freshCfg.ReplyPolicy) == nil &&
					!inboxVisibilityWithMembersExcludedLocked(b, live, freshCfg.Visibility)
				if current {
					policyErr = verifyReplyPolicySuggestionLocked(live, g, record.SuggestionAttempt(live, g.Version), freshPolicy)
				}
			} else if workbenchSend && legacyMirrorVersion == 0 {
				// Explicit zero is a transient legacy draft. It remains sendable only while both schemas stayed out of scope.
				current = live == it && !configChanged && !freshApplies && !vetoApplies &&
					(!beforePolicyRead || !replyPolicyItemApplies(beforePolicy, live)) &&
					!inboxVisibilityWithMembersExcludedLocked(b, live, freshCfg.Visibility)
			}
		}
		b.Release()
		if configChanged {
			return out, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration changed"}
		}
		if attemptErr != nil {
			return out, attemptErr
		}
		if !current || policyErr != nil {
			if errors.Is(policyErr, errSuggestionStale) {
				return out, errSuggestionStale
			}
			if policyErr != nil && current {
				return out, errReplyPolicyBlocked
			}
			return out, errSuggestionStale
		}
		if attempt != nil {
			var selKey proto.SenderKey
			if sel := inboxSelectedSenderFromCtx(ctx); sel != nil {
				selKey = sel.key
			}
			if err := outboundvoice.VerifyApprovedPayloadHash(approvedHash, inboxDispatchPayloadHash(&c, selKey, text, mentions, changes)); err != nil {
				return out, err
			}
		}
	}
	if fromCard {
		// Another reply of the item may have been out (the phone's, a repeat): filed while this one waited for it, the
		// item is not answered again from a card either (#5117).
		b.Hold()
		open := it.Open()
		b.Release()
		if !open {
			return InboxItem{}, errInboxItemDone
		}
	}
	if guard != nil {
		// Last, under the send lock: a rejection, a new version, a filing, a new message or a visibility change may have
		// landed while this send waited.
		if out, refused := guardReply(ctx, s, guard, id); refused != nil {
			return out, guard.ForAttempt(attempt != nil, refused)
		}
	}
	req := inboxReplyReq{id: id, live: it, item: c, text: text, clientID: clientID, mentions: slices.Clone(mentions), changes: changes, once: once,
		sendID: replySendID(id, text, clientID, changes, mentions...)}
	var already bool
	var err error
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
			err = errCannotReply
		}
	}
	if err != nil {
		return InboxItem{}, err
	}
	if suggestionSendOnly(ctx) {
		// A confirmed suggestion commits under its version/attempt/source fence after this send returns. The
		// direct reply path must not file, mark cards sent or move a replacement suggestion in the meantime.
		return b.SnapshotListedOf(it), nil
	}
	guard.Remember(once, clientID, text, changes)
	now := time.Now()
	if already {
		if once.Unsaved() { // the reply's item was not written: a repeat writes it (#4627)
			s.saveReplied(ctx, it, once)
		}
		out := b.SnapshotListedOf(it)
		s.markCardsSent(ctx, id, now, text, true)
		settleInboxSpawnedTodos(ctx, s, id, inboxcontext.TriggerReplied)
		return out, nil
	}
	var loc *time.Location
	if followDirect {
		loc = s.location(ctx)
	}
	b.Hold()
	// The reply answers what the item held when it was sent. A move that came in meanwhile (collection runs while the
	// reply is out) is not answered: the item stays open with it, so it is not filed unseen (#1828). An item filed
	// meanwhile (read elsewhere) is filed as replied.
	kept := !file && it.Open() || it.Open() && it.Last != c.Last
	// A direct reply with a processing conversation waits for the other side instead of filing the matter. Old-App
	// card sends keep filing. If new messages arrived while the reply was out, the existing kept-open path is unchanged.
	if followDirect && !fromCard && file {
		resetInboxFollowChecks(it)
	}
	wait := followDirect && !fromCard && file && !kept && it.Open() && it.Agent != nil && it.Agent.SessionID != ""
	kept = kept || wait
	once.SetKeptOpen(kept)
	if c.Mail != nil {
		once.SetClientID(text)
	}
	b.noteSent(it, now)
	tell := false
	if wait {
		it.Suggestion = nil // the user's own reply supersedes a suggestion still waiting for confirmation
		it.Agent.SentOf = c.Last
		b.waitForOtherSide(it, defaultInboxFollow(now), ViaUser, now, loc, true)
		b.tell(it, inboxNote{Name: prompts.NoteSent, Text: text}, false, now)
		tell = true
	} else if !kept {
		it.Done(now, "replied")
		tell = b.CloseHandling(it, "replied", now) // its conversation stops
	}
	out := it.Listed()
	b.Release()
	if !kept || wait {
		s.saveReplied(ctx, it, once)
	} else if !file {
		s.saveInbox(ctx, []*InboxItem{it})
	}
	if tell {
		s.tellSoon(ctx, it)
	}
	// The item's cards in the assistant's conversations show it sent, wherever it was sent from.
	s.markCardsSent(ctx, id, now, text, true)
	settleInboxSpawnedTodos(ctx, s, id, inboxcontext.TriggerReplied)
	return out, nil
}

// saveReplied writes the item after its reply, filed or waiting. The reply went out, so a failed write keeps the item's
// resulting state in memory (rolling it back would let a repeat send the reply again) and is remembered on the item's
// replies: a repeat writes it then, instead of the item returning to its pre-reply state after a restart. With once.mu held.
func (s *Service) saveReplied(ctx context.Context, it *InboxItem, once *inboxReply) {
	failed := s.saveInbox(ctx, []*InboxItem{it})
	once.SetUnsaved(failed[it.ID])
	if once.Unsaved() {
		s.logf("inbox: %s was replied to but its resulting state could not be saved", it.ID)
	}
}

// replyMail answers the newest mail of the thread from the account that received it (the hub sends it).
func (s *Service) replyMail(ctx context.Context, r inboxReplyReq) (bool, error) {
	m := r.item.Mail
	if m == nil || len(m.UIDs) == 0 {
		return false, errCannotReply
	}
	b := &s.inbox
	b.Hold()
	repeated := !suggestionSendOnly(ctx) && r.once.Repeated(r.text, r.live.DoneBy == "replied", r.live.Open())
	b.Release()
	if repeated {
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
	source := p.Source
	if source == "" {
		source = "-preview" // no source has it: its kinds come with the request
	}
	hello := s.hello(ctx)
	language := answerLanguage(hello.Locale)
	b := &s.inbox
	out := make([]assistantwire.InboxTriageVerdict, len(things))
	var wg sync.WaitGroup
	for i, t := range things {
		it := &InboxItem{ID: "preview", Source: source}
		fillConnectorItem(it, t)
		allowed, err := s.inboxVisibilityModelAllowed(ctx, it)
		if err != nil || !allowed {
			why := "This chat is excluded from AI reads."
			if err != nil {
				why = "Chat visibility could not be verified."
			}
			out[i] = assistantwire.InboxTriageVerdict{State: "error", Why: why}
			continue
		}
		b.Hold()
		item := b.triagePromptItem(it, language)
		b.Release()
		if item.Described == "" {
			item.Described = p.Kinds[it.Kind]
		}
		input := prompts.RenderInboxItem(item)
		wg.Go(func() {
			v := s.triageModelIn(ctx, input, it.Rules, triagePreviewWait, hello)
			out[i] = assistantwire.InboxTriageVerdict{Tier: v.tier, Summary: v.summary, Reason: v.reason, Urgent: v.urgent,
				State: v.state, Why: v.why}
		})
	}
	wg.Wait()
	return out
}
