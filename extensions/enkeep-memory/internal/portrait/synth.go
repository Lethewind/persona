package portrait

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const synthMaxTokens = 3200

//go:embed synth.md
var synthPrompt string

//go:embed synth.schema.json
var synthSchema json.RawMessage

// RefreshOptions configures Refresh.
type RefreshOptions struct {
	Model              model.Model
	Tier               model.Tier // defaults to model.Medium (Sonnet class)
	Lang               string
	DataThrough        string
	LedgerItems        []entry.ResidentLedgerItem
	RejectedLineages   []entry.LineageTombstone
	Now                func() time.Time
	Logf               func(format string, args ...any)
	SkipModel          bool
	Force              bool
	ApplicabilityMerge string
}

type synthInClaim struct {
	ID    string `json:"id"`
	Text  string `json:"text"`
	Quote string `json:"quote,omitempty"`
}

type synthInDimension struct {
	Dimension string         `json:"dimension"`
	Claims    []synthInClaim `json:"claims"`
}

type synthInput struct {
	Language    string             `json:"language"`
	Dimensions  []synthInDimension `json:"dimensions"`
	Guardrails  []string           `json:"guardrails,omitempty"`
	RetryNotice string             `json:"retry_notice,omitempty"`
}

type synthOutput struct {
	BioOverview        string            `json:"bio_overview,omitempty"`
	BioSentences       []BioSentence     `json:"bio_sentences,omitempty"`
	DimensionSummaries map[string]string `json:"dimension_summaries"`
}

// Refresh rebuilds the 10-dimension Portrait from st, optionally synthesizes BioOverview and general dimension
// summaries with the model when BasisHash changed, guards against foreign-script contamination, ops-rule bleed,
// and ungrounded bio exaggeration, and atomically saves portrait.json.
func Refresh(ctx context.Context, st *store.State, dir string, o RefreshOptions) (*Portrait, error) {
	pt, _, _, err := RefreshWithFingerprint(ctx, st, dir, o)
	return pt, err
}

// RefreshWithFingerprint runs Refresh and also returns the verified store.FileFingerprint for
// portrait.json along with saved=true when a new file was written to disk (saved=false when
// the existing on-disk portrait was returned unchanged without rewriting).
func RefreshWithFingerprint(ctx context.Context, st *store.State, dir string, o RefreshOptions) (*Portrait, store.FileFingerprint, bool, error) {
	nowFn := o.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	var existing *Portrait
	var existingFP store.FileFingerprint
	if dir != "" {
		raw, fp, err := store.ReadFileWithFingerprint(filepath.Join(dir, FileName))
		if err != nil {
			// portrait.json is there but unreadable: never replace it with a fresh deterministic build.
			return nil, store.FileFingerprint{}, false, err
		}
		existingFP = fp
		if fp.Exists {
			prev, perr := ParseBytes(raw)
			if perr != nil {
				return nil, store.FileFingerprint{}, false, perr
			}
			existing = prev
		}
	}

	base := Build(st, BuildOptions{
		Now:                now,
		Lang:               o.Lang,
		DataThrough:        o.DataThrough,
		LedgerItems:        o.LedgerItems,
		Existing:           existing,
		RejectedLineages:   o.RejectedLineages,
		ApplicabilityMerge: o.ApplicabilityMerge,
	})

	needsHydrate := needsQuoteHydration(existing, base)
	// A portrait saved under another applicability_merge mode keeps guardrail
	// source spaces differently: it is rebuilt, never returned as is.
	if existing == nil || existing.PreserveGuardrailOrigin == base.PreserveGuardrailOrigin {
		if !o.Force && !needsHydrate && existing != nil && existing.BasisHash == base.BasisHash {
			if existing.Mode == ModeModel || o.SkipModel || o.Model == nil {
				return existing, existingFP, false, nil
			}
		}
		// A model portrait already merged with this very deterministic basis: nothing new to keep.
		if !needsHydrate && existing != nil && existing.Mode == ModeModel && existing.DeterministicBasisHash == base.BasisHash &&
			(o.SkipModel || o.Model == nil) {
			return existing, existingFP, false, nil
		}
	}

	out := base
	if !o.SkipModel && o.Model != nil && hasConfirmedGeneralClaims(base) {
		if polished, contaminated, err := synthesize(ctx, o.Model, o.Tier, base, base.Lang); err == nil && polished != nil {
			out = polished
			out.ScriptContaminated += contaminated
		} else {
			out.ScriptContaminated += contaminated
			if err != nil && o.Logf != nil {
				o.Logf("portrait synth fell back to deterministic: %v", err)
			}
		}
	}

	// Never downgrade: a deterministic result (light refresh at start-up or hot swap, a skipped or failed model
	// pass) does not replace a model portrait on disk. It is merged into it instead, keeping the model's
	// confirmed claims, guardrails, bio_overview and summaries until the next model refresh.
	if out.Mode != ModeModel && existing != nil && existing.Mode == ModeModel {
		out = preserveModelWithState(st, existing, base)
	}

	if out.PreserveGuardrailOrigin != base.PreserveGuardrailOrigin {
		out.PreserveGuardrailOrigin = base.PreserveGuardrailOrigin // kept from a portrait saved under another mode
	}
	raw, dev, ino, err := SaveBytes(dir, out)
	if err != nil {
		return out, store.FileFingerprint{}, false, err
	}
	var savedFP store.FileFingerprint
	if dir != "" {
		savedFP = store.StatFingerprintWithHashAndIdentity(filepath.Join(dir, FileName), raw, dev, ino)
	}
	if err := RecordShadowSnapshot(dir, base, now); err != nil && o.Logf != nil {
		o.Logf("portrait: shadow snapshot: %v", err)
	}
	return out, savedFP, true, nil
}

