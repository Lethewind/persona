package outboundcompose

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	// DocBriefMarker is the idempotency sentinel prepended above a generated Decision Brief.
	DocBriefMarker = "<!-- persona:decision-brief -->"

	// Single-pass Decision Brief generation bounds (zero multi-chunk rewrite, 0 online retries).
	DefaultDocBriefDeadline = 30 * time.Second
	DocBriefMaxTokens       = 1200
	DocBriefMaxInputRunes   = 12000
	MinDocBriefRunes        = 300
	MaxDocBriefRunes        = 1150
	DocBriefPolicyVersionV1 = "doc_brief_v1"

	defaultDocBriefDedupCap = 256
)

// --- DocOperation closed enum ---

const (
	docOpInvalid uint8 = iota
	docOpNew
	docOpFullDraft
	docOpPartialEdit
	docOpBlockReplace
	docOpMeetingNotes
	docOpTable
	docOpRawDump
)

// DocOperation classifies the document write operation so Decision Brief insertion activates ONLY
// for explicit new documents or full-draft writes and 100% bypasses partial edits, block replaces,
// meeting notes, tables, and raw dumps.
type DocOperation struct{ value uint8 }

var (
	DocOpNew          = DocOperation{value: docOpNew}
	DocOpFullDraft    = DocOperation{value: docOpFullDraft}
	DocOpPartialEdit  = DocOperation{value: docOpPartialEdit}
	DocOpBlockReplace = DocOperation{value: docOpBlockReplace}
	DocOpMeetingNotes = DocOperation{value: docOpMeetingNotes}
	DocOpTable        = DocOperation{value: docOpTable}
	DocOpRawDump      = DocOperation{value: docOpRawDump}
)

var docOperationNames = [...]string{
	docOpNew:          "new",
	docOpFullDraft:    "full_draft",
	docOpPartialEdit:  "partial_edit",
	docOpBlockReplace: "block_replace",
	docOpMeetingNotes: "meeting_notes",
	docOpTable:        "table",
	docOpRawDump:      "raw_dump",
}

func AllDocOperations() []DocOperation {
	return []DocOperation{
		DocOpNew,
		DocOpFullDraft,
		DocOpPartialEdit,
		DocOpBlockReplace,
		DocOpMeetingNotes,
		DocOpTable,
		DocOpRawDump,
	}
}

func ParseDocOperation(raw string) (DocOperation, bool) {
	norm := asciiLower(strings.TrimSpace(raw))
	for i := docOpNew; i <= docOpRawDump; i++ {
		if docOperationNames[i] == norm {
			return DocOperation{value: i}, true
		}
	}
	return DocOperation{}, false
}

func (o DocOperation) Valid() bool { return o.value >= docOpNew && o.value <= docOpRawDump }
func (o DocOperation) String() string {
	if !o.Valid() {
		return ""
	}
	return docOperationNames[o.value]
}
func (o DocOperation) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("DocOperation", o.Valid(), o.String())
}
func (o *DocOperation) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("DocOperation", data, ParseDocOperation, o)
}

// --- Zero-PII DocBriefOutcome telemetry ---

// DocBriefTelemetrySink receives strictly anonymous DocBriefOutcome records.
type DocBriefTelemetrySink interface {
	RecordDocBriefOutcome(outcome DocBriefOutcome)
}

// DocBriefOutcome is a strictly anonymous, zero-PII telemetry digest of one Decision Brief run.
// It carries only 16-hex SHA-256 hashes, closed enum strings, closed precheck/guard codes,
// sanitized model ID, durations, and rune counts — never raw document text, URLs, or bare IDs.
type DocBriefOutcome struct {
	mode             Mode
	operation        DocOperation
	kind             OutcomeKind
	fallbackReason   FallbackReason
	actionHash       string
	accountScopeHash string
	targetScopeHash  string
	modelID          string
	latencyMs        int64
	docRunes         int
	briefRunes       int
	truncated        bool
	inserted         bool
	circuitOpen      bool
	precheckCodes    []string
	guardCodes       []string
	recordedAt       string
}

func (o DocBriefOutcome) Mode() Mode                     { return o.mode }
func (o DocBriefOutcome) Operation() DocOperation        { return o.operation }
func (o DocBriefOutcome) Kind() OutcomeKind              { return o.kind }
func (o DocBriefOutcome) FallbackReason() FallbackReason { return o.fallbackReason }
func (o DocBriefOutcome) ActionHash() string             { return o.actionHash }
func (o DocBriefOutcome) AccountScopeHash() string       { return o.accountScopeHash }
func (o DocBriefOutcome) TargetScopeHash() string        { return o.targetScopeHash }
func (o DocBriefOutcome) ModelID() string                { return o.modelID }
func (o DocBriefOutcome) LatencyMs() int64               { return o.latencyMs }
func (o DocBriefOutcome) DocRunes() int                  { return o.docRunes }
func (o DocBriefOutcome) BriefRunes() int                { return o.briefRunes }
func (o DocBriefOutcome) Truncated() bool                { return o.truncated }
func (o DocBriefOutcome) Inserted() bool                 { return o.inserted }
func (o DocBriefOutcome) CircuitOpen() bool              { return o.circuitOpen }
func (o DocBriefOutcome) PrecheckCodes() []string        { return slices.Clone(o.precheckCodes) }
func (o DocBriefOutcome) GuardCodes() []string           { return slices.Clone(o.guardCodes) }
func (o DocBriefOutcome) RecordedAt() string             { return o.recordedAt }

type docBriefOutcomeWire struct {
	Event            string   `json:"event"`
	RecordedAt       string   `json:"recorded_at,omitempty"`
	Mode             string   `json:"mode"`
	Operation        string   `json:"operation,omitempty"`
	Outcome          string   `json:"outcome"`
	FallbackReason   string   `json:"fallback_reason"`
	ActionHash       string   `json:"action_hash,omitempty"`
	AccountScopeHash string   `json:"account_scope_hash,omitempty"`
	TargetScopeHash  string   `json:"target_scope_hash,omitempty"`
	ModelID          string   `json:"model_id,omitempty"`
	LatencyMs        int64    `json:"latency_ms"`
	DocRunes         int      `json:"doc_runes"`
	BriefRunes       int      `json:"brief_runes"`
	Truncated        bool     `json:"truncated"`
	Inserted         bool     `json:"inserted"`
	CircuitOpen      bool     `json:"circuit_open"`
	PrecheckCodes    []string `json:"precheck_codes,omitempty"`
	GuardCodes       []string `json:"guard_codes,omitempty"`
}

