package exitaudit

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Every value here is synthetic: synth-* ids and garden, library and kitchen
// sentences.

const auditToday = "2026-12-07"

func synthEntry(id, text string) *entry.Entry {
	return &entry.Entry{
		ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.Behavior,
		Text: text, First: "2026-12-01", Last: "2026-12-01",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-said-" + id, Day: "2026-12-01",
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}},
	}
}

func entriesOf(es ...*entry.Entry) map[string]*entry.Entry {
	m := map[string]*entry.Entry{}
	for _, e := range es {
		m[e.ID] = e
	}
	return m
}

func perTurn(lines ...Line) Exit {
	return Exit{
		Name:  "per_turn",
		Facts: settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona}, MainConversation: true, Actor: settle.ActorMain, Now: auditToday},
		Room:  1400,
		Lines: lines,
	}
}

func line(id, text string, entries ...string) Line {
	return Line{ID: id, Text: text, Entries: entries}
}

func synthEvent(id, group string, by settle.ApplicabilityLogBy, typ settle.ApplicabilityCorrectionType) settle.ApplicabilityLogEvent {
	ev := settle.ApplicabilityLogEvent{
		V: settle.ApplicabilityLogVersion, ID: id, At: "2026-12-06T10:00:00Z", Type: typ, Group: group, By: by,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-said-" + id, Day: "2026-12-06"},
	}
	if by == settle.ApplicabilityByReading {
		ev.Basis = settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "notes/synth-row-" + id, Day: "2026-12-06"}
	}
	return ev
}

func actorMainNarrowing(id, group string, by settle.ApplicabilityLogBy) settle.ApplicabilityLogEvent {
	ev := synthEvent(id, group, by, settle.ApplicabilityNotHere)
	ev.Dimension = settle.CorrectionDimensionActor
	ev.Actor = settle.ActorMain
	return ev
}

func placeEvent(id, group string, typ settle.ApplicabilityCorrectionType, p settle.Place) settle.ApplicabilityLogEvent {
	ev := synthEvent(id, group, settle.ApplicabilityByUser, typ)
	ev.Dimension = settle.CorrectionDimensionPlace
	ev.Place = &p
	return ev
}

func hasFailure(r Report, check string, n int) bool {
	for _, f := range r.Failures {
		if f.Check == check {
			return f.Count == n
		}
	}
	return n == 0
}

func TestRunPerTurnReadings(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	library := synthEntry("synth-library", "Return library books on Fridays.")
	kitchen := synthEntry("synth-kitchen", "Wipe the kitchen counter after baking.")
	lines := []Line{
		line("synth-garden", "Water the garden beds before noon.", "synth-garden"),
		line("synth-library", "Return library books on Fridays.", "synth-library"),
		line("lr-synth-1", "Tidy the garden shed and the kitchen.", "synth-garden", "synth-kitchen"),
		line("pc-synth-1", "Likes quiet library mornings."),
	}
	rep := Run(Input{
		Today:   auditToday,
		Exits:   []Exit{perTurn(lines...)},
		Entries: entriesOf(garden, library, kitchen),
		Log:     []settle.ApplicabilityLogEvent{actorMainNarrowing("ac-synth-1", "synth-library", settle.ApplicabilityByUser)},
	})
	x := rep.Exits[0]
	wantBytes := 0
	for _, l := range lines {
		wantBytes += len(l.Text) + 1
	}
	if x.Lines != 4 || x.Bytes != wantBytes || x.Room != 1400 {
		t.Fatalf("measure: lines %d bytes %d (want %d) room %d", x.Lines, x.Bytes, wantBytes, x.Room)
	}
	if len(x.Mismatch) != 1 || x.Mismatch[0].Line != "synth-library" || x.Mismatch[0].Reason != string(settle.HideActorCorrected) {
		t.Fatalf("mismatch: %+v", x.Mismatch)
	}
	if len(x.Unchecked) != 1 || x.Unchecked[0] != "pc-synth-1" || x.Checked != 3 {
		t.Fatalf("checked %d unchecked %v", x.Checked, x.Unchecked)
	}
	if rep.LinesChecked != 3 || rep.LinesUnchecked != 1 || rep.ReadingsFit || rep.Pass {
		t.Fatalf("summary: %d/%d fit=%v pass=%v", rep.LinesChecked, rep.LinesUnchecked, rep.ReadingsFit, rep.Pass)
	}
	if !hasFailure(rep, CheckMismatch, 1) || !hasFailure(rep, CheckUnchecked, 1) || len(x.MemberDetail) != 0 {
		t.Fatalf("failures %+v detail %+v", rep.Failures, x.MemberDetail)
	}
	// The user's narrowing still holds: no regression.
	if rep.Regression.Answers != 1 || len(rep.Regression.Violations) != 0 || rep.Regression.Probes != 1 {
		t.Fatalf("regression: %+v", rep.Regression)
	}
	if rep.LineStatsProvided || rep.LineStats != nil {
		t.Fatalf("line stats reported without input")
	}
}

func TestRunUncheckedLineKeepsReadingsFromFitting(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	in := Input{Today: auditToday, Entries: entriesOf(garden)}
	in.Exits = []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"))}
	rep := Run(in)
	if !rep.Pass || !rep.ReadingsFit || rep.LinesChecked != 1 || rep.LinesUnchecked != 0 || len(rep.Failures) != 0 {
		t.Fatalf("clean run: %+v", rep)
	}
	// One line with nothing under it, and an empty line: both unchecked,
	// the readings do not fit and the audit fails.
	in.Exits = []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"), line("pc-synth-2", "Enjoys the kitchen radio."), line("synth-garden", " "))}
	rep = Run(in)
	if rep.Pass || rep.ReadingsFit || rep.LinesUnchecked != 2 || !hasFailure(rep, CheckUnchecked, 2) || rep.Exits[0].Lines != 3 {
		t.Fatalf("unchecked run: pass=%v fit=%v unchecked=%d failures=%+v", rep.Pass, rep.ReadingsFit, rep.LinesUnchecked, rep.Failures)
	}
	// No line read at all: neither fits nor passes.
	in.Exits = []Exit{perTurn()}
	rep = Run(in)
	if rep.Pass || rep.ReadingsFit || !hasFailure(rep, CheckNothingChecked, 1) {
		t.Fatalf("empty run: pass=%v fit=%v failures=%+v", rep.Pass, rep.ReadingsFit, rep.Failures)
	}
	// An exit that could not be built counts as one unchecked line.
	in.Exits = []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"))}
	in.Skipped = []Skipped{{Name: "exit_files", Why: "synthetic"}}
	rep = Run(in)
	if rep.Pass || rep.ReadingsFit || rep.LinesUnchecked != 1 || len(rep.Skipped) != 1 {
		t.Fatalf("skipped run: %+v", rep)
	}
}

// Lines resting on no entry are listed and checked for references only; a
// never-quote list is counted and not read.
func TestRunLinesWithoutEntryAndQuoteList(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	quotes := Exit{Name: "never_quote", QuoteList: true, Lines: []Line{{Text: "the shed is here"}, {Text: ""}}}
	rep := Run(Input{Today: auditToday, Entries: entriesOf(garden), Exits: []Exit{
		perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"), Line{Text: "Kitchen tools are kept here."}),
		quotes,
	}})
	x, q := rep.Exits[0], rep.Exits[1]
	if x.Lines != 2 || x.Checked != 1 || len(x.Unchecked) != 0 || len(x.NoEntry) != 1 || rep.LinesWithoutEntry != 1 {
		t.Fatalf("no-entry line: %+v", x)
	}
	if len(x.Dangling) != 1 || x.Dangling[0].Line != "Kitchen tools are kept here." || x.Dangling[0].Detail != "here" {
		t.Fatalf("dangling: %+v", x.Dangling)
	}
	if q.Lines != 2 || q.Checked != 0 || len(q.Unchecked) != 0 || len(q.Dangling) != 0 || len(q.NoEntry) != 0 {
		t.Fatalf("quote list: %+v", q)
	}
	if rep.LinesUnchecked != 0 || !hasFailure(rep, CheckDangling, 1) {
		t.Fatalf("summary: %+v", rep)
	}
}

func TestRunConditionDropped(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	garden.Exception = "unless it rained overnight"
	library := synthEntry("synth-library", "Return library books on Fridays.")
	library.Situation = "when the reading room is closed"
	kitchen := synthEntry("synth-kitchen", "Wipe the kitchen counter after baking.")
	kitchen.Exception = "unless the oven is still on"
	rep := Run(Input{Today: auditToday, Entries: entriesOf(garden, library, kitchen), Exits: []Exit{perTurn(
		line("synth-garden", "Water the garden beds before noon.", "synth-garden"),
		line("synth-library", "Return library books on Fridays.", "synth-library"),
		line("synth-kitchen", "Wipe the kitchen counter after baking.（例外：unless the oven is still on）", "synth-kitchen"),
	)}})
	got := map[string]string{}
	for _, f := range rep.Exits[0].ConditionDropped {
		got[f.Line] = f.Detail
	}
	if len(got) != 2 || got["synth-garden"] != "exception" || got["synth-library"] != "situation" {
		t.Fatalf("condition dropped: %+v", rep.Exits[0].ConditionDropped)
	}
	if !hasFailure(rep, CheckConditionDropped, 2) {
		t.Fatalf("failures: %+v", rep.Failures)
	}
}

