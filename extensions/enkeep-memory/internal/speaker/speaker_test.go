package speaker

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/wire"
)

func lines(ls ...string) []norm.Line {
	var out []norm.Line
	for i, l := range ls {
		out = append(out, norm.Parse(i+1, l))
	}
	return out
}

var owner = OwnerOf(wire.KBOwner{Name: "user-a", Aliases: []string{"ua"}, Handles: []wire.KBHandle{{Kind: "email", Value: "me@example.com"}}}, nil)

func TestGroupUniqueSelfAndSameName(t *testing.T) {
	u := Unit{Entity: "chats", Source: "lark", Kind: "group", Members: []Person{
		{ID: "lark-1", Name: "person-b"}, {ID: "lark-2", Name: "person-c"}, {ID: "lark-3", Name: "person-c"},
	}, Lines: lines("10:00 我: hello", "10:01 person-b: hi", "10:02 person-c: same name twice", "10:03 person-z: not a member", "10:04 ?: no name")}
	r := Resolve(u, owner)
	want := map[int]string{1: entry.WhoSelf, 2: "person:lark-1", 3: "", 4: "", 5: ""}
	for n, w := range want {
		if r.Who[n] != w {
			t.Errorf("line %d: who %q, want %q (%s)", n, r.Who[n], w, r.Why[n])
		}
	}
	if r.Why[3] != WhyAmbiguous {
		t.Errorf("same name: why %q, want ambiguous", r.Why[3])
	}
	if r.Why[4] != WhyNone {
		t.Errorf("not a member: why %q, want none (never looked up in the whole knowledge base)", r.Why[4])
	}
}

func TestRenamedPerson(t *testing.T) {
	// The display name changed: the knowledge base keeps the old one as an alias, so old and new lines are one
	// person. A rename it did not record leaves the old lines unresolved instead of guessing.
	u := Unit{Entity: "chats", Source: "lark", Kind: "group", Members: []Person{
		{ID: "lark-1", Name: "person-new", Aliases: []string{"person-old"}}, {ID: "lark-2", Name: "person-d"},
	}, Lines: lines("09:00 person-old: before the rename", "09:05 person-new: after the rename", "09:06 person-gone: renamed, not recorded")}
	r := Resolve(u, owner)
	if r.Who[1] != "person:lark-1" || r.Who[2] != "person:lark-1" {
		t.Fatalf("renamed: %v", r.Who)
	}
	if r.Who[3] != "" {
		t.Fatalf("unrecorded rename resolved to %q", r.Who[3])
	}
}

func TestDMOtherSide(t *testing.T) {
	u := Unit{Entity: "chats", Source: "wechat", Kind: "dm", Members: []Person{{ID: "wx-1", Name: "person-b"}},
		Lines: lines("10:00 我: hi", "10:01 remark-name: a remark name the member list does not have")}
	r := Resolve(u, owner)
	if r.Who[1] != entry.WhoSelf || r.Who[2] != "person:wx-1" {
		t.Fatalf("dm: %v", r.Who)
	}
}

func TestDMWithOwnEntryAmongMembers(t *testing.T) {
	// The user's own person entry at the source is a member too: it is recognised by name and left out.
	u := Unit{Entity: "chats", Source: "lark", Kind: "dm", Members: []Person{{ID: "lark-me", Name: "user-a"}, {ID: "lark-2", Name: "person-b"}},
		Lines: lines("10:00 person-b: hi")}
	if r := Resolve(u, owner); r.Who[1] != "person:lark-2" {
		t.Fatalf("dm with own entry: %v", r.Who)
	}
}

func TestWeChatGroupUnresolved(t *testing.T) {
	u := Unit{Entity: "chats", Source: "wechat", Kind: "group", Members: []Person{{ID: "wx-1", Name: "person-b"}},
		Lines: lines("10:00 person-b: hi", "10:01 我: mine")}
	r := Resolve(u, owner)
	if r.Who[1] != "" || r.Why[1] != WhyUnsupported {
		t.Fatalf("wechat group: %q %q", r.Who[1], r.Why[1])
	}
	if r.Who[2] != entry.WhoSelf {
		t.Fatalf("the user's own line in a wechat group: %q", r.Who[2])
	}
}

func TestBotsAndAssistantAreNobody(t *testing.T) {
	u := Unit{Entity: "chats", Source: "lark", Kind: "group", Members: []Person{{ID: "lark-1", Name: "alert-bot"}},
		Lines: lines("10:00 alert-bot: disk full", "10:01 助手: reply", "10:02 我·代写: drafted")}
	r := Resolve(u, owner)
	for n := 1; n <= 3; n++ {
		if r.Who[n] != "" {
			t.Errorf("line %d resolved to %q", n, r.Who[n])
		}
	}
}