// needsQuoteHydration reports whether existing has any confirmed non-sensitive claim lacking quotes
// that base (built with v0.7 Members/ledger_synced hydration) now populates with quotes.
func needsQuoteHydration(existing, base *Portrait) bool {
	if existing == nil || base == nil {
		return false
	}
	for _, sec := range existing.Sections {
		if sec.Group == GroupSensitive {
			continue
		}
		bsec, ok := base.Section(sec.Dimension)
		if !ok {
			continue
		}
		for _, old := range sec.Claims {
			if old.Status != entry.PortraitStatusConfirmed || len(old.Quotes) > 0 || len(old.Categories) > 0 {
				continue
			}
			for _, cur := range bsec.Claims {
				if len(cur.Quotes) == 0 {
					continue
				}
				if cur.ID == old.ID || claimMatchLevel(cur, old) > 0 {
					return true
				}
			}
		}
	}
	return false
}

// PreserveModel merges a fresh deterministic build into an existing model-polished portrait without downgrading it.
// The result keeps Mode=model, the model's BioOverview, BioSentences and section summaries, and every confirmed claim
// of existing (guardrails included) unless the user rejected it since or a lineage tombstone now covers it. A claim the
// deterministic build also produced takes the build's copy (it carries the latest user decisions and hydrated quotes);
// claims only the build has are added after the kept ones, within MaxClaimsPerDim live claims per dimension. BasisHash
// stays the model's, so the next model refresh still sees a changed basis and polishes again; DeterministicBasisHash
// records the build merged here so later light refreshes on the same basis skip the rewrite.
func PreserveModel(existing, base *Portrait) *Portrait {
	return preserveModelWithState(nil, existing, base)
}

