package signals

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestSignalsDemoteNonOwnerCorrectionsInsteadOfDropping(t *testing.T) {
	st := &store.State{
		Switches: map[string]entry.SwitchSetting{
			entry.K8AutoEffective: {Value: "on"},
		},
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-disp": {
				ByPersona:    true,
				SessionClass: entry.SessionDispatchedTask,
			},
		},
	}
	var observed []*entry.Entry
	l := &ledger{
		o: &Options{
			Run: "test-run",
			Observe: func(e *entry.Entry, _ string) string {
				cp := *e
				observed = append(observed, &cp)
				return "obs-1"
			},
		},
		st:  st,
		sd:  &side{Issues: map[string]*Issue{}},
		day: "2026-12-12",
	}
	at1 := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	at2 := time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC)

	c1 := l.keep(msg{
		Source:       entry.SrcAgent,
		Ref:          "agents/host-a/ses-disp",
		Session:      "agents/host-a/ses-disp",
		Seq:          1,
		At:           at1,
		Text:         "Always verify the synthetic checksum before uploading",
		Relayed:      true,
		SessionClass: entry.SessionDispatchedTask,
		Authority:    entry.AuthAutomatedDispatch,
	}, verdict{Correction: true, IssueKey: "checksum-check", IssueText: "Verify checksum before upload"}, nil)

	c2 := l.keep(msg{
		Source:       entry.SrcAgent,
		Ref:          "agents/host-a/ses-disp",
		Session:      "agents/host-a/ses-disp-2",
		Seq:          2,
		At:           at2,
		Text:         "Verify the synthetic checksum before every upload",
		SessionClass: entry.SessionDispatchedTask,
	}, verdict{Correction: true, IssueKey: "checksum-check", IssueText: "Verify checksum before upload"}, nil)

	if !c1.Demoted || c1.DemoteReason != "relayed_quote" {
		t.Fatalf("c1 should be demoted as relayed_quote: %+v", c1)
	}
	if !c2.Demoted || c2.DemoteReason != "dispatched_session" {
		t.Fatalf("c2 should be demoted as dispatched_session: %+v", c2)
	}
	if len(st.Corrections) != 2 {
		t.Fatalf("demoted corrections must be retained for audit, got %d", len(st.Corrections))
	}

	made := l.fileIssues()
	if len(made) != 1 || len(observed) != 1 {
		t.Fatalf("demoted issue must be downgraded to observation rather than silently dropped: made=%v observed=%d", made, len(observed))
	}
	e := observed[0]
	if e.Type != "observation" {
		t.Fatalf("demoted issue Type = %q, want observation", e.Type)
	}
	if e.Status == entry.Stable {
		t.Fatalf("demoted issue must not auto-promote under K8")
	}
	for _, ev := range e.Evidence {
		if ev.Authority == entry.AuthDirectSelfCorrection {
			t.Fatalf("demoted evidence must never carry AuthDirectSelfCorrection: %+v", ev)
		}
	}
	if !slices.Contains(e.Flags, "demoted:relayed_quote") {
		t.Fatalf("expected demoted flag on observation entry, got flags=%v", e.Flags)
	}
}

func TestDigToEntryDemotesAutomatedCorrectionToObservation(t *testing.T) {
	st := &store.State{
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-auto": {
				ByPersona:    true,
				SessionClass: entry.SessionDispatchedTask,
			},
		},
	}
	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	s := &session{
		Session:      hubapi.Session{ID: "ses-auto", Machine: "host-a", ByPersona: true},
		Ref:          "agents/host-a/ses-auto",
		Source:       entry.SrcAgent,
		SessionClass: entry.SessionDispatchedTask,
	}
	shown := map[int]hubapi.Item{
		3: {Seq: 3, At: at, Kind: kUser, Text: "Do not skip unit tests in CI"},
	}
	rec := &entry.Dig{ID: "dig-1", Day: "2026-12-12", Signal: entry.SigRepeat}
	e, why := toEntry(&Options{Lang: "en"}, st, s, rec, mined{
		Facet: string(entry.Interaction),
		Type:  "correction",
		Text:  "Run unit tests before opening a pull request",
		Seq:   3,
		Quote: "Do not skip unit tests in CI",
	}, shown)
	if e == nil || why != "" {
		t.Fatalf("toEntry dropped demoted correction instead of downgrading: e=%+v why=%q", e, why)
	}
	if e.Type != "observation" {
		t.Fatalf("toEntry Type = %q, want observation", e.Type)
	}
	if len(e.Evidence) != 1 || e.Evidence[0].Authority != entry.AuthAutomatedDispatch {
		t.Fatalf("toEntry Evidence = %+v, want AuthAutomatedDispatch", e.Evidence)
	}
}

