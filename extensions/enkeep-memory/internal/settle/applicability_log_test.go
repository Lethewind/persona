package settle

// Synthetic, offline tests for the applicability correction log format
// (applicability_log.go). Every id, group, place and reference is an invented
// placeholder; no real entry or message appears here.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func synthUserNotHere(group string, place Place, ref string) ApplicabilityLogEvent {
	p := place
	return FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At:        "2026-12-06T09:00:00Z",
		Type:      ApplicabilityNotHere,
		Group:     group,
		Dimension: CorrectionDimensionPlace,
		Place:     &p,
		By:        ApplicabilityByUser,
		Basis:     ApplicabilityBasis{Kind: BasisUserSaid, Source: "S1", Ref: ref, Day: "2026-12-06", N: 1},
		Reason:    "synthetic: not said for this place",
	})
}

func synthReadingHereToo(group string, place Place, ref string) ApplicabilityLogEvent {
	p := place
	return FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At:        "2026-12-06T09:30:00Z",
		Type:      ApplicabilityHereToo,
		Group:     group,
		Dimension: CorrectionDimensionPlace,
		Place:     &p,
		By:        ApplicabilityByReading,
		Basis:     ApplicabilityBasis{Kind: BasisDraftRuling, Ref: ref, Day: "2026-12-06"},
	})
}

// synthSameTextGroup is a test-only stand-in for the merge package's group
// rule: "<id>-ap<N>" belongs to the group "<id>".
func synthSameTextGroup(id string) string {
	if i := strings.LastIndex(id, "-ap"); i > 0 {
		if n := id[i+3:]; n != "" && strings.Trim(n, "0123456789") == "" {
			return id[:i]
		}
	}
	return id
}