func preserveModelWithState(st *store.State, existing, base *Portrait) *Portrait {
	if existing == nil || existing.Mode != ModeModel {
		return base
	}
	if base == nil {
		return existing
	}
	out := clonePortrait(base)
	out.Mode = ModeModel
	out.BasisHash = existing.BasisHash
	out.DeterministicBasisHash = base.BasisHash
	out.ScriptContaminated = existing.ScriptContaminated
	if existing.BioOverview != "" {
		out.BioOverview = existing.BioOverview
		if len(existing.BioSentences) > 0 {
			out.BioSentences = cloneBioSentences(existing.BioSentences)
		}
	}
	if out.DataThrough < existing.DataThrough {
		out.DataThrough = existing.DataThrough
	}
	out.MergeTombstones(existing.RejectedLineages)

	for i := range out.Sections {
		sec := &out.Sections[i]
		spec, _ := DimSpecOf(sec.Dimension)
		prev, ok := existing.Section(sec.Dimension)
		if !ok || prev == nil {
			continue
		}
		if prev.Summary != "" {
			sec.Summary = prev.Summary
		}
		built := sec.Claims
		used := make([]bool, len(built))
		builtByID := map[string]int{}
		for k, cl := range built {
			if cl.ID != "" {
				builtByID[cl.ID] = k
			}
		}
		var merged []PortraitClaim
		for _, old := range prev.Claims {
			if k, ok := builtByID[old.ID]; ok && !used[k] {
				used[k] = true
				merged = append(merged, built[k])
				continue
			}
			if old.Status != entry.PortraitStatusConfirmed || claimMatchesAnyTombstone(old, out.RejectedLineages) {
				continue
			}
			keepOld := true
			for k, cl := range built {
				if used[k] || claimMatchLevel(cl, old) == 0 {
					continue
				}
				used[k] = true
				if cl.Status == entry.PortraitStatusConfirmed || cl.Status == entry.PortraitStatusRejected {
					merged = append(merged, cl)
					keepOld = false
				} else if len(old.Quotes) == 0 && len(cl.Quotes) > 0 {
					old.Quotes = append([]PortraitQuote(nil), cl.Quotes...)
				}
				break
			}
			if keepOld {
				if len(old.Quotes) == 0 && st != nil {
					if q := hydrateQuotesForClaim(st, claimLookupIDs(old), MaxQuotesPerClaim); len(q) > 0 {
						old.Quotes = q
					}
				}
				merged = append(merged, old)
			}
		}
		for k, cl := range built {
			if used[k] {
				continue
			}
			live, all := 0, len(merged)
			for _, m := range merged {
				if m.Status != entry.PortraitStatusRejected {
					live++
				}
			}
			if cl.Status != entry.PortraitStatusRejected && live >= MaxClaimsPerDim {
				continue
			}
			if cl.Status == entry.PortraitStatusRejected && all >= MaxClaimsPerDim*2 {
				continue
			}
			merged = append(merged, cl)
		}
		for k := range merged {
			merged[k] = enforceTombstoneOnClaim(merged[k], out)
			enforceClaimInvariants(&merged[k], spec)
		}
		sec.Claims = merged
	}
	out.recount()
	return out
}

func hasConfirmedGeneralClaims(p *Portrait) bool {
	if p == nil {
		return false
	}
	for _, dim := range GeneralDims {
		sec, ok := p.Section(dim)
		if !ok {
			continue
		}
		for _, cl := range sec.Claims {
			if cl.Status == entry.PortraitStatusConfirmed {
				return true
			}
		}
	}
	return false
}

// buildSynthInput constructs the model input strictly from confirmed claims of the 5 general dimensions
// (with structured {id, text, quote}) plus confirmed anti-misread guardrails for boundary self-checking.
// Sensitive dimensions (7–10) and proposed/rejected claims NEVER enter this prompt.
func buildSynthInput(base *Portrait, lang, retryNotice string) (synthInput, map[string]PortraitClaim, []string) {
	in := synthInput{
		Language:    lang,
		RetryNotice: retryNotice,
	}
	if in.Language == "" {
		in.Language = "zh-Hans"
	}
	allowed := map[string]PortraitClaim{}
	for _, dim := range GeneralDims {
		sec, ok := base.Section(dim)
		if !ok {
			continue
		}
		var claims []synthInClaim
		for _, cl := range sec.Claims {
			if cl.Status != entry.PortraitStatusConfirmed || len(cl.Categories) > 0 {
				continue
			}
			txt := cleanLine(cl.Shown())
			if txt == "" || looksLikeOpsOrCollabRule(txt) {
				continue
			}
			firstQuote := ""
			if len(cl.Quotes) > 0 {
				firstQuote = cleanLine(cl.Quotes[0].Text)
			}
			claims = append(claims, synthInClaim{
				ID:    cl.ID,
				Text:  txt,
				Quote: firstQuote,
			})
			allowed[cl.ID] = cl
		}
		if len(claims) > 0 {
			in.Dimensions = append(in.Dimensions, synthInDimension{
				Dimension: dim,
				Claims:    claims,
			})
		}
	}
	var guardrails []string
	if gsec, ok := base.Section(entry.PortraitDimGuardrails); ok {
		for _, cl := range gsec.Claims {
			if cl.Status != entry.PortraitStatusConfirmed || len(cl.Categories) > 0 {
				continue
			}
			if txt := cleanLine(cl.Shown()); txt != "" {
				guardrails = append(guardrails, txt)
			}
		}
	}
	in.Guardrails = guardrails
	return in, allowed, guardrails
}

