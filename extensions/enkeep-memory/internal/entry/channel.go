package entry

import "strings"

// Channel is the evidence channel: the deterministic,
// zero-model classification of how one evidence row's words reached the memory. The
// channel bounds what a single evidence row may do to a slot (fill, flip, challenge).
// ChannelOf derives it from the source code, the persisted authority, session class and
// unit metadata; it is never taken from a model self-report.
type Channel string

const (
	// ChannelConfirm is C0: structured strong credentials — calendar entries, contacts,
	// to-do decisions, ask-card answers, user phone-confirmed imports or marks.
	ChannelConfirm Channel = "confirm"
	// ChannelCorrect is C1: the user's own correction in a direct human, non-speech
	// session, at correction authority.
	ChannelCorrect Channel = "correct"
	// ChannelTyped is C2: the user's own typed line in a direct human, non-speech
	// session.
	ChannelTyped Channel = "typed"
	// ChannelASR is C3: a recording (source code S11) or an adapter-marked speech
	// transcription. A speech source can never become C1 correct, no
	// matter how explicit a "not A, but B" correction cue the transcript contains.
	ChannelASR Channel = "asr"
	// ChannelDerived is C4: someone else's relayed speech, assistant/agent lines, topic
	// pages, project summaries, notes, ledger rows, summaries, inference and every other
	// low-tier source: a challenger only, never closing a slot or writing authority back.
	ChannelDerived Channel = "derived"
)

// Channels lists all five channels in descending credential rank (C0 → C4).
var Channels = []Channel{ChannelConfirm, ChannelCorrect, ChannelTyped, ChannelASR, ChannelDerived}

// Valid reports whether c is one of the five locked channel values.
func (c Channel) Valid() bool {
	for _, x := range Channels {
		if c == x {
			return true
		}
	}
	return false
}

// ParseChannel normalizes s (trimmed, lower-cased) and returns the matching channel.
func ParseChannel(s string) (Channel, bool) {
	c := Channel(strings.ToLower(strings.TrimSpace(s)))
	return c, c.Valid()
}

// Weight is the deterministic credential rank used for sorting and conflict
// comparison (higher is stronger). It follows the credential ordering C0 > C1 > C2 > C3 >
// C4; an unknown channel weighs 0. The numeric gaps leave room for future sub-ranks.
func (c Channel) Weight() int {
	switch c {
	case ChannelConfirm:
		return 50
	case ChannelCorrect:
		return 40
	case ChannelTyped:
		return 30
	case ChannelASR:
		return 20
	case ChannelDerived:
		return 10
	default:
		return 0
	}
}

// evidenceRoleUser is the wire value of voice.RoleUser ("user") on Evidence.Role.
// The entry package stays below the voice vocabulary package; the role is a persisted
// JSON string whose contract is the voice.Role* set.
const evidenceRoleUser = "user"

// UnitMeta is the minimal unit-level context ChannelOf needs beyond the per-line
// fields already carried on Evidence (Source, Ref, Authority, SessionClass, Who, Role,
// Reported). It is a pure data projection: the curator adapts curate.Unit into it at
// the call site (Ref prefix / Entity and kbsrc.Meta), and the settle package may pass
// the zero value because Ref already carries the unit-kind prefix for persisted rows.
type UnitMeta struct {
	// Kind is the unit's coarse kind, using the curator/KB unit vocabulary
	// ("chats", "events", "meetings", "recordings", "recording", "todos", "asks",
	// "agents", "about", "memory", "ledger", "sent", "docs", "people", "contacts",
	// "projects", "topics") or a chat transport kind ("dm", "group", "bot", "mail").
	// Empty when unknown.
	Kind string
	// Transcribed marks the cited line/unit as adapter-produced speech-to-text,
	// for example a chat voice message whose archive carries a transcription marker.
	// Recording units are also identified by
	// Evidence.Source == SrcRecording, the "recordings/" Ref prefix or Kind.
	Transcribed bool
}

// normalizeChannelInputs trims and lower-cases the free-text metadata once.
func normalizeChannelInputs(ev Evidence, meta UnitMeta) (src, ref, kind string) {
	src = strings.TrimSpace(ev.Source)
	ref = strings.TrimSpace(ev.Ref)
	kind = strings.ToLower(strings.TrimSpace(meta.Kind))
	return src, ref, kind
}

