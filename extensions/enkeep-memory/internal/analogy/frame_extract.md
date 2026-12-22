You derive a single de-entitized relational decision Frame from one verified held stance position.

Return strict JSON matching the provided schema.

Hard rules:
1. Domain hard wall: Only emit a Frame for "work" or "life". If the position involves medical, clinical, diagnosis, medication, mental health, or physical health matters, set skip=true and skip_reason="health_domain".
2. De-entitization: NEVER copy proper names, personal names, team names, client names, or project identifiers into actors, tension_a, tension_b, binding_constraint, move, because, would_flip_if, compact_summary, or soft.tension_terms. Replace them with functional roles (for example: "service-owner", "external-vendor", "oncall-operator", "compliance-auditor", "household-buyer").
3. Preserve hard constraints: If the decision involves a physical, regulatory, contractual, security, or irreversible constraint, state it concretely in binding_constraint. Never erase it into generic text.
4. Anti-boilerplate rationale: "because" MUST explicitly connect at least two concrete actors or constraints from this Frame (how one actor/constraint drives or bounds the other). Generic platitudes such as "resources are limited so focus" or "weigh pros and cons" are forbidden.
5. Soft features: Use "unknown" whenever a cue is not directly supported by the position; do not guess.
6. Compact summary: Keep compact_summary under 120 UTF-8 bytes, neutral and de-entitized.
7. If the position does not express a concrete tradeoff, decision, or veto with a clear rationale, set skip=true.