func TestRunExpiredLine(t *testing.T) {
	garden := synthEntry("synth-garden", "Cover the garden beds this autumn.")
	garden.Vt = &entry.ValidTime{F: "2026-09-01", T: "2026-11-20", P: entry.VTPrecDay, B: entry.VTBasisStated}
	rep := Run(Input{Today: auditToday, Entries: entriesOf(garden), Exits: []Exit{perTurn(
		line("synth-garden", "Cover the garden beds this autumn.", "synth-garden"),
	)}})
	x := rep.Exits[0]
	if len(x.Expired) != 1 || x.Expired[0].Line != "synth-garden" || len(x.Mismatch) != 0 {
		t.Fatalf("expired %+v mismatch %+v", x.Expired, x.Mismatch)
	}
	if !hasFailure(rep, CheckExpired, 1) || rep.Pass || rep.ReadingsFit {
		t.Fatalf("failures: %+v fit=%v", rep.Failures, rep.ReadingsFit)
	}
}

func TestDanglingPhrases(t *testing.T) {
	for _, c := range []struct {
		text   string
		phrase string
		marked bool
	}{
		{"Keep the kitchen tidy in this workspace.", "this workspace", false},
		{"在本系统（出处不明）里给花园浇水。", "本系统", true},
		{"Water the beds in this system (source place unspecified).", "this system", true},
		{"The garden gate is here.", "here", false},
		{"图书馆的书放在这里。", "这里", false},
		{"Adhere to the library quiet hours.", "", false},
		{"Somewhere in the kitchen there is a timer.", "", false},
		{"Sweep the garden path.", "", false},
		{"把花园工具放回本仓库（出处不明）。", "本仓库", true},
		{"这边（出处不明）有一个厨房计时器。", "（出处不明）", true},
		{"Water this repo first (Source Place Unspecified).", "this repo", true},
		{"The shed key hangs by the door (SOURCE PLACE UNSPECIFIED).", "(source place unspecified)", true},
		{"Bake on this machine only.", "this machine", false},
		{"这台机器上的图书馆目录。", "这台机器", false},
		{"Read the repository notes in the library.", "", false},
	} {
		p, marked := danglingPhrase(c.text)
		if p != c.phrase || marked != c.marked {
			t.Errorf("%q: got %q/%v want %q/%v", c.text, p, marked, c.phrase, c.marked)
		}
	}
}

func TestRunDanglingCountsMarkedLines(t *testing.T) {
	garden := synthEntry("synth-garden", "Keep the kitchen tidy in this workspace.")
	library := synthEntry("synth-library", "在本系统（出处不明）里给花园浇水。")
	rep := Run(Input{Today: auditToday, Entries: entriesOf(garden, library), Exits: []Exit{perTurn(
		line("synth-garden", "Keep the kitchen tidy in this workspace.", "synth-garden"),
		line("synth-library", "在本系统（出处不明）里给花园浇水。", "synth-library"),
	)}})
	x := rep.Exits[0]
	if len(x.Dangling) != 1 || len(x.DanglingMarked) != 1 || x.DanglingMarked[0].Line != "synth-library" {
		t.Fatalf("dangling %+v marked %+v", x.Dangling, x.DanglingMarked)
	}
	// A line with the unresolved-place note still counts as dangling.
	if !hasFailure(rep, CheckDangling, 2) || rep.Pass {
		t.Fatalf("failures: %+v", rep.Failures)
	}
}

func TestLogReportGradesAndBases(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	phone := actorMainNarrowing("ac-synth-p", "synth-garden", settle.ApplicabilityByUser)
	phone.Basis = settle.ApplicabilityBasis{Kind: settle.BasisPhoneConfirmed, Ref: "phone/synth-confirm-1", Day: "2026-12-06"}
	chat := actorMainNarrowing("ac-synth-c", "synth-garden", settle.ApplicabilityByUser)
	chat.Basis.Source = entry.SrcChat
	relayed := actorMainNarrowing("ac-synth-r", "synth-garden", settle.ApplicabilityByUser)
	relayed.Basis.Kind = settle.BasisSupervisorRelayed
	said := actorMainNarrowing("ac-synth-s", "synth-garden", settle.ApplicabilityByUser)
	reading := actorMainNarrowing("ac-synth-d", "synth-gone", settle.ApplicabilityByReading)
	readingRevoke := synthEvent("ac-synth-x", "synth-garden", settle.ApplicabilityByReading, settle.ApplicabilityRevoke)
	readingRevoke.Revokes = "ac-synth-s"
	periodic := actorMainNarrowing("ac-synth-w", "synth-garden", settle.ApplicabilityByPeriodic)
	rep := Run(Input{
		Today:     auditToday,
		Entries:   entriesOf(garden),
		Log:       []settle.ApplicabilityLogEvent{phone, chat, relayed, said, reading, readingRevoke, periodic},
		LogIssues: []settle.ApplicabilityLogIssue{{Line: 3, Reason: "bad json"}, {Line: 9, Reason: "line too long", Stopped: true}},
	})
	l := rep.Log
	if l.Events != 7 || l.User != 4 || l.Reading != 2 || l.Periodic != 1 || l.ReadingRevokesOfUser != 1 {
		t.Fatalf("grades: %+v", l)
	}
	if len(l.UserNotMain) != 1 || l.UserNotMain[0].Event != "ac-synth-c" {
		t.Fatalf("user not main: %+v", l.UserNotMain)
	}
	if len(l.SupervisorRelayed) != 1 || l.SupervisorRelayed[0].Event != "ac-synth-r" {
		t.Fatalf("relayed: %+v", l.SupervisorRelayed)
	}
	if len(l.MissingGroups) != 1 || l.MissingGroups[0].Group != "synth-gone" {
		t.Fatalf("missing groups: %+v", l.MissingGroups)
	}
	if len(l.Unreadable) != 2 || !l.Stopped {
		t.Fatalf("unreadable: %+v stopped=%v", l.Unreadable, l.Stopped)
	}
	if !hasFailure(rep, CheckLogUnreadable, 2) || !hasFailure(rep, CheckGroupMissing, 1) {
		t.Fatalf("failures: %+v", rep.Failures)
	}
	// The reading revoke of a user event does not retire it; the reading
	// event is never a standard answer.
	if rep.Regression.Answers != 4 {
		t.Fatalf("answers: %d", rep.Regression.Answers)
	}
}

func TestRegressionRevokedAnswerIsDropped(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	n := actorMainNarrowing("ac-synth-1", "synth-garden", settle.ApplicabilityByUser)
	rv := synthEvent("ac-synth-2", "synth-garden", settle.ApplicabilityByUser, settle.ApplicabilityRevoke)
	rv.Revokes = "ac-synth-1"
	rep := Run(Input{Today: auditToday, Entries: entriesOf(garden), Log: []settle.ApplicabilityLogEvent{n, rv}})
	if rep.Regression.Answers != 0 || rep.Regression.Probes != 0 {
		t.Fatalf("revoked answer still checked: %+v", rep.Regression)
	}
	// Revoking the revoke brings the answer back.
	rv2 := synthEvent("ac-synth-3", "synth-garden", settle.ApplicabilityByUser, settle.ApplicabilityRevoke)
	rv2.Revokes = "ac-synth-2"
	rep = Run(Input{Today: auditToday, Entries: entriesOf(garden), Log: []settle.ApplicabilityLogEvent{n, rv, rv2}})
	if rep.Regression.Answers != 1 || len(rep.Regression.Violations) != 0 {
		t.Fatalf("restored answer: %+v", rep.Regression)
	}
}

func TestRegressionLaterAnswerSupersedes(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	alpha := settle.Place{System: settle.SystemPersona, Project: "project-alpha"}
	root := settle.Place{System: settle.SystemPersona}
	rep := Run(Input{Today: auditToday, Entries: entriesOf(garden), Log: []settle.ApplicabilityLogEvent{
		placeEvent("ac-synth-1", "synth-garden", settle.ApplicabilityNotHere, alpha),
		placeEvent("ac-synth-2", "synth-garden", settle.ApplicabilityHereToo, root),
	}})
	if rep.Regression.Answers != 2 || rep.Regression.Superseded != 1 || len(rep.Regression.Violations) != 0 {
		t.Fatalf("superseded: %+v", rep.Regression)
	}
}

// The user changing their mind at a place whose coordinates leave the space
// out is a change of mind, not a regression.
func TestRegressionChangeOfMindAtAProject(t *testing.T) {
	alpha := settle.Place{System: settle.SystemPersona, Project: "project-alpha"}
	deep := settle.Place{System: settle.SystemPersona, Space: "garden-shed", Project: "project-alpha", Task: "t1"}
	for name, log := range map[string][]settle.ApplicabilityLogEvent{
		"same project": {
			placeEvent("ac-synth-1", "synth-garden", settle.ApplicabilityNotHere, alpha),
			placeEvent("ac-synth-2", "synth-garden", settle.ApplicabilityHereToo, alpha),
		},
		"everywhere then one project": {
			func() settle.ApplicabilityLogEvent {
				ev := synthEvent("ac-synth-1", "synth-garden", settle.ApplicabilityByUser, settle.ApplicabilityNotHere)
				ev.Dimension, ev.All = settle.CorrectionDimensionPlace, true
				return ev
			}(),
			placeEvent("ac-synth-2", "synth-garden", settle.ApplicabilityHereToo, alpha),
		},
		"a task under the project": {
			placeEvent("ac-synth-1", "synth-garden", settle.ApplicabilityNotHere, deep),
			placeEvent("ac-synth-2", "synth-garden", settle.ApplicabilityHereToo, alpha),
		},
	} {
		garden := synthEntry("synth-garden", "Water the garden beds before noon.")
		rep := Run(Input{Today: auditToday, Entries: entriesOf(garden), Log: log})
		g := rep.Regression
		if g.Answers != 2 || g.Superseded < 1 || len(g.Violations) != 0 || len(g.Unverifiable) != 0 {
			t.Errorf("%s: %+v", name, g)
		}
	}
}