func TestConversationRoleUserIsSelfWithoutOwner(t *testing.T) {
	empty := OwnerOf(wire.KBOwner{}, nil)
	u := Unit{Entity: "agents", Source: "persona", Lines: lines("10:00 user: please do x", "10:01 助手: done")}
	r := Resolve(u, empty)
	if r.Who[1] != entry.WhoSelf || r.Who[2] != "" {
		t.Fatalf("agent session: %v", r.Who)
	}
	if SelfOff(u, empty) != "" {
		t.Fatal("conversations are used whatever kb.owner says")
	}
}

func TestMailBySenderAndQuotedOlderMail(t *testing.T) {
	body := "10:00 person-b: Sounds good, shipping friday.\nOn Mon, person-c <c@example.com> wrote:\n> the old plan was monday"
	u := Unit{Entity: "chats", Source: "mail", Kind: "mail", Members: []Person{
		{ID: "mail-b@example.com", Name: "person-b", Handles: []string{"b@example.com"}},
		{ID: "mail-c@example.com", Name: "person-c", Handles: []string{"c@example.com"}},
	}, Lines: []norm.Line{norm.Parse(1, body), norm.Parse(5, "11:00 person-b: ---------- Forwarded message ---------\nFrom: person-c <c@example.com>\nold text"),
		norm.Parse(9, "12:00 me@example.com: from my own address")}}
	r := Resolve(u, owner)
	if r.Who[1] != "person:mail-b@example.com" {
		t.Fatalf("sender: %v", r.Who)
	}
	l := u.Lines[0]
	if Quoted(l.Body, "Sounds good, shipping friday") {
		t.Fatal("the sender's own words were taken as quoted")
	}
	if !Quoted(l.Body, "the old plan was monday") {
		t.Fatal("the quoted older mail counted as the outer sender's")
	}
	if r.Who[5] != "" || r.Why[5] != WhyQuoted {
		t.Fatalf("a pure forward is not the forwarder's words: %q %q", r.Who[5], r.Why[5])
	}
	if r.Who[9] != entry.WhoSelf {
		t.Fatalf("the owner's address: %q", r.Who[9])
	}
}

func TestRecordings(t *testing.T) {
	memoUnit := Unit{Entity: "recordings", Kind: "memo", Lines: lines("thinking aloud about project-x", "and the next step")}
	r := Resolve(memoUnit, owner)
	if r.Who[1] != entry.WhoSelf || r.Who[2] != entry.WhoSelf {
		t.Fatalf("voice memo: %v", r.Who)
	}
	meeting := Unit{Entity: "recordings", Members: []Person{{ID: "lark-1", Name: "person-b"}},
		Lines: lines("decision: ship on friday (who: person-b)", "we talked about the launch", "next: draft the plan (who: user-a)")}
	r = Resolve(meeting, owner)
	if r.Who[1] != "person:lark-1" || r.Who[3] != entry.WhoSelf {
		t.Fatalf("minutes with who: %v", r.Who)
	}
	if r.Who[2] != "" {
		t.Fatalf("a line without who resolved to %q", r.Who[2])
	}
	// A recording that is not marked as a memo is not taken as the user's, even with no other member.
	plain := Unit{Entity: "recordings", Lines: lines("someone talking")}
	if r := Resolve(plain, owner); r.Who[1] != "" {
		t.Fatalf("unmarked recording: %v", r.Who)
	}
}

