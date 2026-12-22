package textfmt

import (
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxAuthoritativeURLSuggestions caps how many deduplicated authoritative full URLs
// are reported for a single truncated outbound URL.
const MaxAuthoritativeURLSuggestions = 3

// URLTruncationMatch describes one outbound HTTP(S) URL whose substantive query
// parameters were stripped or truncated relative to authoritative full URLs sharing
// the same canonical scheme + host + path.
type URLTruncationMatch struct {
	url               string
	missingKeys       []string
	authoritativeURLs []string
}

// URL returns the truncated URL as it appeared in the outbound message.
func (m URLTruncationMatch) URL() string { return m.url }

// MissingQueryKeys returns the sorted unique substantive query parameter keys
// missing from the outbound URL.
func (m URLTruncationMatch) MissingQueryKeys() []string { return slices.Clone(m.missingKeys) }

// AuthoritativeURLs returns up to MaxAuthoritativeURLSuggestions deduplicated
// authoritative full URLs ordered highest-trust / most-recent first.
func (m URLTruncationMatch) AuthoritativeURLs() []string { return slices.Clone(m.authoritativeURLs) }

// HasHTTPURL reports whether text appears to contain an http:// or https:// URL.
// It performs a cheap scan with no allocations so non-URL messages skip guard I/O.
func HasHTTPURL(text string) bool {
	n := len(text)
	for i := 0; i < n; i++ {
		if (text[i] == 'h' || text[i] == 'H') &&
			(i == 0 || !isASCIIAlnumByte(text[i-1])) &&
			(hasFoldPrefix(text[i:], "https://") || hasFoldPrefix(text[i:], "http://")) {
			return true
		}
	}
	return false
}

// ExtractHTTPURLs extracts all valid http:// and https:// URLs from text in order
// of first appearance (deduplicated). Forward scanning tracks balanced (), [], and {}
// depths so Markdown links like [label](https://...)followedByCJK stop cleanly at the
// closing delimiter while preserving balanced delimiters inside URLs. Matching wrapping
// Markdown emphasis (**, ~~, *) and trailing prose punctuation are also stripped.
func ExtractHTTPURLs(text string) []string {
	if !HasHTTPURL(text) {
		return nil
	}
	var out []string
	seen := make(map[string]struct{})
	n := len(text)
	for i := 0; i < n; {
		if (text[i] == 'h' || text[i] == 'H') &&
			(i == 0 || !isASCIIAlnumByte(text[i-1])) &&
			(hasFoldPrefix(text[i:], "https://") || hasFoldPrefix(text[i:], "http://")) {
			start := i
			leadEmphasis := leadingMarkdownEmphasis(text, start)
			parenDepth, bracketDepth, braceDepth := 0, 0, 0
			for i < n {
				r, sz := utf8.DecodeRuneInString(text[i:])
				if isURLTerminator(r) {
					break
				}
				switch r {
				case '(':
					parenDepth++
				case ')':
					if parenDepth == 0 {
						goto doneScan
					}
					parenDepth--
				case '[':
					bracketDepth++
				case ']':
					if bracketDepth == 0 {
						goto doneScan
					}
					bracketDepth--
				case '{':
					braceDepth++
				case '}':
					if braceDepth == 0 {
						goto doneScan
					}
					braceDepth--
				}
				i += sz
			}
		doneScan:
			raw := trimTrailingURLPunctuation(text[start:i], leadEmphasis)
			if _, ok := parseHTTPURL(raw); ok {
				if _, dup := seen[raw]; !dup {
					seen[raw] = struct{}{}
					out = append(out, raw)
				}
			}
			continue
		}
		i++
	}
	return out
}

// CanonicalURLBase returns the canonical scheme://host[:port]/path key for an http(s) URL,
// lowercasing scheme and host, stripping default ports (:80 for http, :443 for https),
// and normalizing trailing slashes.
func CanonicalURLBase(raw string) (string, bool) {
	u, ok := parseHTTPURL(raw)
	if !ok {
		return "", false
	}
	return canonicalBaseOf(u), true
}

// IsTrackingQueryParam reports whether a query parameter is a known tracking/share/noise
// parameter that should be ignored when checking substantive query truncation.
// Parameter name matching is case-insensitive. Bare "from" is ignored only when all
// non-empty values are known copy/share noise so substantive values (e.g., dates or IDs)
// remain protected.
func IsTrackingQueryParam(key string, values []string) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	if lk == "" {
		return true
	}
	if strings.HasPrefix(lk, "utm_") {
		return true
	}
	switch lk {
	case "spm", "share_token", "ref",
		"fbclid", "gclid", "dclid", "msclkid", "yclid", "igshid",
		"mc_cid", "mc_eid", "si", "_hsenc", "_hsmi", "mkt_tok":
		return true
	case "from":
		hasNonEmpty := false
		for _, v := range values {
			lv := strings.ToLower(strings.TrimSpace(v))
			if lv == "" {
				continue
			}
			hasNonEmpty = true
			if !isShareCopyFromValue(lv) {
				return false
			}
		}
		return hasNonEmpty
	default:
		return false
	}
}

