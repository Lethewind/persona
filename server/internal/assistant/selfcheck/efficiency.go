package selfcheck

import (
	"cmp"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// Match visible ASCII URL characters only (excluding delimiters), so CJK prose
// and fullwidth punctuation immediately after a URL terminate the match cleanly.
var httpURLPattern = lazyre.New(`(?i)https?://[A-Za-z0-9\-._~:/?#@!$&*+,;=%]+`)

// TodoSample carries the pre-extracted read-only efficiency signals of one todo.
// All fields stay unexported to respect application record boundaries.
type TodoSample struct {
	completedAt    time.Time
	excludedProbe  bool
	hasPR          bool
	urls           []string
	excludedURLs   []string
	texts          []string
	hasReview      bool
	reviewAt       time.Time
	reviewProbe    bool
	reviewState    assistantwire.AutoReviewRunState
	reviewOutcome  assistantwire.AutoReviewOutcome
	reviewBlocking int
}

// NewTodoSample starts building an efficiency sample for one todo.
func NewTodoSample(excludedProbe bool) TodoSample {
	return TodoSample{excludedProbe: excludedProbe}
}

// WithCompleted attaches a todo's completion timestamp (zero means not completed or excluded such as cancelled/start-error).
func (s TodoSample) WithCompleted(doneAt time.Time) TodoSample {
	s.completedAt = doneAt
	return s
}

// WithKnownPR marks the todo as already having a verified PR/MR delivery link (e.g. from stored repository links).
func (s TodoSample) WithKnownPR(hasPR bool) TodoSample {
	s.hasPR = s.hasPR || hasPR
	return s
}

// WithURLs attaches direct URL fields (such as PRURL, PRs, PRStatus.URL, and deliverable artifact URLs).
func (s TodoSample) WithURLs(urls ...string) TodoSample {
	s.urls = append(s.urls, urls...)
	return s
}

// WithExcludedURLs attaches reference-only URLs (e.g. LinkRoleReference) to subtract from any extracted
// PR/MR URLs for this todo, including when repeated in free-text notes or done reasons.
func (s TodoSample) WithExcludedURLs(urls ...string) TodoSample {
	s.excludedURLs = append(s.excludedURLs, urls...)
	return s
}

// WithTexts attaches prose/result/notes fields scanned conservatively for valid PR/MR URLs.
func (s TodoSample) WithTexts(texts ...string) TodoSample {
	s.texts = append(s.texts, texts...)
	return s
}

// WithAutoReview attaches the todo's latest auto-review run signals.
// at should be EndedAt when present, falling back to StartedAt.
func (s TodoSample) WithAutoReview(
	at time.Time,
	probeDir bool,
	state assistantwire.AutoReviewRunState,
	outcome assistantwire.AutoReviewOutcome,
	blocking int,
) TodoSample {
	s.hasReview = true
	s.reviewAt = at
	s.reviewProbe = probeDir
	s.reviewState = state
	s.reviewOutcome = outcome
	s.reviewBlocking = blocking
	return s
}

func classifyAutoReview(state assistantwire.AutoReviewRunState, outcome assistantwire.AutoReviewOutcome, blocking int) assistantwire.AutoReviewRunState {
	switch state {
	case assistantwire.AutoReviewRunStateRunning,
		assistantwire.AutoReviewRunStateSkipped,
		assistantwire.AutoReviewRunStateCancelled:
		return ""
	case assistantwire.AutoReviewRunStateBlocking:
		return assistantwire.AutoReviewRunStateBlocking
	case assistantwire.AutoReviewRunStateClean:
		if blocking > 0 {
			return assistantwire.AutoReviewRunStateBlocking
		}
		return assistantwire.AutoReviewRunStateClean
	case assistantwire.AutoReviewRunStateFailed:
		return assistantwire.AutoReviewRunStateFailed
	default:
		switch outcome {
		case assistantwire.AutoReviewOutcomeBlocking, assistantwire.AutoReviewOutcomeReworkCapReached:
			return assistantwire.AutoReviewRunStateBlocking
		case assistantwire.AutoReviewOutcomeClean:
			return assistantwire.AutoReviewRunStateClean
		case assistantwire.AutoReviewOutcomeFailed,
			assistantwire.AutoReviewOutcomeTimedOut,
			assistantwire.AutoReviewOutcomeBudgetExceeded,
			assistantwire.AutoReviewOutcomePermissionBlocked,
			assistantwire.AutoReviewOutcomeUnavailable:
			return assistantwire.AutoReviewRunStateFailed
		default:
			return ""
		}
	}
}

// IsValidTerminalReview reports whether a review reached a valid terminal auto-review verdict
// (clean or blocking), including same-model fallback reviews (surfaced separately via same_model_warning),
// and strictly excluding failed, skipped, cancelled, and running states.
func IsValidTerminalReview(state assistantwire.AutoReviewRunState, outcome assistantwire.AutoReviewOutcome, blocking int) bool {
	b := classifyAutoReview(state, outcome, blocking)
	return b == assistantwire.AutoReviewRunStateClean || b == assistantwire.AutoReviewRunStateBlocking
}

// ComputeEfficiency aggregates 24h and 7d completed todos, PR/MR deliverables (both legacy todo-level
// counts and deduplicated canonical PR URL counts), terminal auto-review outcomes, effective pass rate,
// PR review coverage, and tokens per completed todo over the half-open windows [win24hStart, until) and
// [win7dStart, until).
//
// AutoReviewCoverage7d uses unit-aligned canonical PR sets:
//   - Denominator: len(uniquePRs7d), the deduplicated set of canonical PR/MR URLs (plus a synthetic
//     "known-pr-todo:<idx>" fallback when a completed todo has hasPR=true with zero parseable URLs)
//     across completed non-probe todos in [win7dStart, until).
//   - Numerator: count of canonical PRs in uniquePRs7d covered by at least one non-probe todo carrying
//     a valid terminal auto-review (clean or blocking, including same-model fallback reviews which are
//     surfaced separately via same_model_warning — strictly excluding failed, skipped, cancelled,
//     running, and reviewProbe runs), where that reviewed todo is either itself completed in
//     [win7dStart, until) or has inHalfOpen(reviewAt, win7dStart, until).
//
// AutoReviewEffectivePassRate7d counts clean / (clean + blocking + failed) over valid terminal auto-reviews
// in [win7dStart, until), including same-model fallback reviews (surfaced separately via same_model_warning).
//
// Both AutoReviewEffectivePassRate7d and AutoReviewCoverage7d remain nil when their denominator is 0,
// and explicitly hold 0.0 when their denominator is > 0 with 0 numerator.
func ComputeEfficiency(
	samples []TodoSample,
	win7dStart, win24hStart, until time.Time,
	totalTokens7d int64,
	usageUnknown bool,
) *assistantwire.SelfCheckEfficiency {
	eff := &assistantwire.SelfCheckEfficiency{}
	uniquePRs24h := map[string]struct{}{}
	uniquePRs7d := map[string]struct{}{}
	reviewedPRs7d := map[string]struct{}{}
	for i, s := range samples {
		if s.excludedProbe {
			continue
		}
		completed7d := inHalfOpen(s.completedAt, win7dStart, until)
		reviewIn7d := s.hasReview && !s.reviewProbe && inHalfOpen(s.reviewAt, win7dStart, until)
		var bucket assistantwire.AutoReviewRunState
		if s.hasReview && !s.reviewProbe && (completed7d || reviewIn7d) {
			bucket = classifyAutoReview(s.reviewState, s.reviewOutcome, s.reviewBlocking)
		}
		validReview := bucket == assistantwire.AutoReviewRunStateClean || bucket == assistantwire.AutoReviewRunStateBlocking

		var prs []string
		if completed7d || validReview {
			excluded := normalizedURLSet(s.excludedURLs)
			prs = filterExcludedURLs(ExtractPRURLs(s.urls, nil), excluded)
			// Prefer structured primary PR URLs when present so incidental PR URLs in free-text notes/done reasons
			// do not inflate uniquePRs or cross-todo coverage. Only completed todos fall back to free-text extraction;
			// uncompleted reviewed todos require structured URLs so casual mentions never mark another PR covered.
			if len(prs) == 0 && completed7d {
				prs = filterExcludedURLs(ExtractPRURLs(nil, s.texts), excluded)
			}
		}
		if completed7d {
			eff.TodosCompleted7d++
			in24h := !s.completedAt.Before(win24hStart)
			if in24h {
				eff.TodosCompleted24h++
			}
			keys := prs
			if len(keys) == 0 && s.hasPR {
				keys = []string{"known-pr-todo:" + strconv.Itoa(i)}
			}
			if len(keys) > 0 {
				eff.PRDeliverables7d++
				for _, k := range keys {
					uniquePRs7d[k] = struct{}{}
					if in24h {
						uniquePRs24h[k] = struct{}{}
					}
				}
				if in24h {
					eff.PRDeliverables24h++
				}
			}
			if validReview {
				for _, k := range keys {
					reviewedPRs7d[k] = struct{}{}
				}
			}
		} else if validReview {
			for _, k := range prs {
				reviewedPRs7d[k] = struct{}{}
			}
		}
		if reviewIn7d {
			switch bucket {
			case assistantwire.AutoReviewRunStateBlocking:
				eff.AutoReviewBlocking7d++
			case assistantwire.AutoReviewRunStateClean:
				eff.AutoReviewClean7d++
			case assistantwire.AutoReviewRunStateFailed:
				eff.AutoReviewFailed7d++
			}
		}
	}
	eff.UniquePRDeliverables24h = len(uniquePRs24h)
	eff.UniquePRDeliverables7d = len(uniquePRs7d)
	eff.AutoReviewCleanRate7d = FiniteRatio(int64(eff.AutoReviewClean7d), int64(eff.AutoReviewClean7d+eff.AutoReviewBlocking7d))
	if total := eff.AutoReviewClean7d + eff.AutoReviewBlocking7d + eff.AutoReviewFailed7d; total > 0 {
		v := FiniteRatio(int64(eff.AutoReviewClean7d), int64(total))
		eff.AutoReviewEffectivePassRate7d = &v
	}
	if len(uniquePRs7d) > 0 {
		covered := 0
		for pr := range uniquePRs7d {
			if _, ok := reviewedPRs7d[pr]; ok {
				covered++
			}
		}
		cov := min(1.0, FiniteRatio(int64(covered), int64(len(uniquePRs7d))))
		eff.AutoReviewCoverage7d = &cov
	}
	if !usageUnknown && eff.TodosCompleted7d > 0 && totalTokens7d > 0 {
		eff.TokensPerCompletedTodo7d = totalTokens7d / int64(eff.TodosCompleted7d)
	}
	return eff
}

// HasEfficiencySignal reports whether eff carries unknown state or any non-zero output/review activity.
func HasEfficiencySignal(eff *assistantwire.SelfCheckEfficiency) bool {
	if eff == nil {
		return false
	}
	return eff.Unknown || HasEfficiencyDisplay(eff)
}

// HasEfficiencyDisplay reports whether eff has known, non-zero efficiency activity worth rendering in rep.Lines.
func HasEfficiencyDisplay(eff *assistantwire.SelfCheckEfficiency) bool {
	if eff == nil || eff.Unknown {
		return false
	}
	return eff.TodosCompleted24h > 0 ||
		eff.TodosCompleted7d > 0 ||
		eff.PRDeliverables24h > 0 ||
		eff.PRDeliverables7d > 0 ||
		eff.UniquePRDeliverables24h > 0 ||
		eff.UniquePRDeliverables7d > 0 ||
		eff.AutoReviewClean7d > 0 ||
		eff.AutoReviewBlocking7d > 0 ||
		eff.AutoReviewFailed7d > 0
}

func inHalfOpen(at, start, end time.Time) bool {
	return !at.IsZero() && !at.Before(start) && at.Before(end)
}

func normalizedURLSet(raws []string) map[string]struct{} {
	if len(raws) == 0 {
		return nil
	}
	var set map[string]struct{}
	for _, raw := range raws {
		canon, ok := NormalizePRURL(raw)
		if !ok {
			continue
		}
		if set == nil {
			set = map[string]struct{}{}
		}
		set[canon] = struct{}{}
	}
	return set
}

func filterExcludedURLs(urls []string, excluded map[string]struct{}) []string {
	if len(urls) == 0 || len(excluded) == 0 {
		return urls
	}
	out := urls[:0]
	for _, u := range urls {
		if _, drop := excluded[u]; !drop {
			out = append(out, u)
		}
	}
	return out
}

// ExtractPRURLs extracts and deduplicates canonical pull-request/merge-request URLs from direct URL
// fields and prose texts, preserving first-seen order.
func ExtractPRURLs(urls, texts []string) []string {
	var out []string
	var seen map[string]struct{}
	add := func(raw string) {
		canon, ok := NormalizePRURL(raw)
		if !ok {
			return
		}
		if seen == nil {
			seen = map[string]struct{}{}
		}
		if _, exists := seen[canon]; exists {
			return
		}
		seen[canon] = struct{}{}
		out = append(out, canon)
	}
	for _, raw := range urls {
		add(raw)
	}
	for _, text := range texts {
		if text == "" {
			continue
		}
		for _, match := range httpURLPattern.FindAllString(text, -1) {
			add(match)
		}
	}
	return out
}

// ContainsPRURL reports whether text contains at least one valid pull-request or merge-request URL.
func ContainsPRURL(text string) bool {
	if text == "" {
		return false
	}
	for _, match := range httpURLPattern.FindAllString(text, -1) {
		if IsValidPRURL(match) {
			return true
		}
	}
	return false
}

// IsValidPRURL validates whether raw is a conservative HTTP(S) pull-request or merge-request URL
// (e.g. GitHub /pull/<n>, GitLab /-/merge_requests/<n> or /merge_requests/<n>, or /pulls/<n>).
func IsValidPRURL(raw string) bool {
	_, ok := NormalizePRURL(raw)
	return ok
}

// NormalizePRURL trims surrounding punctuation/wrappers, validates raw as an HTTP(S) pull-request or
// merge-request URL, and returns its canonical root URL for deduplication across todos.
func NormalizePRURL(raw string) (string, bool) {
	clean := trimURLPunctuation(trimLeadingURLWrappers(raw))
	if clean == "" {
		return "", false
	}
	u, err := url.Parse(clean)
	if err != nil || u.User != nil {
		return "", false
	}
	origin, ok := canonicalPROrigin(u)
	if !ok {
		return "", false
	}
	rawEscaped := cmp.Or(u.RawPath, u.EscapedPath())
	if !utf8.ValidString(u.Path) || containsEncodedSlash(rawEscaped) {
		return "", false
	}
	u.RawQuery, u.ForceQuery = "", false
	u.Fragment, u.RawFragment = "", ""
	u.Path = strings.TrimRight(u.Path, "/")
	if u.RawPath != "" {
		u.RawPath = strings.TrimRight(u.RawPath, "/")
	}
	parts, ok := validatedPRPathSegments(u.Path)
	if !ok {
		return "", false
	}
	if strings.EqualFold(u.Hostname(), "api.github.com") {
		if origin == "https://api.github.com" && len(parts) >= 5 && strings.EqualFold(parts[0], "repos") &&
			strings.EqualFold(parts[3], "pulls") && isPositiveIntSegment(parts[4]) && isAllowedPRTail(parts[5:]) {
			return "https://github.com/" + strings.ToLower(parts[1]+"/"+parts[2]) + "/pull/" + parts[4], true
		}
		return "", false
	}
	for i := len(parts) - 1; i >= 3; i-- {
		if !isPositiveIntSegment(parts[i]) {
			continue
		}
		if !isAllowedPRTail(parts[i+1:]) {
			continue
		}
		seg := strings.ToLower(parts[i-1])
		switch seg {
		case "pull", "pulls", "pull-requests":
			// Require at least <owner>/<repo>/pull/<n>.
			if i >= 3 && parts[i-2] != "-" {
				repoPath := strings.ToLower(strings.Join(parts[:i-1], "/"))
				return origin + "/" + repoPath + "/" + seg + "/" + parts[i], true
			}
		case "merge_requests":
			// Support both <group>/<project>/-/merge_requests/<n> and <group>/<project>/merge_requests/<n>.
			if parts[i-2] == "-" {
				if i >= 4 {
					repoPath := strings.ToLower(strings.Join(parts[:i-2], "/"))
					return origin + "/" + repoPath + "/-/merge_requests/" + parts[i], true
				}
			} else if i >= 3 {
				repoPath := strings.ToLower(strings.Join(parts[:i-1], "/"))
				return origin + "/" + repoPath + "/-/merge_requests/" + parts[i], true
			}
		}
	}
	if _, link, err := repositorywire.ParseTaskLink(u.String()); err == nil && link.Kind == "pull_request" {
		if lu, lerr := url.Parse(cmp.Or(link.CanonicalURL, u.String())); lerr == nil {
			if lOrigin, lok := canonicalPROrigin(lu); lok {
				lPath := strings.ToLower(strings.TrimRight(lu.Path, "/"))
				if lPath != "" {
					return lOrigin + lPath, true
				}
			}
		}
	}
	return "", false
}

func canonicalPROrigin(u *url.URL) (string, bool) {
	if u == nil || u.User != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if (scheme != "http" && scheme != "https") || host == "" {
		return "", false
	}
	if host == "www.github.com" || host == "www.gitlab.com" {
		host = strings.TrimPrefix(host, "www.")
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port == "" && scheme == "http" {
		scheme = "https"
	}
	netHost := host
	if port != "" {
		netHost = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		netHost = "[" + host + "]"
	}
	return scheme + "://" + netHost, true
}

func trimLeadingURLWrappers(raw string) string {
	return strings.TrimLeftFunc(strings.TrimSpace(raw), func(r rune) bool {
		switch r {
		case '<', '(', '[', '{', '`', '\'', '"',
			'\uff08', '\u3010', '\u300a', '\u300c', '\u300e':
			return true
		default:
			return false
		}
	})
}

func trimURLPunctuation(raw string) string {
	return strings.TrimRightFunc(strings.TrimSpace(raw), func(r rune) bool {
		switch r {
		case '.', ',', ';', ':', '!', '?', ')', ']', '}', '>', '\'', '"', '`',
			'\u3002', '\uff0c', '\u3001', '\uff1b', '\uff1a', '\uff01', '\uff1f',
			'\uff09', '\u3011', '\u300b', '\u300d', '\u300f':
			return true
		default:
			return false
		}
	})
}

func containsEncodedSlash(escaped string) bool {
	lower := strings.ToLower(escaped)
	return strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c")
}

func validatedPRPathSegments(p string) ([]string, bool) {
	trimmed := strings.TrimPrefix(p, "/")
	if trimmed == "" {
		return nil, false
	}
	raw := strings.Split(trimmed, "/")
	for _, seg := range raw {
		if seg == "" || seg == "." || seg == ".." ||
			strings.ContainsFunc(seg, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\' }) {
			return nil, false
		}
	}
	return raw, true
}

func isPositiveIntSegment(seg string) bool {
	if seg == "" || seg[0] < '1' || seg[0] > '9' {
		return false
	}
	n, err := strconv.ParseUint(seg, 10, 64)
	return err == nil && n > 0
}

func isAllowedPRTail(tail []string) bool {
	switch len(tail) {
	case 0:
		return true
	case 1:
		return isKnownPRSubpath(tail[0])
	case 2:
		switch strings.ToLower(tail[0]) {
		case "commits":
			return isHexSHA(tail[1])
		case "checks":
			return isPositiveIntSegment(tail[1])
		default:
			return false
		}
	default:
		return false
	}
}

func isHexSHA(seg string) bool {
	if len(seg) < 7 || len(seg) > 64 {
		return false
	}
	for i := range len(seg) {
		c := seg[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func isKnownPRSubpath(seg string) bool {
	switch strings.ToLower(seg) {
	case "diffs", "diff", "commits", "pipelines", "checks", "changes", "files", "overview", "activity", "notes":
		return true
	default:
		return false
	}
}

// FormatCompactTokens formats a positive token count concisely (e.g. 950, 12.5K, 1.2M, 3.4B).
func FormatCompactTokens(n int64) string {
	if n < 0 {
		n = 0
	}
	formatScaled := func(v float64, unit string) string {
		s := strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0")
		return s + unit
	}
	switch {
	case n >= 1_000_000_000:
		return formatScaled(float64(n)/1_000_000_000, "B")
	case n >= 1_000_000:
		return formatScaled(float64(n)/1_000_000, "M")
	case n >= 1_000:
		return formatScaled(float64(n)/1_000, "K")
	default:
		return strconv.FormatInt(n, 10)
	}
}
