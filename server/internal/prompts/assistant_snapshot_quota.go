package prompts

import "time"

// SnapshotQuota is the model allowance line (#34143, docs/assistant/assistant.md "Live snapshots and prefix caching"): each account's
// windows with how much is used and when they reset, so the assistant can pick where work goes. Its numbers are
// coarse on purpose (SnapshotQuotaWindow): the node sends a section again only when its text changes. No Accounts
// says no computer or gateway reported any.
type SnapshotQuota struct {
	Accounts   []SnapshotQuotaAccount   // fullest first, at most a few
	More       int                      // accounts left out for length
	Guardrails []SnapshotQuotaGuardrail // coarse provider protection levels, never percentages
}

// SnapshotQuotaGuardrail is one deduped protection reading. Level is the source's coarse level; observed and
// threshold percentages deliberately stay out of the prompt so small movements do not break the prefix cache.
type SnapshotQuotaGuardrail struct {
	Provider string
	Level    string
	Warning  bool
}

// SnapshotQuotaAccount is one account: its name, where it was read (computers, then gateways, at most two), its
// windows, and whether its numbers are out of date (Stale, with SampledAt in the user's zone) or its source failed
// the last read and kept the earlier numbers (Failed).
type SnapshotQuotaAccount struct {
	Name      string
	Where     []string
	Windows   []SnapshotQuotaWindow
	Stale     bool
	Failed    bool
	SampledAt time.Time
}

// SnapshotQuotaWindow is one window: Label "5h" or "7d", Model for a per-model allowance ("" the plan's), Used the
// percent used (in steps of 10 below 90, whole above; 100 is used up), Resets when it starts over in the user's zone
// (zero: the source did not say), and how long until then: Days from two days on, else Hours, neither under an hour.
type SnapshotQuotaWindow struct {
	Label, Model string
	Used         int
	Resets       time.Time
	Hours, Days  int
}
