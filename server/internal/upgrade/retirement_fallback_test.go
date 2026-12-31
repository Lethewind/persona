package upgrade

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetirementFallbackConsumersRealLedger(t *testing.T) {
	raw, err := os.ReadFile("testdata/retirements.json")
	if err != nil {
		t.Fatal(err)
	}
	l, err := decodeRetirements(raw)
	if err != nil {
		t.Fatal(err)
	}
	// The scoped field is additive: the locked inventory count tracks the ledger entries.
	if len(l.Items) != 111 {
		t.Fatalf("items = %d, want 111", len(l.Items))
	}
	// The seven model_led storage-migration targets are permanent: v0.12-v0.15 clients can jump to this release.
	if len(l.Keep) != 48 {
		t.Fatalf("keep targets = %d, want 48", len(l.Keep))
	}
	for _, id := range []string{"assistant.legacy-todos-get", "assistant.legacy-todos-post"} {
		r := l.byID(id)
		if r.ID == "" {
			t.Fatalf("missing %s", id)
		}
		if len(r.FallbackConsumers) != 1 {
			t.Fatalf("%s: want one fallback consumer, got %+v", id, r.FallbackConsumers)
		}
		f := r.FallbackConsumers[0]
		if f.MinSupportedHubProtocol != 1 || f.Match != "route" {
			t.Fatalf("%s: unexpected fallback window %+v", id, f)
		}
		if len(f.Files) == 0 {
			t.Fatalf("%s: fallback must name reviewed files", id)
		}
		// Every reviewed scope must be a real repository file the selector
		// actually reaches; a typo or a deleted call site must not hide behind
		// the exemption.
		for _, file := range f.Files {
			if _, err := os.Stat(filepath.Join("../../..", file)); err != nil {
				t.Errorf("%s: fallback scope %q does not exist: %v", id, file, err)
			}
		}
	}
}