// synthesize polishes BioOverview (3–5 sentences about "who I am", with per-sentence claim_ids binding)
// and the 5 general dimension summaries. Sensitive dimensions 7–10 are NEVER sent to the model.
// If the model output fails script-purity, ops-bleed, claim-binding, or anti-exaggeration checks,
// synthesize retries once with an explicit retry_notice and falls back deterministically on persistent failure.
func synthesize(ctx context.Context, m model.Model, tier model.Tier, base *Portrait, lang string) (*Portrait, int, error) {
	if lang == "" {
		lang = "zh-Hans"
	}
	if tier == "" {
		tier = model.Medium
	}
	contaminatedCount := 0

	var lastErr error
	var retryReason string
	for attempt := 0; attempt < 2; attempt++ {
		retryNotice := ""
		if attempt > 0 {
			if retryReason != "" {
				retryNotice = fmt.Sprintf(
					"Previous output failed validation (%s). Rewrite strictly in %s: bind every bio_sentences item to 1-3 valid input claim_ids, avoid exaggeration or ungrounded role upgrades, respect every guardrail, and include zero foreign-script tokens, ops rules, or sensitive facts.",
					retryReason, lang,
				)
			} else {
				retryNotice = fmt.Sprintf(
					"Previous output contained unexpected foreign-script characters or operational rules. Rewrite strictly in %s with zero foreign script tokens, zero AI collaboration rules, and zero ops/tool commands.",
					lang,
				)
			}
		}
		in, allowed, guardrails := buildSynthInput(base, lang, retryNotice)
		if len(in.Dimensions) == 0 {
			return base, contaminatedCount, nil
		}
		rawIn, err := json.Marshal(in)
		if err != nil {
			return nil, contaminatedCount, err
		}
		resp, err := m.Complete(ctx, model.Request{
			Step:      "portrait_synth",
			Tier:      tier,
			System:    synthPrompt,
			User:      string(rawIn),
			MaxTokens: synthMaxTokens,
			Schema:    synthSchema,
		})
		if err != nil {
			return nil, contaminatedCount, err
		}

		var parsed synthOutput
		if err := json.Unmarshal([]byte(strings.TrimSpace(resp.Text)), &parsed); err != nil {
			lastErr = err
			retryReason = "invalid JSON response"
			continue
		}

		contaminated, opsBleed := inspectSynthOutput(parsed, lang)
		if contaminated {
			contaminatedCount++
			lastErr = errors.New("script contamination detected in portrait synthesis output")
			retryReason = "unexpected foreign-script contamination"
			continue
		}
		if opsBleed {
			lastErr = errors.New("ops or collaboration rule bleed detected in bio_overview")
			retryReason = "ops or collaboration rule bleed"
			continue
		}

		var validatedSentences []BioSentence
		if len(parsed.BioSentences) > 0 {
			cleaned, sentContam, reason := validateBioSentences(parsed.BioSentences, allowed, guardrails, lang)
			if sentContam {
				contaminatedCount++
			}
			if reason != "" {
				lastErr = errors.New(reason)
				retryReason = reason
				continue
			}
			validatedSentences = cleaned
		} else if ov := cleanLine(parsed.BioOverview); ov != "" {
			if len(entry.PayloadCategories(entry.Persona, ov)) > 0 {
				lastErr = errors.New("sensitive payload leaked in bio_overview")
				retryReason = "sensitive payload leak in bio_overview"
				continue
			}
		}

		out := clonePortrait(base)
		applied := false
		if len(validatedSentences) > 0 {
			out.BioSentences = validatedSentences
			out.BioOverview = clipRunes(joinBioSentences(validatedSentences, lang), 480)
			applied = true
		} else if ov := cleanLine(parsed.BioOverview); ov != "" {
			out.BioOverview = clipRunes(ov, 420)
			out.BioSentences = nil
			applied = true
		}
		for i := range out.Sections {
			sec := &out.Sections[i]
			if !IsGeneralDim(sec.Dimension) {
				continue
			}
			if s := cleanLine(parsed.DimensionSummaries[sec.Dimension]); s != "" && !norm.HasScriptContamination(s, lang) {
				sec.Summary = clipRunes(s, 280)
				applied = true
			}
		}
		if applied {
			out.Mode = ModeModel
		}
		return out, contaminatedCount, nil
	}

	return nil, contaminatedCount, lastErr
}