// MarshalJSON encodes o as compact, strictly anonymous JSON with zero raw prose or raw identifiers.
func (o DocBriefOutcome) MarshalJSON() ([]byte, error) {
	wire := docBriefOutcomeWire{
		Event:            "doc_brief",
		RecordedAt:       o.recordedAt,
		Mode:             NormalizeMode(o.mode).String(),
		Operation:        o.operation.String(),
		Outcome:          o.kind.String(),
		FallbackReason:   o.fallbackReason.String(),
		ActionHash:       o.actionHash,
		AccountScopeHash: o.accountScopeHash,
		TargetScopeHash:  o.targetScopeHash,
		ModelID:          o.modelID,
		LatencyMs:        o.latencyMs,
		DocRunes:         o.docRunes,
		BriefRunes:       o.briefRunes,
		Truncated:        o.truncated,
		Inserted:         o.inserted,
		CircuitOpen:      o.circuitOpen,
		PrecheckCodes:    o.precheckCodes,
		GuardCodes:       o.guardCodes,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(wire); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// FormatLogFields formats strictly anonymous key=value fields suitable for structured server logs.
func (o DocBriefOutcome) FormatLogFields() string {
	parts := make([]string, 0, 18)
	parts = append(parts, "event=doc_brief", "mode="+NormalizeMode(o.mode).String())
	if o.operation.Valid() {
		parts = append(parts, "op="+o.operation.String())
	}
	if o.kind.Valid() {
		parts = append(parts, "outcome="+o.kind.String())
	}
	if o.fallbackReason.Valid() && o.fallbackReason != FallbackNone {
		parts = append(parts, "fallback="+o.fallbackReason.String())
	}
	if o.actionHash != "" {
		parts = append(parts, "action_hash="+o.actionHash)
	}
	if o.accountScopeHash != "" {
		parts = append(parts, "account_hash="+o.accountScopeHash)
	}
	if o.targetScopeHash != "" {
		parts = append(parts, "target_scope_hash="+o.targetScopeHash)
	}
	if o.modelID != "" {
		parts = append(parts, "model="+o.modelID)
	}
	parts = append(parts,
		fmt.Sprintf("latency_ms=%d", o.latencyMs),
		fmt.Sprintf("doc_runes=%d", o.docRunes),
		fmt.Sprintf("brief_runes=%d", o.briefRunes),
		fmt.Sprintf("truncated=%t", o.truncated),
		fmt.Sprintf("inserted=%t", o.inserted),
	)
	if o.circuitOpen {
		parts = append(parts, "circuit_open=true")
	}
	if len(o.precheckCodes) > 0 {
		parts = append(parts, "precheck="+strings.Join(o.precheckCodes, ","))
	}
	if len(o.guardCodes) > 0 {
		parts = append(parts, "guard="+strings.Join(o.guardCodes, ","))
	}
	return strings.Join(parts, " ")
}

// --- Decision Brief eligibility, excerpting, dedup key, prompt builder ---

// CheckDocBriefEligibility enforces the strict fail-closed eligibility gate for single-pass
// proposal Decision Brief insertion. Partial edits, block replaces, meeting notes, tables, raw
// dumps, non-proposal_review docs, verbatim/user-edited writes, and docs that already carry a
// Decision Brief are 100% bypassed.
func CheckDocBriefEligibility(
	env visiblewrite.Envelope,
	op DocOperation,
	rawBody string,
	verbatim, userEdited bool,
) (eligible bool, reason string) {
	if !env.Audience().IsHumanExternal() {
		return false, "non_external_audience"
	}
	if env.Scope() == visiblewrite.PrivacyOwnerPrivate {
		return false, "owner_private_scope"
	}
	if env.Channel() != visiblewrite.ChannelDoc {
		return false, "non_doc_channel"
	}
	intent, ok := env.Intent()
	if !ok || !intent.Valid() || intent.Purpose() != visiblewrite.PurposeProposalReview {
		return false, "non_proposal_review_purpose"
	}
	if op != DocOpNew && op != DocOpFullDraft {
		return false, "ineligible_doc_operation"
	}
	if userEdited {
		return false, "user_edited"
	}
	if verbatim || hasVerbatimSignal(env.Ask()) {
		return false, "verbatim_requested"
	}
	trimmed := strings.TrimSpace(normalizeLF(rawBody))
	if trimmed == "" {
		return false, "empty_doc"
	}
	if isRawCodeOrLogDoc(trimmed) {
		return false, "raw_code_block"
	}
	if isTableDominatedDoc(trimmed) {
		return false, "table_dominated"
	}
	if hasExistingDecisionBrief(trimmed) {
		return false, "already_has_decision_brief"
	}
	return true, ""
}

// isRawCodeOrLogDoc returns true only when the document itself is essentially a raw code dump or
// log paste: either the entire trimmed document is wrapped in a single fenced code block, or
// fenced code lines plus raw command/log lines account for >= 70% of non-empty lines.
// Proposal documents that embed illustrative code snippets remain eligible.
func isRawCodeOrLogDoc(trimmed string) bool {
	lines := strings.Split(trimmed, "\n")
	if len(lines) == 0 {
		return false
	}
	if ch, n, ok := parseFenceLine(lines[0]); ok {
		closedAt := -1
		for i := 1; i < len(lines); i++ {
			if c2, n2, ok2 := parseFenceLine(lines[i]); ok2 && c2 == ch && n2 >= n &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(lines[i], " \t"), string(c2))) == "" {
				closedAt = i
				break
			}
		}
		if closedAt == -1 || closedAt == len(lines)-1 {
			return true
		}
	}
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
		nonEmpty  int
		codeOrLog int
	)
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if ch, n, ok := parseFenceLine(raw); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
				nonEmpty++
				codeOrLog++
				continue
			}
			if ch == fenceChar && n >= fenceLen &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(raw, " \t"), string(ch))) == "" {
				inFence = false
				nonEmpty++
				codeOrLog++
				continue
			}
		}
		if line == "" {
			continue
		}
		nonEmpty++
		if inFence || looksLikeCommandOrLogLine(line) {
			codeOrLog++
		}
	}
	return nonEmpty >= 3 && codeOrLog*10 >= nonEmpty*7
}