// Format: the same event encodes to identical bytes twice, and every fixture line
// survives decode -> encode byte for byte (fixed field order, compact JSON).
func TestApplicabilityLogEncodeTwiceIdentical(t *testing.T) {
	ev := synthUserNotHere("synth-g1", Place{System: "persona", Project: "project-alpha"}, "chats/synth-said-1")
	var b1, b2 bytes.Buffer
	if err := EncodeApplicabilityLogEvent(&b1, ev); err != nil {
		t.Fatal(err)
	}
	if err := EncodeApplicabilityLogEvent(&b2, ev); err != nil {
		t.Fatal(err)
	}
	if b1.Len() == 0 || !bytes.Equal(b1.Bytes(), b2.Bytes()) {
		t.Fatalf("encoding is not byte-identical:\n%s\n%s", b1.String(), b2.String())
	}
	if !strings.HasSuffix(b1.String(), "}\n") || strings.Count(b1.String(), "\n") != 1 {
		t.Fatalf("an event must be exactly one JSON line: %q", b1.String())
	}
	if !strings.HasPrefix(b1.String(), `{"v":1,"id":"ac-`) {
		t.Fatalf("line must start with v then id: %q", b1.String())
	}

	raw, err := os.ReadFile(filepath.Join("testdata", "applicability_log", "valid.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	events, issues := DecodeApplicabilityLog(bytes.NewReader(raw))
	if len(issues) != 0 {
		t.Fatalf("valid fixture produced issues: %+v", issues)
	}
	if len(events) != 3 {
		t.Fatalf("decoded %d events, want 3", len(events))
	}
	var again bytes.Buffer
	for _, e := range events {
		if err := EncodeApplicabilityLogEvent(&again, e); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(again.Bytes(), raw) {
		t.Fatalf("decode -> encode is not byte-identical:\n got: %s\nwant: %s", again.String(), string(raw))
	}
}

// Format: the id is derived from content only (not at), so a re-run of the same
// fact dedups, while any content change gives a new id.
func TestApplicabilityLogEventIDContentDerived(t *testing.T) {
	a := synthUserNotHere("synth-g1", Place{System: "persona"}, "chats/synth-said-1")
	b := a
	b.At = "2026-12-07T23:59:59Z"
	b = FinalizeApplicabilityLogEvent(b)
	if a.ID != b.ID {
		t.Fatalf("id depends on at: %s vs %s", a.ID, b.ID)
	}
	if !strings.HasPrefix(a.ID, ApplicabilityLogIDPrefix) || len(a.ID) <= len(ApplicabilityLogIDPrefix)+8 {
		t.Fatalf("id %q has no ac- content digest", a.ID)
	}
	c := a
	c.Reason = "synthetic: a different why"
	c = FinalizeApplicabilityLogEvent(c)
	d := a
	d.Group = "synth-g2"
	d = FinalizeApplicabilityLogEvent(d)
	if c.ID == a.ID || d.ID == a.ID || c.ID == d.ID {
		t.Fatalf("content changes must change the id: a=%s c=%s d=%s", a.ID, c.ID, d.ID)
	}
	if reason := ValidateApplicabilityLogAppend(a); reason != "" {
		t.Fatalf("finalized event refused: %s", reason)
	}
	tampered := a
	tampered.Group = "synth-other"
	if reason := ValidateApplicabilityLogAppend(tampered); !strings.Contains(reason, "does not match") {
		t.Fatalf("append must refuse an id that does not match the content, got %q", reason)
	}
}

// Format: a bad line, an unknown version, an unknown type and an unknown grade
// each give one issue with their line number; every other line still reads.
func TestApplicabilityLogTolerantRead(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "applicability_log", "mixed.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	events, issues := DecodeApplicabilityLog(bytes.NewReader(raw))
	gotIDs := make([]string, 0, len(events))
	for _, e := range events {
		gotIDs = append(gotIDs, e.ID)
	}
	if strings.Join(gotIDs, ",") != "ac-synth-0101,ac-synth-0107,ac-synth-0108" {
		t.Fatalf("readable events = %v", gotIDs)
	}
	want := []struct {
		line int
		has  string
	}{
		{2, "invalid JSON"},
		{3, "unsupported version 2"},
		{4, "unknown type"},
		{6, "unknown by"},
	}
	if len(issues) != len(want) {
		t.Fatalf("issues = %+v, want %d", issues, len(want))
	}
	for i, w := range want {
		if issues[i].Line != w.line || !strings.Contains(issues[i].Reason, w.has) {
			t.Errorf("issue %d = %+v, want line %d containing %q", i, issues[i], w.line, w.has)
		}
	}
	if !strings.Contains(issues[0].Error(), "applicability-corrections.jsonl line 2") {
		t.Errorf("issue error text = %q", issues[0].Error())
	}

	// Garbage never panics.
	for _, s := range []string{"", "\n\n", "null\n", "[]\n", `{"v":"x"}` + "\n", strings.Repeat("{", 2048)} {
		evs, _ := DecodeApplicabilityLog(strings.NewReader(s))
		if len(evs) != 0 {
			t.Errorf("garbage %q decoded to events %+v", s, evs)
		}
	}
}

// Format: values outside the three grades are refused, periodic lines are
// refused on append, and each grade only accepts its own basis kinds.
func TestApplicabilityLogRejectsUnknownGradesAndBases(t *testing.T) {
	base := synthUserNotHere("synth-g1", Place{System: "persona"}, "chats/synth-said-1")
	for _, by := range []ApplicabilityLogBy{"tool", "system", "assistant", "User", ""} {
		ev := base
		ev.By = by
		ev = FinalizeApplicabilityLogEvent(ev)
		if reason := ValidateApplicabilityLogEvent(ev); !strings.Contains(reason, "unknown by") {
			t.Errorf("by %q: reason %q, want unknown by", by, reason)
		}
	}

	periodic := base
	periodic.By = ApplicabilityByPeriodic
	periodic.Basis = ApplicabilityBasis{Kind: BasisPeriodicSuggestion, Ref: "suggestions/synth-1", Day: "2026-12-06"}
	periodic = FinalizeApplicabilityLogEvent(periodic)
	if reason := ValidateApplicabilityLogEvent(periodic); reason != "" {
		t.Fatalf("a periodic line is well-formed for the reader, got %q", reason)
	}
	if reason := ValidateApplicabilityLogAppend(periodic); !strings.Contains(reason, "periodic") {
		t.Fatalf("periodic append reason = %q", reason)
	}

	cases := []struct {
		name string
		by   ApplicabilityLogBy
		kind string
		ok   bool
	}{
		{"user said", ApplicabilityByUser, BasisUserSaid, true},
		{"user phone", ApplicabilityByUser, BasisPhoneConfirmed, true},
		{"user relayed", ApplicabilityByUser, BasisSupervisorRelayed, true},
		{"user from draft", ApplicabilityByUser, BasisDraftRuling, false},
		{"user from a coding session", ApplicabilityByUser, "coding_session", false},
		{"user without kind", ApplicabilityByUser, "", false},
		{"reading draft", ApplicabilityByReading, BasisDraftRuling, true},
		{"reading as user said", ApplicabilityByReading, BasisUserSaid, false},
	}
	for _, c := range cases {
		ev := base
		ev.By = c.by
		ev.Basis = ApplicabilityBasis{Kind: c.kind, Ref: "synth/ref", Day: "2026-12-06"}
		ev = FinalizeApplicabilityLogEvent(ev)
		reason := ValidateApplicabilityLogAppend(ev)
		if (reason == "") != c.ok {
			t.Errorf("%s: reason %q, want ok=%v", c.name, reason, c.ok)
		}
	}
}

// Format: the shape rules of one line.
func TestApplicabilityLogShapeRules(t *testing.T) {
	good := synthUserNotHere("synth-g1", Place{System: "persona"}, "chats/synth-said-1")
	mutate := func(f func(*ApplicabilityLogEvent)) ApplicabilityLogEvent {
		ev := good
		if ev.Place != nil {
			p := *ev.Place
			ev.Place = &p
		}
		f(&ev)
		return FinalizeApplicabilityLogEvent(ev)
	}
	bad := map[string]ApplicabilityLogEvent{
		"no group":          mutate(func(e *ApplicabilityLogEvent) { e.Group = "" }),
		"no dimension":      mutate(func(e *ApplicabilityLogEvent) { e.Dimension = "" }),
		"unknown dimension": mutate(func(e *ApplicabilityLogEvent) { e.Dimension = "time" }),
		"place and all":     mutate(func(e *ApplicabilityLogEvent) { e.All = true }),
		"neither place/all": mutate(func(e *ApplicabilityLogEvent) { e.Place = nil }),
		"place without sys": mutate(func(e *ApplicabilityLogEvent) { e.Place = &Place{Project: "project-alpha"} }),
		"place with actor":  mutate(func(e *ApplicabilityLogEvent) { e.Actor = ActorWorker }),
		"unknown actor": mutate(func(e *ApplicabilityLogEvent) {
			e.Dimension = CorrectionDimensionActor
			e.Place = nil
			e.Actor = "robot"
		}),
		"revoke with target": mutate(func(e *ApplicabilityLogEvent) { e.Type = ApplicabilityRevoke; e.Revokes = "ac-x" }),
		"revoke without id":  mutate(func(e *ApplicabilityLogEvent) { e.Type = ApplicabilityRevoke; e.Dimension = ""; e.Place = nil }),
		"revokes on narrow":  mutate(func(e *ApplicabilityLogEvent) { e.Revokes = "ac-x" }),
		"no basis ref":       mutate(func(e *ApplicabilityLogEvent) { e.Basis.Ref = "" }),
		"bad basis day":      mutate(func(e *ApplicabilityLogEvent) { e.Basis.Day = "12/06/2026" }),
		"long reason":        mutate(func(e *ApplicabilityLogEvent) { e.Reason = strings.Repeat("长", MaxApplicabilityReasonRunes+1) }),
		"reading widens all": mutate(func(e *ApplicabilityLogEvent) {
			e.Type = ApplicabilityHereToo
			e.Place = nil
			e.All = true
			e.By = ApplicabilityByReading
			e.Basis = ApplicabilityBasis{Kind: BasisDraftRuling, Ref: "draft/synth", Day: "2026-12-06"}
		}),
	}
	for name, ev := range bad {
		if reason := ValidateApplicabilityLogAppend(ev); reason == "" {
			t.Errorf("%s: accepted, want refused", name)
		}
	}
	okRevoke := mutate(func(e *ApplicabilityLogEvent) {
		e.Type = ApplicabilityRevoke
		e.Dimension = ""
		e.Place = nil
		e.Revokes = good.ID
	})
	if reason := ValidateApplicabilityLogAppend(okRevoke); reason != "" {
		t.Errorf("plain revoke refused: %s", reason)
	}
	okUserAll := mutate(func(e *ApplicabilityLogEvent) {
		e.Type = ApplicabilityHereToo
		e.Place = nil
		e.All = true
	})
	if reason := ValidateApplicabilityLogAppend(okUserAll); reason != "" {
		t.Errorf("user widening a whole dimension refused: %s", reason)
	}
}

// Selection: within a group, reading lines go first and user lines last, so a user
// narrowing wins over a later reading widening; user lines reach the replay as direct
// statements.
func TestSelectReadingBeforeUser(t *testing.T) {
	user := synthUserNotHere("synth-g1", Place{System: "persona"}, "chats/synth-said-1")
	reading := synthReadingHereToo("synth-g1", Place{System: "persona", Project: "project-alpha"}, "draft/synth-row-1")
	other := synthUserNotHere("synth-g9", Place{System: "persona"}, "chats/synth-said-9")
	log := []ApplicabilityLogEvent{user, other, reading} // file order: user first

	got, stats := SelectApplicabilityCorrections(log, "synth-g1", nil)
	if len(got) != 2 || got[0].ID != reading.ID || got[1].ID != user.ID {
		t.Fatalf("selected order = %+v, want reading then user", got)
	}
	if got[0].DirectUser || !got[1].DirectUser {
		t.Fatalf("DirectUser flags = %v,%v, want false,true", got[0].DirectUser, got[1].DirectUser)
	}
	if stats.Group != "synth-g1" || stats.Selected != 2 {
		t.Fatalf("stats = %+v", stats)
	}

	e := &entry.Entry{ID: "synth-g1", Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-origin-1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}}}
	app := ComputeApplicability(ApplicabilityFromEntry(e, false, got, nil))
	m := Match(app, SessionFacts{Place: Place{System: "persona", Project: "project-alpha"}, Actor: ActorLeader, Now: "2026-12-07"})
	if m.Shown || m.Reason != HidePlaceCorrected {
		t.Fatalf("user narrowing must win over the reading widening: %+v", m)
	}

	// Replaying in raw file order would let the later reading reopen
	// project-alpha: the ordering is what makes the user win.
	raw := []ApplicabilityCorrection{got[1], got[0]}
	rawApp := ComputeApplicability(ApplicabilityFromEntry(e, false, raw, nil))
	if rm := Match(rawApp, SessionFacts{Place: Place{System: "persona", Project: "project-alpha"}, Actor: ActorLeader, Now: "2026-12-07"}); !rm.Shown {
		t.Fatalf("control: raw order should have reopened project-alpha, got %+v", rm)
	}
}

// Selection: periodic lines never reach the replay, and a reading revoke of a user line is
// dropped (and counted) so the user line stays in force.
func TestSelectSkipsPeriodicAndReadingRevokeOfUser(t *testing.T) {
	user := synthUserNotHere("synth-g1", Place{System: "persona"}, "chats/synth-said-1")
	periodic := user
	periodic.By = ApplicabilityByPeriodic
	periodic.Basis = ApplicabilityBasis{Kind: BasisPeriodicSuggestion, Ref: "suggestions/synth-1", Day: "2026-12-06"}
	periodic.Place = &Place{System: "persona", Project: "project-beta"}
	periodic = FinalizeApplicabilityLogEvent(periodic)
	readingRevoke := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-06T10:00:00Z", Type: ApplicabilityRevoke, Group: "synth-g1", Revokes: user.ID,
		By: ApplicabilityByReading, Basis: ApplicabilityBasis{Kind: BasisDraftRuling, Ref: "draft/synth-row-1", Day: "2026-12-06"},
	})
	readingNarrow := synthReadingHereToo("synth-g1", Place{System: "persona", Project: "project-gamma"}, "draft/synth-row-2")
	readingNarrow.Type = ApplicabilityNotHere
	readingNarrow = FinalizeApplicabilityLogEvent(readingNarrow)
	readingRevokeOwn := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-06T10:05:00Z", Type: ApplicabilityRevoke, Group: "synth-g1", Revokes: readingNarrow.ID,
		By: ApplicabilityByReading, Basis: ApplicabilityBasis{Kind: BasisDraftRuling, Ref: "draft/synth-row-3", Day: "2026-12-06"},
	})

	log := []ApplicabilityLogEvent{user, periodic, readingRevoke, readingNarrow, readingRevokeOwn}
	got, stats := SelectApplicabilityCorrections(log, "synth-g1", nil)
	if stats.Periodic != 1 || stats.ReadingRevokesUser != 1 {
		t.Fatalf("stats = %+v, want 1 periodic and 1 reading revoke of a user line", stats)
	}
	ids := make([]string, 0, len(got))
	for _, c := range got {
		ids = append(ids, c.ID)
	}
	want := []string{readingNarrow.ID, readingRevokeOwn.ID, user.ID}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("selected = %v, want %v", ids, want)
	}
	e := &entry.Entry{ID: "synth-g1"}
	app := ComputeApplicability(ApplicabilityFromEntry(e, false, got, nil))
	if m := Match(app, SessionFacts{Place: Place{System: "persona"}, MainConversation: true, Actor: ActorMain, Now: "2026-12-07"}); m.Shown {
		t.Fatalf("the user narrowing must stay in force: %+v", m)
	}
	if len(app.Place.NotApplicableAt) != 1 || app.Place.NotApplicableAt[0].Project != "" {
		t.Fatalf("revoked reading must be gone and the periodic line ignored: %+v", app.Place.NotApplicableAt)
	}
}

