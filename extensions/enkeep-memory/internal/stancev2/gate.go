package stancev2

import (
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

const (
	minStandardReactionRunes    = 4
	minShortRebuttalRunes       = 2
	shortRebuttalMaxTailRunes   = 3 // allow at most 3 trailing particle runes after short prefix (e.g. "不行吧", "暂缓一下")
	shortRebuttalMaxLineAdvance = 4 // owner short rebuttal must appear within 1..4 lines after the stimulus line
)

// Candidate is one raw model-extracted exchange-pair candidate before the
// deterministic dual-track speaker and anti-mixing gate.
type Candidate struct {
	Domain                 string           `json:"domain"`
	Topic                  string           `json:"topic"`
	SpeechAct              string           `json:"speech_act"`
	Commitment             string           `json:"commitment"`
	Stimulus               *StimulusContext `json:"stimulus,omitempty"`
	ReactionQuote          string           `json:"reaction_quote"`
	Proposition            string           `json:"proposition"`
	Condition              string           `json:"condition,omitempty"`
	Projects               []string         `json:"projects,omitempty"`
	Entities               []string         `json:"entities,omitempty"`
	Locator                string           `json:"locator,omitempty"`
	IsAssistantInstruction bool             `json:"is_assistant_instruction,omitempty"`
}

// SpeakerContext provides authoritative unit provenance for dual-track gating.
// Fields are constructed exclusively from host/unit metadata, never from model output.
type SpeakerContext struct {
	Source          string
	Ref             string
	Day             string
	Locator         string
	SpeakerStatus   string
	SpeakerVerified bool
	StaleFetchedAt  string
	OriginSpace     string
	Projects        []string
	RecordedAt      string
	OwnerLines      []string
	OtherLines      []string
	BodyLines       []UnitLine
	UnitBody        string
	PrivateKeywords []string
}

// GateOutcome carries the validated StanceEvent plus diagnostic metadata.
type GateOutcome struct {
	Event            StanceEvent
	ShortRebuttal    bool
	SelfRetractValid bool
	Reject           RejectReason
}

// selfRetractMarkers require explicit first-person / self-referential owner
// retraction wording for the offline self_retract supersede path.
// Generic imperative verbs like bare "撤回" or non-self phrases are excluded
// so operational statements ("把这个 PR 撤回") never trigger supersede.
var selfRetractMarkers = []string{
	"i retract", "i take back", "taking back my", "i withdraw my", "retract my earlier",
	"retract my previous", "withdraw my earlier", "withdraw my previous",
	"changing my mind", "changed my mind", "reversing my earlier", "reverse my earlier",
	"reversed my previous", "override my earlier", "scratch my earlier", "forget what i said",
	"我撤回", "撤回我", "收回我", "收回之前", "收回刚才", "收回上次",
	"我改口", "我推翻之前", "推翻我之前", "收回原话", "作废我之前", "撤销我之前",
}

// HasExplicitSelfRetractSignal reports whether quote carries explicit
// self-referential owner retraction wording.
func HasExplicitSelfRetractSignal(quote string) bool {
	low := strings.ToLower(strings.TrimSpace(quote))
	if low == "" {
		return false
	}
	for _, m := range selfRetractMarkers {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

// EventMatchesPrivacyKeywords checks every model-emitted and metadata text field
// of ev against privateKeywords as a second defense-in-depth barrier before persistence.
func EventMatchesPrivacyKeywords(ev StanceEvent, privateKeywords []string) bool {
	if len(privateKeywords) == 0 {
		return false
	}
	fields := []string{
		ev.Topic,
		ev.Proposition,
		ev.Condition,
		ev.ReactionQuote,
		ev.OriginSpace,
		ev.Locator,
	}
	if ev.Stimulus != nil {
		fields = append(fields, ev.Stimulus.Quote, ev.Stimulus.Locator)
	}
	fields = append(fields, ev.Projects...)
	fields = append(fields, ev.Entities...)
	for _, f := range fields {
		if strings.TrimSpace(f) != "" && triage.PrivateLine(f, privateKeywords) {
			return true
		}
	}
	return false
}

// ValidateCandidate runs the Stimulus-Response dual-track speaker gate,
// AI operational rule anti-mixing check, and persistence-side privacy filter.
//
// Hard invariants enforced here:
//  1. Other participants' lines may ONLY enter Stimulus, NEVER ReactionQuote
//     and NEVER verified_self.
//  2. ReactionQuote must appear verbatim (normalized) in UnitBody, and on any
//     unit with speaker attribution it MUST match OwnerLines (100% owner-line hit)
//     and never match OtherLines-only.
//  3. Minimum reaction quote length is 4 normalized runes by default, relaxed to
//     2 normalized runes ONLY when ALL of the following hold:
//     (a) verified non-owner Stimulus + verified_self + speech_act in {veto, rebut, condition, probe};
//     (b) NOT matched by any OtherLines (ambiguous short word in both owner & other lines is rejected);
//     (c) an owner line equals the normalized short quote OR starts with it with <= 3 trailing runes;
//     (d) that matching owner line appears AFTER the stimulus line within shortRebuttalMaxLineAdvance lines.
//  4. AI/assistant operational rules are hard-rejected via stance.IsAIOperationRule.
//  5. probe/defer acts and unverified speaker contexts are capped at exploring
//     commitment so they can never be promoted to held.
//  6. Any text field matching PrivateKeywords is dropped before persistence.
func ValidateCandidate(cand Candidate, src SpeakerContext) GateOutcome {
	prop := strings.TrimSpace(cand.Proposition)
	if prop == "" {
		return GateOutcome{Reject: RejectEmptyProposition}
	}
	act := normalizeSpeechAct(cand.SpeechAct)
	if act == "" {
		return GateOutcome{Reject: RejectInvalidSpeechAct}
	}
	domain := normalizeDomain(cand.Domain)
	if domain == "" {
		return GateOutcome{Reject: RejectInvalidDomain}
	}
	topic := strings.TrimSpace(cand.Topic)
	cond := strings.TrimSpace(cand.Condition)
	reaction := strings.TrimSpace(cand.ReactionQuote)

	// Anti-mixing gate: reject AI/assistant operational rules before any attribution.
	if cand.IsAssistantInstruction ||
		stance.IsAIOperationRule(topic, prop, cond, reaction) ||
		stance.IsAIOperationRule(topic, reaction, "", "") {
		return GateOutcome{Reject: RejectAIOperationRule}
	}

	if reaction == "" {
		return GateOutcome{Reject: RejectMissingReactionQuote}
	}

	ownerLines, otherLines := effectiveSpeakerLines(src)
	unitBodyTrimmed := strings.TrimSpace(src.UnitBody)
	unitBodyNorm := normalizeMatchRunes(unitBodyTrimmed)

	// Verify optional Stimulus (strictly non-owner track).
	var verifiedStim *StimulusContext
	if cand.Stimulus != nil && strings.TrimSpace(cand.Stimulus.Quote) != "" {
		stimRole := normalizeStimulusRole(cand.Stimulus.SpeakerRole)
		if stimRole == "" {
			return GateOutcome{Reject: RejectStimulusAttributedToSelf}
		}
		stimQuote := strings.TrimSpace(cand.Stimulus.Quote)
		stimNorm := normalizeMatchRunes(stimQuote)
		if len([]rune(stimNorm)) < minShortRebuttalRunes {
			return GateOutcome{Reject: RejectStimulusNotInBody}
		}
		if unitBodyNorm != "" && !strings.Contains(unitBodyNorm, stimNorm) {
			return GateOutcome{Reject: RejectStimulusNotInBody}
		}
		// Stimulus must not be an owner-only utterance when speaker lines are resolved.
		if len(ownerLines) > 0 && stimRole == StimulusRoleOther {
			stimOwner := quoteMatchesAnyLine(stimQuote, ownerLines, minShortRebuttalRunes)
			stimOther := len(otherLines) > 0 && quoteMatchesAnyLine(stimQuote, otherLines, minShortRebuttalRunes)
			if stimOwner && !stimOther {
				return GateOutcome{Reject: RejectStimulusAttributedToSelf}
			}
		}
		verifiedStim = &StimulusContext{
			SpeakerRole: stimRole,
			Quote:       stimQuote,
			Locator:     strings.TrimSpace(cand.Stimulus.Locator),
		}
	}

	// Determine effective minimum reaction length:
	// 2 normalized runes ONLY with a verified stimulus AND speech_act in {veto, rebut, condition, probe}.
	minRunes := minStandardReactionRunes
	allowShort := verifiedStim != nil && IsShortRebuttalAct(act)
	if allowShort {
		minRunes = minShortRebuttalRunes
	}

	reactionNorm := normalizeMatchRunes(reaction)
	reactionRuneLen := len([]rune(reactionNorm))
	if reactionRuneLen < minRunes {
		return GateOutcome{Reject: RejectReactionTooShort}
	}
	if unitBodyNorm != "" && !strings.Contains(unitBodyNorm, reactionNorm) {
		return GateOutcome{Reject: RejectReactionNotInBody}
	}

	// Dual-track speaker attribution verification.
	// Redline 1: Other participants' utterances may NEVER become owner reactions
	// or verified_self events.
	hasOwnerLines := len(ownerLines) > 0
	hasOtherLines := len(otherLines) > 0
	matchedOwner := hasOwnerLines && quoteMatchesAnyLine(reaction, ownerLines, minRunes)
	matchedOther := hasOtherLines && quoteMatchesAnyLine(reaction, otherLines, minRunes)

	if hasOtherLines && !hasOwnerLines {
		// Multi-speaker unit where the owner did not speak at all.
		return GateOutcome{Reject: RejectOtherSpeakerAttributed}
	}
	if matchedOther && !matchedOwner {
		return GateOutcome{Reject: RejectOtherSpeakerAttributed}
	}
	if hasOwnerLines && !matchedOwner {
		// Owner lines are resolved on this unit, yet the reaction quote does not
		// appear in any owner utterance -> reject to uphold 100% owner-line hit.
		return GateOutcome{Reject: RejectOtherSpeakerAttributed}
	}

	// Enforce speaker epistemic authority ceiling from SpeakerContext.
	auth := normalizeEpistemicAuth(src.SpeakerStatus)
	if auth == "" {
		if src.SpeakerVerified {
			auth = AuthVerifiedSelf
		} else {
			auth = AuthUnverifiedRecap
		}
	}
	if auth == AuthVerifiedSelf && !src.SpeakerVerified {
		auth = AuthUnverifiedRecap
	}
	if auth == AuthVerifiedSelf && hasOwnerLines && !matchedOwner {
		return GateOutcome{Reject: RejectOtherSpeakerAttributed}
	}

	// Tightened <4-rune short-rebuttal verification:
	//  (a) require verified_self + verified stimulus;
	//  (b) reject ambiguity when both owner and other lines contain the short token;
	//  (c) require exact match or strict short-prefix match (<= 3 trailing runes) on an owner line;
	//  (d) require the matching owner line to follow the stimulus line within shortRebuttalMaxLineAdvance.
	isShortRebuttal := allowShort && reactionRuneLen < minStandardReactionRunes
	if isShortRebuttal {
		if auth != AuthVerifiedSelf || !hasOwnerLines {
			return GateOutcome{Reject: RejectReactionTooShort}
		}
		if matchedOther {
			return GateOutcome{Reject: RejectShortRebuttalAmbiguous}
		}
		if !shortRebuttalMatchesOwnerLineStrict(reactionNorm, ownerLines) {
			return GateOutcome{Reject: RejectShortRebuttalAmbiguous}
		}
		if !shortRebuttalFollowsStimulusAdjacent(verifiedStim.Quote, reactionNorm, src) {
			return GateOutcome{Reject: RejectShortRebuttalUnadjacent}
		}
	}

	// Normalize commitment axis conservatively.
	commit := normalizeCommitment(cand.Commitment)
	if commit == "" {
		switch act {
		case ActDecide, ActVeto, ActRetract:
			commit = CommitHardDecision
		case ActCondition:
			commit = CommitConditional
		case ActProbe, ActDefer:
			commit = CommitExploring
		default:
			commit = CommitExploring
		}
	}
	// probe and defer NEVER carry hard_decision or conditional commitment.
	if act == ActProbe || act == ActDefer {
		commit = CommitExploring
	}
	if act == ActCondition && commit == CommitHardDecision {
		commit = CommitConditional
	}
	// Unverified sources NEVER carry hard_decision or conditional commitment.
	if auth != AuthVerifiedSelf && (commit == CommitHardDecision || commit == CommitConditional) {
		commit = CommitExploring
	}

	recordedAt := strings.TrimSpace(src.RecordedAt)
	if recordedAt == "" && strings.TrimSpace(src.Day) != "" {
		if t, err := time.Parse("2006-01-02", strings.TrimSpace(src.Day)); err == nil {
			recordedAt = t.UTC().Format(time.RFC3339)
		}
	}
	if recordedAt == "" {
		recordedAt = time.Now().UTC().Format(time.RFC3339)
	}

	locator := strings.TrimSpace(cand.Locator)
	if locator == "" {
		locator = strings.TrimSpace(src.Locator)
	}

	ev := StanceEvent{
		Kind:           EventKindExtract,
		Day:            strings.TrimSpace(src.Day),
		RecordedAt:     recordedAt,
		Source:         strings.TrimSpace(src.Source),
		Ref:            strings.TrimSpace(src.Ref),
		Locator:        locator,
		Domain:         domain,
		Topic:          topic,
		OriginSpace:    strings.TrimSpace(src.OriginSpace),
		Projects:       mergeUniqueSortedLowerStrings(src.Projects, cand.Projects),
		Entities:       mergeUniqueSortedStrings(nil, cand.Entities),
		SpeechAct:      act,
		EpistemicAuth:  auth,
		Commitment:     commit,
		Stimulus:       verifiedStim,
		ReactionQuote:  reaction,
		Proposition:    prop,
		Condition:      cond,
		StaleFetchedAt: strings.TrimSpace(src.StaleFetchedAt),
	}

	// Second defense-in-depth privacy barrier before persistence: reject any
	// event whose model-generated or metadata fields hit PrivateKeywords.
	if EventMatchesPrivacyKeywords(ev, src.PrivateKeywords) {
		return GateOutcome{Reject: RejectPrivacyKeyword}
	}

	selfRetractValid := act == ActRetract && auth == AuthVerifiedSelf && HasExplicitSelfRetractSignal(reaction)
	if selfRetractValid {
		ev.SupersedeBasis = SupersedeBasisSelfRetract
	}
	ev.EventID = DeterministicEventID(ev)

	return GateOutcome{
		Event:            ev,
		ShortRebuttal:    isShortRebuttal,
		SelfRetractValid: selfRetractValid,
		Reject:           RejectNone,
	}
}

func effectiveSpeakerLines(src SpeakerContext) (ownerLines, otherLines []string) {
	if len(src.OwnerLines) > 0 || len(src.OtherLines) > 0 {
		return src.OwnerLines, src.OtherLines
	}
	for _, ln := range src.BodyLines {
		if ln.IsOwner {
			ownerLines = append(ownerLines, ln.Body)
		} else if ln.IsOther {
			otherLines = append(otherLines, ln.Body)
		}
	}
	return ownerLines, otherLines
}

// shortRebuttalMatchesOwnerLineStrict requires that at least one owner line,
// after normalization, either equals reactionNorm verbatim OR starts with
// reactionNorm with at most shortRebuttalMaxTailRunes trailing runes (e.g. "不行吧").
// A question or longer clause such as "不行吗我看可以" fails because tail > 3 runes.
func shortRebuttalMatchesOwnerLineStrict(reactionNorm string, ownerLines []string) bool {
	if reactionNorm == "" {
		return false
	}
	qLen := len([]rune(reactionNorm))
	for _, line := range ownerLines {
		if shortRebuttalLineMatchesStrict(reactionNorm, qLen, line) {
			return true
		}
	}
	return false
}

func shortRebuttalLineMatchesStrict(reactionNorm string, qLen int, line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	// Reject interrogative / rhetorical questions (e.g. "不行吗？", "No?") so a
	// short question is never promoted into a hard veto/rebuttal.
	if strings.HasSuffix(trimmed, "?") || strings.HasSuffix(trimmed, "？") {
		return false
	}
	ln := normalizeMatchRunes(trimmed)
	if ln == "" {
		return false
	}
	if ln == reactionNorm {
		return true
	}
	if strings.HasPrefix(ln, reactionNorm) {
		lnRunes := []rune(ln)
		tailRunes := lnRunes[qLen:]
		if len(tailRunes) >= 0 && len(tailRunes) <= shortRebuttalMaxTailRunes {
			tail := string(tailRunes)
			for _, qParticle := range []string{"吗", "呢", "么", "嘛"} {
				if strings.Contains(tail, qParticle) {
					return false
				}
			}
			return true
		}
	}
	return false
}

// shortRebuttalFollowsStimulusAdjacent verifies that a strictly matching owner
// short-rebuttal line appears AFTER a matching stimulus line within
// shortRebuttalMaxLineAdvance ordered lines. When BodyLines carry original line
// numbers (N > 0), distance is computed on original line numbers so windowing
// gaps cannot make distant turns look adjacent.
func shortRebuttalFollowsStimulusAdjacent(stimQuote, reactionNorm string, src SpeakerContext) bool {
	stimNorm := normalizeMatchRunes(stimQuote)
	if stimNorm == "" || reactionNorm == "" {
		return false
	}
	qLen := len([]rune(reactionNorm))

	type ordLine struct {
		origN   int
		body    string
		isOwner bool
		isOther bool
		isGap   bool
	}
	var seq []ordLine
	if len(src.BodyLines) > 0 {
		seq = make([]ordLine, 0, len(src.BodyLines))
		for _, ln := range src.BodyLines {
			seq = append(seq, ordLine{
				origN:   ln.N,
				body:    ln.Body,
				isOwner: ln.IsOwner,
				isOther: ln.IsOther,
			})
		}
	} else if strings.TrimSpace(src.UnitBody) != "" {
		rawLines := strings.Split(src.UnitBody, "\n")
		seq = make([]ordLine, 0, len(rawLines))
		for _, raw := range rawLines {
			t := strings.TrimSpace(raw)
			if t == "" {
				continue
			}
			if t == "..." {
				seq = append(seq, ordLine{isGap: true})
				continue
			}
			isOwner := strings.HasPrefix(t, "[OWNER] ")
			isOther := strings.HasPrefix(t, "[OTHER] ")
			cleaned := stripDisplayLinePrefix(t)
			if !isOwner && !isOther {
				if len(src.OwnerLines) > 0 && shortRebuttalLineMatchesStrict(reactionNorm, qLen, cleaned) {
					isOwner = true
				}
			}
			seq = append(seq, ordLine{body: cleaned, isOwner: isOwner, isOther: isOther})
		}
	}
	if len(seq) == 0 {
		return false
	}

	var stimIdxs []int
	for i, ln := range seq {
		if ln.isOwner || ln.isGap {
			continue
		}
		if strings.Contains(normalizeMatchRunes(ln.body), stimNorm) {
			stimIdxs = append(stimIdxs, i)
		}
	}
	if len(stimIdxs) == 0 {
		return false
	}
	for _, si := range stimIdxs {
		stimOrigN := seq[si].origN
		for j := si + 1; j < len(seq); j++ {
			if seq[j].isGap {
				break
			}
			if stimOrigN > 0 && seq[j].origN > 0 {
				dist := seq[j].origN - stimOrigN
				if dist <= 0 {
					continue
				}
				if dist > shortRebuttalMaxLineAdvance {
					break
				}
			} else if j-si > shortRebuttalMaxLineAdvance {
				break
			}
			if !seq[j].isOwner {
				continue
			}
			if shortRebuttalLineMatchesStrict(reactionNorm, qLen, seq[j].body) {
				return true
			}
		}
	}
	return false
}

// stripDisplayLinePrefix removes leading "[OWNER] " / "[OTHER] ", optional HH:MM
// timestamp, and "Speaker: " label from formatted body lines so line-equality
// checks operate strictly on the utterance text.
func stripDisplayLinePrefix(line string) string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "[OWNER] ")
	s = strings.TrimPrefix(s, "[OTHER] ")
	s = strings.TrimSpace(s)
	// Strip optional leading "HH:MM " or "HH:MM:SS " timestamp.
	if len(s) >= 6 && s[2] == ':' && isASCIIDigit(s[0]) && isASCIIDigit(s[1]) && isASCIIDigit(s[3]) && isASCIIDigit(s[4]) {
		if sp := strings.IndexByte(s, ' '); sp > 0 && sp <= 10 {
			s = strings.TrimSpace(s[sp+1:])
		}
	}
	// Strip optional short "Speaker: " prefix when colon appears early.
	if idx := strings.Index(s, ": "); idx > 0 && idx <= 48 {
		s = strings.TrimSpace(s[idx+2:])
	}
	return s
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func quoteMatchesAnyLine(quote string, lines []string, minRunes int) bool {
	qn := normalizeMatchRunes(quote)
	if len([]rune(qn)) < minRunes {
		return false
	}
	for _, line := range lines {
		ln := normalizeMatchRunes(line)
		if ln != "" && strings.Contains(ln, qn) {
			return true
		}
	}
	return false
}

func normalizeMatchRunes(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