// An exclusion of a named place is not lifted in the main conversation by a
// later "applies here too" at a project under it: the main conversation is
// still read against the earlier answer.
func TestRegressionNamedExclusionStandsInMainConversation(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	root := settle.Place{System: settle.SystemPersona}
	alpha := settle.Place{System: settle.SystemPersona, Project: "project-alpha"}
	rep := Run(Input{Today: auditToday, Entries: entriesOf(garden), Log: []settle.ApplicabilityLogEvent{
		placeEvent("ac-synth-1", "synth-garden", settle.ApplicabilityNotHere, root),
		placeEvent("ac-synth-2", "synth-garden", settle.ApplicabilityHereToo, alpha),
	}})
	g := rep.Regression
	// The exclusion is read at the main conversation and at a project under
	// the system, the later answer at alpha: three readings, none skipped.
	if g.Answers != 2 || g.Superseded != 0 || g.Probes != 3 || len(g.Violations) != 0 || len(g.Unverifiable) != 0 {
		t.Fatalf("named exclusion: %+v", g)
	}
}

// A revoked answer followed by the opposite answer: only the later one is a
// standard answer.
func TestRegressionRevokeThenOpposite(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	alpha := settle.Place{System: settle.SystemPersona, Project: "project-alpha"}
	n := placeEvent("ac-synth-1", "synth-garden", settle.ApplicabilityNotHere, alpha)
	rv := synthEvent("ac-synth-2", "synth-garden", settle.ApplicabilityByUser, settle.ApplicabilityRevoke)
	rv.Revokes = "ac-synth-1"
	h := placeEvent("ac-synth-3", "synth-garden", settle.ApplicabilityHereToo, alpha)
	rep := Run(Input{Today: auditToday, Entries: entriesOf(garden), Log: []settle.ApplicabilityLogEvent{n, rv, h}})
	g := rep.Regression
	if g.Answers != 1 || g.Probes != 1 || g.Superseded != 0 || len(g.Violations) != 0 {
		t.Fatalf("revoke then opposite: %+v", g)
	}
}

// A place answer and an actor answer in one group are each read in their
// own dimension.
func TestRegressionBothDimensionsInOneGroup(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	alpha := settle.Place{System: settle.SystemPersona, Project: "project-alpha"}
	worker := synthEvent("ac-synth-2", "synth-garden", settle.ApplicabilityByUser, settle.ApplicabilityNotHere)
	worker.Dimension, worker.Actor = settle.CorrectionDimensionActor, settle.ActorWorker
	rep := Run(Input{Today: auditToday, Entries: entriesOf(garden), Log: []settle.ApplicabilityLogEvent{
		placeEvent("ac-synth-1", "synth-garden", settle.ApplicabilityNotHere, alpha), worker,
	}})
	g := rep.Regression
	if g.Answers != 2 || g.Probes != 2 || len(g.Violations) != 0 || len(g.Undetermined) != 0 || len(g.Unverifiable) != 0 {
		t.Fatalf("two dimensions: %+v", g)
	}
}

// The sessions an answer implies but does not name are read too: a bare
// system as its main conversation and a project in it, "everywhere" also in
// another system.
func TestRegressionProbes(t *testing.T) {
	a := newAuditor(Input{Today: auditToday})
	root := settle.Place{System: settle.SystemPersona}
	got := a.probes(placeEvent("ac-synth-1", "g", settle.ApplicabilityHereToo, root), settle.CorrectionDimensionPlace, []settle.Place{root})
	if len(got) != 2 || !got[0].MainConversation || got[0].Place.System != settle.SystemPersona ||
		got[1].MainConversation || got[1].Place.Project != probeProject || got[1].Place.System != settle.SystemPersona {
		t.Fatalf("bare system probes: %+v", got)
	}
	all := synthEvent("ac-synth-2", "g", settle.ApplicabilityByUser, settle.ApplicabilityHereToo)
	all.Dimension, all.All = settle.CorrectionDimensionPlace, true
	alpha := settle.Place{System: settle.SystemPersona, Project: "project-alpha"}
	got = a.probes(all, settle.CorrectionDimensionPlace, []settle.Place{alpha})
	if len(got) != 3 || !got[0].MainConversation || got[1].Place != alpha || got[2].Place.System != probeSystem || got[2].Place.Project != probeProject {
		t.Fatalf("everywhere probes: %+v", got)
	}
}

// An answer that names no session, or acts on a dimension the replay does
// not know, cannot be checked: it is unverifiable, never a silent pass.
func TestRegressionUncheckableAnswers(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	bare := synthEvent("ac-synth-1", "synth-garden", settle.ApplicabilityByUser, settle.ApplicabilityNotHere)
	bare.Dimension = settle.CorrectionDimensionPlace
	odd := synthEvent("ac-synth-2", "synth-garden", settle.ApplicabilityByUser, settle.ApplicabilityHereToo)
	odd.Dimension = "weather"
	rep := Run(Input{Today: auditToday, Entries: entriesOf(garden), Log: []settle.ApplicabilityLogEvent{bare, odd}})
	u := rep.Regression.Unverifiable
	if len(u) != 2 || u[0].Why != whyNoSession || u[1].Why != whyUnknownDimension || !hasFailure(rep, CheckUnverifiable, 2) {
		t.Fatalf("uncheckable: %+v", u)
	}
}

// A line resting on several entries is shown while one of them is; each
// member's own reading is listed. When every member is stopped, so is the
// line. Their conditions are checked on the line.
func TestRunMembersPartlyAndWhollyHidden(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	library := synthEntry("synth-library", "Return library books on Fridays.")
	kitchen := synthEntry("synth-kitchen", "Wipe the kitchen counter after baking.")
	kitchen.Exception = "unless the oven is still on"
	kitchen.Situations = []string{"when guests visit"}
	in := Input{Today: auditToday, Entries: entriesOf(garden, library, kitchen), Exits: []Exit{perTurn(
		line("lr-synth-1", "Tidy the garden and return the books.", "synth-garden", "synth-library"),
		line("lr-synth-2", "Wipe the kitchen counter.", "synth-kitchen"),
	)}}
	in.Log = []settle.ApplicabilityLogEvent{actorMainNarrowing("ac-synth-1", "synth-library", settle.ApplicabilityByUser)}
	x := Run(in).Exits[0]
	if len(x.Mismatch) != 0 || len(x.MemberDetail) != 1 || x.MemberDetail[0].Detail != "synth-library:"+string(settle.HideActorCorrected) {
		t.Fatalf("partly hidden: mismatch %+v detail %+v", x.Mismatch, x.MemberDetail)
	}
	if len(x.ConditionDropped) != 1 || x.ConditionDropped[0].Line != "lr-synth-2" || x.ConditionDropped[0].Entries[0] != "synth-kitchen" ||
		x.ConditionDropped[0].Detail != "exception,situations" {
		t.Fatalf("member conditions: %+v", x.ConditionDropped)
	}
	if len(x.ContractMismatch) != 0 {
		t.Fatalf("partly hidden, contract mismatch: %+v", x.ContractMismatch)
	}
	in.Log = append(in.Log, actorMainNarrowing("ac-synth-2", "synth-garden", settle.ApplicabilityByUser))
	rep := Run(in)
	x = rep.Exits[0]
	if len(x.Mismatch) != 1 || x.Mismatch[0].Line != "lr-synth-1" || x.Mismatch[0].Reason != string(settle.HideActorCorrected) {
		t.Fatalf("wholly hidden: %+v", x.Mismatch)
	}
	// Read side by side without the members' own corrections, as the exits
	// read it before they are wired to the contract, the line is shown: the
	// difference is listed apart and does not fail the audit by itself.
	want := "contract=hidden:" + string(settle.HideActorCorrected) + " exit=shown"
	if len(x.ContractMismatch) != 1 || x.ContractMismatch[0].Line != "lr-synth-1" || x.ContractMismatch[0].Detail != want || rep.MembersContractMismatch != 1 {
		t.Fatalf("contract mismatch: %+v", x.ContractMismatch)
	}
	for _, fl := range rep.Failures {
		if fl.Check == "members_contract_mismatch" {
			t.Fatalf("contract mismatch counted as a failure: %+v", rep.Failures)
		}
	}
}