var (
	// Universal / absolute exaggeration markers not grounded in the cited claims.
	overclaimAbsoluteRe = regexp.MustCompile(`(?i)绝对不|从不曾|永远只|彻底摆脱|唯一负责|首席|全权负责|100%|` +
		`\b(always exclusively|never once|sole owner|chief executive|universally|without exception)\b`)
	// Learning/interest phrasing vs formal professional role claims (anti-role-upgrade guard).
	learningInterestCueRe = regexp.MustCompile(`(?i)关注|学习|研究|了解|探索|兴趣|爱好|业余|入门|阅读|` +
		`\b(learning|studying|exploring|interested in|hobby|reading about|curious about)\b`)
	formalRoleClaimRe = regexp.MustCompile(`(?i)专职|职业|资深.{0,4}(师|专家|顾问|经理|总监)|担任.{0,12}(师|专家|顾问|负责人|经理|总监)|` +
		`\b(full[- ]time|certified|professional|senior|principal|lead)\s+[a-z]+\s*(architect|advisor|coach|analyst|specialist|consultant|practitioner|manager|director|engineer)\b|` +
		`\b(works as a|serves as a|is a practicing|is a professional)\b`)
	// Guardrail pattern extraction: "不要把 X 误判为 Y" / "do not misread X as Y" / "do not equate X with Y".
	zhGuardrailForbiddenRe = regexp.MustCompile(`(?:误判为|误解为|等同于|当成|看成)([^\s，。；、！？]{2,12})`)
	enGuardrailForbiddenRe = regexp.MustCompile(`(?i)(?:misread|equate|conflate|interpret)[^.,;]{1,40}\b(?:as|with)\s+([a-z][a-z\s-]{2,24})`)
)

func validateBioSentences(sentences []BioSentence, allowed map[string]PortraitClaim, guardrails []string, lang string) ([]BioSentence, bool, string) {
	if len(sentences) == 0 {
		return nil, false, "bio_sentences is empty"
	}
	if len(sentences) > 6 {
		return nil, false, "bio_sentences exceeds 6 sentences"
	}
	cleaned := make([]BioSentence, 0, len(sentences))
	for idx, s := range sentences {
		txt := cleanLine(s.Text)
		if txt == "" {
			return nil, false, fmt.Sprintf("bio_sentences[%d] has empty text", idx)
		}
		if norm.HasScriptContamination(txt, lang) {
			return nil, true, fmt.Sprintf("script contamination in bio_sentences[%d]", idx)
		}
		if looksLikeOpsOrCollabRule(txt) {
			return nil, false, fmt.Sprintf("ops or collaboration rule bleed in bio_sentences[%d]", idx)
		}
		if len(entry.PayloadCategories(entry.Persona, txt)) > 0 {
			return nil, false, fmt.Sprintf("sensitive payload leaked in bio_sentences[%d]", idx)
		}
		var ids []string
		for _, rawID := range s.ClaimIDs {
			cid := strings.TrimSpace(rawID)
			if cid == "" || slices.Contains(ids, cid) {
				continue
			}
			ids = append(ids, cid)
		}
		if len(ids) == 0 || len(ids) > 3 {
			return nil, false, fmt.Sprintf("bio_sentences[%d] must bind 1-3 claim_ids, got %d", idx, len(ids))
		}
		bound := make([]PortraitClaim, 0, len(ids))
		for _, cid := range ids {
			cl, ok := allowed[cid]
			if !ok {
				return nil, false, fmt.Sprintf("bio_sentences[%d] references unknown or disallowed claim_id %q", idx, cid)
			}
			bound = append(bound, cl)
		}
		if reason := checkSentenceOverclaimAndGuardrails(txt, bound, guardrails); reason != "" {
			return nil, false, fmt.Sprintf("bio_sentences[%d]: %s", idx, reason)
		}
		cleaned = append(cleaned, BioSentence{Text: clipRunes(txt, 180), ClaimIDs: ids})
	}
	return cleaned, false, ""
}