// Selection: a correction recorded on a group reaches every sibling of the group,
// whether it was recorded through the original id or a split sibling id.
func TestSelectSameTextGroupSiblings(t *testing.T) {
	viaSibling := synthUserNotHere(ApplicabilityGroupOf("synth-g1-ap2", synthSameTextGroup), Place{System: "persona"}, "chats/synth-said-1")
	if viaSibling.Group != "synth-g1" {
		t.Fatalf("group via sibling = %q", viaSibling.Group)
	}
	other := synthUserNotHere("synth-g10", Place{System: "persona"}, "chats/synth-said-10")
	log := []ApplicabilityLogEvent{viaSibling, other}

	ref, _ := SelectApplicabilityCorrections(log, "synth-g1", synthSameTextGroup)
	refJSON, _ := json.Marshal(ref)
	for _, id := range []string{"synth-g1-ap1", "synth-g1-ap2", "synth-g1-ap10"} {
		got, stats := SelectApplicabilityCorrections(log, id, synthSameTextGroup)
		gotJSON, _ := json.Marshal(got)
		if stats.Group != "synth-g1" || !bytes.Equal(gotJSON, refJSON) || len(got) != 1 {
			t.Errorf("%s: group %q corrections %s, want %s", id, stats.Group, gotJSON, refJSON)
		}
	}
	// A different group shares nothing, even with a common prefix.
	if got, _ := SelectApplicabilityCorrections(log, "synth-g10", synthSameTextGroup); len(got) != 1 || got[0].ID != other.ID {
		t.Fatalf("synth-g10 corrections = %+v", got)
	}
	// A nil group function means an entry is its own group.
	if got, _ := SelectApplicabilityCorrections(log, "synth-g1-ap1", nil); len(got) != 0 {
		t.Fatalf("nil group function must not strip suffixes: %+v", got)
	}
}