// A class entry with members is read from its live members, not from its
// own fields; one without a live member is unchecked.
func TestRunClassEntryReadsItsMembers(t *testing.T) {
	a := synthEntry("synth-kitchen-a", "Wipe the counter after baking.")
	b := synthEntry("synth-kitchen-b", "Wipe the counter after slicing bread.")
	class := synthEntry("synth-kitchen", "Wipe the kitchen counter after using it.")
	class.Grain, class.Members = entry.Class, []string{"synth-kitchen-a", "synth-kitchen-b"}
	gone := synthEntry("synth-garden", "Water the garden beds.")
	gone.Grain, gone.Members = entry.Class, []string{"synth-garden-missing"}
	in := Input{Today: auditToday, Entries: entriesOf(a, b, class, gone), Exits: []Exit{perTurn(
		line("synth-kitchen", "Wipe the kitchen counter after using it.", "synth-kitchen"),
		line("synth-garden", "Water the garden beds.", "synth-garden"),
	)}}
	in.Log = []settle.ApplicabilityLogEvent{actorMainNarrowing("ac-synth-1", "synth-kitchen-a", settle.ApplicabilityByUser)}
	x := Run(in).Exits[0]
	if x.Checked != 1 || len(x.Unchecked) != 1 || x.Unchecked[0] != "synth-garden" {
		t.Fatalf("checked %d unchecked %v", x.Checked, x.Unchecked)
	}
	if len(x.Mismatch) != 0 || len(x.MemberDetail) != 1 || x.MemberDetail[0].Detail != "synth-kitchen-a:"+string(settle.HideActorCorrected) {
		t.Fatalf("one member hidden: %+v %+v", x.Mismatch, x.MemberDetail)
	}
	if len(x.ContractMismatch) != 0 {
		t.Fatalf("one member hidden, contract mismatch: %+v", x.ContractMismatch)
	}
	in.Log = append(in.Log, actorMainNarrowing("ac-synth-2", "synth-kitchen-b", settle.ApplicabilityByUser))
	x = Run(in).Exits[0]
	if len(x.Mismatch) != 1 || x.Mismatch[0].Line != "synth-kitchen" {
		t.Fatalf("every member hidden: %+v", x.Mismatch)
	}
	// The exits read the class entry from its own fields, which nobody
	// corrected: shown there.
	if len(x.ContractMismatch) != 1 || x.ContractMismatch[0].Detail != "contract=hidden:"+string(settle.HideActorCorrected)+" exit=shown" {
		t.Fatalf("contract mismatch: %+v", x.ContractMismatch)
	}
}

// An abstract entry is read through its class down to the class's actions;
// the class's own fields are never read. When every action is excluded the
// line is not let through, and a live class whose members are missing
// synthesizes an unstated reading (NoGroupUnstated) instead of hiding as a
// place mismatch.
func TestRunAbstractReadsTwoLevels(t *testing.T) {
	a := synthEntry("synth-shelf-a", "Shelve the returned library books by noon.")
	b := synthEntry("synth-shelf-b", "Shelve the new library books by evening.")
	class := synthEntry("synth-shelf", "Shelve library books the same day.")
	class.Grain, class.Members = entry.Class, []string{"synth-shelf-a", "synth-shelf-b"}
	abs := synthEntry("synth-tidy", "Keep the library tidy.")
	abs.Grain, abs.Members = entry.Abstract, []string{"synth-shelf"}
	hollow := synthEntry("synth-hollow", "Sort the kitchen drawers.")
	hollow.Grain, hollow.Members = entry.Class, []string{"synth-drawer-gone"}
	abs2 := synthEntry("synth-kitchen-tidy", "Keep the kitchen tidy.")
	abs2.Grain, abs2.Members = entry.Abstract, []string{"synth-hollow"}
	in := Input{Today: auditToday, Entries: entriesOf(a, b, class, abs, hollow, abs2), Exits: []Exit{perTurn(
		line("synth-tidy", "Keep the library tidy.", "synth-tidy"),
		line("synth-kitchen-tidy", "Keep the kitchen tidy.", "synth-kitchen-tidy"),
	)}}
	in.Log = []settle.ApplicabilityLogEvent{actorMainNarrowing("ac-synth-1", "synth-shelf-a", settle.ApplicabilityByUser)}
	x := Run(in).Exits[0]
	if x.Checked != 2 || len(x.Mismatch) != 0 {
		t.Fatalf("one action excluded: checked %d mismatch %+v", x.Checked, x.Mismatch)
	}
	if x.NoGroupByReason[settle.NoGroupUnstated] != 1 || len(x.NoGroupUnstatedIDs) != 1 || x.NoGroupUnstatedIDs[0] != "synth-kitchen-tidy" {
		t.Fatalf("hollow live container should record NoGroupUnstated: reasons=%+v ids=%+v", x.NoGroupByReason, x.NoGroupUnstatedIDs)
	}
	in.Log = append(in.Log, actorMainNarrowing("ac-synth-2", "synth-shelf-b", settle.ApplicabilityByUser))
	x = Run(in).Exits[0]
	got := map[string]string{}
	for _, m := range x.Mismatch {
		got[m.Line] = m.Reason
	}
	if len(got) != 1 || got["synth-tidy"] != string(settle.HideActorCorrected) {
		t.Fatalf("every action excluded: %+v", x.Mismatch)
	}
	detail := map[string]string{}
	for _, d := range x.MemberDetail {
		detail[d.Line] = d.Detail
	}
	if detail["synth-tidy"] != "synth-shelf:"+string(settle.HideActorCorrected) {
		t.Fatalf("member detail: %+v", x.MemberDetail)
	}
	mism := map[string]string{}
	for _, c := range x.ContractMismatch {
		mism[c.Line] = c.Detail
	}
	if mism["synth-tidy"] != "contract=hidden:"+string(settle.HideActorCorrected)+" exit=shown" {
		t.Fatalf("contract mismatch: %+v", x.ContractMismatch)
	}
}

// A later change that rewrites an entry into a new one (the old one merged
// away) leaves the user's past correction with nothing to hold on: it is
// caught and reported with its session, and the run fails.
// projectExit is an exit read in a project other than the one the synthetic
// entries are scoped to.
func projectExit(lines ...Line) Exit {
	return Exit{
		Name:  "project_beta",
		Facts: settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona, Project: "project-beta"}, Actor: settle.ActorMain, Now: auditToday},
		Room:  1400,
		Lines: lines,
	}
}

func projectScoped(id, text string, personFact bool) *entry.Entry {
	e := synthEntry(id, text)
	e.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}}
	if personFact {
		e.MemoryClass = entry.ClassCoreProfile
	}
	return e
}

// A member that is a fact about the user follows the user: its project
// scope is only where it was seen, so it is still carried in another
// project. Whether it is such a fact is read from the member's own entry.
func TestRunPersonFactMemberCarriedInAnotherProject(t *testing.T) {
	shed := projectScoped("synth-shed", "Synthetic placeholder fact about the garden shed.", true)
	shelf := projectScoped("synth-shelf", "Shelve the returned library books by noon.", false)
	in := Input{Today: auditToday, Base: settle.ClaimsContext{KnownProjects: []string{"project-alpha", "project-beta"}},
		Entries: entriesOf(shed, shelf), Exits: []Exit{projectExit(
			line("lr-synth-shed", "Garden shed and library shelves.", "synth-shed", "synth-shelf"),
		)}}
	x := Run(in).Exits[0]
	if x.Checked != 1 || len(x.Mismatch) != 0 || len(x.ContractMismatch) != 0 {
		t.Fatalf("person-fact member: checked %d mismatch %+v contract %+v", x.Checked, x.Mismatch, x.ContractMismatch)
	}
	if len(x.MemberDetail) != 1 || !strings.HasPrefix(x.MemberDetail[0].Detail, "synth-shelf:") {
		t.Fatalf("only the project-scoped rule is hidden here: %+v", x.MemberDetail)
	}
	// The same member read as an ordinary entry stays in its project.
	in.Entries = entriesOf(projectScoped("synth-shed", "Synthetic placeholder fact about the garden shed.", false), shelf)
	x = Run(in).Exits[0]
	if len(x.Mismatch) != 1 || x.Mismatch[0].Line != "lr-synth-shed" {
		t.Fatalf("without the person fact: %+v", x.Mismatch)
	}
}

// The single-entry reading takes whether the entry is a fact about the user
// from the entry itself, as wide as before the audit stopped setting it.
func TestRunPersonFactEntryCarriedInAnotherProject(t *testing.T) {
	shed := projectScoped("synth-shed", "Synthetic placeholder fact about the garden shed.", true)
	in := Input{Today: auditToday, Base: settle.ClaimsContext{KnownProjects: []string{"project-alpha", "project-beta"}},
		Entries: entriesOf(shed), Exits: []Exit{projectExit(
			line("synth-shed", "Synthetic placeholder fact about the garden shed.", "synth-shed"),
		)}}
	x := Run(in).Exits[0]
	if x.Checked != 1 || len(x.Mismatch) != 0 || len(x.ContractMismatch) != 0 {
		t.Fatalf("person-fact entry: checked %d mismatch %+v contract %+v", x.Checked, x.Mismatch, x.ContractMismatch)
	}
	in.Entries = entriesOf(projectScoped("synth-shed", "Synthetic placeholder fact about the garden shed.", false))
	x = Run(in).Exits[0]
	if len(x.Mismatch) != 1 || x.Mismatch[0].Line != "synth-shed" {
		t.Fatalf("without the person fact: %+v", x.Mismatch)
	}
}

