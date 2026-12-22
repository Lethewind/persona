package model

// CacheSystemSupported reports whether this hub advertised the system-cache capability.
func (h Hub) CacheSystemSupported() bool { return h.SupportsCacheSystem }

// ModelSupportsCacheSystem follows the common model decorators and asks the underlying transport. Test doubles
// can implement CacheSystemSupported directly; unknown wrappers conservatively report false.
func ModelSupportsCacheSystem(m Model) bool {
	switch x := m.(type) {
	case nil:
		return false
	case Hub:
		return x.SupportsCacheSystem
	case *Hub:
		return x != nil && x.SupportsCacheSystem
	case *Metered:
		return x != nil && ModelSupportsCacheSystem(x.Model)
	case Limited:
		return ModelSupportsCacheSystem(x.Model)
	case *Limited:
		return x != nil && ModelSupportsCacheSystem(x.Model)
	case interface{ CacheSystemSupported() bool }:
		return x.CacheSystemSupported()
	default:
		return false
	}
}

// BatchCache reports whether a step may ask the hub for an explicit cache breakpoint on its fixed system
// prompt. It is deliberately limited to steps that run more than once in a pass and whose static prompt is
// large enough for the provider to cache. A single call, and the short or one-shot steps omitted from the
// allowlist, stays off: a cache write on those calls can cost more than it saves.
//
// multiple describes the current pass: at least two calls, batches, or independently processed units.
// Hub capability negotiation is applied separately when the request reaches the wire.
func BatchCache(step string, multiple bool) bool {
	if !multiple {
		return false
	}
	switch step {
	case "daily", "ledger_map", "cards", "consolidate", "merge",
		"export_rewrite", "export_emptiness", "overview_synth", "overview_contracts",
		"triage", "signals_mine", "signals_dig", "signals_correct",
		"abstract", "review", "weekly", "rule_backfill_meta", "graph_resolve":
		return true
	default:
		return false
	}
}