// A user-grade basis never points at a coding session or a draft: such a
// source or reference is refused whatever kind it claims.
func TestApplicabilityUserBasisRefusesCodingSessionAndDraft(t *testing.T) {
	bad := map[string]ApplicabilityBasis{
		"source S3":           {Kind: BasisUserSaid, Source: "S3", Ref: "chats/synth-u1", Day: "2026-12-06"},
		"source s4 lowercase": {Kind: BasisUserSaid, Source: "s4", Ref: "chats/synth-u1", Day: "2026-12-06"},
		"agents ref":          {Kind: BasisUserSaid, Source: "S1", Ref: "agents/synth-host/s1", Day: "2026-12-06"},
		"draft ref":           {Kind: BasisUserSaid, Ref: "draft/synth-row-55", Day: "2026-12-06"},
		"relayed draft ref":   {Kind: BasisSupervisorRelayed, Ref: " Draft/synth-row-55", Day: "2026-12-06"},
		"phone from S3":       {Kind: BasisPhoneConfirmed, Source: "S3", Ref: "phone/synth-1", Day: "2026-12-06"},
	}
	for name, b := range bad {
		if r := ValidateApplicabilityBasis(ApplicabilityByUser, b); r == "" {
			t.Errorf("%s: user basis accepted, want refused", name)
		}
		ev := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
			At: "2026-12-06T09:00:00Z", Type: ApplicabilityNotHere, Group: "synth-g1",
			Dimension: CorrectionDimensionPlace, Place: &Place{System: SystemPersona}, By: ApplicabilityByUser, Basis: b,
		})
		if r := ValidateApplicabilityLogAppend(ev); r == "" {
			t.Errorf("%s: user line accepted, want refused", name)
		}
	}
	ok := ApplicabilityBasis{Kind: BasisUserSaid, Source: "S1", Ref: "chats/synth-u1", Day: "2026-12-06"}
	if r := ValidateApplicabilityBasis(ApplicabilityByUser, ok); r != "" {
		t.Fatalf("main-conversation basis refused: %s", r)
	}
	// A reading may still point at a draft row.
	if r := ValidateApplicabilityBasis(ApplicabilityByReading, ApplicabilityBasis{Kind: BasisDraftRuling, Ref: "draft/synth-row-55", Day: "2026-12-06"}); r != "" {
		t.Fatalf("reading draft basis refused: %s", r)
	}
}

