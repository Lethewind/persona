package admissionline

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// PlacementHitView is one normalized rule hit recorded for a candidate machine during automatic placement. Its fields
// are private (the domain rules' app-exported-record); NewPlacementHitView builds one.
type PlacementHitView struct {
	key  string
	args i18n.Args
}

// NewPlacementHitView is the hit with the rule key and its arguments as placement recorded them.
func NewPlacementHitView(key string, args i18n.Args) PlacementHitView {
	return PlacementHitView{key: key, args: args}
}

// PlacementCandidateView holds a machine's display label, ID, and recorded rule hits for formatting. Its fields are
// private; NewPlacementCandidateView builds one.
type PlacementCandidateView struct {
	machine string
	label   string
	hits    []PlacementHitView
}

// NewPlacementCandidateView is the candidate machine's ID, its display label and the rule hits recorded for it.
func NewPlacementCandidateView(machine, label string, hits []PlacementHitView) PlacementCandidateView {
	return PlacementCandidateView{machine: machine, label: label, hits: hits}
}

// PlacementArg reads key from args as a non-empty trimmed string, falling back to fallback.
func PlacementArg(args i18n.Args, key, fallback string) string {
	if args == nil {
		return fallback
	}
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
		return s
	}
	return fallback
}

// PlacementHitText renders one placement hit into localized owner-facing text.
func PlacementHitText(lang i18n.Lang, h PlacementHitView) string {
	if strings.HasPrefix(h.key, "assistant-tasks.") {
		return strings.TrimRightFunc(i18n.T(lang, h.key, h.args), func(r rune) bool {
			return r == '.' || r == '\u3002'
		})
	}
	switch h.key {
	case "offline":
		return i18n.T(lang, "assistant-tasks.placement_hit_offline")
	case "unresponsive":
		return i18n.T(lang, "assistant-tasks.placement_hit_unresponsive")
	case "pending":
		return i18n.T(lang, "assistant-tasks.placement_hit_pending")
	case "machine_blocked_by_scheduler":
		return i18n.T(lang, "assistant-tasks.placement_hit_blocked")
	case "hub_excluded":
		return i18n.T(lang, "assistant-tasks.placement_hit_hub_excluded")
	case "hub_required":
		return i18n.T(lang, "assistant-tasks.placement_hit_hub_required")
	case "not_candidate":
		return i18n.T(lang, "assistant-tasks.placement_hit_not_candidate")
	case "os_mismatch":
		return i18n.T(lang, "assistant-tasks.placement_hit_os_mismatch", i18n.Args{
			"actual":   PlacementArg(h.args, "actual", "unknown"),
			"required": PlacementArg(h.args, "required", "unknown"),
		})
	case "capability_mismatch":
		return i18n.T(lang, "assistant-tasks.placement_hit_capability_mismatch", i18n.Args{
			"capability": PlacementArg(h.args, "capability", "unknown"),
		})
	case DedicatedHitKey:
		return i18n.T(lang, "assistant-tasks.placement_hit_dedicated_machine", i18n.Args{
			"capabilities": PlacementArg(h.args, "capabilities", "unknown"),
		})
	case "assistant_workspace":
		return i18n.T(lang, "assistant-tasks.placement_hit_assistant_workspace")
	case "directory_missing":
		return i18n.T(lang, "assistant-tasks.placement_hit_directory_missing")
	case "directory_unknown":
		return i18n.T(lang, "assistant-tasks.placement_hit_directory_unknown")
	case "scratch_unsupported":
		return i18n.T(lang, "assistant-tasks.placement_hit_scratch_unsupported")
	case "launcher_missing":
		return i18n.T(lang, "assistant-tasks.placement_hit_launcher_missing", i18n.Args{
			"launcher": PlacementArg(h.args, "launcher", "unknown"),
		})
	case "launcher_unhealthy":
		return i18n.T(lang, "assistant-tasks.placement_hit_launcher_unhealthy", i18n.Args{
			"launcher": PlacementArg(h.args, "launcher", "unknown"),
			"kind":     PlacementArg(h.args, "kind", "unhealthy"),
		})
	case "no_resources":
		return i18n.T(lang, "assistant-tasks.placement_hit_no_resources")
	case "manifest_unavailable":
		return i18n.T(lang, "assistant-tasks.placement_hit_manifest_unavailable")
	case "cli_missing":
		return i18n.T(lang, "assistant-tasks.placement_hit_cli_missing", i18n.Args{
			"required": PlacementArg(h.args, "required", "unknown"),
		})
	case "cli_version_mismatch":
		return i18n.T(lang, "assistant-tasks.placement_hit_cli_version_mismatch", i18n.Args{
			"required": PlacementArg(h.args, "required", "unknown"),
			"actual":   PlacementArg(h.args, "actual", "unknown"),
		})
	case "repo_missing":
		return i18n.T(lang, "assistant-tasks.placement_hit_repo_missing", i18n.Args{
			"required": PlacementArg(h.args, "required", "unknown"),
		})
	case "egress_mismatch":
		return i18n.T(lang, "assistant-tasks.placement_hit_egress_mismatch", i18n.Args{
			"required": PlacementArg(h.args, "required", "unknown"),
			"actual":   PlacementArg(h.args, "actual", "unspecified"),
		})
	case "skill_fingerprint_mismatch":
		return i18n.T(lang, "assistant-tasks.placement_hit_skill_fingerprint_mismatch", i18n.Args{
			"required": PlacementArg(h.args, "required", "unknown"),
			"actual":   PlacementArg(h.args, "actual", "none"),
		})
	default:
		return h.key
	}
}