// isSpeechSource reports whether the row's words come from a recording or an
// adapter-marked transcription (the C3 speech population). Any of the four independent
// signals suffices: the S11 source code, the "recordings/" Ref prefix, the unit kind
// (both the KB list kind "recordings" and the adapter shorthand "recording"), or an
// explicit transcription mark.
func isSpeechSource(src, ref, kind string, meta UnitMeta) bool {
	return src == SrcRecording ||
		strings.HasPrefix(ref, "recordings/") ||
		kind == "recordings" || kind == "recording" ||
		meta.Transcribed
}

// isDerivedLocation reports structural KB/unit locations whose material is a
// derived page or summary rather than a structured identity/credential: topic pages
// and project summaries are C4 challengers even when their source code is S9.
func isDerivedLocation(ref, kind string) bool {
	return strings.HasPrefix(ref, "topics/") ||
		strings.HasPrefix(ref, "projects/") ||
		kind == "topics" || kind == "topic" ||
		kind == "projects" || kind == "project"
}

// isKBIdentity reports whether an S9 knowledge-base row is a structured identity /
// contact credential (C0): a people card ref, the kb.owner anchor, or a people/
// contacts unit kind. Everything else under S9 (relations, topic/project pages,
// unknown shapes) stays conservative C4.
func isKBIdentity(ref, kind string) bool {
	if strings.HasPrefix(ref, "people/") || ref == "kb.owner" || strings.HasPrefix(ref, "kb.owner/") {
		return true
	}
	switch kind {
	case "people", "person", "contacts", "contact":
		return true
	}
	return false
}

// hasDerivedTaint reports the hard ceiling conditions under which an evidence row
// can never be classified above C4 derived, regardless of an explicit ev.Ch or a
// high-looking authority value: caller/adapter-supplied channel and trust labels
// cannot override structural provenance, and non-direct-human contexts never write
// self slots. The conditions are:
//   - the line is attributed as someone else's report (Reported or
//     AuthReportedByOther);
//   - its authority is AI inference or automated dispatch;
//   - its session class is untrusted (coding_agent / dispatched_task / meta_dev /
//     scheduled);
//   - it sits on a topic/project derived location;
//   - its source is an assistant memory note (S6), a tool segment (S4) or the
//     structured ledger (S12), unless the row carries AuthUserConfirmedSeed (a
//     user-confirmed import stays C0);
//   - it is an agent session (S3) without an explicit SessionDirectHuman class —
//     this covers legacy S3 rows whose SessionClass is empty (aligned with the
//     legacy fallback in v05_types.go isUntrustedAgentEvidence).
func hasDerivedTaint(ev Evidence, src, ref, kind string) bool {
	return hasDerivedTaintWithHint(ev, src, ref, kind, SessionQuoteHint{})
}

func hasDerivedTaintWithHint(ev Evidence, src, ref, kind string, hint SessionQuoteHint) bool {
	if ev.Reported {
		return true
	}
	switch ev.Authority {
	case AuthReportedByOther, AuthAIInferred, AuthAutomatedDispatch:
		return true
	}
	if IsNonOwnerRole(ev.Role) {
		return true
	}
	if who := strings.TrimSpace(ev.Who); who != "" && who != WhoSelf {
		return true
	}
	// Unified owner-quote Step 3: any automated/dispatched/scheduled signal on ev
	// or its session hint always taints to ChannelDerived, closing legacy v0.5
	// mislabeled SessionDirectHuman gaps without relaxing coding_agent/meta_dev.
	if IsAutomatedOwnerQuote(ev, hint, ProfileDefault) {
		return true
	}
	if ev.SessionClass.IsUntrusted() || hint.SessionClass.IsUntrusted() {
		return true
	}
	if isDerivedLocation(ref, kind) {
		return true
	}
	switch src {
	case SrcMemory, SrcTools, SrcLedger:
		// A user-confirmed seed authority is the one C0-grade exception on these
		// derived source codes; the Reported/session/location guards above still
		// apply and the speech floor is evaluated separately first.
		return ev.Authority != AuthUserConfirmedSeed
	case SrcAgent:
		return ev.SessionClass != SessionDirectHuman
	}
	return false
}

