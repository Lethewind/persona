package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

func TestV07DomainDeterministicInferenceAndInvalidEnumRejection(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"

	// 1. Missing domain in an assistant conversation defaults deterministically to work and counts obs_domain_inferred.
	uWork, dWork := d8unit("chats/persona-v07-a", "assistant",
		"10:00 Me: Always water the tomato beds before the afternoon sun.",
		"10:01 Assistant: Understood, the tomato beds get watered first.",
	)
	uWork.Who = map[int]string{1: entry.WhoSelf}
	uWork.Lines[0].Speaker = norm.Me
	uWork.Lines[1].Speaker = voice.AI

	missingWork := schema.Observation{
		Facet:      string(entry.Interaction),
		Text:       "Water the tomato beds before the afternoon sun",
		Situation:  "When tending the vegetable garden",
		Choice:     "Water the tomato beds before the afternoon sun",
		Domain:     "", // intentionally omitted by model
		Confidence: "high",
		Impact:     schema.ObsImpact{Moment: "every_turn", Action: "plan tomato watering before the afternoon heat"},
		Evidence:   []schema.Evidence{{N: 1, Quote: "Always water the tomato beds before the afternoon sun."}},
	}
	invalidEnum := schema.Observation{
		Facet:      string(entry.Interaction),
		Text:       "Never water the tomatoes at midday",
		Situation:  "When tending tomatoes",
		Choice:     "Avoid midday watering",
		Domain:     "bogus_domain", // invalid enum must still be rejected as SCHEMA
		Confidence: "high",
		Impact:     schema.ObsImpact{Moment: "every_turn", Action: "avoid watering at midday"},
		Evidence:   []schema.Evidence{{N: 1, Quote: "Always water the tomato beds before the afternoon sun."}},
	}

	run := d8ingest(t, c, uWork, dWork, schema.DailyOutput{
		Observations: []schema.Observation{missingWork, invalidEnum},
	}, nil)

	if run.Counts["obs_domain_inferred"] != 1 {
		t.Fatalf("obs_domain_inferred = %d, want 1 (counts=%+v)", run.Counts["obs_domain_inferred"], run.Counts)
	}
	if run.Counts["obs_rejected:"+verify.Schema] != 1 {
		t.Fatalf("obs_rejected:SCHEMA = %d, want 1 (invalid enum only; counts=%+v)", run.Counts["obs_rejected:"+verify.Schema], run.Counts)
	}
	if got := obsRejected(c, invalidEnum.Text); got != verify.Schema {
		t.Fatalf("invalid enum rejection = %q, want %q", got, verify.Schema)
	}
	kept := entryWith(c, missingWork.Text)
	if kept == nil {
		t.Fatalf("missing-domain observation was dropped; rejections=%+v", c.St.S.Rejections)
	}
	if kept.Domain != entry.Work {
		t.Fatalf("inferred domain = %q, want %q", kept.Domain, entry.Work)
	}

	// 2. Missing domain in a personal/health space on persona facet infers life.
	uLife, dLife := d8unit("chats/chat-v07-life", "dm",
		"11:00 Me: Pruning the orchard every weekend keeps my apple trees in shape.",
	)
	uLife.Meta.Space = "health"
	uLife.Who = map[int]string{1: entry.WhoSelf}
	uLife.Lines[0].Speaker = norm.Me

	missingLife := schema.Observation{
		Facet:      string(entry.Persona),
		Type:       "interests",
		Text:       "The user prunes the orchard apple trees every weekend",
		Domain:     "", // omitted -> inferred as life
		Confidence: "high",
		Impact:     schema.ObsImpact{Moment: "every_turn", Action: "keep the weekend orchard pruning in mind when planning"},
		Evidence:   []schema.Evidence{{N: 1, Quote: "Pruning the orchard every weekend keeps my apple trees in shape."}},
	}
	runLife := d8ingest(t, c, uLife, dLife, schema.DailyOutput{
		Observations: []schema.Observation{missingLife},
	}, nil)
	if runLife.Counts["obs_domain_inferred"] != 1 {
		t.Fatalf("life obs_domain_inferred = %d, want 1", runLife.Counts["obs_domain_inferred"])
	}
	keptLife := entryWith(c, missingLife.Text)
	if keptLife == nil || keptLife.Domain != entry.Life {
		t.Fatalf("expected life entry with inferred domain=life, got %+v (rejections=%+v)", keptLife, c.St.S.Rejections)
	}
}