func isTableDominatedDoc(norm string) bool {
	lines := strings.Split(norm, "\n")
	nonEmpty := 0
	tableLines := 0
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		nonEmpty++
		if isMarkdownTableLine(line) {
			tableLines++
		}
	}
	return nonEmpty >= 3 && tableLines*10 > nonEmpty*6
}

func isMarkdownTableLine(trimmed string) bool {
	if strings.HasPrefix(trimmed, "|") && strings.Count(trimmed, "|") >= 2 {
		return true
	}
	return strings.Count(trimmed, "|") >= 2 && strings.Contains(trimmed, " | ")
}

func hasExistingDecisionBrief(trimmed string) bool {
	if strings.HasPrefix(trimmed, DocBriefMarker) {
		return true
	}
	lines := strings.Split(trimmed, "\n")
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
		checked   int
	)
	for _, raw := range lines {
		if ch, n, ok := parseFenceLine(raw); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
			} else if ch == fenceChar && n >= fenceLen &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(raw, " \t"), string(ch))) == "" {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if line == DocBriefMarker || strings.HasPrefix(line, DocBriefMarker) {
			return true
		}
		if level, title, isH := parseMarkdownHeading(line); isH && level <= 3 && isDecisionBriefBannerHeading(title) {
			return true
		}
		checked++
		if checked >= 20 {
			break
		}
	}
	return false
}

// BuildDocBriefExcerpt builds a deterministic, single-pass bounded excerpt (<= maxRunes, default
// DocBriefMaxInputRunes = 12000) for huge proposal documents by combining opening prose, section
// headings outline, decision/sign-off sections, and closing text. Never performs multi-chunk
// rewriting.
func BuildDocBriefExcerpt(rawBody string, maxRunes int) (excerpt string, truncated bool) {
	if maxRunes <= 0 {
		maxRunes = DocBriefMaxInputRunes
	}
	norm := normalizeLF(rawBody)
	if utf8.RuneCountInString(norm) <= maxRunes {
		return norm, false
	}
	openBudget := maxRunes * 40 / 100
	headingsBudget := maxRunes * 15 / 100
	decisionBudget := maxRunes * 30 / 100
	closeBudget := maxRunes - openBudget - headingsBudget - decisionBudget
	if closeBudget < 200 {
		closeBudget = 200
	}

	opening := clipPrefixRunes(norm, openBudget)
	headings := clipPrefixRunes(extractDocHeadingsOutline(norm), headingsBudget)
	decisions := clipPrefixRunes(extractDocDecisionSections(norm), decisionBudget)
	closing := clipSuffixRunes(norm, closeBudget)

	var parts []string
	parts = append(parts, strings.TrimSpace(opening))
	if strings.TrimSpace(headings) != "" {
		parts = append(parts, "[... section outline ...]\n"+strings.TrimSpace(headings))
	}
	if strings.TrimSpace(decisions) != "" {
		parts = append(parts, "[... decision sections ...]\n"+strings.TrimSpace(decisions))
	}
	if strings.TrimSpace(closing) != "" {
		parts = append(parts, "[... closing ...]\n"+strings.TrimSpace(closing))
	}
	joined := strings.Join(parts, "\n\n")
	if utf8.RuneCountInString(joined) > maxRunes {
		joined = clipPrefixRunes(joined, maxRunes)
	}
	return joined, true
}

func extractDocHeadingsOutline(norm string) string {
	lines := strings.Split(norm, "\n")
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
		out       []string
	)
	for _, line := range lines {
		if ch, n, ok := parseFenceLine(line); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
			} else if ch == fenceChar && n >= fenceLen && strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(line, " \t"), string(ch))) == "" {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}
		if level, title, isH := parseMarkdownHeading(line); isH && level <= 4 && title != "" {
			out = append(out, strings.Repeat("#", level)+" "+title)
		}
	}
	return strings.Join(out, "\n")
}

func extractDocDecisionSections(norm string) string {
	lines := strings.Split(norm, "\n")
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
		inSec     bool
		secLevel  int
		out       []string
	)
	for _, line := range lines {
		if ch, n, ok := parseFenceLine(line); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
			} else if ch == fenceChar && n >= fenceLen && strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(line, " \t"), string(ch))) == "" {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}
		if level, title, isH := parseMarkdownHeading(line); isH {
			if inSec && level <= secLevel {
				inSec = false
			}
			if isDecisionHeading(title) {
				inSec = true
				secLevel = level
				out = append(out, line)
			}
			continue
		}
		if inSec {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func clipSuffixRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	total := utf8.RuneCountInString(s)
	if total <= maxRunes {
		return s
	}
	skip := total - maxRunes
	seen := 0
	for i := range s {
		if seen == skip {
			return s[i:]
		}
		seen++
	}
	return ""
}