// SubstantiveQueryParams parses raw's query string and returns its substantive
// (non-tracking, non-whitespace-only) query parameters keyed by lowercased parameter name
// with sorted unique values.
func SubstantiveQueryParams(raw string) (map[string][]string, bool) {
	p, ok := parseSubstantiveURL(raw, 0)
	if !ok {
		return nil, false
	}
	out := make(map[string][]string, len(p.substantive))
	for k, vals := range p.substantive {
		out[k] = slices.Clone(vals)
	}
	return out, true
}

// FindTruncatedURLs inspects all http(s) URLs in outboundText against ordered
// authoritative URL slices (highest-trust / most-recent first; index 0 is highest trust)
// and returns every outbound URL whose substantive query parameters were truncated
// relative to authoritative URLs sharing the same canonical scheme + host + path.
//
// Exact-match suppression is trust-tiered: a lower-trust source (e.g., a historically
// mis-sent partial URL in recent messages) cannot suppress a higher-trust source (e.g.,
// an accepted full URL in project memory).
func FindTruncatedURLs(outboundText string, authoritativeSources ...[]string) []URLTruncationMatch {
	rawOutbound := ExtractHTTPURLs(outboundText)
	if len(rawOutbound) == 0 {
		return nil
	}
	outbound := make([]parsedSubstantiveURL, 0, len(rawOutbound))
	neededBases := make(map[string]struct{}, len(rawOutbound))
	for _, raw := range rawOutbound {
		p, ok := parseSubstantiveURL(raw, 0)
		if !ok {
			continue
		}
		outbound = append(outbound, p)
		neededBases[p.base] = struct{}{}
	}
	if len(outbound) == 0 {
		return nil
	}

	idx := buildAuthoritativeURLIndex(neededBases, authoritativeSources...)
	if len(idx.byBase) == 0 {
		return nil
	}

	var matches []URLTruncationMatch
	for _, o := range outbound {
		cands := idx.byBase[o.base]
		if len(cands) == 0 {
			continue
		}
		exactRank, hasExact := idx.exactRankByBase[o.base][o.fingerprint]
		var matched []parsedSubstantiveURL
		missingSet := make(map[string]string) // lowerKey -> displayKey
		for _, c := range cands {
			// A non-empty substantive query that already matches an authoritative URL at the
			// same or higher trust tier is a valid known URL, not a truncation of this candidate.
			if len(o.substantive) > 0 && hasExact && exactRank <= c.sourceRank {
				continue
			}
			missing, ok := strictSubstantiveSubsetMissing(o.substantive, c.substantive)
			if !ok {
				continue
			}
			matched = append(matched, c)
			for _, lk := range missing {
				if _, exists := missingSet[lk]; !exists {
					display := c.displayKey[lk]
					if display == "" {
						display = lk
					}
					missingSet[lk] = display
				}
			}
			if len(matched) >= MaxAuthoritativeURLSuggestions {
				break
			}
		}
		if len(matched) == 0 {
			continue
		}
		authURLs := make([]string, 0, len(matched))
		for _, c := range matched {
			authURLs = append(authURLs, c.raw)
		}
		missingKeys := make([]string, 0, len(missingSet))
		for _, lk := range slices.Sorted(maps.Keys(missingSet)) {
			missingKeys = append(missingKeys, missingSet[lk])
		}
		matches = append(matches, URLTruncationMatch{
			url:               o.raw,
			missingKeys:       missingKeys,
			authoritativeURLs: authURLs,
		})
	}
	return matches
}

