package inboxcontext

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ValidReplyPolicyRoute reports whether route is one of the server-recognized reply policy routes.
func ValidReplyPolicyRoute(route string) bool {
	switch route {
	case assistantwire.ReplyRouteOwnerDraft,
		assistantwire.ReplyRouteBot,
		assistantwire.ReplyRouteOwnerOnly,
		assistantwire.ReplyRouteNoReply:
		return true
	default:
		return false
	}
}

// ReplyPolicySourceUnion returns the sorted, deduplicated union of source names across groups.
func ReplyPolicySourceUnion(groups ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, group := range groups {
		for _, source := range group {
			if !seen[source] {
				seen[source] = true
				out = append(out, source)
			}
		}
	}
	sort.Strings(out)
	return out
}

// CompileReplyPolicyFields normalizes an enabled compiled InboxReplyPolicyConfig and derives
// its deterministic revision digest, normalized category map, sorted category names, source
// set, trimmed rules, and effective timeout.
func CompileReplyPolicyFields(
	cfg assistantwire.InboxReplyPolicyConfig,
	defaultCats map[string]string,
	defaultTimeout time.Duration,
) (rev string, cats map[string]string, names []string, sources map[string]bool, rules string, timeout time.Duration) {
	rawCats := cfg.Categories
	if len(rawCats) == 0 {
		rawCats = defaultCats
	}
	cats = make(map[string]string, len(rawCats))
	// Sort raw keys so duplicate case/whitespace collisions resolve deterministically to invalid (fail closed).
	rawKeys := slices.Sorted(maps.Keys(rawCats))
	for _, k := range rawKeys {
		normKey := strings.ToLower(strings.TrimSpace(k))
		if normKey == "" {
			continue
		}
		normVal := strings.ToLower(strings.TrimSpace(rawCats[k]))
		if prev, exists := cats[normKey]; exists && prev != normVal {
			cats[normKey] = "" // ambiguous config fails closed
			continue
		}
		cats[normKey] = normVal
	}
	names = slices.Sorted(maps.Keys(cats))
	sources = map[string]bool{}
	for _, source := range cfg.Sources {
		if source = strings.TrimSpace(source); source != "" {
			sources[source] = true
		}
	}
	sourceNames := slices.Sorted(maps.Keys(sources))
	rules = strings.TrimSpace(cfg.Rules)
	timeout = defaultTimeout
	if cfg.TimeoutSeconds > 0 {
		timeout = time.Duration(cfg.TimeoutSeconds) * time.Second
	}

	h := sha256.New()
	explicitRev := strings.TrimSpace(cfg.Revision)
	fmt.Fprintf(h, "rev=%s\nrules=%s\ntimeout=%d\nindependent_review=%t\n", explicitRev, rules, int(timeout/time.Second), cfg.RequireIndependentReview)
	for _, source := range sourceNames {
		fmt.Fprintf(h, "source=%s\n", source)
	}
	for _, name := range names {
		fmt.Fprintf(h, "%s=%s\n", name, cats[name])
	}
	digest := hex.EncodeToString(h.Sum(nil))
	rev = "sha256:" + digest[:16]
	if explicitRev != "" {
		rev = explicitRev + "@" + digest[:12]
	}
	return rev, cats, names, sources, rules, timeout
}

// StrictReplyPolicyCategory accepts exactly one flat JSON object with no duplicate or unexpected
// keys, returning its trimmed "category" value. Authorization must never depend on first-object
// extraction or last-duplicate-wins unmarshalling.
func StrictReplyPolicyCategory(raw string) (string, error) {
	dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(raw)))
	opening, err := dec.Token()
	if err != nil || opening != json.Delim('{') {
		return "", errors.New("reply policy response is not one JSON object")
	}
	seen := map[string]bool{}
	category := ""
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return "", err
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return "", errors.New("ambiguous duplicate reply policy key")
		}
		if key != "category" {
			return "", errors.New("unexpected reply policy key")
		}
		seen[key] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return "", err
		}
		if key == "category" {
			if err := json.Unmarshal(value, &category); err != nil {
				return "", errors.New("invalid reply policy category")
			}
		}
	}
	if _, err := dec.Token(); err != nil {
		return "", err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return "", errors.New("multiple reply policy JSON values")
	}
	return strings.TrimSpace(category), nil
}

// StrictReplyPolicyClassifierOutput accepts exactly one flat JSON object with no duplicate or
// unexpected keys for the compiled reply-policy classifier. Any model-supplied "route" key causes
// rejection while still parsing the rest of the object so the caller can retain the category.
func StrictReplyPolicyClassifierOutput(raw string) (category, reason string, err error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	opening, err := dec.Token()
	if err != nil || opening != json.Delim('{') {
		return "", "", errors.New("reply policy response is not one JSON object")
	}
	seen := map[string]bool{}
	routeSeen := false
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return "", "", err
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return "", "", errors.New("ambiguous duplicate reply policy key")
		}
		if key != "category" && key != "reason" && key != "route" {
			return "", "", errors.New("unexpected reply policy key")
		}
		seen[key] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return "", "", err
		}
		if key == "route" {
			// Parse the whole object so the failed attempt can retain the server-resolved category, but never accept the
			// model's route or use it as authorization.
			routeSeen = true
			continue
		}
		target := &category
		if key == "reason" {
			target = &reason
		}
		if err := json.Unmarshal(value, target); err != nil {
			return "", "", fmt.Errorf("invalid reply policy %s", key)
		}
	}
	closing, err := dec.Token()
	if err != nil || closing != json.Delim('}') {
		return "", "", errors.New("unterminated reply policy JSON object")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return "", "", errors.New("multiple reply policy JSON values")
	}
	if routeSeen {
		return category, reason, errors.New("unexpected reply policy key")
	}
	return category, reason, nil
}
