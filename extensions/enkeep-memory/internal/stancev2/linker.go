package stancev2

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
)

//go:embed linker.md
var linkerSystemPrompt string

//go:embed linker.schema.json
var linkerSchemaBytes []byte

const (
	defaultLinkerMaxTokens  = 512
	defaultLinkerCandidates = 16
	linkerModelStep         = "stance_v2_link"
)

// LinkDecision represents a raw or enforced link outcome between a StanceEvent
// and an existing Position.
type LinkDecision struct {
	Relation         string `json:"relation"`
	TargetPositionID string `json:"target_position_id,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

// LinkResult carries the guarded link outcome and token accounting.
type LinkResult struct {
	Decision                 LinkDecision
	SilentSupersedeBlocked   bool
	ExploringPromotedBlocked bool
	ModelCalled              bool
	Model                    string
	InTokens                 int
	OutTokens                int
}

// FoldStats records conservative state-machine enforcement counters during folding.
type FoldStats struct {
	SilentSupersedeBlocked   int
	ExploringPromotedBlocked int
	ExplicitSupersedes       int
	ContestedPairs           int
	ArchivedContested        int
	ExploringDecayed         int
}

type linkerInputPayload struct {
	Event      linkerEventView       `json:"event"`
	Candidates []linkerCandidateView `json:"candidates"`
}

type linkerEventView struct {
	EventID          string           `json:"event_id"`
	Day              string           `json:"day"`
	Domain           string           `json:"domain"`
	Topic            string           `json:"topic,omitempty"`
	Projects         []string         `json:"projects,omitempty"`
	Entities         []string         `json:"entities,omitempty"`
	SpeechAct        string           `json:"speech_act"`
	EpistemicAuth    string           `json:"epistemic_auth"`
	Commitment       string           `json:"commitment"`
	Stimulus         *StimulusContext `json:"stimulus,omitempty"`
	ReactionQuote    string           `json:"reaction_quote"`
	Proposition      string           `json:"proposition"`
	Condition        string           `json:"condition,omitempty"`
	ExplicitTargetID string           `json:"explicit_target_id,omitempty"`
}

type linkerCandidateView struct {
	PositionID  string   `json:"position_id"`
	Domain      string   `json:"domain"`
	Topic       string   `json:"topic"`
	Proposition string   `json:"proposition"`
	Condition   string   `json:"condition,omitempty"`
	Projects    []string `json:"projects,omitempty"`
	Entities    []string `json:"entities,omitempty"`
	Status      string   `json:"status"`
	Commitment  string   `json:"commitment"`
	UpdatedAt   string   `json:"updated_at"`
}

// IsExplicitSupersedeAllowed enforces Redline 2: ONLY three explicit paths may
// transition an existing Position to PosSuperseded:
//  1. Explicit owner self-retraction (`self_retract`): speech_act == retract,
//     verified_self, explicit self-referential retraction wording in ReactionQuote,
//     AND minimum topic/keyword overlap with target so a linker cannot misbind
//     an unrelated position.
//  2. Live session ledger explicit target ID (`ledger_target_id`): verified_self,
//     source == "live_ledger", and explicit_target_id matching target.PositionID.
//  3. Side-by-side user confirmation (`side_by_side_confirmed`): verified_self,
//     side_by_side_shown == true, and explicit_target_id matching target.PositionID.
//
// Any offline contradiction lacking one of these three explicit paths is strictly
// denied and MUST remain dual-retained as contested.
func IsExplicitSupersedeAllowed(ev StanceEvent, target *Position) bool {
	if target == nil || target.PositionID == "" {
		return false
	}
	if normalizeEpistemicAuth(ev.EpistemicAuth) != AuthVerifiedSelf {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(ev.SupersedeBasis)) {
	case SupersedeBasisSelfRetract:
		return normalizeSpeechAct(ev.SpeechAct) == ActRetract &&
			HasExplicitSelfRetractSignal(ev.ReactionQuote) &&
			hasSelfRetractTopicOverlap(ev, target)
	case SupersedeBasisLedgerTargetID:
		return strings.TrimSpace(ev.ExplicitTargetID) != "" &&
			strings.TrimSpace(ev.ExplicitTargetID) == target.PositionID &&
			strings.EqualFold(strings.TrimSpace(ev.Source), "live_ledger")
	case SupersedeBasisSideBySideConfirmed:
		return strings.TrimSpace(ev.ExplicitTargetID) != "" &&
			strings.TrimSpace(ev.ExplicitTargetID) == target.PositionID &&
			ev.SideBySideShown
	default:
		return false
	}
}

// hasSelfRetractTopicOverlap requires minimum semantic anchoring between a
// self-retract event and the target position (exact topic match, shared topic
// token, or >=2 shared proposition/project/entity tokens).
func hasSelfRetractTopicOverlap(ev StanceEvent, target *Position) bool {
	if target == nil {
		return false
	}
	evTopic := strings.ToLower(strings.TrimSpace(ev.Topic))
	tgTopic := strings.ToLower(strings.TrimSpace(target.Topic))
	if evTopic != "" && tgTopic != "" && evTopic == tgTopic {
		return true
	}
	if tokenOverlap(tokenizeKeyWords(ev.Topic), tokenizeKeyWords(target.Topic)) >= 1 {
		return true
	}
	evWords := tokenizeKeyWords(ev.Topic + " " + ev.Proposition + " " + ev.ReactionQuote)
	tgWords := tokenizeKeyWords(target.Topic + " " + target.Proposition)
	if tokenOverlap(evWords, tgWords) >= 2 {
		return true
	}
	for _, p := range ev.Projects {
		if slices.Contains(target.Projects, strings.ToLower(strings.TrimSpace(p))) {
			return true
		}
	}
	return false
}

// eventQualifiesForHeld enforces Redline 3: ONLY verified_self events with
// hard_decision or conditional commitment (and never probe/defer) may hold or
// create a PosHeld position.
func eventQualifiesForHeld(ev StanceEvent) bool {
	if normalizeEpistemicAuth(ev.EpistemicAuth) != AuthVerifiedSelf {
		return false
	}
	act := normalizeSpeechAct(ev.SpeechAct)
	if act == ActProbe || act == ActDefer {
		return false
	}
	c := normalizeCommitment(ev.Commitment)
	return c == CommitHardDecision || c == CommitConditional
}

// negationTokens captures deterministic English word-level polarity markers for
// contradiction screening when a Linker returns RelRefine or RelCorroborate
// against an existing held/contested position. Chinese negation uses explicit
// multi-character phrases in hasNegationSignal rather than single Han characters
// to avoid false positives on neutral compounds (e.g. "改进", "非常", "无缝").
var negationTokens = map[string]bool{
	"no": true, "not": true, "never": true, "cannot": true, "cant": true, "can't": true,
	"wont": true, "won't": true, "dont": true, "don't": true, "shouldnt": true, "shouldn't": true,
	"mustnt": true, "mustn't": true, "stop": true, "drop": true, "reject": true, "veto": true,
	"avoid": true, "disable": true, "forbid": true, "ban": true, "without": true, "instead": true,
	"switch": true, "replace": true, "abandon": true,
}

func hasNegationSignal(s string) bool {
	low := strings.ToLower(s)
	for _, phrase := range []string{
		"do not", "must not", "should not", "no longer", "instead of", "rather than", "switch to", "replace with",
		"不要", "不能", "不再", "不是", "不行", "不对", "不可", "不得", "不用", "别用", "别做", "别再",
		"禁止", "严禁", "停用", "停止", "取消", "放弃", "废除", "改用", "改为", "换成", "替换",
		"拒绝", "否定", "反对", "暂缓", "撤回", "推翻", "绝不",
	} {
		if strings.Contains(low, phrase) {
			return true
		}
	}
	for tok := range tokenizeKeyWords(s) {
		if negationTokens[tok] {
			return true
		}
	}
	return false
}

// isPotentiallyContradictoryUpdate deterministically detects when a RelRefine
// or RelCorroborate event diverges from or contradicts target's Proposition or
// Condition so the state machine downgrades it to RelContested with dual retention.
func isPotentiallyContradictoryUpdate(ev StanceEvent, target *Position) bool {
	if target == nil {
		return false
	}
	// Replacing a non-empty Condition with a different Condition is a conflict, not a safe merge.
	evCond := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(ev.Condition))), " ")
	tgCond := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(target.Condition))), " ")
	if tgCond != "" && evCond != "" && tgCond != evCond {
		return true
	}
	// Retracting an existing position is always oppositional.
	act := normalizeSpeechAct(ev.SpeechAct)
	if act == ActRetract {
		return true
	}
	// Polarity flip (one side has negation/replacement markers, the other does not).
	evNeg := hasNegationSignal(ev.Proposition)
	tgNeg := hasNegationSignal(target.Proposition)
	if evNeg != tgNeg {
		return true
	}
	// Exact normalized proposition match with matching polarity and compatible condition is safe.
	evPropNorm := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(ev.Proposition))), " ")
	tgPropNorm := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(target.Proposition))), " ")
	if evPropNorm == tgPropNorm {
		return false
	}
	// Veto / rebut speech act with a non-identical proposition against an existing position is oppositional.
	if act == ActVeto || act == ActRebut {
		return true
	}
	// Compare meaningful proposition tokens: if propositions differ and share
	// less than half of target's non-stopword tokens (e.g. Postgres -> SQLite),
	// treat as a conflict/substitution rather than an additive refinement/corroboration.
	evToks := contentTokens(ev.Proposition)
	tgToks := contentTokens(target.Proposition)
	if len(tgToks) == 0 {
		return false
	}
	overlap := tokenOverlap(evToks, tgToks)
	if overlap*2 < len(tgToks) {
		return true
	}
	// Direct entity/object substitution (e.g., "Keep Postgres as primary database"
	// vs "Use SQLite as primary database"): novel core tokens introduced while
	// omitting tokens from target.
	omitted := 0
	for k := range tgToks {
		if !evToks[k] {
			omitted++
		}
	}
	added := 0
	for k := range evToks {
		if !tgToks[k] {
			added++
		}
	}
	if omitted >= 2 && added >= 2 {
		return true
	}
	return false
}

var refineStopwords = map[string]bool{
	"the": true, "a": true, "an": true, "as": true, "to": true, "of": true, "in": true,
	"on": true, "for": true, "at": true, "by": true, "with": true, "is": true, "are": true,
	"be": true, "we": true, "our": true, "should": true, "will": true, "that": true, "this": true,
	"it": true, "and": true, "or": true, "if": true, "when": true,
}

func contentTokens(s string) map[string]bool {
	raw := tokenizeKeyWords(s)
	out := make(map[string]bool, len(raw))
	for k := range raw {
		if !refineStopwords[k] {
			out[k] = true
		}
	}
	return out
}

// EnforceLinkDecision applies deterministic code-level guards over any model or
// caller LinkDecision, guaranteeing zero silent supersedes (including via
// RelRefine or unconditioned RelCoexistConditional) and zero exploring->held
// in-place promotions.
func EnforceLinkDecision(ev StanceEvent, raw LinkDecision, positions map[string]*Position) (LinkDecision, bool, bool) {
	rel := normalizeLinkRelation(raw.Relation)
	if rel == "" {
		rel = RelNew
	}
	targetID := strings.TrimSpace(raw.TargetPositionID)
	if targetID == "" {
		targetID = strings.TrimSpace(ev.ExplicitTargetID)
	}
	var target *Position
	if targetID != "" && positions != nil {
		target = positions[targetID]
	}

	if rel == RelNew || rel == RelUnlinked {
		return LinkDecision{Relation: rel, Reason: strings.TrimSpace(raw.Reason)}, false, false
	}
	if target == nil {
		return LinkDecision{Relation: RelNew, Reason: "missing_target_fallback_new"}, false, false
	}

	silentBlocked := false
	exploringBlocked := false

	if rel == RelExplicitSupersede {
		if !IsExplicitSupersedeAllowed(ev, target) {
			silentBlocked = true
			rel = RelContested
		}
	}

	// Guard: RelRefine and RelCorroborate against a held/contested target whose
	// proposition or condition conflicts with the target MUST downgrade to
	// RelContested so contradictory decisions are never absorbed or overwritten.
	if (rel == RelRefine || rel == RelCorroborate) && (target.Status == PosHeld || target.Status == PosContested) && eventQualifiesForHeld(ev) {
		if isPotentiallyContradictoryUpdate(ev, target) {
			silentBlocked = true
			rel = RelContested
		}
	}

	// Guard: RelCoexistConditional requires at least one side to carry a
	// non-empty Condition and the two conditions must not be identical; otherwise
	// downgrade to RelContested so direct contradictions cannot disguise as coexist.
	if rel == RelCoexistConditional && (target.Status == PosHeld || target.Status == PosContested) {
		evCond := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(ev.Condition))), " ")
		tgCond := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(target.Condition))), " ")
		if (evCond == "" && tgCond == "") || (evCond != "" && evCond == tgCond) {
			silentBlocked = true
			rel = RelContested
		}
	}

	// Redline 3: An exploring/unverified event may NEVER supersede, overwrite, or
	// degrade an existing held position.
	act := normalizeSpeechAct(ev.SpeechAct)
	commit := normalizeCommitment(ev.Commitment)
	isExploring := act == ActProbe || act == ActDefer || commit == CommitExploring || commit == CommitOpen ||
		normalizeEpistemicAuth(ev.EpistemicAuth) != AuthVerifiedSelf
	if isExploring {
		if rel == RelExplicitSupersede {
			silentBlocked = true
			rel = RelContested
		}
		if target.Status == PosHeld && (rel == RelRefine || rel == RelContested) {
			exploringBlocked = true
		}
	} else if !eventQualifiesForHeld(ev) && rel != RelExplicitSupersede {
		if target.Status == PosHeld && (rel == RelRefine || rel == RelContested) {
			exploringBlocked = true
		}
	}

	return LinkDecision{
		Relation:         rel,
		TargetPositionID: target.PositionID,
		Reason:           strings.TrimSpace(raw.Reason),
	}, silentBlocked, exploringBlocked
}

// SelectLinkCandidates chooses up to maxCandidates active/exploring/contested
// existing positions relevant to ev for decoupled linking.
func SelectLinkCandidates(ev StanceEvent, positions map[string]*Position, maxCandidates int) []*Position {
	if len(positions) == 0 {
		return nil
	}
	if maxCandidates <= 0 {
		maxCandidates = defaultLinkerCandidates
	}
	evDomain := normalizeDomain(ev.Domain)
	evTopicTokens := tokenizeKeyWords(ev.Topic)
	evPropTokens := tokenizeKeyWords(ev.Proposition)
	evProjects := make(map[string]bool, len(ev.Projects))
	for _, p := range ev.Projects {
		if k := strings.ToLower(strings.TrimSpace(p)); k != "" {
			evProjects[k] = true
		}
	}
	evEntities := make(map[string]bool, len(ev.Entities))
	for _, e := range ev.Entities {
		if k := strings.ToLower(strings.TrimSpace(e)); k != "" {
			evEntities[k] = true
		}
	}

	type scoredPos struct {
		pos   *Position
		score int
	}
	var scored []scoredPos
	for _, pos := range positions {
		if pos == nil {
			continue
		}
		switch pos.Status {
		case PosHeld, PosExploring, PosContested:
		default:
			continue
		}
		if evDomain != "" && pos.Domain != "" && evDomain != pos.Domain && evDomain != DomainGeneral && pos.Domain != DomainGeneral {
			continue
		}
		sc := 0
		if strings.TrimSpace(ev.ExplicitTargetID) != "" && ev.ExplicitTargetID == pos.PositionID {
			sc += 1000
		}
		if evDomain != "" && evDomain == pos.Domain {
			sc += 5
		}
		if ev.OriginSpace != "" && strings.EqualFold(ev.OriginSpace, pos.OriginSpace) {
			sc += 8
		}
		for _, p := range pos.Projects {
			if evProjects[strings.ToLower(strings.TrimSpace(p))] {
				sc += 20
			}
		}
		for _, e := range pos.Entities {
			if evEntities[strings.ToLower(strings.TrimSpace(e))] {
				sc += 18
			}
		}
		if strings.TrimSpace(ev.Topic) != "" && strings.EqualFold(strings.TrimSpace(ev.Topic), strings.TrimSpace(pos.Topic)) {
			sc += 40
		}
		sc += tokenOverlap(evTopicTokens, tokenizeKeyWords(pos.Topic)) * 12
		sc += tokenOverlap(evPropTokens, tokenizeKeyWords(pos.Proposition)) * 6

		if sc >= 12 {
			scored = append(scored, scoredPos{pos: pos, score: sc})
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].pos.PositionID < scored[j].pos.PositionID
	})
	if len(scored) > maxCandidates {
		scored = scored[:maxCandidates]
	}
	out := make([]*Position, len(scored))
	for i, s := range scored {
		out[i] = s.pos
	}
	return out
}

// LinkEvent links one gated StanceEvent against existing positions using the
// decoupled non-GPT Linker model, then applies EnforceLinkDecision.
func LinkEvent(ctx context.Context, m model.Model, rt *model.Route, ev StanceEvent, positions map[string]*Position) (LinkResult, error) {
	if tid := strings.TrimSpace(ev.ExplicitTargetID); tid != "" {
		if _, ok := positions[tid]; ok {
			dec, silentBlocked, expBlocked := EnforceLinkDecision(ev, LinkDecision{
				Relation:         RelExplicitSupersede,
				TargetPositionID: tid,
			}, positions)
			return LinkResult{
				Decision:                 dec,
				SilentSupersedeBlocked:   silentBlocked,
				ExploringPromotedBlocked: expBlocked,
			}, nil
		}
	}

	candidates := SelectLinkCandidates(ev, positions, defaultLinkerCandidates)
	if len(candidates) == 0 {
		return LinkResult{
			Decision: LinkDecision{Relation: RelNew, Reason: "no_candidates"},
		}, nil
	}

	if m == nil {
		return LinkResult{
			Decision: LinkDecision{Relation: RelUnlinked, Reason: "model_unavailable"},
		}, model.ErrUnavailable
	}
	if rt == nil {
		return LinkResult{}, stance.ErrNoAllowedModel
	}

	candViews := make([]linkerCandidateView, len(candidates))
	candAllowed := make(map[string]bool, len(candidates))
	for i, p := range candidates {
		candAllowed[p.PositionID] = true
		candViews[i] = linkerCandidateView{
			PositionID:  p.PositionID,
			Domain:      p.Domain,
			Topic:       p.Topic,
			Proposition: p.Proposition,
			Condition:   p.Condition,
			Projects:    p.Projects,
			Entities:    p.Entities,
			Status:      p.Status,
			Commitment:  p.Commitment,
			UpdatedAt:   p.UpdatedAt,
		}
	}

	payload := linkerInputPayload{
		Event: linkerEventView{
			EventID:          ev.EventID,
			Day:              ev.Day,
			Domain:           ev.Domain,
			Topic:            ev.Topic,
			Projects:         ev.Projects,
			Entities:         ev.Entities,
			SpeechAct:        ev.SpeechAct,
			EpistemicAuth:    ev.EpistemicAuth,
			Commitment:       ev.Commitment,
			Stimulus:         ev.Stimulus,
			ReactionQuote:    ev.ReactionQuote,
			Proposition:      ev.Proposition,
			Condition:        ev.Condition,
			ExplicitTargetID: ev.ExplicitTargetID,
		},
		Candidates: candViews,
	}
	userJSON, err := json.Marshal(payload)
	if err != nil {
		return LinkResult{}, fmt.Errorf("marshal stancev2 linker input: %w", err)
	}

	timeout := rt.Timeout
	if timeout <= 0 {
		timeout = 180
	}
	req := model.Request{
		Step:         linkerModelStep,
		Tier:         model.Small,
		System:       linkerSystemPrompt,
		User:         string(userJSON),
		MaxTokens:    defaultLinkerMaxTokens,
		Schema:       json.RawMessage(linkerSchemaBytes),
		Timeout:      timeout,
		StrictModels: true,
		CacheSystem:  true,
	}

	resp, err := completeNoGPT(ctx, m, rt, req)
	if err != nil {
		return LinkResult{}, err
	}

	var rawDec LinkDecision
	s := stripJSONCodeFence(resp.Text)
	if s == "" {
		return LinkResult{
			ModelCalled: true,
			Model:       resp.Model,
			InTokens:    resp.InTokens,
			OutTokens:   resp.OutTokens,
		}, fmt.Errorf("%w: empty linker response", model.ErrUnreadableOutput)
	}
	if err := json.Unmarshal([]byte(s), &rawDec); err != nil {
		return LinkResult{
			ModelCalled: true,
			Model:       resp.Model,
			InTokens:    resp.InTokens,
			OutTokens:   resp.OutTokens,
		}, fmt.Errorf("%w: %v", model.ErrUnreadableOutput, err)
	}
	if tid := strings.TrimSpace(rawDec.TargetPositionID); tid != "" && !candAllowed[tid] {
		rawDec.Relation = RelUnlinked
		rawDec.TargetPositionID = ""
	}

	dec, silentBlocked, expBlocked := EnforceLinkDecision(ev, rawDec, positions)
	return LinkResult{
		Decision:                 dec,
		SilentSupersedeBlocked:   silentBlocked,
		ExploringPromotedBlocked: expBlocked,
		ModelCalled:              true,
		Model:                    resp.Model,
		InTokens:                 resp.InTokens,
		OutTokens:                resp.OutTokens,
	}, nil
}

// FoldEvents deterministically folds an append-only slice of StanceEvents into
// the current Position map from scratch, applying all conservative three-state
// invariants and decay passes as of asOf (when non-zero).
func FoldEvents(events []StanceEvent, asOf time.Time) (map[string]*Position, FoldStats) {
	positions := make(map[string]*Position)
	stats := FoldEventsIncremental(positions, events, asOf)
	return positions, stats
}

// FoldEventsIncremental applies new events in Seq order onto an existing
// positions map in place (used during incremental unit commits so normal daily
// passes never re-read or re-fold full historical archives).
func FoldEventsIncremental(positions map[string]*Position, events []StanceEvent, asOf time.Time) FoldStats {
	ordered := make([]StanceEvent, len(events))
	copy(ordered, events)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Seq != 0 && ordered[j].Seq != 0 && ordered[i].Seq != ordered[j].Seq {
			return ordered[i].Seq < ordered[j].Seq
		}
		return false
	})

	var stats FoldStats
	for _, ev := range ordered {
		switch strings.ToLower(strings.TrimSpace(ev.Kind)) {
		case EventKindContestIgnored:
			applyContestIgnoredEvent(positions, ev, &stats)
		case EventKindDecay:
			if t, ok := parseEventTime(ev.RecordedAt, ev.Day); ok {
				applyDecayPass(positions, t, &stats)
			}
		case EventKindExtract, EventKindLink, EventKindSupersedeConfirmed, "":
			applyStanceEvent(positions, ev, &stats)
		}
	}

	if !asOf.IsZero() {
		applyDecayPass(positions, asOf.UTC(), &stats)
	}
	return stats
}

// computeNewPositionID computes the deterministic position ID that applyStanceEvent
// assigns when creating a new position for ev.
func computeNewPositionID(ev StanceEvent, evID string, positions map[string]*Position) string {
	topic := strings.TrimSpace(ev.Topic)
	if topic == "" {
		topic = ev.Domain
	}
	pid := DeterministicPositionID(ev.Domain, topic, ev.Proposition, ev.Condition, evID)
	if positions != nil {
		if _, exists := positions[pid]; exists {
			pid = DeterministicPositionID(ev.Domain, topic, ev.Proposition, ev.Condition, evID+"#"+fmt.Sprint(ev.Seq))
		}
	}
	return pid
}

// resolvePromotedMergeTargetForCommit deterministically resolves at commit time
// whether a qualified RelCorroborate/RelRefine event targeting an exploring
// position should merge into an active already-promoted held/contested position
// (returned as mergeTargetID) or create a new held position (returning its
// target exploring ID and new position ID so same-batch follow-up events stay
// consistent). Pinning this choice in StanceEvent.PromotedMergeTargetID makes
// replay pure and guarantees incremental commits always equal full FoldEvents.
func resolvePromotedMergeTargetForCommit(
	ev StanceEvent,
	positions map[string]*Position,
	inBatchPromoted map[string]string,
) (mergeTargetID, expID, createdHeldID string) {
	if strings.TrimSpace(ev.Proposition) == "" || strings.TrimSpace(ev.PromotedMergeTargetID) != "" {
		return "", "", ""
	}
	switch strings.ToLower(strings.TrimSpace(ev.Kind)) {
	case EventKindExtract, EventKindLink, EventKindSupersedeConfirmed, "":
	default:
		return "", "", ""
	}
	if !eventQualifiesForHeld(ev) {
		return "", "", ""
	}
	rawRel := normalizeLinkRelation(ev.LinkerRelation)
	if rawRel != RelCorroborate && rawRel != RelRefine {
		return "", "", ""
	}
	targetID := strings.TrimSpace(ev.LinkedPositionID)
	if targetID == "" {
		targetID = strings.TrimSpace(ev.ExplicitTargetID)
	}
	if targetID == "" || positions == nil {
		return "", "", ""
	}
	target := positions[targetID]
	if target == nil || target.Status != PosExploring {
		return "", "", ""
	}
	for _, pid := range target.PromotedToIDs {
		if p := positions[pid]; p != nil && (p.Status == PosHeld || p.Status == PosContested) {
			return pid, targetID, ""
		}
	}
	if inBatchPromoted != nil {
		if pid := inBatchPromoted[targetID]; pid != "" {
			return pid, targetID, ""
		}
	}
	evID := strings.TrimSpace(ev.EventID)
	if evID == "" {
		evID = DeterministicEventID(ev)
	}
	return "", targetID, computeNewPositionID(ev, evID, positions)
}

func applyStanceEvent(positions map[string]*Position, ev StanceEvent, stats *FoldStats) {
	if strings.TrimSpace(ev.Proposition) == "" {
		return
	}
	evID := strings.TrimSpace(ev.EventID)
	if evID == "" {
		evID = DeterministicEventID(ev)
	}
	rawRel := normalizeLinkRelation(ev.LinkerRelation)
	if rawRel == "" {
		if strings.TrimSpace(ev.ExplicitTargetID) != "" {
			rawRel = RelExplicitSupersede
		} else {
			rawRel = RelNew
		}
	}
	targetID := strings.TrimSpace(ev.LinkedPositionID)
	if targetID == "" {
		targetID = strings.TrimSpace(ev.ExplicitTargetID)
	}

	dec, silentBlocked, expBlocked := EnforceLinkDecision(ev, LinkDecision{
		Relation:         rawRel,
		TargetPositionID: targetID,
	}, positions)
	if silentBlocked {
		stats.SilentSupersedeBlocked++
	}
	if expBlocked {
		stats.ExploringPromotedBlocked++
	}

	ts := strings.TrimSpace(ev.RecordedAt)
	if ts == "" {
		if t, ok := parseEventTime("", ev.Day); ok {
			ts = t.UTC().Format(time.RFC3339)
		}
	}

	qualifiesHeld := eventQualifiesForHeld(ev)
	newStatus := PosExploring
	if qualifiesHeld {
		newStatus = PosHeld
	}

	newPositionFromEvent := func(status string) *Position {
		topic := strings.TrimSpace(ev.Topic)
		if topic == "" {
			topic = ev.Domain
		}
		pid := computeNewPositionID(ev, evID, positions)
		var refs []string
		if r := strings.TrimSpace(ev.Ref); r != "" {
			refs = []string{r}
		}
		p := &Position{
			PositionID:     pid,
			Domain:         normalizeDomain(ev.Domain),
			Topic:          topic,
			Proposition:    strings.TrimSpace(ev.Proposition),
			Condition:      strings.TrimSpace(ev.Condition),
			OriginSpace:    strings.TrimSpace(ev.OriginSpace),
			Projects:       mergeUniqueSortedLowerStrings(nil, ev.Projects),
			Entities:       mergeUniqueSortedStrings(nil, ev.Entities),
			EpistemicAuth:  normalizeEpistemicAuth(ev.EpistemicAuth),
			Commitment:     normalizeCommitment(ev.Commitment),
			Status:         status,
			EventIDs:       []string{evID},
			EventCount:     1,
			SourceRefs:     refs,
			SourceRefCount: len(refs),
			CreatedAt:      ts,
			UpdatedAt:      ts,
			LastTouchedAt:  ts,
		}
		positions[pid] = p
		return p
	}

	// promoteOrMergeExploring keeps an exploring target immutable when a
	// qualified event arrives. The merge-vs-create decision is pinned at commit
	// time in ev.PromotedMergeTargetID so folding is a pure function of the
	// event stream and incremental commits always match full FoldEvents.
	promoteOrMergeExploring := func(exp *Position, rel string) {
		mergeID := strings.TrimSpace(ev.PromotedMergeTargetID)
		if mergeID != "" {
			if promoted := positions[mergeID]; promoted != nil {
				pdec, pSilentBlocked, _ := EnforceLinkDecision(ev, LinkDecision{
					Relation:         rel,
					TargetPositionID: promoted.PositionID,
				}, positions)
				if pSilentBlocked {
					stats.SilentSupersedeBlocked++
				}
				if pdec.Relation == RelContested {
					np := newPositionFromEvent(PosContested)
					promoted.Status = PosContested
					promoted.ContestedWithIDs = appendBoundedUnique(promoted.ContestedWithIDs, np.PositionID, DefaultMaxPositionRefs)
					promoted.UpdatedAt = maxTimestamp(promoted.UpdatedAt, ts)
					promoted.LastTouchedAt = maxTimestamp(promoted.LastTouchedAt, ts)
					np.ContestedWithIDs = appendBoundedUnique(np.ContestedWithIDs, promoted.PositionID, DefaultMaxPositionRefs)
					stats.ContestedPairs++
				} else {
					mergeEventProvenance(promoted, ev, evID, ts)
					if rel == RelRefine {
						promoted.RefinedByIDs = appendBoundedUnique(promoted.RefinedByIDs, evID, DefaultMaxPositionRefs)
					}
				}
				exp.UpdatedAt = maxTimestamp(exp.UpdatedAt, ts)
				exp.LastTouchedAt = maxTimestamp(exp.LastTouchedAt, ts)
				return
			}
		}
		np := newPositionFromEvent(PosHeld)
		exp.PromotedToIDs = appendBoundedUnique(exp.PromotedToIDs, np.PositionID, DefaultMaxPositionRefs)
		exp.UpdatedAt = maxTimestamp(exp.UpdatedAt, ts)
		exp.LastTouchedAt = maxTimestamp(exp.LastTouchedAt, ts)
	}

	target := positions[dec.TargetPositionID]
	switch dec.Relation {
	case RelNew, RelUnlinked:
		newPositionFromEvent(newStatus)

	case RelCorroborate:
		if target == nil {
			newPositionFromEvent(newStatus)
			return
		}
		// Invariant: NEVER mutate an existing exploring position's Status to held
		// in place (which would leave tentative wording in a held position). Instead,
		// create a new held position carrying the qualified event's proposition (or
		// merge into its existing promoted held position) and link PromotedToIDs.
		if target.Status == PosExploring {
			if qualifiesHeld {
				promoteOrMergeExploring(target, RelCorroborate)
				return
			}
			mergeEventProvenance(target, ev, evID, ts)
			return
		}
		mergeEventProvenance(target, ev, evID, ts)

	case RelRefine:
		if target == nil {
			newPositionFromEvent(newStatus)
			return
		}
		// Invariant: qualified event refining an exploring position creates a
		// held position (or merges into its existing promoted held position) and
		// leaves the exploring record in exploring state.
		if target.Status == PosExploring {
			if qualifiesHeld {
				promoteOrMergeExploring(target, RelRefine)
				return
			}
			mergeEventProvenance(target, ev, evID, ts)
			return
		}
		if target.Status == PosHeld && !qualifiesHeld {
			// Redline 3: Exploring/unverified event must never overwrite a held position.
			newPositionFromEvent(PosExploring)
			return
		}
		// Invariant: RelRefine NEVER mutates target.Proposition or an existing
		// non-empty target.Condition in place. It only appends provenance and
		// records evID in RefinedByIDs.
		mergeEventProvenance(target, ev, evID, ts)
		target.RefinedByIDs = appendBoundedUnique(target.RefinedByIDs, evID, DefaultMaxPositionRefs)

	case RelCoexistConditional:
		// Both positions coexist as distinct scoped/conditional entries linked by CoexistsWithIDs.
		np := newPositionFromEvent(newStatus)
		if target != nil {
			target.CoexistsWithIDs = appendBoundedUnique(target.CoexistsWithIDs, np.PositionID, DefaultMaxPositionRefs)
			target.UpdatedAt = maxTimestamp(target.UpdatedAt, ts)
			target.LastTouchedAt = maxTimestamp(target.LastTouchedAt, ts)
			np.CoexistsWithIDs = appendBoundedUnique(np.CoexistsWithIDs, target.PositionID, DefaultMaxPositionRefs)
		}

	case RelContested:
		if target == nil {
			newPositionFromEvent(newStatus)
			return
		}
		if !qualifiesHeld {
			newPositionFromEvent(PosExploring)
			return
		}
		if target.Status == PosHeld || target.Status == PosContested {
			np := newPositionFromEvent(PosContested)
			target.Status = PosContested
			target.ContestedWithIDs = appendBoundedUnique(target.ContestedWithIDs, np.PositionID, DefaultMaxPositionRefs)
			target.UpdatedAt = maxTimestamp(target.UpdatedAt, ts)
			target.LastTouchedAt = maxTimestamp(target.LastTouchedAt, ts)
			np.ContestedWithIDs = appendBoundedUnique(np.ContestedWithIDs, target.PositionID, DefaultMaxPositionRefs)
			stats.ContestedPairs++
		} else {
			newPositionFromEvent(PosHeld)
		}

	case RelExplicitSupersede:
		if target == nil || !IsExplicitSupersedeAllowed(ev, target) {
			stats.SilentSupersedeBlocked++
			if target != nil && qualifiesHeld && (target.Status == PosHeld || target.Status == PosContested) {
				np := newPositionFromEvent(PosContested)
				target.Status = PosContested
				target.ContestedWithIDs = appendBoundedUnique(target.ContestedWithIDs, np.PositionID, DefaultMaxPositionRefs)
				np.ContestedWithIDs = appendBoundedUnique(np.ContestedWithIDs, target.PositionID, DefaultMaxPositionRefs)
				stats.ContestedPairs++
			} else {
				newPositionFromEvent(newStatus)
			}
			return
		}
		np := newPositionFromEvent(PosHeld)
		target.Status = PosSuperseded
		target.SupersededBy = np.PositionID
		target.UpdatedAt = maxTimestamp(target.UpdatedAt, ts)
		target.LastTouchedAt = maxTimestamp(target.LastTouchedAt, ts)
		stats.ExplicitSupersedes++
	}
}

func applyContestIgnoredEvent(positions map[string]*Position, ev StanceEvent, stats *FoldStats) {
	tid := strings.TrimSpace(ev.LinkedPositionID)
	if tid == "" {
		tid = strings.TrimSpace(ev.ExplicitTargetID)
	}
	target := positions[tid]
	if target == nil {
		return
	}
	ts := strings.TrimSpace(ev.RecordedAt)
	target.ContestAskedCnt++
	target.ContestIgnored++
	if ts != "" {
		target.UpdatedAt = maxTimestamp(target.UpdatedAt, ts)
	}
	if target.Status == PosContested && target.ContestIgnored >= DefaultContestZombieIgnoreLimit {
		target.Status = PosArchivedContested
		stats.ArchivedContested++
	}
}

func applyDecayPass(positions map[string]*Position, asOf time.Time, stats *FoldStats) {
	if asOf.IsZero() {
		return
	}
	exploringLimit := time.Duration(DefaultExploringDecayDays) * 24 * time.Hour
	contestedLimit := time.Duration(DefaultContestZombieDecayDays) * 24 * time.Hour

	for _, pos := range positions {
		if pos == nil {
			continue
		}
		touched, ok := parseEventTime(pos.LastTouchedAt, "")
		if !ok {
			touched, ok = parseEventTime(pos.UpdatedAt, "")
		}
		switch pos.Status {
		case PosExploring:
			singleSource := len(pos.SourceRefs) <= 1 && pos.SourceRefCount <= 1
			if ok && singleSource && asOf.Sub(touched) >= exploringLimit {
				pos.Status = PosRetired
				stats.ExploringDecayed++
			}
		case PosContested:
			if pos.ContestIgnored >= DefaultContestZombieIgnoreLimit ||
				(ok && asOf.Sub(touched) >= contestedLimit) {
				pos.Status = PosArchivedContested
				stats.ArchivedContested++
			}
		}
	}

	// Deterministically prune aged terminal positions from the hot snapshot.
	// Cutoffs depend solely on asOf and immutable event timestamps, so running
	// on incremental commits produces the exact same hot set as full FoldEvents.
	pruneTerminalPositions(positions, asOf)
}

func pruneTerminalPositions(positions map[string]*Position, asOf time.Time) int {
	if asOf.IsZero() || len(positions) == 0 {
		return 0
	}
	grace := time.Duration(DefaultTerminalRetentionDays) * 24 * time.Hour
	retiredCutoff := time.Duration(DefaultExploringDecayDays+DefaultTerminalRetentionDays) * 24 * time.Hour
	archivedDecayCutoff := time.Duration(DefaultContestZombieDecayDays+DefaultTerminalRetentionDays) * 24 * time.Hour

	pruned := 0
	for id, pos := range positions {
		if pos == nil {
			delete(positions, id)
			pruned++
			continue
		}
		touched, hasTouched := parseEventTime(pos.LastTouchedAt, "")
		updated, hasUpdated := parseEventTime(pos.UpdatedAt, "")
		if !hasTouched {
			touched, hasTouched = updated, hasUpdated
		}
		if !hasUpdated {
			updated, hasUpdated = touched, hasTouched
		}
		switch pos.Status {
		case PosRetired:
			if hasTouched && asOf.Sub(touched) >= retiredCutoff {
				delete(positions, id)
				pruned++
			}
		case PosArchivedContested:
			if pos.ContestIgnored >= DefaultContestZombieIgnoreLimit {
				if hasUpdated && asOf.Sub(updated) >= grace {
					delete(positions, id)
					pruned++
				}
			} else if hasTouched && asOf.Sub(touched) >= archivedDecayCutoff {
				delete(positions, id)
				pruned++
			}
		case PosSuperseded:
			if hasTouched && asOf.Sub(touched) >= grace {
				delete(positions, id)
				pruned++
			}
		}
	}
	return pruned
}

func appendBoundedUnique(slice []string, item string, limit int) []string {
	if item == "" {
		return slice
	}
	if slices.Contains(slice, item) {
		return slice
	}
	slice = append(slice, item)
	if limit > 0 && len(slice) > limit {
		slice = slice[len(slice)-limit:]
	}
	return slice
}

func mergeEventProvenance(pos *Position, ev StanceEvent, evID, ts string) {
	if evID != "" && !slices.Contains(pos.EventIDs, evID) {
		pos.EventIDs = appendBoundedUnique(pos.EventIDs, evID, DefaultMaxPositionRefs)
		pos.EventCount++
	}
	if pos.EventCount < len(pos.EventIDs) {
		pos.EventCount = len(pos.EventIDs)
	}
	if r := strings.TrimSpace(ev.Ref); r != "" && !slices.Contains(pos.SourceRefs, r) {
		pos.SourceRefs = appendBoundedUnique(pos.SourceRefs, r, DefaultMaxPositionRefs)
		pos.SourceRefCount++
	}
	if pos.SourceRefCount < len(pos.SourceRefs) {
		pos.SourceRefCount = len(pos.SourceRefs)
	}
	pos.Projects = mergeUniqueSortedLowerStrings(pos.Projects, ev.Projects)
	pos.Entities = mergeUniqueSortedStrings(pos.Entities, ev.Entities)
	if pos.OriginSpace == "" && strings.TrimSpace(ev.OriginSpace) != "" {
		pos.OriginSpace = strings.TrimSpace(ev.OriginSpace)
	}
	if ts != "" {
		pos.UpdatedAt = maxTimestamp(pos.UpdatedAt, ts)
		pos.LastTouchedAt = maxTimestamp(pos.LastTouchedAt, ts)
	}
}

func SummarizePositions(positions map[string]*Position) PositionSummary {
	var sum PositionSummary
	for _, p := range positions {
		if p == nil {
			continue
		}
		sum.Total++
		switch p.Status {
		case PosHeld:
			sum.Held++
		case PosExploring:
			sum.Exploring++
		case PosContested:
			sum.Contested++
		case PosArchivedContested:
			sum.ArchivedContested++
		case PosSuperseded:
			sum.Superseded++
		case PosRetired:
			sum.Retired++
		}
	}
	return sum
}

func parseEventTime(ts, day string) (time.Time, bool) {
	if s := strings.TrimSpace(ts); s != "" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC(), true
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC(), true
		}
	}
	if d := strings.TrimSpace(day); d != "" {
		if t, err := time.Parse("2006-01-02", d); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func maxTimestamp(a, b string) string {
	ta, oka := parseEventTime(a, "")
	tb, okb := parseEventTime(b, "")
	if oka && okb {
		if tb.After(ta) {
			return b
		}
		return a
	}
	if b != "" && a == "" {
		return b
	}
	return a
}

func tokenizeKeyWords(s string) map[string]bool {
	out := make(map[string]bool)
	var cur []rune
	flush := func() {
		if len(cur) >= 2 {
			out[string(cur)] = true
		}
		cur = cur[:0]
	}
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.Is(unicode.Han, r):
			flush()
			out[string(r)] = true
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			cur = append(cur, r)
		default:
			flush()
		}
	}
	flush()
	return out
}

func tokenOverlap(a, b map[string]bool) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	n := 0
	for k := range a {
		if b[k] {
			n++
		}
	}
	return n
}