func TestV07SinglePrimaryDomainNoWorkLifeSplit(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"

	u, d := d8unit("chats/persona-v07-split", "assistant",
		"12:00 Me: Never merge a pull request before running remote verification.",
		"12:01 Assistant: Got it, I will run remote verification before merging.",
	)
	u.Who = map[int]string{1: entry.WhoSelf}
	u.Lines[0].Speaker = norm.Me
	u.Lines[1].Speaker = voice.AI

	const quote = "Never merge a pull request before running remote verification."
	workTwin := schema.Observation{
		Facet:      string(entry.Interaction),
		Type:       "correction",
		Text:       "Never merge a pull request before remote verification passes",
		Situation:  "When merging a pull request",
		Choice:     "Wait for remote verification before merging",
		Rejected:   "Merging without verification",
		Domain:     entry.Work,
		Confidence: "high",
		Impact:     schema.ObsImpact{Moment: "every_turn", Action: "run remote verification before merging a PR"},
		Evidence:   []schema.Evidence{{N: 1, Quote: quote}},
	}
	lifeTwin := schema.Observation{
		Facet:      string(entry.Interaction),
		Type:       "correction",
		Text:       "Do not merge pull requests without running remote verification first",
		Situation:  "When merging a pull request",
		Choice:     "Wait for remote verification before merging",
		Rejected:   "Merging without verification",
		Domain:     entry.Life,
		Confidence: "high",
		Impact:     schema.ObsImpact{Moment: "every_turn", Action: "verify remotely before merging PRs"},
		Evidence:   []schema.Evidence{{N: 1, Quote: quote}},
	}

	run := d8ingest(t, c, u, d, schema.DailyOutput{
		Observations: []schema.Observation{workTwin, lifeTwin},
	}, nil)

	if run.Counts["obs_kept"] != 1 {
		t.Fatalf("obs_kept = %d, want 1 (work+life twin on same quote must collapse; counts=%+v)", run.Counts["obs_kept"], run.Counts)
	}
	if run.Counts["obs_domain_deduped"] != 1 {
		t.Fatalf("obs_domain_deduped = %d, want 1", run.Counts["obs_domain_deduped"])
	}

	domains := map[string]int{}
	for _, e := range c.St.S.Entries {
		if e != nil && e.Live() {
			domains[e.Domain]++
		}
	}
	if len(domains) != 1 || domains[entry.Work] != 1 {
		t.Fatalf("expected single work entry for quote event, got domains=%+v", domains)
	}

	// A subsequent direct Observe call citing the exact same (day, ref, norm.Q(quote)) with Domain=life
	// must unify to the existing primary domain (work) rather than creating a life copy.
	second := &entry.Entry{
		Facet:  entry.Persona,
		Grain:  entry.Action,
		Type:   "values",
		Text:   "The user keeps a pruning log for the orchard before harvest",
		Domain: entry.Life,
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: u.Ref, Day: u.Day, N: 1,
			Who: entry.WhoSelf, Role: "user", Quote: quote,
		}},
	}
	id2 := c.Observe(second, "run-2")
	if id2 == "" {
		t.Fatal("expected second Observe to succeed")
	}
	if got := c.St.S.Entries[id2].Domain; got != entry.Work {
		t.Fatalf("second entry on same (day,ref,quote) got domain=%q, want single primary domain %q", got, entry.Work)
	}
}

func TestHubSpaceDomainPrecedenceAndOlderHubFallback(t *testing.T) {
	obs := schema.Observation{Facet: string(entry.World), Type: "decision", Text: "Keep weekly planning notes structured."}
	cases := []struct {
		name        string
		space       string
		spaceDomain string
		want        string
	}{
		{name: "hub resolved work overrides life-space slug", space: "life-space", spaceDomain: entry.Work, want: entry.Work},
		{name: "hub resolved work overrides exact life slug", space: "life", spaceDomain: entry.Work, want: entry.Work},
		{name: "explicit hub life domain wins on neutral slug", space: "team-ops", spaceDomain: entry.Life, want: entry.Life},
		{name: "builtin health defaults to life", space: "health", spaceDomain: "", want: entry.Life},
		{name: "older hub omitting space_domain keeps legacy life slug fallback", space: "life", spaceDomain: "", want: entry.Life},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := &Unit{Ref: "chats/persona-space-test"}
			u.Meta.Space = tc.space
			u.Meta.SpaceDomain = tc.spaceDomain
			if got := inferObservationDomain(u, entry.World, entry.SessionDirectHuman, obs); got != tc.want {
				t.Fatalf("inferObservationDomain(space=%q, space_domain=%q) = %q, want %q", tc.space, tc.spaceDomain, got, tc.want)
			}
		})
	}
}
