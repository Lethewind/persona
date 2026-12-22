package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

// synthG15CorrectionQuote is a synthetic recording transcript line carrying an
// explicit "not A, but B" correction that also hits the correction cue regex
// (fastCue matches "搞错").
const synthG15CorrectionQuote = "搞错了，不是甲，是乙"

// synthG15PlainCorrection is the same "not A, but B" wording without a fastCue hit;
// it reaches the authority branch only through the observation's correction flag.
const synthG15PlainCorrection = "不是甲，是乙"

func g15RecordingUnit() *Unit {
	return &Unit{
		Ref:    "recordings/synth-g15-rec-0001",
		Entity: "recordings",
		Day:    "2026-12-05",
		Meta:   kbsrc.Meta{ID: "synth-g15-rec-0001", Kind: "recording"},
		Lines:  []norm.Line{{N: 1, Speaker: norm.Me, Body: synthG15CorrectionQuote}},
		// Speaker resolution already attributed the line to the owner (the recording
		// resolver sets WhoSelf + AuthDirectSelfStatement).
		Who: map[int]string{1: entry.WhoSelf},
	}
}

// deriveOneEvidence drives the actual attributeEvidence + entryEvidenceWith path of
// observe.go for a single cited user line and returns the persisted entry.Evidence.
func deriveOneEvidence(t *testing.T, u *Unit, quote string, isCorrection bool) entry.Evidence {
	t.Helper()
	w := &verify.Window{
		Kind: "", // recordings carry no dm/group/mail window kind; QuotedIn is a no-op
		All:  map[int]norm.Line{1: {N: 1, Speaker: norm.Me, Body: quote}},
	}
	cited := []store.Evidence{{N: 1, Speaker: norm.Me, Role: voice.RoleUser, Quote: quote}}
	c := &Curator{} // zero Curator: state() is nil-safe and these methods use no store
	attributed := c.attributeEvidence(u, nil, w, cited)
	if len(attributed) != 1 {
		t.Fatalf("attributeEvidence returned %d rows, want 1", len(attributed))
	}
	got := c.entryEvidenceWith(u, nil, w, isCorrection, attributed, nil)
	if len(got) != 1 {
		t.Fatalf("entryEvidenceWith returned %d rows, want 1", len(got))
	}
	return got[0]
}

// TestRecordingCorrectionStaysASR verifies the recording channel floor:
// a recording (S11) owner line with an obvious correction must never receive the
// highest "direct self correction" authority, and ChannelOf must classify it as C3
// asr in both trigger variants (regex cue and explicit correction flag).
func TestRecordingCorrectionStaysASR(t *testing.T) {
	// Variant 1: the quote itself hits fastCue (the original upgrade hole at
	// observe.go's authority switch).
	u := g15RecordingUnit()
	ev := deriveOneEvidence(t, u, synthG15CorrectionQuote, false)
	if ev.Source != entry.SrcRecording {
		t.Fatalf("evidence source = %q, want %q", ev.Source, entry.SrcRecording)
	}
	if ev.Authority == entry.AuthDirectSelfCorrection {
		t.Fatalf("recording channel floor violated: S11 recording correction line got %q", ev.Authority)
	}
	if ev.Authority != entry.AuthDirectSelfStatement {
		t.Fatalf("S11 self line authority = %q, want %q (recording's own direct statement)", ev.Authority, entry.AuthDirectSelfStatement)
	}
	if ch := entry.ChannelOf(ev, entry.UnitMeta{Kind: u.Entity}); ch != entry.ChannelASR {
		t.Fatalf("speech-floor variant 1 channel = %q, want %q (authority=%q)", ch, entry.ChannelASR, ev.Authority)
	}

	// Variant 2: the extraction answer marks the observation as a correction
	// (o.Type == "correction" / non-empty Rejected -> isCorrection), with a plain
	// "not A, but B" line that does not match fastCue.
	ev2 := deriveOneEvidence(t, g15RecordingUnit(), synthG15PlainCorrection, true)
	if ev2.Authority == entry.AuthDirectSelfCorrection {
		t.Fatalf("recording channel floor violated via isCorrection: S11 recording got %q", ev2.Authority)
	}
	if ev2.Authority != entry.AuthDirectSelfStatement {
		t.Fatalf("S11 flagged-correction authority = %q, want %q", ev2.Authority, entry.AuthDirectSelfStatement)
	}
	if ch := entry.ChannelOf(ev2, entry.UnitMeta{Kind: "recordings"}); ch != entry.ChannelASR {
		t.Fatalf("speech-floor variant 2 channel = %q, want %q", ch, entry.ChannelASR)
	}

	// Defense in depth: even a persisted wrong explicit channel cannot lift S11.
	ev2.Ch = entry.ChannelCorrect
	if ch := entry.ChannelOf(ev2, entry.UnitMeta{Kind: "recordings"}); ch != entry.ChannelASR {
		t.Fatalf("S11 with explicit ch=correct channel = %q, want asr (recording floor)", ch)
	}
}