func TestRetirementFallbackConsumersValidation(t *testing.T) {
	withFallback := func(body string) string {
		// Insert at the item-level evidence array (the requires block also has
		// an "evidence" key), identified by its object entries.
		return strings.Replace(retirementFixture, `"evidence": [{"check"`,
			body+`, "evidence": [{"check"`, 1)
	}
	cases := []struct {
		name string
		json string
		want string
	}{
		{
			name: "zero window is rejected",
			json: withFallback(`"fallback_consumers":[{"match":"literal","value":"legacy-flag","min_supported_hub_protocol":0}]`),
			want: "invalid fallback consumer",
		},
		{
			name: "negative window is rejected",
			json: withFallback(`"fallback_consumers":[{"match":"literal","value":"legacy-flag","min_supported_hub_protocol":-1}]`),
			want: "invalid fallback consumer",
		},
		{
			name: "invalid selector is rejected",
			json: withFallback(`"fallback_consumers":[{"match":"bogus","value":"x","min_supported_hub_protocol":1}]`),
			want: "invalid fallback consumer",
		},
		{
			name: "unknown field is rejected",
			json: withFallback(`"fallback_consumers":[{"match":"literal","value":"legacy-flag","min_hub_protocol":1}]`),
			want: "unknown field",
		},
		{
			name: "missing reviewed files is rejected",
			json: withFallback(`"fallback_consumers":[{"match":"route","value":"GET /api/v1/todos","min_supported_hub_protocol":1}]`),
			want: "invalid fallback consumer",
		},
		{
			name: "invalid scope path is rejected",
			json: withFallback(`"fallback_consumers":[{"match":"route","value":"GET /api/v1/todos","min_supported_hub_protocol":1,"files":["../outside.go"]}]`),
			want: "invalid fallback scope file",
		},
		{
			name: "legal window and scope decode",
			json: withFallback(`"fallback_consumers":[{"match":"route","value":"GET /api/v1/todos","min_supported_hub_protocol":1,"files":["apple/Shared/LegacyFallback.swift"]}]`),
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l, err := decodeRetirements([]byte(tc.json))
			if tc.want == "" {
				if err != nil {
					t.Fatalf("legal fallback rejected: %v", err)
				}
				if len(l.Items[0].FallbackConsumers) != 1 {
					t.Fatalf("fallback not decoded: %+v", l.Items[0].FallbackConsumers)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

// A removed server Provider must not be blocked by client literals that are
// declared legacy-Hub fallbacks inside a legal protocol window.
func TestRetirementFallbackProtectsInWindow(t *testing.T) {
	l := exampleLedger(t)
	r := &l.Items[0]
	r.State, r.RemovedIn = "removed", "v1.1.0"
	r.FallbackConsumers = []fallbackConsumer{{
		selector:                selector{Match: "route", Value: "GET /api/v1/todos"},
		MinSupportedHubProtocol: 1,
		Files:                   []string{"apple/Shared/LegacyFallback.swift"},
	}}
	// The Provider file is gone (server deleted the route); only a client
	// fallback literal remains.
	tree := retirementTree{
		"apple/Shared/LegacyFallback.swift": {text: "let response = try await request(\"GET\", \"/api/v1/todos\")\n"},
	}
	policy := releasePolicy{MinClientProtocol: 2, Protocol: 1, RecommendedBridge: "v0.20.0"}
	if err := l.audit(tree, policy, nil); err != nil {
		t.Fatalf("in-window fallback must not block removal: %v", err)
	}
}

// The same literal is still a strict residual when the window is closed or
// when no fallback declaration covers it.
func TestRetirementFallbackWindowClosedBlocks(t *testing.T) {
	clientTree := retirementTree{
		"apple/Shared/LegacyFallback.swift": {text: "let response = try await request(\"GET\", \"/api/v1/todos\")\n"},
	}
	for _, tc := range []struct {
		name   string
		policy releasePolicy
		fb     []fallbackConsumer
	}{
		{
			name:   "declared floor ahead of current protocol",
			policy: releasePolicy{MinClientProtocol: 2, Protocol: 1, RecommendedBridge: "v0.20.0"},
			fb: []fallbackConsumer{{
				selector:                selector{Match: "route", Value: "GET /api/v1/todos"},
				MinSupportedHubProtocol: 2,
				Files:                   []string{"apple/Shared/LegacyFallback.swift"},
			}},
		},
		{
			name:   "no fallback declaration",
			policy: releasePolicy{MinClientProtocol: 2, Protocol: 1, RecommendedBridge: "v0.20.0"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := exampleLedger(t)
			r := &l.Items[0]
			r.State, r.RemovedIn = "removed", "v1.1.0"
			r.FallbackConsumers = tc.fb
			err := l.audit(clientTree, tc.policy, nil)
			if err == nil || !strings.Contains(err.Error(), "removal blocked") {
				t.Fatalf("closed/absent window must block removal, got %v", err)
			}
		})
	}
}

// An undeclared residual consumer is blocked even when another literal is a
// protected fallback. The protection is location-scoped, not a blanket pardon.
func TestRetirementUndeclaredResidualStillBlocked(t *testing.T) {
	l := exampleLedger(t)
	r := &l.Items[0]
	r.State, r.RemovedIn = "removed", "v1.1.0"
	r.FallbackConsumers = []fallbackConsumer{{
		selector:                selector{Match: "route", Value: "GET /api/v1/todos"},
		MinSupportedHubProtocol: 1,
		Files:                   []string{"apple/Shared/LegacyFallback.swift"},
	}}
	// Add a second consumer pattern that no fallback entry covers.
	r.Consumers = append(r.Consumers, selector{Match: "literal", Value: "legacy-residual-token"})
	tree := retirementTree{
		"apple/Shared/LegacyFallback.swift": {text: "let response = try await request(\"GET\", \"/api/v1/todos\")\n"},
		"scripts/legacy-scan.sh":            {text: "echo legacy-residual-token\n"},
	}
	policy := releasePolicy{MinClientProtocol: 2, Protocol: 1, RecommendedBridge: "v0.20.0"}
	err := l.audit(tree, policy, nil)
	if err == nil {
		t.Fatal("undeclared residual consumer must still block")
	}
	if !strings.Contains(err.Error(), "legacy-scan.sh") {
		t.Fatalf("error must name the undeclared residual location, got %v", err)
	}
}

// For a still-deprecated item with complete evidence, an undeclared hit takes
// the dedicated residual-consumer branch; a fully fallback-covered tree passes.
func TestRetirementDeprecatedResidualBranch(t *testing.T) {
	provider := "server/internal/list.go"
	providerSrc := `package example
const list = "GET /api/v1/todos"`
	covered := retirementTree{
		provider:                            {text: providerSrc},
		"apple/Shared/LegacyFallback.swift": {text: "request(\"GET\", \"/api/v1/todos\")\n"},
	}
	policy := releasePolicy{MinClientProtocol: 2, Protocol: 1, RecommendedBridge: "v0.20.0"}

	t.Run("fallback covered passes", func(t *testing.T) {
		l := exampleLedger(t)
		l.Items[0].FallbackConsumers = []fallbackConsumer{{
			selector:                selector{Match: "route", Value: "GET /api/v1/todos"},
			MinSupportedHubProtocol: 1,
			Files:                   []string{"apple/Shared/LegacyFallback.swift"},
		}}
		if err := l.audit(covered, policy, nil); err != nil {
			t.Fatalf("covered fallback must pass: %v", err)
		}
	})
	t.Run("extra undeclared hit blocks", func(t *testing.T) {
		l := exampleLedger(t)
		l.Items[0].FallbackConsumers = []fallbackConsumer{{
			selector:                selector{Match: "route", Value: "GET /api/v1/todos"},
			MinSupportedHubProtocol: 1,
			Files:                   []string{"apple/Shared/LegacyFallback.swift"},
		}}
		tree := covered
		tree["scripts/extra.sh"] = retirementSource{text: "curl legacy-residual-token\n"}
		l.Items[0].Consumers = append(l.Items[0].Consumers, selector{Match: "literal", Value: "legacy-residual-token"})
		err := l.audit(tree, policy, nil)
		if err == nil || !strings.Contains(err.Error(), "residual consumers") {
			t.Fatalf("want residual consumers error, got %v", err)
		}
	})
}

func TestFallbackWindowPredicate(t *testing.T) {
	p := releasePolicy{Protocol: 2}
	for _, tc := range []struct {
		min  int
		want bool
	}{{1, true}, {2, true}, {3, false}, {0, false}, {-1, false}} {
		if got := fallbackWindowActive(tc.min, p); got != tc.want {
			t.Errorf("fallbackWindowActive(%d, Protocol=2)=%v want %v", tc.min, got, tc.want)
		}
	}
}

// A same-route occurrence in a file the fallback declaration does not review is
// an undeclared residual caller and must still block removal, even though the
// selector matches it tree-wide.
func TestRetirementFallbackScopeBlocksUndeclaredFile(t *testing.T) {
	l := exampleLedger(t)
	r := &l.Items[0]
	r.State, r.RemovedIn = "removed", "v1.1.0"
	r.FallbackConsumers = []fallbackConsumer{{
		selector:                selector{Match: "route", Value: "GET /api/v1/todos"},
		MinSupportedHubProtocol: 1,
		Files:                   []string{"apple/Shared/ReviewedFallback.swift"},
	}}
	tree := retirementTree{
		"apple/Shared/ReviewedFallback.swift": {text: "request(\"GET\", \"/api/v1/todos\")\n"},
		"web/src/new-caller.ts":               {text: "fetch(\"/api/v1/todos\")\n"},
	}
	policy := releasePolicy{MinClientProtocol: 2, Protocol: 1, RecommendedBridge: "v0.20.0"}
	err := l.audit(tree, policy, nil)
	if err == nil {
		t.Fatal("same-route call in an undeclared file must block removal")
	}
	if !strings.Contains(err.Error(), "consumers:[web/src/new-caller.ts:1]") {
		t.Fatalf("blocking consumers must name only the undeclared file, got %v", err)
	}
	if !strings.Contains(err.Error(), "fallback:[apple/Shared/ReviewedFallback.swift:1]") {
		t.Fatalf("reviewed file must be recorded as a protected fallback, got %v", err)
	}
}

// A missing declared scope is a ledger error rather than a silent narrowing of
// the exemption.
func TestRetirementFallbackScopeFileMustExist(t *testing.T) {
	l := exampleLedger(t)
	r := &l.Items[0]
	r.State, r.RemovedIn = "removed", "v1.1.0"
	r.FallbackConsumers = []fallbackConsumer{{
		selector:                selector{Match: "route", Value: "GET /api/v1/todos"},
		MinSupportedHubProtocol: 1,
		Files:                   []string{"apple/Shared/Gone.swift"},
	}}
	tree := retirementTree{
		"apple/Shared/Other.swift": {text: "request(\"GET\", \"/api/v1/todos\")\n"},
	}
	policy := releasePolicy{MinClientProtocol: 2, Protocol: 1, RecommendedBridge: "v0.20.0"}
	wantRejection(t, l.audit(tree, policy, nil), "fallback scope file")
}

// A different consumer selector matching the same line is not exempted by the
// route fallback: subtraction keys on location plus selector identity.
func TestRetirementFallbackDoesNotMaskOtherSelectorOnSameLine(t *testing.T) {
	l := exampleLedger(t)
	r := &l.Items[0]
	r.State, r.RemovedIn = "removed", "v1.1.0"
	r.Consumers = append(r.Consumers, selector{Match: "literal", Value: "legacy-residual-token"})
	r.FallbackConsumers = []fallbackConsumer{{
		selector:                selector{Match: "route", Value: "GET /api/v1/todos"},
		MinSupportedHubProtocol: 1,
		Files:                   []string{"apple/Shared/Fallback.swift"},
	}}
	tree := retirementTree{
		"apple/Shared/Fallback.swift": {text: "request(\"GET\", \"/api/v1/todos\"); legacy-residual-token\n"},
	}
	policy := releasePolicy{MinClientProtocol: 2, Protocol: 1, RecommendedBridge: "v0.20.0"}
	err := l.audit(tree, policy, nil)
	if err == nil || !strings.Contains(err.Error(), "Fallback.swift:1") {
		t.Fatalf("the unmatched selector on the same line must block, got %v", err)
	}
}

// Unit-level check of provenance subtraction, including file-level config-key
// hits where two distinct keys share a bare file location.
func TestSubtractFallbackRequiresSameSelectorAndLocation(t *testing.T) {
	consumers := []selectorHit{
		{location: "f.go:10", selector: selector{Match: "route", Value: "GET /api/v1/todos"}},
		{location: "f.go:10", selector: selector{Match: "literal", Value: "token"}},
		{location: "c.go", selector: selector{Match: "config-key", Value: "a.b"}},
		{location: "d.go:2", selector: selector{Match: "route", Value: "GET /api/v1/todos"}},
	}
	protected := []selectorHit{
		{location: "f.go:10", selector: selector{Match: "route", Value: "GET /api/v1/todos"}},
		{location: "c.go", selector: selector{Match: "config-key", Value: "a.other"}},
	}
	got := subtractFallback(consumers, protected)
	want := []string{"c.go", "d.go:2", "f.go:10"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("blocking = %v, want %v", got, want)
	}
	if got := subtractFallback(consumers, nil); len(got) != 3 {
		t.Fatalf("no protection must return unique locations, got %v", got)
	}
}
