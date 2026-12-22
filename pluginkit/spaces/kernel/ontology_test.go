package kernel

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"
)

func TestDeclaredSafety(t *testing.T) {
	for _, a := range []Action{
		{Key: "inspect", Name: "Inspect", Safety: ActionRead},
		{Key: "freeze", Name: "Freeze", Safety: ActionConfirm, Confirm: strings.Repeat("字", 200)},
		{Key: "remove", Name: "Remove", Safety: ActionDeny},
	} {
		if err := a.Check(); err != nil {
			t.Errorf("%s: %v", a.Key, err)
		}
	}
	for _, a := range []Action{
		{Key: "run", Name: "Run"},
		{Key: "run", Name: "Run", Safety: "write", Confirm: "Run?"},
		{Key: "../run", Name: "Run", Safety: ActionRead},
		{Key: "run", Name: "\u3000", Safety: ActionRead},
		{Key: "run", Name: "Run\n", Safety: ActionRead},
		{Key: "run", Name: strings.Repeat("x", MaxName+1), Safety: ActionRead},
		{Key: "run", Name: "Run", Safety: ActionConfirm},
		{Key: "run", Name: "Run", Safety: ActionConfirm, Confirm: " "},
		{Key: "run", Name: "Run", Safety: ActionConfirm, Confirm: "Run?\x7f"},
		{Key: "run", Name: "Run", Safety: ActionConfirm, Confirm: strings.Repeat("字", 201)},
	} {
		if a.Check() == nil {
			t.Errorf("accepted invalid declaration %+v", a)
		}
	}
}

func TestDerivedAttentionUsesCalendarAndStage(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	typ := &Type{Key: "trip", Flow: []Stage{{Name: "open", Phase: Doing}, {Name: "closed", Phase: Done}}, Props: []Prop{
		{Key: "start", Kind: KindDate}, {Key: "end", Kind: KindDate}, {Key: "needs_attention", Kind: KindText},
	}}
	e := &Entity{ID: "e1", Type: typ.Key, Status: "open", Values: map[string]any{"needs_attention": "manual"}}
	sp := &Space{Types: []*Type{typ, {Key: "plain"}}, Entities: []*Entity{e}}
	for _, tc := range []struct {
		today, start, end string
		field             string
		left              int
	}{
		{"2026-03-07", "2026-03-05", "2026-03-14", "end", 7},   // spring forward
		{"2026-10-31", "2026-11-07", "2026-11-08", "start", 7}, // fall back
		{"2026-03-07", "2026-03-05", "2026-03-15", "end", 8},
		{"2026-03-08", "2026-03-08", "2026-03-15", "start", 0},
		{"2026-03-16", "2026-03-05", "2026-03-15", "end", -1},
		{"2026-03-16", "", "not-a-date", "", 0},
	} {
		e.Values["start"], e.Values["end"] = tc.start, tc.end
		w := Open(sp)
		before, err := json.Marshal(sp)
		if err != nil {
			t.Fatal(err)
		}
		now, err := time.ParseInLocation("2006-01-02 15:04", tc.today+" 23:59", loc)
		if err != nil {
			t.Fatal(err)
		}
		a, ok := w.Attention(e, now)
		if ok != (tc.field != "" && tc.left <= 7) || a.Prop.Key != tc.field || a.DaysLeft != tc.left || (tc.field != "" && a.Day != e.Values[tc.field]) {
			t.Errorf("%+v: got %+v, %v", tc, a, ok)
		}
		if w.Phase(e) != Doing || w.Value(e, "phase") != "doing" || w.Value(e, "needs_attention") != "manual" {
			t.Error("ordinary field reads changed")
		}
		if after, err := json.Marshal(sp); err != nil || !bytes.Equal(before, after) {
			t.Fatalf("read changed stored space: %v", err)
		}
	}
	e.Values["end"] = "2026-03-08"
	e.Status = "closed"
	w := Open(sp)
	now := time.Date(2026, 3, 8, 0, 0, 0, 0, loc)
	for _, candidate := range []*Entity{e, nil, {Type: "plain"}, {Type: "other", Status: "open"}, {Type: typ.Key, Status: "unknown"}} {
		if _, ok := w.Attention(candidate, now); ok {
			t.Errorf("unexpected deadline for %+v", candidate)
		}
		if candidate != e && (w.Phase(candidate) != "" || w.Value(candidate, "phase") != nil) {
			t.Errorf("unexpected phase for %+v", candidate)
		}
	}
}