func TestAllDayRecordingNeverWholeSelf(t *testing.T) {
	transcript := lines(
		"discussed deployment rollout window for storage cluster",
		"confirmed index compaction metrics are within budget",
		"reviewed canary alert thresholds with operations team",
		"planned database schema migration rehearsal for thursday",
		"checked backup verification checksums on staging node",
	)

	// Case 1: Kind "day" with no attendees or members must be recognized as an all-day
	// recording and keep every unattributed line unresolved with AuthReportedByOther.
	dayUnit := Unit{
		Entity: "recordings",
		ID:     "rec-synth-day-01",
		Kind:   "day",
		Lines:  transcript,
	}
	if !IsAllDayRecording(dayUnit) {
		t.Fatal("IsAllDayRecording(kind=day) = false, want true")
	}
	r := Resolve(dayUnit, owner)
	for n := 1; n <= len(transcript); n++ {
		if r.Who[n] != "" {
			t.Errorf("day recording line %d: who = %q, want empty (never WhoSelf)", n, r.Who[n])
		}
		if r.Authority[n] != entry.AuthReportedByOther {
			t.Errorf("day recording line %d: authority = %q, want %q", n, r.Authority[n], entry.AuthReportedByOther)
		}
	}

	// Case 2: Even if mis-tagged with kind "memo" and zero members, an explicit all-day tag
	// forces whole=false so ambient speech is never attributed to the owner as a whole.
	memoWithAllDayTag := Unit{
		Entity: "recordings",
		ID:     "rec-synth-day-memo-02",
		Kind:   "memo",
		Tags:   []string{"all_day"},
		Lines:  transcript,
	}
	if !IsAllDayRecording(memoWithAllDayTag) {
		t.Fatal("IsAllDayRecording(kind=memo, tag=all_day) = false, want true")
	}
	rTag := Resolve(memoWithAllDayTag, owner)
	for n := 1; n <= len(transcript); n++ {
		if rTag.Who[n] != "" {
			t.Errorf("all-day-tagged memo line %d: who = %q, want empty", n, rTag.Who[n])
		}
		if rTag.Authority[n] != entry.AuthReportedByOther {
			t.Errorf("all-day-tagged memo line %d: authority = %q, want %q", n, rTag.Authority[n], entry.AuthReportedByOther)
		}
	}

	// Case 3: Non-regression for ordinary single-person voice memo (no all-day marker, no members).
	plainMemo := Unit{
		Entity: "recordings",
		ID:     "rec-synth-memo-03",
		Kind:   "memo",
		Lines:  lines("drafted release checklist for gateway service", "verify failover latency before cutover"),
	}
	if IsAllDayRecording(plainMemo) {
		t.Fatal("IsAllDayRecording(plain memo) = true, want false")
	}
	rMemo := Resolve(plainMemo, owner)
	for n := 1; n <= 2; n++ {
		if rMemo.Who[n] != entry.WhoSelf || rMemo.Authority[n] != entry.AuthDirectSelfStatement {
			t.Errorf("plain memo line %d: who=%q auth=%q, want WhoSelf + AuthDirectSelfStatement", n, rMemo.Who[n], rMemo.Authority[n])
		}
	}

	// Case 4: Non-recording entities (including meetings documents with day/all-day tags)
	// are never flagged as all-day recordings.
	chatUnit := Unit{Entity: "chats", Source: "lark", Kind: "group", Tags: []string{"day"}}
	if IsAllDayRecording(chatUnit) {
		t.Fatal("IsAllDayRecording(chats) = true, want false")
	}
	meetingDocUnit := Unit{Entity: "meetings", Kind: "day", Tags: []string{"全天"}}
	if IsAllDayRecording(meetingDocUnit) {
		t.Fatal("IsAllDayRecording(meetings, kind=day, tag=全天) = true, want false")
	}
}