// ChannelOf derives the channel of one evidence row. It is a pure function: no I/O,
// no model, no clock. The precedence enforces the speech floor, derived ceiling,
// and credential ranking in order:
//
//  1. Hard structural guards run BEFORE any explicit channel or authority:
//     - Speech floor: a recording/transcript row is always C3 asr; if it also
//     carries a derived taint (relayed, AI/automated, untrusted session, derived
//     location) it is C4 derived. It can never be lifted to C0/C1/C2.
//     - Derived ceiling: any row with a derived taint is C4 derived; an
//     explicit ev.Ch cannot raise it.
//  2. Explicit channel — a valid ev.Ch persisted by a source adapter with more exact
//     information is honored only for structurally clean rows.
//  3. C0 confirm — AuthUserConfirmedSeed, the structured source codes S2 (ask-card
//     answers) and S5 (to-do decisions), S9 knowledge-base identity rows
//     (people/kb.owner/contacts; topic/project pages and other S9 shapes are already
//     capped C4), and calendar event units ("events/" ref or Kind == "events").
//  4. C1 correct — correction-level direct-self authority on a clean non-speech row
//     (the observe layer never assigns this authority to S11).
//  5. C2 typed — the resolved user's own user-role line in a direct-human context
//     (Role "" is legacy evidence written before roles were recorded; Who == WhoSelf
//     is the resolved attribution; untrusted sessions and derived sources were
//     already capped).
//  6. C4 derived — every remaining source.
//
// ChannelOf derives the channel of one evidence row using evidence-local fields
// (zero external SessionQuoteHint). Evidence-local pure callers without store access
// use this wrapper; callers that hold a store snapshot should call
// ChannelOfWithHint or ChannelOfWithLookup so SeenSession corrections apply.
func ChannelOf(ev Evidence, meta UnitMeta) Channel {
	return ChannelOfWithHint(ev, meta, SessionQuoteHint{})
}

// ChannelOfWithLookup resolves the session hint for ev.Ref via lookup and
// derives the channel via ChannelOfWithHint.
func ChannelOfWithLookup(ev Evidence, meta UnitMeta, lookup SessionHintLookup) Channel {
	return ChannelOfWithHint(ev, meta, LookupSessionHint(lookup, ev.Ref))
}

// ChannelOfWithHint derives the channel of one evidence row while applying
// session-level owner-quote hints in hasDerivedTaintWithHint. Hard structural
// floors and ceilings (ASR speech floor, derived taint) always outrank explicit
// ev.Ch and authority labels.
func ChannelOfWithHint(ev Evidence, meta UnitMeta, hint SessionQuoteHint) Channel {
	src, ref, kind := normalizeChannelInputs(ev, meta)

	speech := isSpeechSource(src, ref, kind, meta)
	tainted := hasDerivedTaintWithHint(ev, src, ref, kind, hint)

	// 1. Hard floors and ceilings outrank every persisted label.
	if speech {
		if tainted {
			return ChannelDerived
		}
		return ChannelASR
	}
	if tainted {
		return ChannelDerived
	}

	// 2. An explicit adapter channel is the most exact per-line information, but only
	//    for rows that pass the structural guards above.
	if ch := Channel(strings.TrimSpace(string(ev.Ch))); ch.Valid() {
		return ch
	}

	// 3. C0 structured strong credentials.
	if ev.Authority == AuthUserConfirmedSeed {
		return ChannelConfirm
	}
	switch src {
	case SrcAsk, SrcTodo:
		return ChannelConfirm
	case SrcKB:
		if isKBIdentity(ref, kind) {
			return ChannelConfirm
		}
		return ChannelDerived
	}
	if kind == "events" || strings.HasPrefix(ref, "events/") {
		return ChannelConfirm
	}

	// 4. C1 direct self correction.
	if ev.Authority == AuthDirectSelfCorrection {
		return ChannelCorrect
	}

	// 5. C2 the user's own typed line in a direct human context.
	if ev.Who == WhoSelf && (ev.Role == "" || ev.Role == evidenceRoleUser) {
		return ChannelTyped
	}

	// 6. C4 everything else is a low-tier challenger source.
	return ChannelDerived
}