func TestRegressionCatchesRewrittenEntry(t *testing.T) {
	old := synthEntry("synth-library", "Return library books on Fridays.")
	old.MergedInto = "synth-library-rw"
	rewritten := synthEntry("synth-library-rw", "Return library books every Friday.")
	rep := Run(Input{
		Today:   auditToday,
		Entries: entriesOf(old, rewritten),
		Exits:   []Exit{perTurn(line("synth-library-rw", "Return library books every Friday.", "synth-library-rw"))},
		Log:     []settle.ApplicabilityLogEvent{actorMainNarrowing("ac-synth-1", "synth-library", settle.ApplicabilityByUser)},
	})
	u := rep.Regression.Unverifiable
	if len(u) != 1 || u[0].Event != "ac-synth-1" || u[0].Group != "synth-library" || u[0].Session == nil || u[0].Session.Actor != settle.ActorMain || u[0].Expect != "hidden" {
		t.Fatalf("unverifiable: %+v", u)
	}
	if rep.Pass || !hasFailure(rep, CheckUnverifiable, 1) || !hasFailure(rep, CheckGroupMissing, 1) {
		t.Fatalf("failures: %+v", rep.Failures)
	}
}

func TestVerdictReadsOnlyTheAnswersDimension(t *testing.T) {
	shown := settle.MatchResult{Shown: true}
	hid := func(r settle.HideReason) settle.MatchResult { return settle.MatchResult{Reason: r} }
	place := settle.CorrectionDimensionPlace
	actor := settle.CorrectionDimensionActor
	ans := func(dim settle.CorrectionDimension, typ settle.ApplicabilityCorrectionType) answer {
		return answer{ev: settle.ApplicabilityLogEvent{Type: typ}, dim: dim}
	}
	for _, c := range []struct {
		dim  settle.CorrectionDimension
		typ  settle.ApplicabilityCorrectionType
		m    settle.MatchResult
		want string
	}{
		{place, settle.ApplicabilityNotHere, shown, verdictViolation},
		{place, settle.ApplicabilityNotHere, hid(settle.HidePlaceCorrected), verdictHolds},
		{place, settle.ApplicabilityNotHere, hid(settle.HidePlaceMismatch), verdictHolds},
		{place, settle.ApplicabilityNotHere, hid(settle.HideActorCorrected), verdictUndetermined},
		{place, settle.ApplicabilityNotHere, hid(settle.HideExpired), verdictExpired},
		{place, settle.ApplicabilityHereToo, shown, verdictHolds},
		{place, settle.ApplicabilityHereToo, hid(settle.HidePlaceMismatch), verdictViolation},
		{place, settle.ApplicabilityHereToo, hid(settle.HideActorMismatch), verdictUndetermined},
		{place, settle.ApplicabilityHereToo, hid(settle.HideExpired), verdictExpired},
		{actor, settle.ApplicabilityNotHere, hid(settle.HideActorCorrected), verdictHolds},
		{actor, settle.ApplicabilityNotHere, hid(settle.HidePlaceCorrected), verdictUndetermined},
		{actor, settle.ApplicabilityNotHere, shown, verdictViolation},
		{actor, settle.ApplicabilityHereToo, hid(settle.HideActorMismatch), verdictViolation},
		{actor, settle.ApplicabilityHereToo, hid(settle.HidePlaceMismatch), verdictUndetermined},
		{place, settle.ApplicabilityHereToo, settle.MatchResult{Shown: true, PlaceUnverified: true}, verdictUndetermined},
		{place, settle.ApplicabilityHereToo, settle.MatchResult{Shown: true, ActorUnverified: true}, verdictHolds},
		{actor, settle.ApplicabilityHereToo, settle.MatchResult{Shown: true, ActorUnverified: true}, verdictUndetermined},
		{place, settle.ApplicabilityNotHere, settle.MatchResult{Shown: true, PlaceUnverified: true}, verdictViolation},
	} {
		if got := verdict(ans(c.dim, c.typ), c.m); got != c.want {
			t.Errorf("%s %s %+v: got %s want %s", c.dim, c.typ, c.m, got, c.want)
		}
	}
}

func TestRunIsDeterministicAndPassesLineStats(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	library := synthEntry("synth-library", "Return library books on Fridays.")
	stats := &exitline.AuditStats{Total: 3, Emitted: 2, OverBudgetDropped: 1, TailTrimmed: 1, DroppedIDs: []string{"synth-kitchen"}}
	in := Input{
		Today:     auditToday,
		Entries:   entriesOf(garden, library),
		Exits:     []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"), line("synth-library", "Return library books on Fridays.", "synth-library"))},
		Log:       []settle.ApplicabilityLogEvent{actorMainNarrowing("ac-synth-1", "synth-library", settle.ApplicabilityByUser)},
		LineStats: stats,
	}
	a, err := json.Marshal(Run(in))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(Run(in))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatalf("two runs differ:\n%s\n%s", a, b)
	}
	rep := Run(in)
	if !rep.LineStatsProvided || rep.LineStats.OverBudgetDropped != 1 || rep.LineStats.DroppedIDs[0] != "synth-kitchen" {
		t.Fatalf("line stats: %+v", rep.LineStats)
	}
}

func TestRunWireFoldViolationHardCheck(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	base := Input{
		Today:   auditToday,
		Entries: entriesOf(garden),
		Exits:   []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"))},
	}

	// Clean wire audit with zero fold violations passes and appears in JSON.
	inClean := base
	inClean.WireAudit = &memsrc.WireApplicabilityAudit{
		Evaluated: 1,
		Attached:  1,
	}
	repClean := Run(inClean)
	if !repClean.Pass || repClean.WireAudit == nil || repClean.WireAudit.Evaluated != 1 || repClean.WireAudit.Attached != 1 {
		t.Fatalf("clean wire audit should pass: %+v", repClean)
	}
	rawClean, err := json.Marshal(repClean)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawClean), `"wire_applicability"`) {
		t.Fatalf("report JSON missing wire_applicability: %s", string(rawClean))
	}

	// User exclusions over 32 is a legal NoSendReason, NOT a fold violation, so it passes.
	inOver32 := base
	inOver32.WireAudit = &memsrc.WireApplicabilityAudit{
		Evaluated:               1,
		Attached:                0,
		NoSend:                  1,
		NoSendIDs:               []string{"synth-garden"},
		NoSendReasons:           map[string]int{settle.FoldNoSendUserExclusionsOver32: 1},
		UserExclusionsOver32:    1,
		UserExclusionsOver32IDs: []string{"synth-garden"},
	}
	repOver32 := Run(inOver32)
	if !repOver32.Pass || !hasFailure(repOver32, CheckWireFoldViolation, 0) {
		t.Fatalf("user_exclusions_over_32 must NOT fail %s: pass=%v failures=%+v", CheckWireFoldViolation, repOver32.Pass, repOver32.Failures)
	}

	// Non-zero fold self-check violations fail the wire_fold_violation hard check.
	inFail := base
	inFail.WireAudit = &memsrc.WireApplicabilityAudit{
		Evaluated:  2,
		Attached:   0,
		NoSend:     2,
		NoSendIDs:  []string{"synth-garden", "synth-shed"},
		Violations: map[string]int{settle.FoldViolationNarrower: 1, settle.FoldViolationOffLine: 1},
	}
	repFail := Run(inFail)
	if repFail.Pass || !hasFailure(repFail, CheckWireFoldViolation, 2) {
		t.Fatalf("non-zero wire fold violations must fail %s: pass=%v failures=%+v", CheckWireFoldViolation, repFail.Pass, repFail.Failures)
	}

	// Wire evaluation error must fail the wire_not_evaluated hard check rather than
	// silently passing with 0 violations, and must record status="error" + reason.
	inErr := base
	inErr.WireAssumptions = &WireAssumptions{
		HubCapabilities: []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded},
		HubReincluded:   true,
		Status:          WireStatusError,
		Reason:          "hub page evaluation failed",
	}
	repErr := Run(inErr)
	if repErr.Pass || !hasFailure(repErr, CheckWireNotEvaluated, 1) || !hasFailure(repErr, CheckWireFoldViolation, 0) {
		t.Fatalf("wire evaluation error must fail %s: pass=%v failures=%+v", CheckWireNotEvaluated, repErr.Pass, repErr.Failures)
	}
	if repErr.WireAssumptions == nil || repErr.WireAssumptions.Status != WireStatusError || repErr.WireAssumptions.Reason != "hub page evaluation failed" {
		t.Fatalf("wire error assumptions = %+v, want status=error + reason", repErr.WireAssumptions)
	}
	if repErr.WireAudit != nil {
		t.Fatalf("wire error report must leave WireAudit nil, got %+v", repErr.WireAudit)
	}

	// Explicitly skipped wire evaluation (e.g. -wire-hub-caps none) must also fail
	// wire_not_evaluated (non-zero exit) so exit-code-only checks never mistake
	// skipped for passed, while JSON status="skipped" distinguishes it from error.
	inSkip := base
	inSkip.WireAssumptions = &WireAssumptions{
		HubCapabilities: []string{},
		HubReincluded:   false,
		Status:          WireStatusSkipped,
		Reason:          "hub lacks memory_applicability capability",
	}
	repSkip := Run(inSkip)
	if repSkip.Pass || !hasFailure(repSkip, CheckWireNotEvaluated, 1) || !hasFailure(repSkip, CheckWireFoldViolation, 0) || repSkip.WireAudit != nil {
		t.Fatalf("skipped wire evaluation must fail %s with nil WireAudit: pass=%v failures=%+v WireAudit=%+v",
			CheckWireNotEvaluated, repSkip.Pass, repSkip.Failures, repSkip.WireAudit)
	}
	if repSkip.WireAssumptions == nil || repSkip.WireAssumptions.Status != WireStatusSkipped || repSkip.WireAssumptions.Reason != "hub lacks memory_applicability capability" {
		t.Fatalf("skipped wire assumptions = %+v, want status=skipped + reason", repSkip.WireAssumptions)
	}

	// Alignment omission counters (e.g. unaligned_user_exclusion / align_collision_user)
	// are reported with entry IDs only (never text) and do NOT fail wire_fold_violation.
	inAligned := base
	inAligned.WireAssumptions = &WireAssumptions{
		HubCapabilities: []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded},
		HubReincluded:   true,
		Status:          WireStatusEvaluated,
	}
	inAligned.WireAudit = &memsrc.WireApplicabilityAudit{
		Evaluated:        4,
		Attached:         3,
		NoSend:           1,
		NoSendIDs:        []string{"synth-unaligned"},
		NoSendReasons:    map[string]int{memsrc.WireNoSendUnalignedUserExclusion: 1},
		DegradedEntries:  1,
		DegradedReasons:  map[string]int{memsrc.WireDegradeUnalignedProject: 1},
		AlignedExact:     1,
		AlignedCoarsened: 1,
		AlignedDegraded:  1,
		AlignedNoSend:    1,
		AlignedNoSendIDs: []string{"synth-unaligned"},
	}
	repAligned := Run(inAligned)
	if !repAligned.Pass || !hasFailure(repAligned, CheckWireFoldViolation, 0) || !hasFailure(repAligned, CheckWireNotEvaluated, 0) {
		t.Fatalf("alignment counts must NOT fail hard checks: pass=%v failures=%+v", repAligned.Pass, repAligned.Failures)
	}
	rawAligned, err := json.Marshal(repAligned)
	if err != nil {
		t.Fatal(err)
	}
	for _, wantTok := range []string{`"aligned_exact":1`, `"aligned_coarsened":1`, `"aligned_degraded":1`, `"aligned_no_send":1`, `"aligned_no_send_ids":["synth-unaligned"]`} {
		if !strings.Contains(string(rawAligned), wantTok) {
			t.Fatalf("report JSON missing %s: %s", wantTok, string(rawAligned))
		}
	}
}