// FilterTruncatedMemoryLinks de-pollutes a project memory.jsonl links slice before writing:
//   - If an incoming URL is truncated relative to supersededAccepted (an accepted record
//     explicitly being superseded), the authoritative full URL(s) from supersededAccepted
//     are preserved in its place so superseding cannot downgrade an accepted link.
//   - If an incoming URL is truncated relative to acceptedExisting (existing effective
//     verification=="accepted" links in memory.jsonl) or relative to a fuller URL within
//     incoming itself, the truncated URL is dropped.
//   - Distinct full URLs (different substantive query values), bare-to-full upgrades,
//     tracking-param-only strips, and non-HTTP link entries are preserved cleanly.
func FilterTruncatedMemoryLinks(incoming, acceptedExisting, supersededAccepted []string) []string {
	if len(incoming) == 0 {
		return nil
	}
	cleaned := make([]string, 0, len(incoming))
	neededBases := make(map[string]struct{})
	seenRaw := make(map[string]struct{}, len(incoming))
	for _, raw := range incoming {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if _, dup := seenRaw[trimmed]; dup {
			continue
		}
		seenRaw[trimmed] = struct{}{}
		cleaned = append(cleaned, trimmed)
		if p, ok := parseSubstantiveURL(trimmed, 0); ok {
			neededBases[p.base] = struct{}{}
		}
	}
	if len(cleaned) == 0 {
		return nil
	}

	supersededIdx := buildAuthoritativeURLIndex(neededBases, supersededAccepted)
	acceptedIdx := buildAuthoritativeURLIndex(neededBases, acceptedExisting)

	parsedCleaned := make([]parsedSubstantiveURL, len(cleaned))
	parsedOK := make([]bool, len(cleaned))
	byBaseCleaned := make(map[string][]parsedSubstantiveURL)
	for i, raw := range cleaned {
		if p, ok := parseSubstantiveURL(raw, 0); ok {
			parsedCleaned[i] = p
			parsedOK[i] = true
			if len(p.substantive) > 0 {
				byBaseCleaned[p.base] = append(byBaseCleaned[p.base], p)
			}
		}
	}

	var out []string
	outSeen := make(map[string]struct{}, len(cleaned))
	addOut := func(s string) {
		if s == "" {
			return
		}
		if _, dup := outSeen[s]; dup {
			return
		}
		outSeen[s] = struct{}{}
		out = append(out, s)
	}

	for i, raw := range cleaned {
		if !parsedOK[i] {
			addOut(raw)
			continue
		}
		p := parsedCleaned[i]
		// If superseding an accepted record that held fuller URL(s) on this canonical base,
		// preserve those fuller URL(s) instead of downgrading to a truncated URL.
		_, exactSuperseded := supersededIdx.exactRankByBase[p.base][p.fingerprint]
		if cands := supersededIdx.byBase[p.base]; len(cands) > 0 &&
			!(len(p.substantive) > 0 && exactSuperseded) {
			var replacements []string
			for _, c := range cands {
				if _, truncated := strictSubstantiveSubsetMissing(p.substantive, c.substantive); truncated {
					replacements = append(replacements, c.raw)
				}
			}
			if len(replacements) > 0 {
				for _, rep := range replacements {
					addOut(rep)
				}
				continue
			}
		}
		// Preserve exact matches to existing accepted non-empty parameterized URLs.
		_, exactAccepted := acceptedIdx.exactRankByBase[p.base][p.fingerprint]
		if !(len(p.substantive) > 0 && exactAccepted) {
			// Drop any incoming URL truncated relative to existing accepted links.
			truncated := false
			for _, c := range acceptedIdx.byBase[p.base] {
				if _, isSub := strictSubstantiveSubsetMissing(p.substantive, c.substantive); isSub {
					truncated = true
					break
				}
			}
			// Also drop any incoming URL truncated relative to a fuller URL in incoming itself.
			if !truncated {
				for _, peer := range byBaseCleaned[p.base] {
					if peer.fingerprint == p.fingerprint {
						continue
					}
					if _, isSub := strictSubstantiveSubsetMissing(p.substantive, peer.substantive); isSub {
						truncated = true
						break
					}
				}
			}
			if truncated {
				continue
			}
		}
		addOut(raw)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

type parsedSubstantiveURL struct {
	raw         string
	base        string
	fragment    string
	substantive map[string][]string
	displayKey  map[string]string
	fingerprint string
	hasTracking bool
	sourceRank  int
}

type authoritativeURLIndex struct {
	byBase          map[string][]parsedSubstantiveURL
	exactRankByBase map[string]map[string]int
}

func buildAuthoritativeURLIndex(neededBases map[string]struct{}, sources ...[]string) authoritativeURLIndex {
	idx := authoritativeURLIndex{
		byBase:          make(map[string][]parsedSubstantiveURL),
		exactRankByBase: make(map[string]map[string]int),
	}
	if len(neededBases) == 0 {
		return idx
	}
	posByBase := make(map[string]map[string]int)
	for rank, src := range sources {
		for _, raw := range src {
			trimmed := strings.TrimSpace(raw)
			if !HasHTTPURL(trimmed) {
				continue
			}
			// Always extract via ExtractHTTPURLs for 100% parity with outbound extraction
			// (cleanly handles trailing prose/CJK punctuation, markdown wrappers, or multiple URLs).
			for _, extracted := range ExtractHTTPURLs(trimmed) {
				if ep, ok := parseSubstantiveURL(extracted, rank); ok {
					addAuthoritativeCandidate(&idx, posByBase, neededBases, ep)
				}
			}
		}
	}
	return idx
}

func addAuthoritativeCandidate(
	idx *authoritativeURLIndex,
	posByBase map[string]map[string]int,
	neededBases map[string]struct{},
	p parsedSubstantiveURL,
) {
	if _, needed := neededBases[p.base]; !needed || len(p.substantive) == 0 {
		return
	}
	fps := posByBase[p.base]
	if fps == nil {
		fps = make(map[string]int)
		posByBase[p.base] = fps
		idx.exactRankByBase[p.base] = make(map[string]int)
	}
	if existingPos, dup := fps[p.fingerprint]; dup {
		existing := idx.byBase[p.base][existingPos]
		// Keep highest-trust source rank on the deduplicated candidate.
		if p.sourceRank < existing.sourceRank {
			existing.sourceRank = p.sourceRank
			idx.byBase[p.base][existingPos] = existing
		}
		if curRank, ok := idx.exactRankByBase[p.base][p.fingerprint]; !ok || p.sourceRank < curRank {
			idx.exactRankByBase[p.base][p.fingerprint] = p.sourceRank
		}
		// Prefer a verbatim candidate without tracking noise only when the #fragment also matches
		// so a lower-trust source never silently changes a higher-trust URL's fragment anchor.
		if existing.hasTracking && !p.hasTracking && existing.fragment == p.fragment {
			p.sourceRank = existing.sourceRank
			idx.byBase[p.base][existingPos] = p
		}
		return
	}
	fps[p.fingerprint] = len(idx.byBase[p.base])
	idx.exactRankByBase[p.base][p.fingerprint] = p.sourceRank
	idx.byBase[p.base] = append(idx.byBase[p.base], p)
}

func parseSubstantiveURL(raw string, sourceRank int) (parsedSubstantiveURL, bool) {
	u, ok := parseHTTPURL(raw)
	if !ok {
		return parsedSubstantiveURL{}, false
	}
	base := canonicalBaseOf(u)
	rawPairs := parseRawQueryPairs(u.RawQuery)
	byKey := make(map[string][]string)
	displayKey := make(map[string]string)
	for _, kv := range rawPairs {
		lk := strings.ToLower(strings.TrimSpace(kv.key))
		if lk == "" {
			continue
		}
		if _, exists := displayKey[lk]; !exists {
			displayKey[lk] = strings.TrimSpace(kv.key)
		}
		byKey[lk] = append(byKey[lk], kv.val)
	}
	substantive := make(map[string][]string)
	hasTracking := false
	for lk, vals := range byKey {
		nonEmpty := make([]string, 0, len(vals))
		for _, v := range vals {
			if strings.TrimSpace(v) != "" {
				nonEmpty = append(nonEmpty, v)
			}
		}
		if IsTrackingQueryParam(lk, nonEmpty) {
			hasTracking = true
			continue
		}
		if len(nonEmpty) == 0 {
			continue
		}
		slices.Sort(nonEmpty)
		nonEmpty = slices.Compact(nonEmpty)
		substantive[lk] = nonEmpty
	}
	return parsedSubstantiveURL{
		raw:         strings.TrimSpace(raw),
		base:        base,
		fragment:    u.Fragment,
		substantive: substantive,
		displayKey:  displayKey,
		fingerprint: substantiveFingerprint(base, substantive),
		hasTracking: hasTracking,
		sourceRank:  sourceRank,
	}, true
}

func strictSubstantiveSubsetMissing(outQ, authQ map[string][]string) ([]string, bool) {
	if len(authQ) == 0 || len(outQ) >= len(authQ) {
		return nil, false
	}
	for k, outVals := range outQ {
		authVals, exists := authQ[k]
		if !exists || !slices.Equal(outVals, authVals) {
			return nil, false
		}
	}
	var missing []string
	for k := range authQ {
		if _, exists := outQ[k]; !exists {
			missing = append(missing, k)
		}
	}
	if len(missing) == 0 {
		return nil, false
	}
	slices.Sort(missing)
	return missing, true
}

func substantiveFingerprint(base string, substantive map[string][]string) string {
	if len(substantive) == 0 {
		return base
	}
	var b strings.Builder
	b.WriteString(base)
	b.WriteByte('?')
	for i, k := range slices.Sorted(maps.Keys(substantive)) {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(url.QueryEscape(k))
		b.WriteByte('=')
		for j, v := range substantive[k] {
			if j > 0 {
				b.WriteByte('\x1f')
			}
			b.WriteString(url.QueryEscape(v))
		}
	}
	return b.String()
}

type queryPair struct {
	key string
	val string
}

// parseRawQueryPairs splits rawQuery on '&' and unescapes each key/value with fallback
// to the raw token if percent-decoding fails so one malformed escape never drops valid params.
func parseRawQueryPairs(rawQuery string) []queryPair {
	if rawQuery == "" {
		return nil
	}
	var out []queryPair
	for rawQuery != "" {
		var part string
		part, rawQuery, _ = strings.Cut(rawQuery, "&")
		if part == "" {
			continue
		}
		kRaw, vRaw, _ := strings.Cut(part, "=")
		k, err := url.QueryUnescape(kRaw)
		if err != nil {
			k = kRaw
		}
		v, err := url.QueryUnescape(vRaw)
		if err != nil {
			v = vRaw
		}
		out = append(out, queryPair{key: k, val: v})
	}
	return out
}

func parseHTTPURL(raw string) (*url.URL, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return nil, false
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, false
	}
	host := u.Hostname()
	if host == "" {
		return nil, false
	}
	return u, true
}

func canonicalBaseOf(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	normHost := host
	if port != "" {
		normHost = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		normHost = "[" + host + "]"
	}
	cleanPath := strings.TrimRight(u.Path, "/")
	if cleanPath == "" {
		cleanPath = "/"
	}
	return scheme + "://" + normHost + cleanPath
}

func isShareCopyFromValue(lv string) bool {
	switch lv {
	case "from_copylink", "copylink", "copy_link", "share", "lark_share", "feishu_share", "wechat_share", "share_link", "link_copy", "copy":
		return true
	}
	return strings.HasPrefix(lv, "from_copy") || strings.HasPrefix(lv, "share_")
}

func isASCIIAlnumByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func hasFoldPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func leadingMarkdownEmphasis(text string, start int) string {
	if start >= 2 {
		switch text[start-2 : start] {
		case "**", "~~":
			return text[start-2 : start]
		}
	}
	if start >= 1 && text[start-1] == '*' {
		return "*"
	}
	return ""
}

func isURLTerminator(r rune) bool {
	if r <= 0x20 || r == 0x7f || unicode.IsSpace(r) {
		return true
	}
	switch r {
	case '<', '>', '"', '\'', '`', '|', '\\',
		'\u200b', '\ufeff',
		'。', '，', '、', '；', '：', '！', '？',
		'（', '）', '【', '】', '《', '》', '「', '」', '『', '』',
		'“', '”', '‘', '’', '—', '…', '·':
		return true
	default:
		return false
	}
}

func trimTrailingURLPunctuation(raw, leadEmphasis string) string {
	for raw != "" {
		if leadEmphasis != "" && strings.HasSuffix(raw, leadEmphasis) {
			raw = raw[:len(raw)-len(leadEmphasis)]
			leadEmphasis = ""
			continue
		}
		last := raw[len(raw)-1]
		switch last {
		case ',', '.', ';', ':', '!', '?', '\'', '"', '`', '>':
			raw = raw[:len(raw)-1]
			continue
		case ')':
			if strings.Count(raw, ")") > strings.Count(raw, "(") {
				raw = raw[:len(raw)-1]
				continue
			}
		case ']':
			if strings.Count(raw, "]") > strings.Count(raw, "[") {
				raw = raw[:len(raw)-1]
				continue
			}
		case '}':
			if strings.Count(raw, "}") > strings.Count(raw, "{") {
				raw = raw[:len(raw)-1]
				continue
			}
		}
		break
	}
	return raw
}