func checkSentenceOverclaimAndGuardrails(sent string, bound []PortraitClaim, guardrails []string) string {
	var supParts []string
	allLearningOrInterest := len(bound) > 0
	anyFormalRoleSupport := false
	for _, cl := range bound {
		t := cl.Shown()
		supParts = append(supParts, t)
		if !learningInterestCueRe.MatchString(t) {
			allLearningOrInterest = false
		}
		if formalRoleClaimRe.MatchString(t) {
			anyFormalRoleSupport = true
		}
		for _, q := range cl.Quotes {
			supParts = append(supParts, q.Text)
			if formalRoleClaimRe.MatchString(q.Text) {
				anyFormalRoleSupport = true
			}
		}
	}
	supportCorpus := strings.ToLower(strings.Join(supParts, "\n"))
	sentLower := strings.ToLower(sent)

	// 1. Absolute/universal overclaim markers absent from bound claims and quotes.
	for _, m := range overclaimAbsoluteRe.FindAllString(sent, -1) {
		if !strings.Contains(supportCorpus, strings.ToLower(m)) {
			return fmt.Sprintf("ungrounded exaggeration marker %q", m)
		}
	}
	// 2. Role upgrade exaggeration: turning interest/learning claims into a formal professional role.
	if allLearningOrInterest && !anyFormalRoleSupport && formalRoleClaimRe.MatchString(sent) {
		return "ungrounded role upgrade from learning/interest claim"
	}
	// 3. Anti-misread guardrail cross-check: bio sentence must not assert a label forbidden by confirmed guardrails.
	for _, g := range guardrails {
		for _, sub := range zhGuardrailForbiddenRe.FindAllStringSubmatch(g, -1) {
			forb := strings.TrimSpace(sub[1])
			if forb != "" && strings.Contains(sent, forb) && !strings.Contains(supportCorpus, strings.ToLower(forb)) &&
				!strings.Contains(sent, "不要") && !strings.Contains(sent, "并非") && !strings.Contains(sent, "不是") {
				return fmt.Sprintf("violates anti-misread guardrail label %q", forb)
			}
		}
		for _, sub := range enGuardrailForbiddenRe.FindAllStringSubmatch(g, -1) {
			forb := strings.ToLower(strings.TrimSpace(sub[1]))
			if forb != "" && strings.Contains(sentLower, forb) && !strings.Contains(supportCorpus, forb) &&
				!strings.Contains(sentLower, "not "+forb) && !strings.Contains(sentLower, "rather than") && !strings.Contains(sentLower, "instead of") {
				return fmt.Sprintf("violates anti-misread guardrail label %q", forb)
			}
		}
	}
	return ""
}

func joinBioSentences(sentences []BioSentence, lang string) string {
	parts := make([]string, 0, len(sentences))
	for _, s := range sentences {
		if t := cleanLine(s.Text); t != "" {
			parts = append(parts, t)
		}
	}
	if isChinese(lang) {
		return strings.Join(parts, "")
	}
	return strings.Join(parts, " ")
}

func inspectSynthOutput(parsed synthOutput, lang string) (contaminated bool, opsBleed bool) {
	ov := cleanLine(parsed.BioOverview)
	if norm.HasScriptContamination(ov, lang) {
		return true, false
	}
	for _, s := range parsed.BioSentences {
		if norm.HasScriptContamination(cleanLine(s.Text), lang) {
			return true, false
		}
	}
	for _, s := range parsed.DimensionSummaries {
		if norm.HasScriptContamination(cleanLine(s), lang) {
			return true, false
		}
	}
	if ov != "" && looksLikeOpsOrCollabRule(ov) {
		return false, true
	}
	return false, false
}

func cloneBioSentences(src []BioSentence) []BioSentence {
	if len(src) == 0 {
		return nil
	}
	out := make([]BioSentence, len(src))
	for i, s := range src {
		out[i] = BioSentence{
			Text:     s.Text,
			ClaimIDs: slices.Clone(s.ClaimIDs),
		}
	}
	return out
}

func clonePortrait(src *Portrait) *Portrait {
	if src == nil {
		return nil
	}
	cp := *src
	cp.BioSentences = cloneBioSentences(src.BioSentences)
	cp.Sections = make([]DimensionSection, len(src.Sections))
	for i, sec := range src.Sections {
		secCopy := sec
		secCopy.Claims = append([]PortraitClaim(nil), sec.Claims...)
		cp.Sections[i] = secCopy
	}
	if len(src.RejectedLineages) > 0 {
		cp.RejectedLineages = make([]entry.LineageTombstone, len(src.RejectedLineages))
		for i, ts := range src.RejectedLineages {
			cp.RejectedLineages[i] = ts.Canonical()
		}
	}
	return &cp
}