func TestResolveWireEvaluationMatchesRunAcrossAllOutcomes(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	base := Input{
		Today:   auditToday,
		Entries: entriesOf(garden),
		Exits:   []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"))},
	}
	bothCaps := []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded}

	cases := []struct {
		name       string
		caps       []string
		audit      *memsrc.WireApplicabilityAudit
		evalErr    error
		wantStatus string
		wantReason string
		wantNotEv  bool
		wantPass   bool
		wantCheck  string
		wantCount  int
	}{
		{
			name:       "evaluated_clean",
			caps:       bothCaps,
			audit:      &memsrc.WireApplicabilityAudit{Evaluated: 1, Attached: 1},
			wantStatus: WireStatusEvaluated,
			wantPass:   true,
		},
		{
			name:       "evaluated_violation",
			caps:       bothCaps,
			audit:      &memsrc.WireApplicabilityAudit{Evaluated: 1, NoSend: 1, Violations: map[string]int{settle.FoldViolationNarrower: 1}},
			wantStatus: WireStatusEvaluated,
			wantPass:   false,
			wantCheck:  CheckWireFoldViolation,
			wantCount:  1,
		},
		{
			name:       "skipped_none_caps",
			caps:       []string{},
			wantStatus: WireStatusSkipped,
			wantReason: "hub lacks memory_applicability capability",
			wantNotEv:  true,
			wantPass:   false,
			wantCheck:  CheckWireNotEvaluated,
			wantCount:  1,
		},
		{
			name:       "error_eval_failed",
			caps:       bothCaps,
			evalErr:    errors.New("simulated read error"),
			wantStatus: WireStatusError,
			wantReason: "simulated read error",
			wantNotEv:  true,
			wantPass:   false,
			wantCheck:  CheckWireNotEvaluated,
			wantCount:  1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assumptions, resolvedAudit, notEv := ResolveWireEvaluation(tc.caps, tc.audit, tc.evalErr)
			if assumptions.Status != tc.wantStatus || assumptions.Reason != tc.wantReason || notEv != tc.wantNotEv {
				t.Fatalf("ResolveWireEvaluation = (status=%q reason=%q notEv=%v), want (%q %q %v)",
					assumptions.Status, assumptions.Reason, notEv, tc.wantStatus, tc.wantReason, tc.wantNotEv)
			}
			in := base
			in.WireAssumptions = assumptions
			in.WireAudit = resolvedAudit
			rep := Run(in)
			if rep.Pass != tc.wantPass {
				t.Fatalf("Run Pass = %v, want %v (failures=%+v)", rep.Pass, tc.wantPass, rep.Failures)
			}
			if rep.WireAssumptions == nil || rep.WireAssumptions.Status != assumptions.Status || rep.WireAssumptions.Reason != assumptions.Reason {
				t.Fatalf("Run WireAssumptions = %+v, want match %+v", rep.WireAssumptions, assumptions)
			}
			if tc.wantCheck != "" && !hasFailure(rep, tc.wantCheck, tc.wantCount) {
				t.Fatalf("Run Failures = %+v, want %s=%d", rep.Failures, tc.wantCheck, tc.wantCount)
			}
		})
	}
}

func TestRunCarrierGroupsRecognizedAndImportedWholeSystemCounted(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	ledgerEv := synthEntry("synth-ledger-ev", "Always run valve dry-run checks before opening the line.")
	ovEv := synthEntry("synth-ov-ev", "Prefer ceramic pots when repotting winter ferns.")

	ledgerUserActor := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-06T10:00:00Z", Type: settle.ApplicabilityNotHere, Group: "lr-1122334455",
		Dimension: settle.CorrectionDimensionActor, Actor: settle.ActorMain, By: settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-u1", Day: "2026-12-06"},
	})
	ovImportedWholeSys := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-06T10:01:00Z", Type: settle.ApplicabilityNotHere, Group: "ov:pattern:aabbccdd11",
		Dimension: settle.CorrectionDimensionPlace, Place: &settle.Place{System: settle.SystemPersona},
		By:     settle.ApplicabilityByReading,
		Basis:  settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-1", Day: "2026-12-06"},
		Origin: settle.OriginImport,
	})
	nonImportBareSys := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-06T10:02:00Z", Type: settle.ApplicabilityNotHere, Group: "ov:pattern:aabbccdd11",
		Dimension: settle.CorrectionDimensionPlace, Place: &settle.Place{System: settle.SystemPersona},
		By:    settle.ApplicabilityByReading,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-2", Day: "2026-12-06"},
	})
	concreteImportProj := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-06T10:03:00Z", Type: settle.ApplicabilityNotHere, Group: "lr-1122334455",
		Dimension: settle.CorrectionDimensionPlace, Place: &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:     settle.ApplicabilityByReading,
		Basis:  settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-3", Day: "2026-12-06"},
		Origin: settle.OriginImport,
	})

	rep := Run(Input{
		Today:      auditToday,
		ClaimsRead: exitline.ClaimsReadOn,
		Exits:      []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"))},
		Entries:    entriesOf(garden, ledgerEv, ovEv),
		CarrierGroups: map[string][]string{
			"lr-1122334455":         {"synth-ledger-ev"},
			"ov:pattern:aabbccdd11": {"synth-ov-ev"},
		},
		Log: []settle.ApplicabilityLogEvent{ledgerUserActor, ovImportedWholeSys, nonImportBareSys, concreteImportProj},
	})
	if !rep.Pass {
		t.Fatalf("expected audit pass with active carrier groups, got failures=%+v missing=%+v unverifiable=%+v violations=%+v",
			rep.Failures, rep.Log.MissingGroups, rep.Regression.Unverifiable, rep.Regression.Violations)
	}
	if len(rep.Log.MissingGroups) != 0 {
		t.Fatalf("MissingGroups = %+v, want empty", rep.Log.MissingGroups)
	}
	if rep.Log.ImportedWholeSystemExclusions != 1 {
		t.Fatalf("ImportedWholeSystemExclusions = %d, want 1", rep.Log.ImportedWholeSystemExclusions)
	}
	rawRep, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawRep), `"imported_whole_system_exclusions":1`) {
		t.Fatalf("expected imported_whole_system_exclusions:1 in JSON: %s", rawRep)
	}
	zeroRep := Run(Input{
		Today:      auditToday,
		ClaimsRead: exitline.ClaimsReadOn,
		Exits:      []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"))},
		Entries:    entriesOf(garden, ledgerEv),
		CarrierGroups: map[string][]string{
			"lr-1122334455": {"synth-ledger-ev"},
		},
		Log: []settle.ApplicabilityLogEvent{ledgerUserActor},
	})
	rawZero, err := json.Marshal(zeroRep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawZero), `"imported_whole_system_exclusions"`) {
		t.Fatalf("zero imported_whole_system_exclusions must be omitted from JSON: %s", rawZero)
	}
	if rep.Regression.Answers != 1 || rep.Regression.Probes != 1 || len(rep.Regression.Unverifiable) != 0 || len(rep.Regression.Violations) != 0 {
		t.Fatalf("carrier regression = %+v, want answers=1 probes=1 unverifiable=0 violations=0", rep.Regression)
	}

	// If an overview pattern later changes exit class (ov:pattern:* -> ov:guardrail:*),
	// the stale event group must surface under correction_group_missing.
	stale := Run(Input{
		Today:      auditToday,
		ClaimsRead: exitline.ClaimsReadOn,
		Exits:      []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"))},
		Entries:    entriesOf(garden, ovEv),
		CarrierGroups: map[string][]string{
			"ov:guardrail:aabbccdd11": {"synth-ov-ev"},
		},
		Log: []settle.ApplicabilityLogEvent{ovImportedWholeSys},
	})
	if stale.Pass || !hasFailure(stale, CheckGroupMissing, 1) || len(stale.Log.MissingGroups) != 1 || stale.Log.MissingGroups[0].Group != "ov:pattern:aabbccdd11" {
		t.Fatalf("stale overview exit ID must fail correction_group_missing: pass=%v failures=%+v missing=%+v",
			stale.Pass, stale.Failures, stale.Log.MissingGroups)
	}
}