// Format: finalizing spells the same fact one way, so it gets one id; a line
// that is not in that spelling, an empty place next to all, a bare or padded
// id and a day that is not a calendar day are refused.
func TestApplicabilityLogCanonicalForm(t *testing.T) {
	plain := synthUserNotHere("synth-g1", Place{System: "persona"}, "chats/synth-said-1")
	padded := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: " 2026-12-06T09:00:00Z ", Type: ApplicabilityNotHere, Group: " synth-g1 ",
		Dimension: " Place ", Place: &Place{System: " Persona "}, By: ApplicabilityByUser,
		Reason: plain.Reason, Basis: ApplicabilityBasis{Kind: " user_said ", Source: " S1 ", Ref: " chats/synth-said-1 ", Day: " 2026-12-06 ", N: plain.Basis.N},
	})
	if padded.ID != plain.ID || padded.Group != "synth-g1" || padded.Place.System != "persona" {
		t.Fatalf("finalize must normalize: %+v vs %+v", padded, plain)
	}
	if r := ValidateApplicabilityLogAppend(padded); r != "" {
		t.Fatalf("normalized event refused: %s", r)
	}
	actor := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-06T09:00:00Z", Type: ApplicabilityNotHere, Group: "synth-g1",
		Dimension: CorrectionDimensionActor, Actor: " Worker ", By: ApplicabilityByUser, Basis: plain.Basis,
	})
	if actor.Actor != ActorWorker {
		t.Fatalf("actor must be lower case: %q", actor.Actor)
	}

	raw := plain
	raw.Place = &Place{System: "Persona"}
	raw.ID = ApplicabilityLogEventID(raw)
	if r := ValidateApplicabilityLogAppend(raw); !strings.Contains(r, "canonical") {
		t.Fatalf("an event not in canonical form must be refused on append, got %q", r)
	}

	emptyPlaceAll := plain
	emptyPlaceAll.Place = &Place{}
	emptyPlaceAll.All = true
	emptyPlaceAll = FinalizeApplicabilityLogEvent(emptyPlaceAll)
	if r := ValidateApplicabilityLogEvent(emptyPlaceAll); r == "" {
		t.Fatal("an empty place next to all must be refused")
	}
	for name, id := range map[string]string{"bare prefix": ApplicabilityLogIDPrefix, "padded": " " + plain.ID} {
		ev := plain
		ev.ID = id
		if r := ValidateApplicabilityLogEvent(ev); r == "" {
			t.Errorf("%s id accepted", name)
		}
	}
	badDay := plain
	badDay.Basis.Day = "9999-99-99"
	if r := ValidateApplicabilityLogEvent(FinalizeApplicabilityLogEvent(badDay)); r == "" {
		t.Fatal("a day that is not on the calendar must be refused")
	}
}

// Format: a reading may widen to a concrete place under a system, never to a
// bare system root (that drops every source note in the system).
func TestApplicabilityReadingCannotWidenBareSystem(t *testing.T) {
	bare := synthReadingHereToo("synth-g1", Place{System: SystemPersona}, "draft/synth-row-1")
	if r := ValidateApplicabilityLogAppend(bare); !strings.Contains(r, "whole system") {
		t.Fatalf("reading widening a bare system root: %q", r)
	}
	if r := ValidateApplicabilityLogAppend(synthReadingHereToo("synth-g1", Place{System: SystemPersona, Project: "project-alpha"}, "draft/synth-row-1")); r != "" {
		t.Fatalf("reading widening a project refused: %s", r)
	}
	user := synthUserNotHere("synth-g1", Place{System: SystemPersona}, "chats/synth-said-1")
	user.Type = ApplicabilityHereToo
	if r := ValidateApplicabilityLogAppend(FinalizeApplicabilityLogEvent(user)); r != "" {
		t.Fatalf("a user may widen a bare system root: %s", r)
	}
	// A reading narrowing at a bare system root stays allowed.
	narrow := bare
	narrow.Type = ApplicabilityNotHere
	if r := ValidateApplicabilityLogAppend(FinalizeApplicabilityLogEvent(narrow)); r != "" {
		t.Fatalf("a reading narrowing at a system root refused: %s", r)
	}
}