// DocBriefDedupKey computes the scoped SHA-256 deduplication key binding accountScope,
// targetScope, actionID, revision, policyVersion, modelVersion, mode, sha256(rawBody),
// audience register, docTitle, ask, normalized precheck state, and in-scope ContextPack digest
// (Invariants I3 and I6).
func DocBriefDedupKey(
	accountScope string,
	targetScope visiblewrite.PrivacyScope,
	actionID string,
	revision uint64,
	policyVersion, modelVersion string,
	mode Mode,
	rawBody string,
	register visiblewrite.AudienceRegister,
	docTitle, ask string,
	precheck DocPrecheckReport,
	pack ContextPack,
) string {
	if strings.TrimSpace(policyVersion) == "" {
		policyVersion = DocBriefPolicyVersionV1
	}
	bodySum := sha256.Sum256([]byte(rawBody))
	bareIDs := precheck.FlaggedBareIDs()
	slices.Sort(bareIDs)
	codenames := precheck.UndefinedCodenames()
	slices.Sort(codenames)
	packHash := sha256.New()
	for _, sn := range pack.Snippets() {
		_, _ = packHash.Write([]byte(sn.Source().String()))
		_, _ = packHash.Write([]byte{'\x1f'})
		_, _ = packHash.Write([]byte(sn.Text()))
		_, _ = packHash.Write([]byte{'\x1e'})
	}
	payload := strings.ToLower(strings.TrimSpace(accountScope)) + "\x00" +
		targetScope.String() + "\x00" +
		strings.TrimSpace(actionID) + "\x00" +
		strconv.FormatUint(revision, 10) + "\x00" +
		strings.TrimSpace(policyVersion) + "\x00" +
		strings.TrimSpace(modelVersion) + "\x00" +
		mode.String() + "\x00" +
		register.String() + "\x00" +
		SanitizeSnippetText(docTitle, 120) + "\x00" +
		strings.TrimSpace(ask) + "\x00" +
		strings.Join(bareIDs, ",") + "\x00" +
		strings.Join(codenames, ",") + "\x00" +
		strconv.FormatBool(precheck.MissingRationaleCount() > 0) + "\x00" +
		strconv.FormatBool(precheck.StaleAgentDoc()) + "\x00" +
		hex.EncodeToString(packHash.Sum(nil)) + "\x00" +
		hex.EncodeToString(bodySum[:])
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// BuildDocBriefPrompt renders the pure-English embedded Decision Brief system prompt and bounded
// user payload with typed precheck findings and in-scope Context Pack snippets.
func BuildDocBriefPrompt(
	docTitle, ask, excerpt string,
	truncated bool,
	register visiblewrite.AudienceRegister,
	pack ContextPack,
	precheck DocPrecheckReport,
) (system, user string) {
	if !register.Valid() {
		register = visiblewrite.RegisterExecutive
	}
	flaggedBareIDs := precheck.FlaggedBareIDs()
	undefinedCodenames := precheck.UndefinedCodenames()
	hasMissingRationale := precheck.MissingRationaleCount() > 0
	staleAgentDoc := precheck.StaleAgentDoc()
	hasConstraints := len(flaggedBareIDs) > 0 || len(undefinedCodenames) > 0 || hasMissingRationale || staleAgentDoc

	rawSnippets := pack.Snippets()
	snippets := make([]prompts.OutboundComposeSnippet, 0, len(rawSnippets))
	for _, sn := range rawSnippets {
		snippets = append(snippets, prompts.OutboundComposeSnippet{
			Source: sn.Source().String(),
			Text:   sn.Text(),
		})
	}
	system = prompts.RenderOutboundDocBriefSystem(prompts.OutboundDocBriefSystem{
		Executive:              register == visiblewrite.RegisterExecutive,
		HasPrecheckConstraints: hasConstraints,
	})
	user = prompts.RenderOutboundDocBriefInput(prompts.OutboundDocBriefInput{
		AudienceRegister:    register.String(),
		DocTitle:            SanitizeSnippetText(docTitle, 120),
		Ask:                 strings.TrimSpace(ask),
		Truncated:           truncated,
		FlaggedBareIDs:      flaggedBareIDs,
		UndefinedCodenames:  undefinedCodenames,
		HasMissingRationale: hasMissingRationale,
		StaleAgentDoc:       staleAgentDoc,
		Snippets:            snippets,
		DocExcerpt:          excerpt,
	})
	return system, user
}

// --- DocBriefResult, options, and DocBriefGenerator ---

// DocBriefResult is the immutable output of DocBriefGenerator.ComposeDecisionBrief.
type DocBriefResult struct {
	finalDoc  string
	briefText string
	inserted  bool
	precheck  DocPrecheckReport
	outcome   DocBriefOutcome
	// hookCodes carries the legal, already-classified annotation/guard codes
	// returned by an outbound hook provider that produced this candidate. They
	// are advisory hint signals only and never enter Core's canonical outcome
	// guard codes. Empty for the legacy Core-engine path.
	hookCodes []string
}

func (r DocBriefResult) FinalDoc() string            { return r.finalDoc }
func (r DocBriefResult) BriefText() string           { return r.briefText }
func (r DocBriefResult) Inserted() bool              { return r.inserted }
func (r DocBriefResult) Precheck() DocPrecheckReport { return r.precheck }
func (r DocBriefResult) Outcome() DocBriefOutcome    { return r.outcome }

// HookCodes returns a defensive copy of the provider annotation/guard codes.
func (r DocBriefResult) HookCodes() []string { return slices.Clone(r.hookCodes) }

// DocBriefOption configures per-call options on ComposeDecisionBrief.
type DocBriefOption func(*docBriefCallConfig)

type docBriefCallConfig struct {
	mode          Mode
	docTitle      string
	verbatim      bool
	userEdited    bool
	policyVersion string
	modelVersion  string
}

func WithDocBriefMode(mode Mode) DocBriefOption {
	return func(c *docBriefCallConfig) {
		if mode.Valid() {
			c.mode = mode
		}
	}
}

func WithDocBriefTitle(title string) DocBriefOption {
	return func(c *docBriefCallConfig) { c.docTitle = strings.TrimSpace(title) }
}

func WithDocBriefVerbatim(v bool) DocBriefOption {
	return func(c *docBriefCallConfig) { c.verbatim = v }
}

func WithDocBriefUserEdited(v bool) DocBriefOption {
	return func(c *docBriefCallConfig) { c.userEdited = v }
}

func WithDocBriefPolicyVersion(v string) DocBriefOption {
	return func(c *docBriefCallConfig) {
		if s := strings.TrimSpace(v); s != "" {
			c.policyVersion = s
		}
	}
}

func WithDocBriefModelVersion(v string) DocBriefOption {
	return func(c *docBriefCallConfig) {
		if s := strings.TrimSpace(v); s != "" {
			c.modelVersion = s
		}
	}
}

// DocBriefGeneratorOption configures a DocBriefGenerator instance.
type DocBriefGeneratorOption func(*DocBriefGenerator)

func WithDocBriefCircuitBreaker(cb *CircuitBreaker) DocBriefGeneratorOption {
	return func(g *DocBriefGenerator) {
		if cb != nil {
			g.breaker = cb
		}
	}
}

func WithDocBriefTelemetrySink(sink DocBriefTelemetrySink) DocBriefGeneratorOption {
	return func(g *DocBriefGenerator) { g.sink = sink }
}

func WithDocBriefClock(now func() time.Time) DocBriefGeneratorOption {
	return func(g *DocBriefGenerator) {
		if now != nil {
			g.now = now
		}
	}
}

func WithDocBriefDedupCapacity(cap int) DocBriefGeneratorOption {
	return func(g *DocBriefGenerator) {
		if cap > 0 {
			g.dedupCap = cap
		}
	}
}

func WithDocBriefTemperature(temp float64) DocBriefGeneratorOption {
	return func(g *DocBriefGenerator) {
		if !math.IsNaN(temp) && !math.IsInf(temp, 0) && temp >= 0 && temp <= 2 {
			g.temperature = temp
		}
	}
}

type inFlightBriefCall struct {
	done    chan struct{}
	result  DocBriefResult
	aborted bool
}

// DocBriefGenerator generates single-pass Decision Briefs for explicit proposal_review new/full
// draft documents with an independent sliding-window circuit breaker (isolated from IM/Inbox
// Composer so doc errors never trip IM/Inbox composition), scoped deduplication, strict
// deterministic post-guards, and byte-for-byte rawBody preservation.
type DocBriefGenerator struct {
	completer   Completer
	breaker     *CircuitBreaker
	sink        DocBriefTelemetrySink
	now         func() time.Time
	temperature float64

	dedupMu    sync.Mutex
	dedupCap   int
	dedupMap   map[string]DocBriefResult
	dedupOrder []string
	inFlight   map[string]*inFlightBriefCall
}

// NewDocBriefGenerator constructs a DocBriefGenerator with its own isolated CircuitBreaker.
func NewDocBriefGenerator(completer Completer, opts ...DocBriefGeneratorOption) *DocBriefGenerator {
	g := &DocBriefGenerator{
		completer:   completer,
		breaker:     NewCircuitBreaker(),
		now:         time.Now,
		temperature: DefaultTemperature,
		dedupCap:    defaultDocBriefDedupCap,
		dedupMap:    make(map[string]DocBriefResult),
		inFlight:    make(map[string]*inFlightBriefCall),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(g)
		}
	}
	return g
}

