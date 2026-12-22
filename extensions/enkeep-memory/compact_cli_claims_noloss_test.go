package main

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestCompactConvertEventToV2PreservesClaimsMutation(t *testing.T) {
	ev1 := []entry.Evidence{
		{
			Source:       entry.SrcChat,
			Ref:          "chats/garden-club",
			Day:          "2026-12-01",
			N:            1,
			Seq:          1,
			Speaker:      "gardener",
			Who:          entry.WhoSelf,
			Role:         "user",
			Quote:        "check greenhouse vents before noon",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
			Workspace:    "garden-ws",
			Space:        "greenhouse",
		},
	}
	c1 := entry.NewClaims()
	obs1, err := entry.NewClaimObs(
		entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}},
			Ss: entry.ClaimStated,
			D:  true,
		},
		"noon check",
		"",
		"chats/garden-club",
		"2026-12-01",
		false,
		[]entry.ClaimCoord{{
			S:   entry.SrcChat,
			Sp:  "greenhouse",
			Ws:  "garden-ws",
			Cls: string(entry.SessionDirectHuman),
			Au:  string(entry.AuthDirectSelfStatement),
			Ro:  "user",
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c1.Observe(obs1); err != nil {
		t.Fatal(err)
	}
	c1.SetSeen(ev1)

	e1 := &entry.Entry{
		ID:       "e-compact-garden",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Text:     "check greenhouse vents before noon",
		Status:   entry.Candidate,
		Origin:   entry.Behavior,
		First:    "2026-12-01",
		Last:     "2026-12-01",
		Count:    1,
		Updated:  "2026-12-01T08:00:00Z",
		Evidence: ev1,
		Claims:   c1,
	}

	// Second v1 event mutates ONLY Claims (e.g. a new group added for the same unit/day).
	c2 := c1.Clone()
	obs2, err := entry.NewClaimObs(
		entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Conservatory"}},
			Ss: entry.ClaimStated,
			D:  true,
		},
		"afternoon check",
		"",
		"chats/garden-club",
		"2026-12-01",
		false,
		[]entry.ClaimCoord{{
			S:   entry.SrcChat,
			Sp:  "greenhouse",
			Ws:  "garden-ws",
			Cls: string(entry.SessionDirectHuman),
			Au:  string(entry.AuthDirectSelfStatement),
			Ro:  "user",
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Observe(obs2); err != nil {
		t.Fatal(err)
	}
	c2.SetSeen(ev1)

	e2 := *e1
	e2.Claims = c2
	e2.Updated = "2026-12-02T08:00:00Z"

	raw1, err := json.Marshal(e1)
	if err != nil {
		t.Fatal(err)
	}
	raw2, err := json.Marshal(&e2)
	if err != nil {
		t.Fatal(err)
	}

	tracker := map[string]*compactEntryDigest{}
	v2ev1, err := convertEventToV2(&entry.Event{
		V:     1,
		At:    e1.Updated,
		Kind:  entry.EvCreate,
		Entry: e1.ID,
		Data:  raw1,
	}, tracker)
	if err != nil {
		t.Fatal(err)
	}
	v2ev2, err := convertEventToV2(&entry.Event{
		V:     1,
		At:    e2.Updated,
		Kind:  entry.EvObserve,
		Entry: e1.ID,
		Data:  raw2,
	}, tracker)
	if err != nil {
		t.Fatal(err)
	}

	replayed, err := curate.ReplayEntries([]entry.Event{v2ev1, v2ev2})
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(replayed[e1.ID].Claims)
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(c2)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("convertEventToV2 dropped Claims mutation:\ngot =%s\nwant=%s", got, want)
	}
}