// TestTypedChatCorrectionStillReachesCorrectChannel is the control test for the
// recording channel floor: the same correction wording on a non-recording direct-human
// chat must still earn AuthDirectSelfCorrection and derive C1 correct, confirming the
// restriction is source-specific and does not weaken the legitimate C1 path.
func TestTypedChatCorrectionStillReachesCorrectChannel(t *testing.T) {
	u := &Unit{
		Ref:    "chats/synth-g15-control-chat",
		Entity: "chats",
		Day:    "2026-12-05",
		Meta:   kbsrc.Meta{ID: "synth-g15-control-chat", Kind: "dm"},
		Lines:  []norm.Line{{N: 1, Speaker: norm.Me, Body: synthG15CorrectionQuote}},
		Who:    map[int]string{1: entry.WhoSelf},
	}
	ev := deriveOneEvidence(t, u, synthG15CorrectionQuote, false)
	if ev.Source != entry.SrcChat {
		t.Fatalf("control source = %q, want %q", ev.Source, entry.SrcChat)
	}
	if ev.Authority != entry.AuthDirectSelfCorrection {
		t.Fatalf("typed chat correction authority = %q, want %q", ev.Authority, entry.AuthDirectSelfCorrection)
	}
	if ch := entry.ChannelOf(ev, entry.UnitMeta{Kind: u.Meta.Kind}); ch != entry.ChannelCorrect {
		t.Fatalf("control channel = %q, want %q", ch, entry.ChannelCorrect)
	}
}

// TestNonStandardRefRecordingGuard verifies that a recording unit whose Ref does
// not use the standard "recordings/" prefix (so unitCode maps it to the default S8
// chat source) but whose Entity/Meta.Kind identify it as a recording is still denied
// AuthDirectSelfCorrection and derives ChannelASR when the unit kind is passed to ChannelOf.
func TestNonStandardRefRecordingGuard(t *testing.T) {
	// Variant A: Entity == "recordings" and Meta.Kind == "recording" alias.
	u := &Unit{
		Ref:    "kb/synth-nonstandard-rec-a", // deliberately not "recordings/..."
		Entity: "recordings",
		Day:    "2026-12-05",
		Meta:   kbsrc.Meta{ID: "synth-nonstandard-rec-a", Kind: "recording"},
		Lines:  []norm.Line{{N: 1, Speaker: norm.Me, Body: synthG15CorrectionQuote}},
		Who:    map[int]string{1: entry.WhoSelf},
	}
	if src := unitCode(u); src != entry.SrcChat {
		t.Fatalf("precondition: non-standard ref should default to SrcChat, got %q", src)
	}
	if !isRecordingUnit(u) {
		t.Fatal("isRecordingUnit must detect the recording via Entity/Meta.Kind")
	}
	ev := deriveOneEvidence(t, u, synthG15CorrectionQuote, false)
	if ev.Source != entry.SrcChat {
		t.Fatalf("evidence source = %q (unitCode default), want SrcChat", ev.Source)
	}
	if ev.Authority == entry.AuthDirectSelfCorrection {
		t.Fatalf("non-standard-ref recording got correction authority %q", ev.Authority)
	}
	if ev.Authority != entry.AuthDirectSelfStatement {
		t.Fatalf("authority = %q, want %q", ev.Authority, entry.AuthDirectSelfStatement)
	}
	if ch := entry.ChannelOf(ev, entry.UnitMeta{Kind: u.Meta.Kind}); ch != entry.ChannelASR {
		t.Fatalf("recording channel via meta.Kind = %q, want asr", ch)
	}
	if ch := entry.ChannelOf(ev, entry.UnitMeta{Kind: u.Entity}); ch != entry.ChannelASR {
		t.Fatalf("recording channel via Entity kind = %q, want asr", ch)
	}

	// Variant B: only Entity marks the recording (empty Meta.Kind).
	u2 := &Unit{
		Ref:    "archive/synth-nonstandard-rec-b",
		Entity: "recordings",
		Day:    "2026-12-05",
		Meta:   kbsrc.Meta{ID: "synth-nonstandard-rec-b"},
		Lines:  []norm.Line{{N: 1, Speaker: norm.Me, Body: synthG15PlainCorrection}},
		Who:    map[int]string{1: entry.WhoSelf},
	}
	if !isRecordingUnit(u2) {
		t.Fatal("isRecordingUnit must detect recording via Entity alone")
	}
	ev2 := deriveOneEvidence(t, u2, synthG15PlainCorrection, true)
	if ev2.Authority == entry.AuthDirectSelfCorrection {
		t.Fatalf("variant B violated: flagged correction on Entity-recordings unit got %q", ev2.Authority)
	}

	// Control: a plain chat unit with the same correction cue still upgrades.
	chat := &Unit{
		Ref:    "chats/synth-p1-control",
		Entity: "chats",
		Day:    "2026-12-05",
		Meta:   kbsrc.Meta{ID: "synth-p1-control", Kind: "dm"},
		Lines:  []norm.Line{{N: 1, Speaker: norm.Me, Body: synthG15CorrectionQuote}},
		Who:    map[int]string{1: entry.WhoSelf},
	}
	if isRecordingUnit(chat) {
		t.Fatal("plain dm chat must not be detected as a recording unit")
	}
	ev3 := deriveOneEvidence(t, chat, synthG15CorrectionQuote, false)
	if ev3.Authority != entry.AuthDirectSelfCorrection {
		t.Fatalf("chat control authority = %q, want %q", ev3.Authority, entry.AuthDirectSelfCorrection)
	}
}