// Selection: an id with stray spaces on a hand-made line still counts as the
// user line a reading revoke points at.
func TestSelectReadingRevokeOfPaddedUserID(t *testing.T) {
	user := synthUserNotHere("synth-g1", Place{System: "persona"}, "chats/synth-said-1")
	user.ID = " " + user.ID + " "
	rv := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-06T10:00:00Z", Type: ApplicabilityRevoke, Group: "synth-g1", Revokes: strings.TrimSpace(user.ID),
		By: ApplicabilityByReading, Basis: ApplicabilityBasis{Kind: BasisDraftRuling, Ref: "draft/synth-r", Day: "2026-12-06"},
	})
	_, stats := SelectApplicabilityCorrections([]ApplicabilityLogEvent{user, rv}, "synth-g1", nil)
	if stats.ReadingRevokesUser != 1 || stats.Selected != 1 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestSelectClaimsCorrectionsPreservesGradeAndLogOrder(t *testing.T) {
	userNotHere := synthUserNotHere("synth-g1", Place{System: SystemPersona, Project: "project-pantry"}, "chats/synth-u1")
	readingNotHere := synthReadingHereToo("synth-g1", Place{System: SystemPersona, Project: "project-greenhouse"}, "draft/synth-r1")
	readingNotHere.Type = ApplicabilityNotHere
	readingNotHere = FinalizeApplicabilityLogEvent(readingNotHere)
	readingRevokeUser := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-06T10:00:00Z", Type: ApplicabilityRevoke, Group: "synth-g1", Revokes: userNotHere.ID,
		By: ApplicabilityByReading, Basis: ApplicabilityBasis{Kind: BasisDraftRuling, Ref: "draft/synth-r2", Day: "2026-12-06"},
	})
	periodic := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-07T10:00:00Z", Type: ApplicabilityNotHere, Group: "synth-g1", Dimension: CorrectionDimensionPlace,
		Place: &Place{System: SystemPersona, Project: "project-orchard"},
		By:    ApplicabilityByPeriodic, Basis: ApplicabilityBasis{Kind: BasisPeriodicSuggestion, Ref: "periodic/w49", Day: "2026-12-07"},
	})
	otherGroup := synthUserNotHere("synth-g2", Place{System: SystemPersona, Project: "project-cellar"}, "chats/synth-u2")

	events := []ApplicabilityLogEvent{userNotHere, readingNotHere, readingRevokeUser, periodic, otherGroup}
	got, stats := SelectClaimsCorrections(events, "synth-g1-ap1", func(id string) string {
		return strings.TrimSuffix(id, "-ap1")
	})
	if stats.Group != "synth-g1" || stats.Selected != 2 || stats.Periodic != 1 || stats.ReadingRevokesUser != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2", len(got))
	}
	if got[0].Reading || got[0].Event.ID != userNotHere.ID || !got[0].Event.DirectUser {
		t.Fatalf("got[0] = %+v, want user event %s", got[0], userNotHere.ID)
	}
	if !got[1].Reading || got[1].Event.ID != readingNotHere.ID || got[1].Event.DirectUser {
		t.Fatalf("got[1] = %+v, want reading event %s", got[1], readingNotHere.ID)
	}
}

func TestApplicabilityCorrectionIndexMatchesSelectClaimsCorrections(t *testing.T) {
	userNotHere := synthUserNotHere("synth-g1", Place{System: SystemPersona, Project: "project-pantry"}, "chats/synth-u1")
	readingNotHere := synthReadingHereToo("synth-g1", Place{System: SystemPersona, Project: "project-greenhouse"}, "draft/synth-r1")
	readingNotHere.Type = ApplicabilityNotHere
	readingNotHere = FinalizeApplicabilityLogEvent(readingNotHere)
	readingRevokeUser := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-06T10:00:00Z", Type: ApplicabilityRevoke, Group: "synth-g1", Revokes: userNotHere.ID,
		By: ApplicabilityByReading, Basis: ApplicabilityBasis{Kind: BasisDraftRuling, Ref: "draft/synth-r2", Day: "2026-12-06"},
	})
	periodic := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-07T10:00:00Z", Type: ApplicabilityNotHere, Group: "synth-g1", Dimension: CorrectionDimensionPlace,
		Place: &Place{System: SystemPersona, Project: "project-orchard"},
		By:    ApplicabilityByPeriodic, Basis: ApplicabilityBasis{Kind: BasisPeriodicSuggestion, Ref: "periodic/w49", Day: "2026-12-07"},
	})
	userG2 := synthUserNotHere("synth-g2", Place{System: SystemPersona, Project: "project-cellar"}, "chats/synth-u2")
	userRevokeG2 := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-07T11:00:00Z", Type: ApplicabilityRevoke, Group: "synth-g2", Revokes: userG2.ID,
		By: ApplicabilityByUser, Basis: ApplicabilityBasis{Kind: BasisUserSaid, Source: "S1", Ref: "chats/synth-u3", Day: "2026-12-07", N: 1},
	})

	events := []ApplicabilityLogEvent{userNotHere, readingNotHere, readingRevokeUser, periodic, userG2, userRevokeG2}
	idx := NewApplicabilityCorrectionIndex(events)
	for _, tc := range []struct {
		name    string
		entryID string
		groupOf func(string) string
	}{
		{name: "split_sibling_g1", entryID: "synth-g1-ap2", groupOf: DefaultCorrectionGroupID},
		{name: "direct_g1", entryID: "synth-g1", groupOf: nil},
		{name: "revoked_g2", entryID: "synth-g2", groupOf: DefaultCorrectionGroupID},
		{name: "missing_group", entryID: "synth-g99", groupOf: DefaultCorrectionGroupID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantCorr, _ := SelectClaimsCorrections(events, tc.entryID, tc.groupOf)
			gotCorr := idx.Select(tc.entryID, tc.groupOf)
			if len(gotCorr) != len(wantCorr) || (len(gotCorr) > 0 && !reflect.DeepEqual(gotCorr, wantCorr)) {
				t.Fatalf("index Select corrections mismatch:\n got: %+v\nwant: %+v", gotCorr, wantCorr)
			}
		})
	}
	var nilIdx *ApplicabilityCorrectionIndex
	if gotNil := nilIdx.Select("synth-g1-ap1", DefaultCorrectionGroupID); len(gotNil) != 0 {
		t.Fatalf("nil index Select = %+v, want empty slice", gotNil)
	}
}