func TestLedgerRunCountsDemotedSeparatelyFromCorrectionsAndRecurrences(t *testing.T) {
	dayStart := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)
	st := &store.State{
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-auto-hint": {
				ByPersona:    true,
				SessionClass: entry.SessionDispatchedTask,
			},
			"host-a/ses-auto-relayed": {
				ByPersona:    true,
				SessionClass: entry.SessionDispatchedTask,
			},
			"host-a/ses-human": {
				SessionClass: entry.SessionDirectHuman,
			},
		},
		Entries: map[string]*entry.Entry{
			"e-checksum": {
				ID:        "e-checksum",
				Facet:     entry.Interaction,
				Grain:     entry.Action,
				Status:    entry.Stable,
				Text:      "Verify checksum before upload",
				Effective: "2026-12-01T00:00:00Z",
			},
		},
	}
	mdl := &fakeModel{
		correct: func(text string) map[string]any {
			if strings.Contains(text, "missed") {
				return map[string]any{"target": "e-checksum"}
			}
			if strings.Contains(text, "checksum") {
				return map[string]any{"issue_key": "checksum-issue", "issue_text": "Verify checksum before upload"}
			}
			if strings.Contains(text, "changelog") {
				return map[string]any{"issue_key": "changelog-issue", "issue_text": "Keep changelog clean"}
			}
			return nil
		},
	}
	l := &ledger{
		o: &Options{
			Model: mdl,
			Now:   func() time.Time { return dayStart.Add(15 * time.Hour) },
		},
		st:  st,
		sd:  &side{Issues: map[string]*Issue{}, MemorySeen: map[string]string{}},
		day: "2026-12-12",
	}
	g := &gathered{
		Day:    "2026-12-12",
		Start:  dayStart,
		End:    dayEnd,
		Ledger: []string{"Don't skip checksum verification again"},
		Sessions: []*session{
			{
				// Raw session metadata lacks ByPersona/SessionClass (so userMsgs emits items),
				// while st.SeenSessions marks it dispatched_task -> l.keep demotes via store hint.
				Session: hubapi.Session{ID: "ses-auto-hint", Machine: "host-a"},
				Ref:     "agents/host-a/ses-auto-hint",
				Source:  entry.SrcAgent,
				start:   dayStart,
				end:     dayEnd,
				Items: []hubapi.Item{
					{Seq: 1, At: dayStart.Add(1 * time.Hour), Kind: kUser, Text: "Don't forget to verify the checksum before upload"},
					{Seq: 2, At: dayStart.Add(2 * time.Hour), Kind: kUser, Text: "You missed the checksum verification again"},
				},
			},
			{
				// Dispatched session carrying a ledger-verified relayed quote -> userMsgs emits with Relayed=true.
				Session:      hubapi.Session{ID: "ses-auto-relayed", Machine: "host-a", ByPersona: true},
				Ref:          "agents/host-a/ses-auto-relayed",
				Source:       entry.SrcAgent,
				SessionClass: entry.SessionDispatchedTask,
				start:        dayStart,
				end:          dayEnd,
				Items: []hubapi.Item{
					{Seq: 1, At: dayStart.Add(2*time.Hour + 30*time.Minute), Kind: kUser, Text: "User's exact words:\nDon't skip checksum verification again"},
				},
			},
			{
				Session:      hubapi.Session{ID: "ses-human", Machine: "host-a"},
				Ref:          "agents/host-a/ses-human",
				Source:       entry.SrcAgent,
				SessionClass: entry.SessionDirectHuman,
				start:        dayStart,
				end:          dayEnd,
				Items: []hubapi.Item{
					{Seq: 1, At: dayStart.Add(3 * time.Hour), Kind: kUser, Text: "Don't rewrite the changelog without approval"},
				},
			},
		},
	}

	var res Result
	if err := l.run(context.Background(), g, &res); err != nil {
		t.Fatalf("ledger.run error: %v", err)
	}
	if res.Corrections != 1 {
		t.Fatalf("res.Corrections = %d, want 1 (only non-demoted human correction)", res.Corrections)
	}
	if res.Recurrences != 0 {
		t.Fatalf("res.Recurrences = %d, want 0 (demoted recurrence must not increment Recurrences)", res.Recurrences)
	}
	if got := res.DemotedCorrectionsByReason["dispatched_session"]; got != 2 {
		t.Fatalf("res.DemotedCorrectionsByReason = %+v, want dispatched_session=2", res.DemotedCorrectionsByReason)
	}
	if got := res.DemotedCorrectionsByReason["relayed_quote"]; got != 1 {
		t.Fatalf("res.DemotedCorrectionsByReason = %+v, want relayed_quote=1", res.DemotedCorrectionsByReason)
	}
	sawDemotedRecurrence := false
	for _, c := range st.Corrections {
		if c.Entry == "e-checksum" && c.Recurrence && c.Demoted {
			sawDemotedRecurrence = true
		}
	}
	if !sawDemotedRecurrence {
		t.Fatalf("expected stored demoted recurrence record against e-checksum, got %+v", st.Corrections)
	}
}