// CircuitBreaker returns this generator's isolated sliding-window circuit breaker.
func (g *DocBriefGenerator) CircuitBreaker() *CircuitBreaker {
	if g == nil {
		return nil
	}
	return g.getBreaker()
}

func (g *DocBriefGenerator) nowTime() time.Time {
	if g != nil && g.now != nil {
		return g.now()
	}
	return time.Now()
}

func (g *DocBriefGenerator) getBreaker() *CircuitBreaker {
	if g == nil {
		return nil
	}
	g.dedupMu.Lock()
	defer g.dedupMu.Unlock()
	if g.breaker == nil {
		g.breaker = NewCircuitBreaker()
	}
	return g.breaker
}

// ComposeDecisionBrief runs eligibility gating, ContextPack target-scope binding (I6), scoped
// deduplication (I3+I6), single-pass tool-free completion within a 30s timeout (0 retries),
// deterministic post-guards, and zero-PII telemetry emission.
//
// In ModeOff or ModeShadow, or on any eligibility miss, error, timeout, circuit-open, or post-guard
// violation, FinalDoc() is guaranteed to equal rawBody byte-for-byte (Inserted() == false).
// In ModeEnforce on success, FinalDoc() equals:
//
//	"<!-- persona:decision-brief -->\n" + brief + "\n\n---\n\n" + rawBody
//
// preserving rawBody strictly byte-for-byte at the suffix.
func (g *DocBriefGenerator) ComposeDecisionBrief(
	ctx context.Context,
	env visiblewrite.Envelope,
	op DocOperation,
	rawBody string,
	pack ContextPack,
	precheck DocPrecheckReport,
	opts ...DocBriefOption,
) DocBriefResult {
	start := g.nowTime()
	cfg := docBriefCallConfig{
		mode:          ModeOff,
		policyVersion: DocBriefPolicyVersionV1,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	cfg.mode = NormalizeMode(cfg.mode)
	docRunes := utf8.RuneCountInString(strings.TrimSpace(normalizeLF(rawBody)))
	precheckCodes := precheck.Codes()

	makeOutcome := func(kind OutcomeKind, reason FallbackReason, modelID string, briefRunes int, truncated, inserted, circuitOpen bool, guardCodes []string) DocBriefOutcome {
		now := g.nowTime()
		latency := now.Sub(start).Milliseconds()
		if latency < 0 {
			latency = 0
		}
		return DocBriefOutcome{
			mode:             cfg.mode,
			operation:        op,
			kind:             kind,
			fallbackReason:   reason,
			actionHash:       HashAnonymous16(env.ActionID()),
			accountScopeHash: HashAnonymous16(strings.ToLower(strings.TrimSpace(env.Target().AccountScope()))),
			targetScopeHash:  HashAnonymous16(env.Scope().String()),
			modelID:          SanitizeModelID(modelID),
			latencyMs:        latency,
			docRunes:         docRunes,
			briefRunes:       briefRunes,
			truncated:        truncated,
			inserted:         inserted,
			circuitOpen:      circuitOpen,
			precheckCodes:    precheckCodes,
			guardCodes:       guardCodes,
			recordedAt:       formatRecordedAt(now),
		}
	}
	emit := func(res DocBriefResult) DocBriefResult {
		if g != nil && g.sink != nil {
			g.sink.RecordDocBriefOutcome(res.outcome)
		}
		return res
	}
	untouchedResult := func(kind OutcomeKind, reason FallbackReason, modelID string, truncated, circuitOpen bool, guardCodes []string) DocBriefResult {
		return DocBriefResult{
			finalDoc: rawBody,
			inserted: false,
			precheck: precheck,
			outcome:  makeOutcome(kind, reason, modelID, 0, truncated, false, circuitOpen, guardCodes),
		}
	}

	// ModeOff bypasses LLM completely and returns rawBody byte-for-byte with zero telemetry noise.
	if cfg.mode == ModeOff {
		return untouchedResult(OutcomeSkippedIneligible, FallbackNone, cfg.modelVersion, false, false, nil)
	}
	if g == nil {
		return untouchedResult(OutcomeSkippedUnconfigured, FallbackModelUnconfigured, cfg.modelVersion, false, false, nil)
	}

	// Enforce fail-closed compatibility between ContextPack and Envelope (Invariant I6).
	pack = pack.bindForTarget(env.Scope(), env.Target().AccountScope())

	// Strict fail-closed eligibility gate.
	if eligible, _ := CheckDocBriefEligibility(env, op, rawBody, cfg.verbatim, cfg.userEdited); !eligible {
		return emit(untouchedResult(OutcomeSkippedIneligible, FallbackNone, cfg.modelVersion, false, false, nil))
	}

	docTitle := cfg.docTitle
	if docTitle == "" {
		docTitle = extractDocFirstHeadingTitle(rawBody)
	}
	register := visiblewrite.RegisterExecutive
	if env.AudienceRegister().Valid() {
		register = env.AudienceRegister()
	} else if pack.AudienceRegister().Valid() {
		register = pack.AudienceRegister()
	}

	// Scoped deduplication (Invariants I3 & I6).
	if env.ActionID() != "" {
		dedupKey := DocBriefDedupKey(
			env.Target().AccountScope(),
			env.Scope(),
			env.ActionID(),
			env.Revision(),
			cfg.policyVersion,
			cfg.modelVersion,
			cfg.mode,
			rawBody,
			register,
			docTitle,
			env.Ask(),
			precheck,
			pack,
		)
		cached, wait, leader := g.beginDedup(dedupKey)
		if cached != nil {
			dup := *cached
			dup.outcome.kind = OutcomeDeduplicated
			dup.outcome.mode = cfg.mode
			dup.outcome.latencyMs = 0
			dup.outcome.recordedAt = formatRecordedAt(g.nowTime())
			return emit(dup)
		}
		if wait != nil {
			select {
			case <-wait.done:
				if wait.aborted {
					return emit(untouchedResult(OutcomeFallbackError, FallbackProviderError, cfg.modelVersion, false, false, nil))
				}
				dup := wait.result
				dup.outcome.kind = OutcomeDeduplicated
				dup.outcome.mode = cfg.mode
				dup.outcome.recordedAt = formatRecordedAt(g.nowTime())
				return emit(dup)
			case <-ctx.Done():
				return emit(untouchedResult(OutcomeFallbackTimeout, FallbackTimeout, cfg.modelVersion, false, false, nil))
			}
		}
		if leader != nil {
			finished := false
			defer func() {
				if !finished {
					g.abortDedup(dedupKey, leader)
				}
			}()
			res := g.composeUncached(ctx, env, rawBody, docTitle, register, pack, precheck, cfg, makeOutcome, untouchedResult)
			g.finishDedup(dedupKey, leader, res)
			finished = true
			return emit(res)
		}
	}

	return emit(g.composeUncached(ctx, env, rawBody, docTitle, register, pack, precheck, cfg, makeOutcome, untouchedResult))
}

func (g *DocBriefGenerator) composeUncached(
	ctx context.Context,
	env visiblewrite.Envelope,
	rawBody, docTitle string,
	register visiblewrite.AudienceRegister,
	pack ContextPack,
	precheck DocPrecheckReport,
	cfg docBriefCallConfig,
	makeOutcome func(OutcomeKind, FallbackReason, string, int, bool, bool, bool, []string) DocBriefOutcome,
	untouchedResult func(OutcomeKind, FallbackReason, string, bool, bool, []string) DocBriefResult,
) DocBriefResult {
	if g == nil || g.completer == nil {
		return untouchedResult(OutcomeSkippedUnconfigured, FallbackModelUnconfigured, cfg.modelVersion, false, false, nil)
	}
	breaker := g.getBreaker()
	allowed, isProbe := breaker.Allow()
	if !allowed {
		return untouchedResult(OutcomeFallbackCircuitOpen, FallbackCircuitOpen, cfg.modelVersion, false, true, nil)
	}
	recorded := false
	defer func() {
		if !recorded {
			breaker.RecordFallback(isProbe)
		}
	}()

	excerpt, truncated := BuildDocBriefExcerpt(rawBody, DocBriefMaxInputRunes)
	system, user := BuildDocBriefPrompt(docTitle, env.Ask(), excerpt, truncated, register, pack, precheck)
	req := NewCompletionRequest(system, user, DocBriefMaxTokens, g.temperature, true)

	// Bound single-pass call at 30s max; 0 online retries.
	callCtx := ctx
	var cancel context.CancelFunc
	if callCtx == nil {
		callCtx = context.Background()
	}
	if dl, hasDL := callCtx.Deadline(); !hasDL || time.Until(dl) > DefaultDocBriefDeadline {
		callCtx, cancel = context.WithTimeout(callCtx, DefaultDocBriefDeadline)
		defer cancel()
	}

	resp, err := g.completer.Complete(callCtx, req)
	modelID := resp.ModelID()
	if modelID == "" {
		modelID = cfg.modelVersion
	}
	if err != nil {
		if errors.Is(err, ErrModelUnconfigured) {
			recorded = true
			if isProbe {
				breaker.CancelProbe()
			}
			return untouchedResult(OutcomeSkippedUnconfigured, FallbackModelUnconfigured, modelID, truncated, false, nil)
		}
		recorded = true
		breaker.RecordFallback(isProbe)
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return untouchedResult(OutcomeFallbackTimeout, FallbackTimeout, modelID, truncated, false, nil)
		}
		return untouchedResult(OutcomeFallbackError, FallbackProviderError, modelID, truncated, false, nil)
	}

	candidate := strings.TrimSpace(normalizeLF(resp.Text()))
	if candidate == "" {
		recorded = true
		breaker.RecordFallback(isProbe)
		return untouchedResult(OutcomeFallbackError, FallbackEmptyOutput, modelID, truncated, false, nil)
	}

	// Deterministic post-guards (ANY violation fails open to 100% untouched rawBody).
	guardCodes, isLengthErr := validateDocBriefCandidate(env, rawBody, docTitle, candidate, pack, precheck)
	if len(guardCodes) > 0 {
		recorded = true
		breaker.RecordFallback(isProbe)
		if isLengthErr {
			return untouchedResult(OutcomeFallbackLengthBudget, FallbackLengthBudget, modelID, truncated, false, guardCodes)
		}
		return untouchedResult(OutcomeFallbackGuard, FallbackGuard, modelID, truncated, false, guardCodes)
	}

	briefRunes := utf8.RuneCountInString(candidate)
	recorded = true
	breaker.RecordSuccess(isProbe)

	// Shadow mode ALWAYS returns 100% byte-for-byte untouched rawBody (zero document mutation).
	if cfg.mode == ModeShadow {
		return DocBriefResult{
			finalDoc:  rawBody,
			briefText: candidate,
			inserted:  false,
			precheck:  precheck,
			outcome:   makeOutcome(OutcomeComposed, FallbackNone, modelID, briefRunes, truncated, false, false, nil),
		}
	}

	// Enforce mode: prepend Decision Brief marker + brief + separator above untouched rawBody.
	finalDoc := DocBriefMarker + "\n" + candidate + "\n\n---\n\n" + rawBody
	return DocBriefResult{
		finalDoc:  finalDoc,
		briefText: candidate,
		inserted:  true,
		precheck:  precheck,
		outcome:   makeOutcome(OutcomeComposed, FallbackNone, modelID, briefRunes, truncated, true, false, nil),
	}
}