func TestApplicabilityLogMaxLineLengthAligned(t *testing.T) {
	ev := synthUserNotHere("synth-g1", Place{System: SystemPersona, Project: "project-alpha"}, "chats/synth-said-1")
	ev.Reason = strings.Repeat("x", MaxApplicabilityLogLineBytes)
	ev = FinalizeApplicabilityLogEvent(ev)
	var buf bytes.Buffer
	if err := EncodeApplicabilityLogEvent(&buf, ev); err == nil {
		t.Fatalf("EncodeApplicabilityLogEvent accepted oversized line (%d bytes > %d)", buf.Len(), MaxApplicabilityLogLineBytes)
	}

	// Reader must also stop with an issue on an oversized line exceeding MaxApplicabilityLogLineBytes.
	good := synthUserNotHere("synth-g1", Place{System: SystemPersona, Project: "project-alpha"}, "chats/synth-said-1")
	var raw bytes.Buffer
	if err := EncodeApplicabilityLogEvent(&raw, good); err != nil {
		t.Fatal(err)
	}
	raw.WriteString(`{"v":1,"reason":"`)
	raw.WriteString(strings.Repeat("a", MaxApplicabilityLogLineBytes+64))
	raw.WriteString("\"}\n")
	_, issues := DecodeApplicabilityLog(&raw)
	if len(issues) == 0 {
		t.Fatal("DecodeApplicabilityLog returned 0 issues on oversized line, want reader error")
	}
	foundStopped := false
	for _, iss := range issues {
		if iss.Stopped {
			foundStopped = true
		}
	}
	if !foundStopped {
		t.Fatalf("expected Stopped=true issue for oversized line, got %+v", issues)
	}
}

func TestApplicabilityLogOriginOptionalAndContentIDStability(t *testing.T) {
	base := synthUserNotHere("synth-g1", Place{System: SystemPersona, Project: "project-orchard"}, "chats/synth-u1")
	if base.Origin != "" {
		t.Fatalf("default Origin = %q, want empty", base.Origin)
	}
	var baseBuf bytes.Buffer
	if err := EncodeApplicabilityLogEvent(&baseBuf, base); err != nil {
		t.Fatalf("encode base: %v", err)
	}
	if strings.Contains(baseBuf.String(), `"origin"`) {
		t.Fatalf("empty Origin must be omitted from JSON: %s", baseBuf.String())
	}

	imported := base
	imported.Origin = " IMPORT "
	imported = FinalizeApplicabilityLogEvent(imported)
	if imported.Origin != OriginImport {
		t.Fatalf("normalized Origin = %q, want %q", imported.Origin, OriginImport)
	}
	if r := ValidateApplicabilityLogAppend(imported); r != "" {
		t.Fatalf("valid OriginImport rejected: %s", r)
	}
	if imported.ID == base.ID {
		t.Fatalf("imported origin must yield a distinct content ID from unset origin (%s)", imported.ID)
	}
	var impBuf bytes.Buffer
	if err := EncodeApplicabilityLogEvent(&impBuf, imported); err != nil {
		t.Fatalf("encode imported: %v", err)
	}
	if !strings.Contains(impBuf.String(), `"origin":"import"`) {
		t.Fatalf("expected origin:import in JSON: %s", impBuf.String())
	}
	decoded, issues := DecodeApplicabilityLog(&impBuf)
	if len(issues) != 0 || len(decoded) != 1 || decoded[0].Origin != OriginImport || decoded[0].ID != imported.ID {
		t.Fatalf("round-trip decoded=%+v issues=%+v", decoded, issues)
	}

	bad := base
	bad.Origin = "manual"
	bad = FinalizeApplicabilityLogEvent(bad)
	if r := ValidateApplicabilityLogEvent(bad); !strings.Contains(r, "unknown origin") {
		t.Fatalf("unknown origin validation = %q, want unknown origin error", r)
	}
	if r := ValidateApplicabilityLogAppend(bad); !strings.Contains(r, "unknown origin") {
		t.Fatalf("unknown origin append validation = %q, want unknown origin error", r)
	}

	// Frozen pre-origin log literal: decoding must produce zero issues and
	// re-finalizing/re-encoding must preserve the exact content ID and bytes.
	const legacyID = "ac-5db2ff997d1cf4333626dab519bae1f3"
	const legacyLine = `{"v":1,"id":"ac-5db2ff997d1cf4333626dab519bae1f3","at":"2026-12-07T10:00:00Z","type":"not_applicable_here","group":"synth-3","dimension":"place","place":{"system":"persona","project":"project-orchard"},"by":"user","basis":{"kind":"user_said","source":"S1","ref":"chats/synth-main-u10","day":"2026-12-06","n":1},"reason":"synthetic project exclusion"}`
	legacyDecoded, legacyIssues := DecodeApplicabilityLog(strings.NewReader(legacyLine + "\n"))
	if len(legacyIssues) != 0 || len(legacyDecoded) != 1 {
		t.Fatalf("legacy literal decode = %d events issues=%+v, want 1 event and 0 issues", len(legacyDecoded), legacyIssues)
	}
	if legacyDecoded[0].ID != legacyID || legacyDecoded[0].Origin != "" {
		t.Fatalf("legacy literal decoded id/origin = (%q, %q), want (%q, \"\")", legacyDecoded[0].ID, legacyDecoded[0].Origin, legacyID)
	}
	if refinalized := FinalizeApplicabilityLogEvent(legacyDecoded[0]); refinalized.ID != legacyID {
		t.Fatalf("re-finalized legacy ID = %q, want %q", refinalized.ID, legacyID)
	}
	var reenc bytes.Buffer
	if err := EncodeApplicabilityLogEvent(&reenc, legacyDecoded[0]); err != nil {
		t.Fatalf("re-encode legacy literal: %v", err)
	}
	if reenc.String() != legacyLine+"\n" {
		t.Fatalf("re-encoded legacy literal changed:\nwant: %s\ngot:  %s", legacyLine+"\n", reenc.String())
	}
}