func TestRecordingMinutesAttendeesSelfMarkersAndAuthority(t *testing.T) {
	minutesJSON := []byte(`{
		"title": "Project Alpha Review",
		"attendees": ["发言人1（本人）", "person-b", "person-d"]
	}`)
	u := Unit{
		Entity:  "recordings",
		ID:      "rec-alpha-1",
		Members: []Person{{ID: "kb-b", Name: "person-b"}},
		Minutes: minutesJSON,
		Lines: lines(
			"参会人：发言人1（本人）, person-b, person-d",
			"要点：核心架构拆分为两个模块（本人）",
			"要点：优先补齐全来源覆盖 (who: 发言人1)",
			"决议：灰度发布推迟到下周三 (who: ua)",
			"行动项：补充回滚手册 (who: person-b)",
			"行动项：核对压测指标 (who: person-d)",
			"决议：整体方案待下周核对",
		),
	}
	r := Resolve(u, owner)

	// Line 1: attendee header metadata must never be attributed as user self-speech.
	if r.Who[1] != "" || r.Why[1] != WhyNone || r.Authority[1] != entry.AuthReportedByOther {
		t.Fatalf("line 1 (attendee header): who=%q why=%q auth=%q", r.Who[1], r.Why[1], r.Authority[1])
	}
	// Lines 2-4: explicit （本人）, local self-alias from minutes attendees, and owner alias.
	for _, n := range []int{2, 3, 4} {
		if r.Who[n] != entry.WhoSelf || r.Why[n] != WhySelf || r.Authority[n] != entry.AuthDirectSelfStatement {
			t.Errorf("line %d (self): who=%q why=%q auth=%q", n, r.Who[n], r.Why[n], r.Authority[n])
		}
	}
	// Line 5: existing KB member resolved cleanly with AuthReportedByOther + ReportedBy.
	if r.Who[5] != "person:kb-b" || r.Why[5] != WhyUnique || r.Authority[5] != entry.AuthReportedByOther || r.ReportedBy[5] != "person-b" {
		t.Errorf("line 5 (kb member): who=%q why=%q auth=%q by=%q", r.Who[5], r.Why[5], r.Authority[5], r.ReportedBy[5])
	}
	// Line 6: attendee supplemented from minutes.json resolves cleanly with AuthReportedByOther + ReportedBy.
	if r.Who[6] != "person:attendee-persond" || r.Why[6] != WhyUnique || r.Authority[6] != entry.AuthReportedByOther || r.ReportedBy[6] != "person-d" {
		t.Errorf("line 6 (supplemented attendee): who=%q why=%q auth=%q by=%q", r.Who[6], r.Why[6], r.Authority[6], r.ReportedBy[6])
	}
	// Line 7: unattributed minutes line stays unresolved (never pollutes persona/judgement) with AuthReportedByOther + source.
	if r.Who[7] != "" || r.Why[7] != WhyNone || r.Authority[7] != entry.AuthReportedByOther || r.ReportedBy[7] != "recordings/rec-alpha-1" {
		t.Errorf("line 7 (unattributed): who=%q why=%q auth=%q by=%q", r.Who[7], r.Why[7], r.Authority[7], r.ReportedBy[7])
	}
}

func TestWeakOwner(t *testing.T) {
	for _, tc := range []struct {
		o    wire.KBOwner
		weak bool
	}{
		{wire.KBOwner{}, true},
		{wire.KBOwner{Name: "user-a"}, true},
		{wire.KBOwner{Name: "用户"}, true},
		{wire.KBOwner{Name: "user-a", Aliases: []string{"user-a"}}, true},
		{wire.KBOwner{Name: "user-a", Aliases: []string{"ua"}}, false},
		{wire.KBOwner{Name: "user-a", Handles: []wire.KBHandle{{Kind: "lark", Value: "ou_x"}}}, false},
	} {
		if got := OwnerOf(tc.o, nil).Weak; got != tc.weak {
			t.Errorf("%+v: weak %v, want %v", tc.o, got, tc.weak)
		}
	}
	weak := OwnerOf(wire.KBOwner{Name: "user-a"}, nil)
	for kind, off := range map[string]bool{"group": true, "mail": true, "dm": false} {
		if got := SelfOff(Unit{Entity: "chats", Source: "lark", Kind: kind}, weak) != ""; got != off {
			t.Errorf("%s: self off %v, want %v", kind, got, off)
		}
	}
	if SelfOff(Unit{Entity: "chats", Source: "lark", Kind: "group"}, owner) != "" {
		t.Error("a full kb.owner keeps groups")
	}
}

// Group chats: words in a quote block, a reply lead or a referenced message are not the sender's.
func TestGroupOwnText(t *testing.T) {
	body := "这个先别合\n- - - - - - - -\n「占位同事：今天就合进去吧」"
	if own := GroupOwnText(body); own != "这个先别合" {
		t.Fatalf("own %q", own)
	}
	if !QuotedIn("group", body, "今天就合进去吧") || QuotedIn("group", body, "这个先别合") {
		t.Fatal("quoted part")
	}
	if !QuotedIn("group", "> 占位同事：周五上线\n周五不行，下周一", "周五上线") {
		t.Fatal("quote line")
	}
	if QuotedIn("dm", body, "今天就合进去吧") {
		t.Fatal("a direct chat has no quote blocks here")
	}
}