func (g *DocBriefGenerator) beginDedup(key string) (*DocBriefResult, *inFlightBriefCall, *inFlightBriefCall) {
	g.dedupMu.Lock()
	defer g.dedupMu.Unlock()
	if g.dedupMap == nil {
		g.dedupMap = make(map[string]DocBriefResult)
	}
	if g.inFlight == nil {
		g.inFlight = make(map[string]*inFlightBriefCall)
	}
	if g.dedupCap <= 0 {
		g.dedupCap = defaultDocBriefDedupCap
	}
	if res, ok := g.dedupMap[key]; ok {
		cp := res
		return &cp, nil, nil
	}
	if existing, ok := g.inFlight[key]; ok {
		return nil, existing, nil
	}
	call := &inFlightBriefCall{done: make(chan struct{})}
	g.inFlight[key] = call
	return nil, nil, call
}

func (g *DocBriefGenerator) finishDedup(key string, leader *inFlightBriefCall, res DocBriefResult) {
	g.dedupMu.Lock()
	if g.dedupMap == nil {
		g.dedupMap = make(map[string]DocBriefResult)
	}
	if g.dedupCap <= 0 {
		g.dedupCap = defaultDocBriefDedupCap
	}
	leader.result = res
	if g.inFlight[key] == leader {
		delete(g.inFlight, key)
	}
	if res.outcome.kind != OutcomeSkippedUnconfigured && res.outcome.kind != OutcomeFallbackCircuitOpen {
		if _, exists := g.dedupMap[key]; !exists {
			if len(g.dedupOrder) >= g.dedupCap {
				evict := g.dedupOrder[0]
				g.dedupOrder = g.dedupOrder[1:]
				delete(g.dedupMap, evict)
			}
			g.dedupOrder = append(g.dedupOrder, key)
		}
		g.dedupMap[key] = res
	}
	g.dedupMu.Unlock()
	close(leader.done)
}