func TestSelectWithAliasesLogOrderAndGradeRules(t *testing.T) {
	evPredAExcl := synthUserNotHere("lr-old-a", Place{System: SystemPersona, Project: "project-orchard"}, "chats/synth-a1")
	evPredBHere := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-06T10:05:00Z", Type: ApplicabilityHereToo, Group: "lr-old-b",
		Dimension: CorrectionDimensionPlace, Place: &Place{System: SystemPersona, Project: "project-orchard"},
		By:    ApplicabilityByUser,
		Basis: ApplicabilityBasis{Kind: BasisUserSaid, Source: "S1", Ref: "chats/synth-b1", Day: "2026-12-06"},
	})
	evPredAReading := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-06T10:06:00Z", Type: ApplicabilityNotHere, Group: "lr-old-a",
		Dimension: CorrectionDimensionActor, Actor: ActorMain,
		By:    ApplicabilityByReading,
		Basis: ApplicabilityBasis{Kind: BasisDraftRuling, Ref: "draft/synth-r1", Day: "2026-12-06"},
	})
	evSuccHere := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-06T10:10:00Z", Type: ApplicabilityHereToo, Group: "lr-succ",
		Dimension: CorrectionDimensionPlace, Place: &Place{System: SystemPersona, Project: "project-orchard"},
		By:    ApplicabilityByUser,
		Basis: ApplicabilityBasis{Kind: BasisUserSaid, Source: "S1", Ref: "chats/synth-s1", Day: "2026-12-06"},
	})
	evOvOldReading := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-06T10:11:00Z", Type: ApplicabilityNotHere, Group: "ov:pattern:aabb",
		Dimension: CorrectionDimensionActor, Actor: ActorMain,
		By:    ApplicabilityByReading,
		Basis: ApplicabilityBasis{Kind: BasisDraftRuling, Ref: "draft/synth-ov1", Day: "2026-12-06"},
	})
	evOvOldHere := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At: "2026-12-06T10:12:00Z", Type: ApplicabilityHereToo, Group: "ov:pattern:aabb",
		Dimension: CorrectionDimensionPlace, Place: &Place{System: SystemPersona, Project: "project-orchard"},
		By:    ApplicabilityByUser,
		Basis: ApplicabilityBasis{Kind: BasisUserSaid, Source: "S1", Ref: "chats/synth-ov2", Day: "2026-12-06"},
	})

	// Order in log: [0]=predAExcl, [1]=predBHere, [2]=predAReading, [3]=succHere, [4]=ovOldReading, [5]=ovOldHere
	log := []ApplicabilityLogEvent{evPredAExcl, evPredBHere, evPredAReading, evSuccHere, evOvOldReading, evOvOldHere}
	idx := NewApplicabilityCorrectionIndex(log)

	// Nil aliases must match Select identically.
	if got, want := idx.SelectWithAliases("lr-succ", DefaultCorrectionGroupID, nil), idx.Select("lr-succ", DefaultCorrectionGroupID); len(got) != len(want) || got[0].Event.ID != want[0].Event.ID {
		t.Fatalf("nil aliases mismatch: got=%+v want=%+v", got, want)
	}

	// Many-to-one merged aliases: predA user exclusion inherited; predB user
	// applies_here_too NOT inherited; predA reading exclusion NOT inherited;
	// successor's own later applies_here_too follows in exact log order.
	aliases := map[string][]CorrectionAlias{
		"lr-succ": {
			{From: "lr-old-a", Kind: CorrectionAliasMerged},
			{From: "lr-old-b", Kind: CorrectionAliasMerged},
		},
		"ov:guardrail:aabb": {
			{From: "ov:pattern:aabb", Kind: CorrectionAliasOneToOne},
		},
	}
	gotMerged := idx.SelectWithAliases("lr-succ", DefaultCorrectionGroupID, aliases)
	if len(gotMerged) != 2 || gotMerged[0].Event.ID != evPredAExcl.ID || gotMerged[1].Event.ID != evSuccHere.ID {
		t.Fatalf("merged alias selection = %+v, want [%s, %s] in log order", gotMerged, evPredAExcl.ID, evSuccHere.ID)
	}

	// Without successor's own applies_here_too, predB's later applies_here_too
	// still must NOT leak onto lr-succ and override predA's user exclusion.
	idxNoSucc := NewApplicabilityCorrectionIndex([]ApplicabilityLogEvent{evPredAExcl, evPredBHere, evPredAReading})
	gotNoSucc := idxNoSucc.SelectWithAliases("lr-succ", DefaultCorrectionGroupID, aliases)
	if len(gotNoSucc) != 1 || gotNoSucc[0].Event.ID != evPredAExcl.ID {
		t.Fatalf("merged without successor = %+v, want only predA user exclusion %s", gotNoSucc, evPredAExcl.ID)
	}

	// 1-to-1 alias inherits both reading-grade and user applies_here_too in exact log order.
	gotOneToOne := SelectClaimsCorrectionsWithAliases(log, idx, "ov:guardrail:aabb", DefaultCorrectionGroupID, aliases)
	if len(gotOneToOne) != 2 || gotOneToOne[0].Event.ID != evOvOldReading.ID || gotOneToOne[1].Event.ID != evOvOldHere.ID {
		t.Fatalf("one-to-one alias selection = %+v, want [%s, %s]", gotOneToOne, evOvOldReading.ID, evOvOldHere.ID)
	}
}