func TestRunCarrierTransitionsBrokenOrphanedReimportAndDualModeRegression(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	ev1 := synthEntry("synth-ev-1", "Check greenhouse valves before opening the line.")
	ev2 := synthEntry("synth-ev-2", "Archive pump maintenance logs weekly.")
	ev3 := synthEntry("synth-ev-3", "Inspect orchard irrigation lines each Friday.")
	evClean := synthEntry("synth-ev-clean", "Clean retired rule backing.")

	baseIn := func() Input {
		return Input{
			Today:      auditToday,
			ClaimsRead: exitline.ClaimsReadOn,
			Exits:      []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"))},
			Entries:    entriesOf(garden, ev1, ev2, ev3, evClean),
			CarrierGroups: map[string][]string{
				"lr-succ":              {"synth-ev-1", "synth-ev-2"},
				"ov:guardrail:pat1":    {"synth-ev-2"},
				"lr-rebuilt":           {"synth-ev-3"},
				"lr-rebuilt-protected": {"synth-ev-3"},
			},
		}
	}

	// 1. Broken chains (cycle + hop limit) fail CheckCarrierChainBroken and never downgrade to info.
	evCycle := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "lr-cyc-a",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-cyc", Day: "2026-12-06"},
	})
	evHop := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:01:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "lr-hop-6",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByReading,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-hop", Day: "2026-12-06"},
	})
	brokenIn := baseIn()
	brokenIn.Log = []settle.ApplicabilityLogEvent{evCycle, evHop}
	brokenIn.CarrierTransitions = map[string]CarrierTransition{
		"lr-cyc-a": {Reason: "merge_cycle", ChainBroken: true, HasMergeHop: true},
		"lr-hop-6": {Reason: "merge_hop_limit", ChainBroken: true, HasMergeHop: true},
	}
	brokenRep := Run(brokenIn)
	if brokenRep.Pass || !hasFailure(brokenRep, CheckCarrierChainBroken, 2) {
		t.Fatalf("broken chains must fail %s=2: pass=%v failures=%+v", CheckCarrierChainBroken, brokenRep.Pass, brokenRep.Failures)
	}
	if len(brokenRep.Log.MissingGroups) != 0 || len(brokenRep.Log.InactiveCarriers) != 0 {
		t.Fatalf("broken chains must not appear in missing or inactive: missing=%+v inactive=%+v", brokenRep.Log.MissingGroups, brokenRep.Log.InactiveCarriers)
	}

	// 2. Orphaned active user exclusion on retired carrier whose backing overlaps an
	// active carrier lacking a matching user correction must fail CheckCorrectionOrphaned.
	evOrphan := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:02:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "lr-deleted-old",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-orph", Day: "2026-12-06"},
	})
	orphanIn := baseIn()
	orphanIn.CarrierGroups = map[string][]string{"lr-rebuilt": {"synth-ev-3"}}
	orphanIn.Log = []settle.ApplicabilityLogEvent{evOrphan}
	orphanIn.CarrierTransitions = map[string]CarrierTransition{
		"lr-deleted-old": {Reason: "retired", OrigBacking: []string{"synth-ev-3"}},
	}
	orphanRep := Run(orphanIn)
	if orphanRep.Pass || !hasFailure(orphanRep, CheckCorrectionOrphaned, 1) || len(orphanRep.Log.OrphanedCorrections) != 1 {
		t.Fatalf("overlapping retired carrier with unprotected active carrier must fail %s=1: pass=%v failures=%+v orphaned=%+v",
			CheckCorrectionOrphaned, orphanRep.Pass, orphanRep.Failures, orphanRep.Log.OrphanedCorrections)
	}
	if len(orphanRep.Log.OrphanedCorrections[0].ActiveTargets) != 1 || orphanRep.Log.OrphanedCorrections[0].ActiveTargets[0] != "lr-rebuilt" {
		t.Fatalf("orphaned ActiveTargets = %+v, want [lr-rebuilt]", orphanRep.Log.OrphanedCorrections[0].ActiveTargets)
	}
	if len(orphanRep.Regression.Unverifiable) != 0 {
		t.Fatalf("an orphaned event must be reported only by correction_orphaned, not also unverifiable: %+v", orphanRep.Regression.Unverifiable)
	}

	// Once lr-rebuilt itself carries a matching user exclusion, lr-deleted-old is no longer orphaned.
	evRebuiltCover := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:03:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "lr-rebuilt",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-cov", Day: "2026-12-06"},
	})
	coveredIn := orphanIn
	coveredIn.Log = []settle.ApplicabilityLogEvent{evOrphan, evRebuiltCover}
	coveredRep := Run(coveredIn)
	if !coveredRep.Pass || len(coveredRep.Log.OrphanedCorrections) != 0 || len(coveredRep.Log.InactiveCarriers) != 1 || len(coveredRep.Regression.RetiredCarriers) != 1 {
		t.Fatalf("covered retired carrier should pass as informational: pass=%v failures=%+v orphaned=%+v inactive=%+v retired=%+v",
			coveredRep.Pass, coveredRep.Failures, coveredRep.Log.OrphanedCorrections, coveredRep.Log.InactiveCarriers, coveredRep.Regression.RetiredCarriers)
	}

	// A later user "applies here too" on the same retired carrier lifts the
	// earlier exclusion, so it must not be reported as orphaned/unverifiable.
	evLaterHereToo := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:03:30Z",
		Type:      settle.ApplicabilityHereToo,
		Group:     "lr-deleted-old",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-orphan-reopen", Day: "2026-12-06"},
	})
	supersededIn := orphanIn
	supersededIn.Log = []settle.ApplicabilityLogEvent{evOrphan, evLaterHereToo}
	supersededRep := Run(supersededIn)
	if len(supersededRep.Log.OrphanedCorrections) != 0 || len(supersededRep.Regression.Unverifiable) != 0 {
		t.Fatalf("later here-too must clear orphan/unverifiable: orphaned=%+v unverifiable=%+v",
			supersededRep.Log.OrphanedCorrections, supersededRep.Regression.Unverifiable)
	}

	// 3. ReimportCandidates over_excludes marking + dual-mode regression probe (wire on + wire off)
	// + successor's own later user applies_here_too superseding predecessor's earlier exclusion.
	evMergeUser := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:04:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "lr-old-a",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-ma", Day: "2026-12-06"},
	})
	evClassUser := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:05:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "ov:pattern:pat1",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-cls", Day: "2026-12-06"},
	})
	evCleanRet := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:06:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "lr-ret-clean",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-ret", Day: "2026-12-06"},
	})

	evMergeReading := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:04:30Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "lr-old-a",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByReading,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-merge-reading", Day: "2026-12-06"},
	})

	transIn := baseIn()
	transIn.CarrierGroups = map[string][]string{
		"lr-succ":           {"synth-ev-1", "synth-ev-2"},
		"ov:guardrail:pat1": {"synth-ev-2"},
	}
	transIn.Log = []settle.ApplicabilityLogEvent{evMergeUser, evMergeReading, evClassUser, evCleanRet}
	transIn.CarrierTransitions = map[string]CarrierTransition{
		"lr-old-a":        {Reason: "merged", Successor: "lr-succ", OrigBacking: []string{"synth-ev-1"}, HasMergeHop: true, OtherMergedSources: 2},
		"ov:pattern:pat1": {Reason: "class_changed", Successor: "ov:guardrail:pat1", OrigBacking: []string{"synth-ev-2"}},
		"lr-ret-clean":    {Reason: "retired", OrigBacking: []string{"synth-ev-clean"}},
	}
	// Without CarrierAliases, dual-mode regression probes MUST fail both session and wire-off checks.
	noAliasRep := Run(transIn)
	if noAliasRep.Pass || !hasFailure(noAliasRep, CheckRegression, 4) {
		// 2 transitioned user exclusions x (1 session probe + 1 wire-off probe) = 4 violations.
		t.Fatalf("missing aliases must fail both session and wire-off probes (4 violations), got failures=%+v violations=%+v",
			noAliasRep.Failures, noAliasRep.Regression.Violations)
	}

	// With CarrierAliases, both session and wire-off probes pass cleanly.
	transIn.CarrierAliases = map[string][]settle.CorrectionAlias{
		"lr-succ":           {{From: "lr-old-a", Kind: settle.CorrectionAliasMerged}},
		"ov:guardrail:pat1": {{From: "ov:pattern:pat1", Kind: settle.CorrectionAliasOneToOne}},
	}
	okRep := Run(transIn)
	if !okRep.Pass {
		t.Fatalf("transitioned carriers with aliases must pass: failures=%+v violations=%+v unverifiable=%+v",
			okRep.Failures, okRep.Regression.Violations, okRep.Regression.Unverifiable)
	}
	if len(okRep.Log.ReimportCandidates) != 2 {
		t.Fatalf("ReimportCandidates = %+v, want 2", okRep.Log.ReimportCandidates)
	}
	var sawMergeCand, sawClassCand bool
	for _, c := range okRep.Log.ReimportCandidates {
		if c.By != string(settle.ApplicabilityByUser) {
			t.Fatalf("merge/transition re-import candidate must be a user exclusion only: %+v", c)
		}
		switch c.OldGroup {
		case "lr-old-a":
			sawMergeCand = true
			if !c.OverExcludes || c.OtherMergedSources != 2 || c.Warning != ReimportCandidateOverExcludesWarning || c.NewGroup != "lr-succ" {
				t.Fatalf("many-to-one merge reimport candidate = %+v", c)
			}
		case "ov:pattern:pat1":
			sawClassCand = true
			if c.OverExcludes || c.Warning != "" || c.NewGroup != "ov:guardrail:pat1" {
				t.Fatalf("1-to-1 class_changed reimport candidate = %+v", c)
			}
		}
	}
	if !sawMergeCand || !sawClassCand {
		t.Fatalf("missing expected reimport candidates: %+v", okRep.Log.ReimportCandidates)
	}

	// 4. Successor's own later user applies_here_too supersedes predecessor's earlier exclusion cleanly.
	evSuccReopen := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:10:00Z",
		Type:      settle.ApplicabilityHereToo,
		Group:     "lr-succ",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-reopen", Day: "2026-12-06"},
	})
	reopenIn := transIn
	reopenIn.Log = append(append([]settle.ApplicabilityLogEvent(nil), transIn.Log...), evSuccReopen)
	reopenRep := Run(reopenIn)
	if !reopenRep.Pass || reopenRep.Regression.Superseded != 1 {
		t.Fatalf("successor reopen must supersede predecessor exclusion without violation: pass=%v superseded=%d failures=%+v violations=%+v",
			reopenRep.Pass, reopenRep.Regression.Superseded, reopenRep.Failures, reopenRep.Regression.Violations)
	}

	// 5. Zero transitions keeps JSON byte-identical and omits all new omitempty fields.
	zeroA := Run(Input{
		Today:      auditToday,
		ClaimsRead: exitline.ClaimsReadOn,
		Exits:      []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"))},
		Entries:    entriesOf(garden),
	})
	zeroB := Run(Input{
		Today:              auditToday,
		ClaimsRead:         exitline.ClaimsReadOn,
		Exits:              []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"))},
		Entries:            entriesOf(garden),
		CarrierTransitions: map[string]CarrierTransition{},
		CarrierAliases:     map[string][]settle.CorrectionAlias{},
	})
	rawA, _ := json.Marshal(zeroA)
	rawB, _ := json.Marshal(zeroB)
	if string(rawA) != string(rawB) {
		t.Fatalf("zero-transition JSON diverged:\nA: %s\nB: %s", rawA, rawB)
	}
	for _, field := range []string{"broken_carrier_chains", "orphaned_corrections", "inactive_carriers", "reimport_candidates", "retired_carriers"} {
		if strings.Contains(string(rawA), field) {
			t.Fatalf("zero-transition JSON must omit %q: %s", field, rawA)
		}
	}
}

