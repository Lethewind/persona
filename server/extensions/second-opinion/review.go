package secondopinion

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

const maxFindings = 5

type finding struct {
	Severity                string `json:"severity"`
	Title                   string `json:"title"`
	Detail                  string `json:"detail"`
	EvidenceRef             string `json:"evidence_ref"`
	WhatWouldChangeDecision string `json:"what_would_change_decision"`
}

type rawModelReview struct {
	Outcome        string    `json:"outcome"`
	Summary        string    `json:"summary"`
	Findings       []finding `json:"findings"`
	UncoveredScope []string  `json:"uncovered_scope"`
}

func buildSystemPrompt(kind, lang string) string {
	name := map[string]string{"en": "English", "zh-Hans": "Simplified Chinese", "ja": "Japanese"}[lang]
	return strings.NewReplacer("{{.Kind}}", kind, "{{.Language}}", name).Replace(string(resource("prompts/review.md")))
}

func parseModelReview(rawText string, lang string) (string, string, []finding, []string, error) {
	cleaned := extractJSONPayload(rawText)
	var parsed rawModelReview
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return "", "", nil, nil, fmt.Errorf("reviewer returned invalid JSON: %w", err)
	}

	// Filter non-empty findings first, stably prioritize blocking > concern > note,
	// cap to maxFindings, then derive hasBlocking solely from retained items.
	valid := make([]finding, 0, len(parsed.Findings))
	for _, f := range parsed.Findings {
		title := strings.TrimSpace(f.Title)
		detail := strings.TrimSpace(f.Detail)
		if title == "" && detail == "" {
			continue
		}
		valid = append(valid, finding{
			Severity:                normalizeSeverity(f.Severity),
			Title:                   title,
			Detail:                  detail,
			EvidenceRef:             strings.TrimSpace(f.EvidenceRef),
			WhatWouldChangeDecision: strings.TrimSpace(f.WhatWouldChangeDecision),
		})
	}
	slices.SortStableFunc(valid, func(a, b finding) int {
		return cmp.Compare(severityRank(a.Severity), severityRank(b.Severity))
	})
	if len(valid) > maxFindings {
		valid = valid[:maxFindings]
	}
	findings := valid
	hasBlocking := false
	for _, f := range findings {
		if f.Severity == FindingSeverityBlocking {
			hasBlocking = true
			break
		}
	}

	outcome := SecondOpinionNoBlockingFound
	if hasBlocking || (len(findings) > 0 && strings.EqualFold(strings.TrimSpace(parsed.Outcome), SecondOpinionBlockingFound)) {
		outcome = SecondOpinionBlockingFound
	}

	uncovered := make([]string, 0, len(parsed.UncoveredScope))
	for _, item := range parsed.UncoveredScope {
		if s := strings.TrimSpace(item); s != "" {
			uncovered = append(uncovered, s)
		}
	}
	if outcome == SecondOpinionNoBlockingFound && len(uncovered) == 0 {
		uncovered = []string{defaultUncoveredScope(lang)}
	}

	summary := strings.TrimSpace(parsed.Summary)
	if summary == "" {
		summary = defaultSummary(outcome, len(findings), lang)
	}
	return outcome, summary, findings, uncovered, nil
}

func extractJSONPayload(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "{") && json.Valid([]byte(s)) {
		return s
	}
	var fallback string
	for i := 0; i < len(s); i++ {
		if s[i] != '{' {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(s[i:]))
		var obj map[string]json.RawMessage
		if err := dec.Decode(&obj); err != nil {
			continue
		}
		end := i + int(dec.InputOffset())
		candidate := strings.TrimSpace(s[i:end])
		if hasReviewKey(obj) {
			return candidate
		}
		if fallback == "" {
			fallback = candidate
		}
		if end > i {
			i = end - 1
		}
	}
	if fallback != "" {
		return fallback
	}
	return s
}

func hasReviewKey(obj map[string]json.RawMessage) bool {
	for _, k := range []string{"outcome", "summary", "findings", "uncovered_scope"} {
		if _, ok := obj[k]; ok {
			return true
		}
	}
	return false
}

func normalizeSeverity(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "blocking", "blocker", "critical", "high":
		return FindingSeverityBlocking
	case "note", "info", "low":
		return FindingSeverityNote
	default:
		return FindingSeverityConcern
	}
}

func severityRank(sev string) int {
	switch sev {
	case FindingSeverityBlocking:
		return 0
	case FindingSeverityConcern:
		return 1
	default:
		return 2
	}
}

func defaultUncoveredScope(lang string) string {
	return messages[lang]["default_uncovered"]
}

func defaultSummary(outcome string, findingCount int, lang string) string {
	if outcome == SecondOpinionBlockingFound {
		key := "default_summary_blocking_other"
		if findingCount == 1 {
			key = "default_summary_blocking_one"
		}
		return strings.ReplaceAll(messages[lang][key], "{count}", strconv.Itoa(findingCount))
	}
	return messages[lang]["default_summary_clear"]
}

func renderReportMarkdown(
	outcome string,
	summary string,
	findings []finding,
	uncovered []string,
	receipts []wire.ReviewFileReceipt,
	provider, model string,
	lang string,
) string {
	labels := messages[lang]
	var b strings.Builder
	outcomeLabel := messages[lang]["outcome_clear"]
	if outcome == SecondOpinionBlockingFound {
		outcomeLabel = messages[lang]["outcome_blocking"]
	}
	fmt.Fprintf(&b, "**%s** (%s / %s · %s)\n\n%s\n", outcomeLabel, provider, model, labels["advisory"], summary)
	if len(findings) > 0 {
		fmt.Fprintf(&b, "\n### %s\n", labels["findings"])
		for i, f := range findings {
			fmt.Fprintf(&b, "%d. **[%s] %s**\n   %s\n", i+1, f.Severity, f.Title, f.Detail)
			if f.EvidenceRef != "" {
				fmt.Fprintf(&b, "   - %s: `%s`\n", labels["evidence"], f.EvidenceRef)
			}
			if f.WhatWouldChangeDecision != "" {
				fmt.Fprintf(&b, "   - %s: %s\n", labels["reconsider"], f.WhatWouldChangeDecision)
			}
		}
	}
	if len(uncovered) > 0 {
		fmt.Fprintf(&b, "\n### %s\n", labels["scope"])
		for _, item := range uncovered {
			fmt.Fprintf(&b, "- %s\n", item)
		}
	}
	fmt.Fprintf(&b, "\n### %s\n", labels["files"])
	if len(receipts) == 0 {
		fmt.Fprintf(&b, "- %s\n", labels["none"])
	} else {
		for _, r := range receipts {
			trunc := ""
			if r.Truncated {
				trunc = ", " + labels["truncated"]
			}
			fmt.Fprintf(&b, "- `%s` (sha256:`%s`, %d %s%s)\n", r.Path, r.Sha256, r.BytesRead, labels["bytes"], trunc)
		}
	}
	return b.String()
}
