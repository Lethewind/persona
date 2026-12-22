package model

import (
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

// The candidate-model parts of model.complete (persona #10398), as the hub sends them. They are declared here rather
// than taken from the SDK copy so that the extension builds the same on an SDK copied before them (a repository that
// has not synced its SDK yet); the JSON on the wire is the hub's. On a newer SDK the embedded structs carry fields of
// the same names one level down, and the ones here, shallower, are the ones encoding/json uses.

// capabilityModelCandidateEffort is the hub capability that advertises candidates with per-model effort. Keep the
// literal here so this package still builds against an SDK copy made before the constant existed.
const capabilityModelCandidateEffort = "model_candidate_effort"

// capabilityModelCacheSystem advertises optional cache_control support on the fixed system block. Keep the
// literal here so this package builds against an SDK copy made before the constant existed.
const capabilityModelCacheSystem = "model_cache_system"

// normalizeEffort canonicalizes a configured effort. Empty, unknown and malformed values become "": an optional
// reasoning hint must never make an otherwise valid model call invalid_params. Configuration parsing rejects bad
// history-lane values before they reach this layer; programmatic callers simply omit an unsupported hint.
func normalizeEffort(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "off", "minimal", "low", "medium", "high", "xhigh", "max":
		return s
	default:
		return ""
	}
}

// SupportsCandidateEffort reports whether the hub advertised model_candidate_effort. Older hubs only accept the
// legacy models list, so callers must not send candidates unless this is true.
func SupportsCandidateEffort(caps []string) bool {
	for _, c := range caps {
		if c == capabilityModelCandidateEffort {
			return true
		}
	}
	return false
}

// SupportsCacheSystem reports whether the hub advertised model_cache_system. Requests must omit the field on
// older hubs, whose model.complete decoder rejects unknown parameters.
func SupportsCacheSystem(caps []string) bool {
	for _, c := range caps {
		if c == capabilityModelCacheSystem {
			return true
		}
	}
	return false
}

// candidate is one entry of model.complete's candidates list. Effort is optional; omitting it keeps the provider or
// connection default for that model alone.
type candidate struct {
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
}

// codeCandidatesFailed: every candidate of two or more failed; the data is candidatesFailed.
const codeCandidatesFailed = "model_candidates_failed"

// chainParams is model.complete's params with the candidates, tried in order. Exactly one of Models and Candidates
// is populated: the wire rejects a request carrying both.
type chainParams struct {
	wire.ModelCompleteParams
	Models      []string    `json:"models,omitempty"`
	Candidates  []candidate `json:"candidates,omitempty"`
	CacheSystem bool        `json:"cache_system,omitempty"`
}

// candidatesFor builds the ordered candidate entries for a call. It returns nil unless at least one model requests
// an explicit valid effort, in which case the caller must use the candidates form for the whole list and leave the
// other entries' effort empty. Duplicate model ids are dropped and the protocol's eight-entry cap is enforced here
// because repeated ids are invalid in the candidates form.
func candidatesFor(models []string, r Request) []candidate {
	defaultEffort := normalizeEffort(r.Effort)
	out := make([]candidate, 0, min(len(models), 8))
	seen := make(map[string]struct{}, len(models))
	anyEffort := false
	for _, m := range models {
		if m == "" {
			continue
		}
		if _, ok := seen[m]; ok {
			continue
		}
		seen[m] = struct{}{}
		if len(out) == 8 {
			break
		}
		effort := defaultEffort
		if e, overridden := r.Efforts[m]; overridden {
			// A present override may be empty: that deliberately leaves this candidate at the provider default
			// even when the request's global Effort is set.
			effort = normalizeEffort(e)
		}
		if effort != "" {
			anyEffort = true
		}
		out = append(out, candidate{Model: m, Effort: effort})
	}
	if !anyEffort {
		return nil
	}
	return out
}

// chainResult is model.complete's result with the candidate that answered and the ones that failed before it.
type chainResult struct {
	wire.ModelCompleteResult
	Candidate string    `json:"candidate,omitempty"`
	Attempts  []attempt `json:"attempts,omitempty"`
}

// attempt is a candidate that failed.
type attempt struct {
	Model   string          `json:"model"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Until   string          `json:"until,omitempty"`
	Seconds float64         `json:"seconds"`
	Usage   wire.ModelUsage `json:"usage"`
}

// candidatesFailed is the data of model_candidates_failed.
type candidatesFailed struct {
	Attempts []attempt       `json:"attempts"`
	Usage    wire.ModelUsage `json:"usage"`
}

// notOffered is the data of model_unavailable for a candidate no provider offers.
type notOffered struct {
	Model string `json:"model"`
}