func TestRunSummarizesLineOverBudget(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	base := Input{
		Today:   auditToday,
		Entries: entriesOf(garden),
		Exits:   []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"))},
	}

	// Zero or missing LineStats must omit line_over_budget from JSON.
	repZero := Run(base)
	rawZero, err := json.Marshal(repZero)
	if err != nil {
		t.Fatal(err)
	}
	if repZero.LineOverBudget != 0 || strings.Contains(string(rawZero), `"line_over_budget"`) {
		t.Fatalf("zero LineOverBudget must be omitted from JSON: count=%d raw=%s", repZero.LineOverBudget, rawZero)
	}

	// Non-zero LineStats.OverBudgetDropped must surface in top-level line_over_budget.
	over := base
	over.LineStats = &exitline.AuditStats{Total: 3, Emitted: 1, OverBudgetDropped: 2, DroppedIDs: []string{"synth-long-1", "synth-long-2"}}
	repOver := Run(over)
	rawOver, err := json.Marshal(repOver)
	if err != nil {
		t.Fatal(err)
	}
	if repOver.LineOverBudget != 2 || !strings.Contains(string(rawOver), `"line_over_budget":2`) {
		t.Fatalf("LineOverBudget = %d, want 2 in JSON: %s", repOver.LineOverBudget, rawOver)
	}
}

func TestRunSurfacesOverBudgetBucketsAndReviewListsTextFree(t *testing.T) {
	garden := synthEntry("synth-garden", "Water the garden beds before noon.")
	base := Input{
		Today:   auditToday,
		Entries: entriesOf(garden),
		Exits:   []Exit{perTurn(line("synth-garden", "Water the garden beds before noon.", "synth-garden"))},
	}

	// Empty LineStats omits over_budget_buckets, missing_carrier_situation_ids, and hard_protected_trimmed_ids.
	repEmpty := Run(base)
	rawEmpty, err := json.Marshal(repEmpty)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"over_budget_buckets"`, `"missing_carrier_situation_ids"`, `"hard_protected_trimmed_ids"`} {
		if strings.Contains(string(rawEmpty), key) {
			t.Fatalf("empty audit must omit %s from JSON: %s", key, rawEmpty)
		}
	}

	// Populated LineStats surfaces all four buckets and both review ID lists sorted, deduplicated, and text-free.
	in := base
	in.LineStats = &exitline.AuditStats{
		Total:                      6,
		Emitted:                    2,
		OverBudgetDropped:          4,
		OverBudgetHardIDs:          []string{"lr-auto-2", "lr-auto-1", "lr-auto-2"},
		OverBudgetGuardrailIDs:     []string{"lg-1"},
		OverBudgetPinnedIDs:        []string{"pin-1"},
		OverBudgetOtherIDs:         []string{"ov-other-1"},
		MissingCarrierSituationIDs: []string{"lr-nosit-b", "lr-nosit-a", "lr-nosit-a"},
		HardProtectedTrimmedIDs:    []string{"lr-trim-1"},
	}
	rep := Run(in)
	if rep.OverBudgetBuckets == nil {
		t.Fatalf("expected non-nil OverBudgetBuckets")
	}
	if !slices.Equal(rep.OverBudgetBuckets.Hard, []string{"lr-auto-1", "lr-auto-2"}) {
		t.Fatalf("Hard bucket = %v, want [lr-auto-1 lr-auto-2]", rep.OverBudgetBuckets.Hard)
	}
	if !slices.Equal(rep.OverBudgetBuckets.Guardrail, []string{"lg-1"}) {
		t.Fatalf("Guardrail bucket = %v, want [lg-1]", rep.OverBudgetBuckets.Guardrail)
	}
	if !slices.Equal(rep.OverBudgetBuckets.PinnedIdentity, []string{"pin-1"}) {
		t.Fatalf("PinnedIdentity bucket = %v, want [pin-1]", rep.OverBudgetBuckets.PinnedIdentity)
	}
	if !slices.Equal(rep.OverBudgetBuckets.Other, []string{"ov-other-1"}) {
		t.Fatalf("Other bucket = %v, want [ov-other-1]", rep.OverBudgetBuckets.Other)
	}
	if !slices.Equal(rep.MissingCarrierSituationIDs, []string{"lr-nosit-a", "lr-nosit-b"}) {
		t.Fatalf("MissingCarrierSituationIDs = %v, want [lr-nosit-a lr-nosit-b]", rep.MissingCarrierSituationIDs)
	}
	if !slices.Equal(rep.HardProtectedTrimmedIDs, []string{"lr-trim-1"}) {
		t.Fatalf("HardProtectedTrimmedIDs = %v, want [lr-trim-1]", rep.HardProtectedTrimmedIDs)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, wantKey := range []string{
		`"over_budget_buckets"`, `"hard":["lr-auto-1","lr-auto-2"]`,
		`"guardrail":["lg-1"]`, `"pinned_identity":["pin-1"]`, `"other":["ov-other-1"]`,
		`"missing_carrier_situation_ids":["lr-nosit-a","lr-nosit-b"]`,
		`"hard_protected_trimmed_ids":["lr-trim-1"]`,
	} {
		if !strings.Contains(string(raw), wantKey) {
			t.Fatalf("Report JSON missing %s: %s", wantKey, raw)
		}
	}
}