func TestKeepMinedToolsDemotedPreservesObservationBlocksK8AndAggregatesReason(t *testing.T) {
	st := &store.State{
		Switches: map[string]entry.SwitchSetting{
			entry.K8AutoEffective: {Value: "on"},
		},
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-auto": {
				ByPersona:    true,
				SessionClass: entry.SessionDispatchedTask,
			},
		},
	}
	var observed []*entry.Entry
	o := &Options{
		Lang: "en",
		Run:  "test-run",
		Observe: func(e *entry.Entry, _ string) string {
			cp := *e
			observed = append(observed, &cp)
			return "obs-tools-1"
		},
	}
	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	s := &session{
		Session:      hubapi.Session{ID: "ses-auto", Machine: "host-a", ByPersona: true},
		Ref:          "agents/host-a/ses-auto",
		Source:       entry.SrcAgent,
		SessionClass: entry.SessionDispatchedTask,
	}
	rec := &entry.Dig{ID: "dig-tools-1", Day: "2026-12-12", Signal: entry.SigRepeat}
	got := minedAnswer{
		shown: map[int]hubapi.Item{
			5: {Seq: 5, At: at, Kind: kUser, Text: "Always pass --verify to build-cli"},
		},
		entries: []mined{{
			Facet:  string(entry.Tools),
			Type:   "correction",
			Kind:   "boundary",
			Object: "build-cli",
			Fix:    "Pass --verify before publishing",
			Text:   "Pass --verify to build-cli before publishing",
			Seq:    5,
			Quote:  "Always pass --verify to build-cli",
		}},
	}
	var res Result
	ids := keepMined(o, st, s, rec, got, &res)
	if len(ids) != 1 || len(observed) != 1 {
		t.Fatalf("keepMined returned ids=%v observed=%d, want 1", ids, len(observed))
	}
	e := observed[0]
	if e.Type != "observation" {
		t.Fatalf("demoted Tools entry Type = %q, want observation (must not be overwritten back to correction)", e.Type)
	}
	if e.Status == entry.Stable {
		t.Fatalf("demoted Tools entry must not auto-promote to Stable under K8")
	}
	if got := res.DemotedCorrectionsByReason["automated_session"]; got != 1 {
		t.Fatalf("res.DemotedCorrectionsByReason = %+v, want automated_session=1", res.DemotedCorrectionsByReason)
	}
}