func (g *DocBriefGenerator) abortDedup(key string, leader *inFlightBriefCall) {
	g.dedupMu.Lock()
	leader.aborted = true
	if g.inFlight != nil && g.inFlight[key] == leader {
		delete(g.inFlight, key)
	}
	g.dedupMu.Unlock()
	close(leader.done)
}

// --- Deterministic Decision Brief post-guards ---

type briefSection struct {
	title string
	body  string
}

func validateDocBriefCandidate(
	env visiblewrite.Envelope,
	rawBody, docTitle, candidate string,
	pack ContextPack,
	precheck DocPrecheckReport,
) (guardCodes []string, lengthErr bool) {
	// 1. Disallow fenced code blocks, embedded marker spoofing, unrendered slot delimiters, or new invisible/BiDi/control runes.
	if containsFencedCodeBlock(candidate) {
		return []string{"unexpected_code_fence"}, false
	}
	if strings.Contains(candidate, DocBriefMarker) {
		return []string{"embedded_brief_marker"}, false
	}
	if strings.Contains(candidate, visiblewrite.SlotOpenDelim) || strings.Contains(candidate, visiblewrite.SlotCloseDelim) {
		return []string{"unrendered_slot_placeholder"}, false
	}
	if hasDisallowedInvisibleOrControl(rawBody, candidate) {
		return []string{visiblewrite.DiagInvisibleControlChars.String()}, false
	}

	// 2. Strict length band: [MinDocBriefRunes (300), MaxDocBriefRunes (1150)].
	briefRunes := utf8.RuneCountInString(candidate)
	if briefRunes < MinDocBriefRunes {
		return []string{"brief_too_short"}, true
	}
	if briefRunes > MaxDocBriefRunes {
		return []string{"brief_too_long"}, true
	}

	// 3. Mandatory 4-section structure + decision structure cues in Section 3 (no preamble, no extra sections).
	banner, secs, structCode := parseAndValidateBriefSections(candidate)
	if structCode != "" {
		return []string{structCode}, false
	}

	// Combine in-scope ContextPack snippets with docTitle and ask so legitimate symbols from the
	// title or ask are permitted without relaxing symbol-integrity guards.
	allowedContext := pack.AllowedSnippetTexts()
	if t := strings.TrimSpace(docTitle); t != "" {
		allowedContext = append(allowedContext, t)
	}
	if a := strings.TrimSpace(env.Ask()); a != "" {
		allowedContext = append(allowedContext, a)
	}

	// 4. Deterministic visiblewrite integrity guard (RegisterExecutive + FormatMarkdown):
	//    zero invented/mutated ASCII symbols, zero unauthorized slots/URLs/@mentions/raw <at>.
	prep := visiblewrite.PrepareEnvelope(env)
	val := visiblewrite.ValidateComposedOutput(
		prep.SlotTable(),
		rawBody,
		candidate,
		visiblewrite.RegisterExecutive,
		allowedContext,
		visiblewrite.FormatMarkdown,
	)
	if !val.Valid() {
		codes := closedGuardCodes(val.Diagnostics())
		if len(codes) == 0 {
			codes = []string{"visiblewrite_guard_failed"}
		}
		return codes, false
	}

	// 5. Zero invented >=7-digit numeric IDs (must be subset of rawBody U allowedContext),
	//    and banner + Section 1 heading + Section 1 body must NOT echo flagged bare >=7-digit IDs.
	if hasInventedLongNumericID(candidate, rawBody, allowedContext) {
		return []string{"invented_long_numeric_id"}, false
	}
	openingSurface := banner + "\n" + secs[0].title + "\n" + secs[0].body
	if sectionEchoesFlaggedBareID(openingSurface, precheck.FlaggedBareIDs()) {
		return []string{"bare_id_echoed_in_section_1"}, false
	}

	return nil, false
}