// FormatPlacementNoMatch renders a localized no-match summary across candidate machines, placing online refusals before offline ones.
func FormatPlacementNoMatch(lang i18n.Lang, candidates []PlacementCandidateView) string {
	if len(candidates) == 0 {
		return i18n.T(lang, "assistant-tasks.placement_no_match")
	}
	var onlineParts, offlineParts []string
	for _, c := range candidates {
		if len(c.hits) == 0 {
			continue
		}
		hits := make([]string, 0, len(c.hits))
		onlyOffline := true
		for _, h := range c.hits {
			if h.key != "offline" {
				onlyOffline = false
			}
			hits = append(hits, PlacementHitText(lang, h))
		}
		entry := fmt.Sprintf("%s: %s", c.label, strings.Join(hits, ", "))
		if onlyOffline {
			offlineParts = append(offlineParts, entry)
		} else {
			onlineParts = append(onlineParts, entry)
		}
	}
	parts := append(onlineParts, offlineParts...)
	if len(parts) == 0 {
		return i18n.T(lang, "assistant-tasks.placement_no_match")
	}
	return strings.Join(parts, "; ")
}

// FormatPlacementDiagnosticLog renders a compact deterministic diagnostic line for placement candidates.
func FormatPlacementDiagnosticLog(candidates []PlacementCandidateView) string {
	if len(candidates) == 0 {
		return "no_candidates"
	}
	parts := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if len(c.hits) == 0 {
			continue
		}
		hits := make([]string, 0, len(c.hits))
		for _, h := range c.hits {
			if len(h.args) == 0 {
				hits = append(hits, h.key)
				continue
			}
			keys := make([]string, 0, len(h.args))
			for k := range h.args {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			kvs := make([]string, 0, len(keys))
			for _, k := range keys {
				kvs = append(kvs, fmt.Sprintf("%s=%v", k, h.args[k]))
			}
			hits = append(hits, fmt.Sprintf("%s(%s)", h.key, strings.Join(kvs, ",")))
		}
		parts = append(parts, fmt.Sprintf("%s[%s]", c.machine, strings.Join(hits, ",")))
	}
	if len(parts) == 0 {
		return "no_hits"
	}
	return strings.Join(parts, " ")
}