func TestRecordingSpeakerAttributionGuardrails(t *testing.T) {
	recOwner := OwnerOf(wire.KBOwner{
		Name:    "Alex Mercer",
		Aliases: []string{"Alex"},
	}, nil)
	minutesJSON := []byte(`{
		"title": "Harbor Pipeline Release Sync",
		"attendees": ["Alex Mercer", "Jordan Vale", "Speaker 1 (self)"]
	}`)
	rawLines := []norm.Line{
		{N: 1, Body: "Attendees: Alex Mercer (self), Jordan Vale, Speaker 1 (self)"},
		{N: 2, Body: "Point: Freeze Harbor Pipeline schema before staging tests (who: Alex Mercer)"},
		{N: 3, Body: "Decision: Ship after canary checks pass (who: Alex)"},
		{N: 4, Body: "Point: Keep rollback scripts alongside migrations (who: Speaker 1)"},
		{N: 5, Body: "Point: Verify checksums on release artifacts (who: Speaker 1 (self))"},
		{N: 6, Body: "Point: Prefer deterministic fixtures for nightly jobs (self)"},
		{N: 7, Body: "Point: Pause legacy webhook retries (who: Jordan Vale)"},
		{N: 8, Body: "Point: Jordan Vale quoted Alex (self) on staging order (who: Jordan Vale)"},
		{N: 9, Body: "Point: Split build queue workers (who: Alex Mercer, Jordan Vale)"},
		{N: 10, Body: "Point: Rotate staging tokens weekly (who: Alex, Jordan)"},
		{N: 11, Body: "Point: Audit container layers (who: Alex Mercer / Jordan Vale)"},
		{N: 12, Body: "Point: Review alert thresholds (who: Alex Mercer & Jordan Vale)"},
		{N: 13, Body: "Point: Confirm backup schedule (who: Alex Mercer and Jordan Vale)"},
		{N: 14, Body: "Point: Align release checklist (who: Alex Mercer (self), Jordan Vale)"},
		{N: 15, Body: "Point: Unbracketed multi speaker note who: Alex, Jordan"},
		{N: 16, Body: "Point: Unbracketed full multi speaker note who: Alex Mercer, Jordan Vale"},
		{N: 17, Body: "Point: Check replica lag metrics (who: Unknown Speaker)"},
		{N: 18, Body: "Point: Update cache eviction window"},
		{N: 19, Body: "Point: Empty bracket speaker tag (who: )"},
		{N: 20, Speaker: "Jordan Vale", Body: "Mentioned Alex (self) approved the rollout"},
		{N: 21, Speaker: "Unknown Speaker", Body: "Quoted Alex (self) on rollback timing"},
		{N: 22, Speaker: voice.AI, Body: "Assistant summary (self)"},
		{N: 23, Speaker: voice.Ghost, Body: "Agent draft (who: Alex Mercer)"},
		{N: 24, Body: "Alex Mercer (self), Jordan Vale: Combined discussion note"},
	}

	u := Unit{
		Entity:  "recordings",
		ID:      "rec-synth-guard-01",
		Kind:    "meeting",
		Members: []Person{{ID: "kb-jordan", Name: "Jordan Vale"}},
		Minutes: minutesJSON,
		Lines:   rawLines,
	}
	r := Resolve(u, recOwner)

	// Verified self-attributed lines.
	for _, n := range []int{2, 3, 4, 5, 6} {
		if r.Who[n] != entry.WhoSelf || r.Why[n] != WhySelf || r.Authority[n] != entry.AuthDirectSelfStatement {
			t.Errorf("line %d (%q): got who=%q why=%q auth=%q, want WhoSelf/WhySelf/AuthDirectSelfStatement",
				n, rawLines[n-1].Body, r.Who[n], r.Why[n], r.Authority[n])
		}
	}

	// Explicit third-party lines (including third-party quoting a "(self)" marker).
	for _, n := range []int{7, 8, 20} {
		if r.Who[n] != "person:kb-jordan" || r.Why[n] != WhyUnique || r.Authority[n] != entry.AuthReportedByOther {
			t.Errorf("line %d (%q): got who=%q why=%q auth=%q, want person:kb-jordan/WhyUnique/AuthReportedByOther",
				n, rawLines[n-1].Body, r.Who[n], r.Why[n], r.Authority[n])
		}
	}

	// Attendee header, multi-speaker, unknown, and empty-who lines must stay unattributed (never WhoSelf).
	for _, n := range []int{1, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 21, 24} {
		if r.Who[n] != "" || r.Authority[n] != entry.AuthReportedByOther {
			t.Errorf("line %d (%q): got who=%q why=%q auth=%q, want empty who + AuthReportedByOther",
				n, rawLines[n-1].Body, r.Who[n], r.Why[n], r.Authority[n])
		}
	}

	// Non-person lines (AI / Ghost) must never become WhoSelf.
	for _, n := range []int{22, 23} {
		if r.Who[n] != "" || r.Why[n] != WhyNotPerson {
			t.Errorf("line %d (%q): got who=%q why=%q auth=%q, want empty who + WhyNotPerson",
				n, rawLines[n-1].Body, r.Who[n], r.Why[n], r.Authority[n])
		}
	}
}