func parseAndValidateBriefSections(candidate string) (banner string, sections []briefSection, errCode string) {
	lines := strings.Split(candidate, "\n")
	secLevel := 0
	curIdx := -1
	for _, raw := range lines {
		level, title, isH := parseMarkdownHeading(raw)
		if len(sections) == 0 {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			if isH {
				if banner == "" && level <= 2 && isDecisionBriefBannerHeading(title) {
					banner = title
					continue
				}
				if level >= 2 && level <= 4 {
					secLevel = level
					sections = append(sections, briefSection{title: title})
					curIdx = 0
					continue
				}
			}
			return "", nil, "unexpected_brief_preamble"
		}
		if isH {
			if level <= secLevel {
				sections = append(sections, briefSection{title: title})
				curIdx = len(sections) - 1
				continue
			}
			// Deeper subheadings (e.g. #### Decision 1 inside ### Pending Decisions) stay inside the section body.
		}
		if curIdx >= 0 {
			if sections[curIdx].body == "" {
				sections[curIdx].body = raw
			} else {
				sections[curIdx].body += "\n" + raw
			}
		}
	}
	if len(sections) < 4 {
		return "", nil, "missing_brief_sections"
	}
	if len(sections) > 4 {
		return "", nil, "extra_brief_sections"
	}
	for i := 0; i < 4; i++ {
		sections[i].body = strings.TrimSpace(sections[i].body)
		if sections[i].body == "" || countBriefProseRunes(sections[i].body) < 10 {
			return "", nil, fmt.Sprintf("empty_brief_section_%d", i+1)
		}
	}
	if !matchesBriefSection1Heading(sections[0].title) ||
		!matchesBriefSection2Heading(sections[1].title) ||
		!matchesBriefSection3Heading(sections[2].title) ||
		!matchesBriefSection4Heading(sections[3].title) {
		return "", nil, "invalid_brief_section_headings"
	}
	if !section3HasDecisionStructure(sections[2].body) {
		return "", nil, "missing_decision_structure"
	}
	return banner, sections, ""
}

func countBriefProseRunes(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			n++
		}
	}
	return n
}

func isDecisionBriefBannerHeading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"decision brief",
		"决策摘要", "决策简报",
		"決策摘要", "決策簡報",
		"意思決定ブリーフ", "決定ブリーフ", "意思決定サマリー", "決裁サマリー",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func matchesBriefSection1Heading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"problem", "background", "context", "overview",
		"问题", "問題", "背景", "目标", "目標", "摘要",
		"課題", "概要",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func matchesBriefSection2Heading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"status", "done", "progress", "completed",
		"现状", "現狀", "已完成", "进展", "進展", "当前状态", "當前狀態",
		"現状", "完了", "進捗", "ステータス",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func matchesBriefSection3Heading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"decision", "sign-off", "signoff", "pending", "approval",
		"拍板", "决策", "決策", "待确认", "待確認",
		"意思決定", "判断", "承認", "決定事項", "決裁",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func matchesBriefSection4Heading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"skip", "optional", "details",
		"可跳过", "可跳過", "跳过", "跳過", "选读", "選讀", "略读", "略讀",
		"スキップ", "省略", "読み飛ば",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// section3HasDecisionStructure verifies Section 3 carries at least 3 distinct structured decision
// elements across {Options, Recommendation, Rationale/Explicit-Missing, Cost-of-Wrong-Choice}.
func section3HasDecisionStructure(body string) bool {
	low := asciiLower(body)
	cues := 0
	if containsAnyCue(body, low,
		[]string{"选项", "選項", "备选", "備選", "二选一", "二選一", "方案A", "方案B", "方案 A", "方案 B", "選択肢", "案A", "案B", "案 A", "案 B"},
		[]string{"option", "options", "choice", "choices", "alternative", "alternatives"},
	) {
		cues++
	}
	if containsAnyCue(body, low,
		[]string{"建议", "建議", "推荐", "推薦", "倾向", "傾向", "推奨", "提案"},
		[]string{"recommend", "recommendation", "recommended"},
	) {
		cues++
	}
	if containsAnyCue(body, low,
		[]string{"理由", "依据", "依據", "权衡", "權衡", "原因", "因为", "因為", "未说明", "未說明", "未提供", "待补充", "待補充", "根拠", "トレードオフ", "記載なし", "未記載"},
		[]string{"rationale", "reason", "reasons", "trade-off", "tradeoff", "because", "not provided", "not specified", "missing rationale"},
	) {
		cues++
	}
	if containsAnyCue(body, low,
		[]string{"代价", "代價", "风险", "風險", "误选", "誤選", "错选", "錯選", "后果", "後果", "否则", "否則", "リスク", "コスト", "影響", "誤った場合"},
		[]string{"cost", "wrong choice", "risk", "risks", "consequence", "otherwise"},
	) {
		cues++
	}
	return cues >= 3
}

func containsAnyCue(raw, low string, cjk, ascii []string) bool {
	for _, k := range cjk {
		if strings.Contains(raw, k) {
			return true
		}
	}
	for _, k := range ascii {
		if strings.Contains(k, " ") || strings.Contains(k, "-") {
			if hasASCIIPhraseWordBounded(low, k) {
				return true
			}
		} else if hasASCIIWord(low, k) {
			return true
		}
	}
	return false
}

func extractAllLongDigitRuns(s string) []string {
	var out []string
	seen := make(map[string]struct{})
	n := len(s)
	for i := 0; i < n; {
		if s[i] < '0' || s[i] > '9' {
			i++
			continue
		}
		j := i
		for j < n && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j-i >= 7 {
			tok := s[i:j]
			if _, dup := seen[tok]; !dup {
				seen[tok] = struct{}{}
				out = append(out, tok)
			}
		}
		i = j
	}
	return out
}

func hasInventedLongNumericID(candidate, rawBody string, allowedSnippets []string) bool {
	candIDs := extractAllLongDigitRuns(candidate)
	if len(candIDs) == 0 {
		return false
	}
	allowed := make(map[string]struct{})
	for _, id := range extractAllLongDigitRuns(rawBody) {
		allowed[id] = struct{}{}
	}
	for _, sn := range allowedSnippets {
		for _, id := range extractAllLongDigitRuns(sn) {
			allowed[id] = struct{}{}
		}
	}
	for _, id := range candIDs {
		if _, ok := allowed[id]; !ok {
			return true
		}
	}
	return false
}

func sectionEchoesFlaggedBareID(sectionBody string, flaggedBareIDs []string) bool {
	if len(flaggedBareIDs) == 0 || strings.TrimSpace(sectionBody) == "" {
		return false
	}
	flagged := make(map[string]struct{}, len(flaggedBareIDs))
	for _, id := range flaggedBareIDs {
		if id != "" {
			flagged[id] = struct{}{}
		}
	}
	for _, id := range extractAllLongDigitRuns(sectionBody) {
		if _, bad := flagged[id]; bad {
			return true
		}
	}
	return false
}

func extractDocFirstHeadingTitle(rawBody string) string {
	for _, line := range strings.Split(normalizeLF(rawBody), "\n") {
		if level, title, isH := parseMarkdownHeading(line); isH && level == 1 && title != "" {
			return title
		}
	}
	return ""
}
