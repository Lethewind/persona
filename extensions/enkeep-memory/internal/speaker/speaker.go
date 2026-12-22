// Package speaker says who each line of a unit is by (design 3.2): the user (entry.WhoSelf), the one person among
// the unit's own members the line's name points at ("person:<kb id>"), or nobody ("": unresolved). An unresolved
// line is never put on anyone: it teaches nothing about the user (③④⑥), feeds no one's card (⑤′) and no relation
// between people; at most it is a topic-level source of a ⑤ fact that passes the release rules (5.4).
//
// The rules, by source:
//   - the user is the connector's Mine (the knowledge base writes "我"), or a speaker that is one of kb.owner's
//     names, aliases or accounts; in the assistant's and agents' conversations role=user is the user whatever
//     kb.owner says;
//   - a direct chat has two sides: anyone but the user is the other member;
//   - a group (and a mail thread, a pull request, an issue) matches the display name against the unit's own members
//     only, never the whole knowledge base (one name is several people there); a name two members share is
//     unresolved;
//   - mail is by the sender: a forwarded or quoted older mail inside a message is not the outer sender's words
//     (OwnText, Quoted);
//   - recordings have no speaker separation: a single-person voice memo is the user's as a whole, a minutes line
//     that names its speaker (who: …) is that speaker's, everything else is unresolved;
//   - WeChat groups are unresolved until it is known whether the connector gives the sender's account.
package speaker

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Person is one member of a unit as the knowledge base has it.
type Person struct {
	ID      string   // kb id, without "person:"
	Name    string   // the current display name
	Aliases []string // earlier names, nicknames
	Handles []string // accounts at the source: a mail address, a login, an open id
}

// Owner is who the user is, from kb.owner (and the user's own additions in the configuration).
type Owner struct {
	Names   []string // the name and aliases, without generic words ("用户", "我", "owner")
	Handles []string // accounts at the sources, lower case
	// Weak: kb.owner has a name at most (no alias, no account). The user's lines in groups and mail are then known
	// only by the connector's Mine, and a line naming the user cannot be told: ③④⑥ are not taken from groups and
	// mail (5.0 "本人核验"), the assistant's and agents' conversations are used as usual.
	Weak bool
}

// OwnerOf reads kb.owner plus extra aliases (the configuration's).
func OwnerOf(o wire.KBOwner, extra []string) Owner {
	var out Owner
	aliases := voice.Names(append(slices.Clone(o.Aliases), extra...))
	out.Names = voice.Names(append([]string{o.Name}, aliases...))
	for _, h := range o.Handles {
		if v := strings.ToLower(strings.TrimSpace(h.Value)); v != "" && !slices.Contains(out.Handles, v) {
			out.Handles = append(out.Handles, v)
		}
	}
	// An alias that only repeats the name is no alias.
	distinct := slices.DeleteFunc(slices.Clone(aliases), func(a string) bool { return norm.Q(a) == norm.Q(o.Name) })
	out.Weak = len(distinct) == 0 && len(out.Handles) == 0
	return out
}

// Is says whether a speaker label is the user by name or account.
func (o Owner) Is(speaker string) bool {
	q := norm.Q(speaker)
	if q == "" {
		return false
	}
	for _, n := range o.Names {
		if norm.Q(n) == q {
			return true
		}
	}
	low := strings.ToLower(speaker)
	for _, h := range o.Handles {
		if h != "" && (low == h || strings.Contains(low, "<"+h+">") || norm.Q(h) == q) {
			return true
		}
	}
	return false
}

// Unit is what resolution needs of one unit of a day.
type Unit struct {
	Entity  string // chats | docs | meetings | events | recordings | agents | asks | todos
	Source  string // lark, mail, wechat, github, persona…
	Kind    string // dm | group | mail | bot | pr | issue; recordings: memo for a voice memo
	ID      string
	Tags    []string
	Members []Person // the unit's own members (meta.people), the user's own person entries included or not
	// Attendees are attendee display names from recording minutes (minutes.json.attendees), used to supplement
	// Members when meta.people is absent or incomplete.
	Attendees []string
	// Minutes is optional raw minutes.json for a recording, parsed for attendees when Attendees is empty.
	Minutes json.RawMessage
	Lines   []norm.Line
}

// Reasons a line got its Who, for the attribution table (U8) and the sources card.
const (
	WhySelf        = "self"        // the user
	WhyUnique      = "unique"      // the one member the name points at
	WhyAmbiguous   = "ambiguous"   // two or more members go by the name
	WhyNone        = "none"        // no member goes by the name, or the line has no speaker
	WhyUnsupported = "unsupported" // a source whose senders cannot be told yet (WeChat groups)
	WhyNotPerson   = "not_person"  // the assistant, an agent's draft, a bot or an alert
	WhyQuoted      = "quoted"      // a mail that is only a forwarded or quoted older mail
	WhyRelayed     = "relayed"     // the user's words relayed verbatim in a task prompt, verified (relay.RelayedMark)
)

// Result is a unit's resolution.
type Result struct {
	Who map[int]string // line number → entry.WhoSelf, "person:<id>", or ""
	Why map[int]string // line number → Why*
	// Authority records the v0.5 epistemic speaker authority per line (e.g. AuthDirectSelfStatement for verified
	// self-speech, AuthReportedByOther for third-party or unattributed meeting minutes lines).
	Authority map[int]entry.SpeakerAuthority
	// ReportedBy records the speaker name or recording source for AuthReportedByOther lines.
	ReportedBy map[int]string
}

// Count of lines by reason.
func (r Result) Count(why string) int {
	n := 0
	for _, w := range r.Why {
		if w == why {
			n++
		}
	}
	return n
}

// PersonRef is the Who of a knowledge-base person.
func PersonRef(id string) string { return "person:" + id }

// PersonID is the kb id of a Who, or "" when it is not a person.
func PersonID(who string) string {
	id, ok := strings.CutPrefix(who, "person:")
	if !ok {
		return ""
	}
	return id
}

// conversational sources: role=user is the user, whatever kb.owner says.
func conversational(u Unit) bool {
	return u.Entity == "agents" || u.Entity == "asks" || u.Source == "persona" || strings.HasPrefix(u.ID, "persona-")
}

func wechat(source string) bool {
	s := strings.ToLower(source)
	return strings.Contains(s, "wechat") || s == "wx" || s == "weixin"
}

// notUserLabels are the labels the sources give user-role text that is not the user's (internal/sources): what
// Persona sent (a task prompt, a relay), a test prompt, pasted material, another session's message.
var notUserLabels = []string{"Persona", "测试提示", "粘贴材料", "其他会话", "转达待核"}

// userLabels are the speaker labels the user's own side carries in the assistant's and agents' conversations.
var userLabels = []string{norm.Me, "user", "User", "用户"}

// Resolve resolves every line of a unit.
func Resolve(u Unit, o Owner) Result {
	r := Result{
		Who:        map[int]string{},
		Why:        map[int]string{},
		Authority:  map[int]entry.SpeakerAuthority{},
		ReportedBy: map[int]string{},
	}
	setFull := func(n int, who, why string, auth entry.SpeakerAuthority, reportedBy string) {
		r.Who[n], r.Why[n] = who, why
		if auth != "" {
			r.Authority[n] = auth
		}
		if reportedBy != "" {
			r.ReportedBy[n] = reportedBy
		}
	}
	if u.Entity == "recordings" || u.Entity == "meetings" {
		recording(u, o, setFull)
		return r
	}
	others := otherMembers(u.Members, o)
	namesByID := map[string]string{}
	for _, m := range others {
		if m.ID != "" && m.Name != "" {
			namesByID[m.ID] = m.Name
		}
	}
	idx := index(others)
	for _, l := range u.Lines {
		sp := strings.TrimSpace(l.Speaker)
		switch {
		case sp == norm.Me && !voice.GhostWritten(l.Body):
			if u.Kind == "mail" && pureForward(l.Body) {
				setFull(l.N, "", WhyQuoted, "", "")
				continue
			}
			setFull(l.N, entry.WhoSelf, WhySelf, entry.AuthDirectSelfStatement, "")
		case conversational(u) && slices.Contains(userLabels, sp):
			setFull(l.N, entry.WhoSelf, WhySelf, entry.AuthDirectSelfStatement, "")
		case conversational(u) && slices.Contains(notUserLabels, sp):
			setFull(l.N, "", WhyNotPerson, entry.AuthAutomatedDispatch, "")
		case sp == voice.Ghost || sp == voice.AI || voice.Automated(sp) || (u.Kind == "bot" && sp != norm.Me):
			auth := entry.AuthAutomatedDispatch
			if sp == voice.AI {
				auth = entry.AuthAIInferred
			}
			setFull(l.N, "", WhyNotPerson, auth, "")
		case sp == "" || sp == "?":
			setFull(l.N, "", WhyNone, "", "")
		case o.Is(sp):
			if u.Kind == "mail" && pureForward(l.Body) {
				setFull(l.N, "", WhyQuoted, "", "")
				continue
			}
			setFull(l.N, entry.WhoSelf, WhySelf, entry.AuthDirectSelfStatement, "")
		case wechat(u.Source) && u.Kind != "dm":
			setFull(l.N, "", WhyUnsupported, "", "")
		case u.Kind == "mail" && pureForward(l.Body):
			setFull(l.N, "", WhyQuoted, "", "")
		case u.Kind == "dm":
			// Two sides: anyone but the user is the other member. With several non-user members (the user's own
			// entries not known as such) the name decides among them.
			switch ids := idx.find(sp); {
			case len(others) == 1:
				setFull(l.N, PersonRef(others[0].ID), WhyUnique, entry.AuthReportedByOther, firstNonEmpty(others[0].Name, sp))
			case len(ids) == 1:
				setFull(l.N, PersonRef(ids[0]), WhyUnique, entry.AuthReportedByOther, firstNonEmpty(namesByID[ids[0]], sp))
			case len(ids) > 1:
				setFull(l.N, "", WhyAmbiguous, "", "")
			default:
				setFull(l.N, "", WhyNone, "", "")
			}
		default:
			switch ids := idx.find(sp); {
			case len(ids) == 1:
				setFull(l.N, PersonRef(ids[0]), WhyUnique, entry.AuthReportedByOther, firstNonEmpty(namesByID[ids[0]], sp))
			case len(ids) > 1:
				setFull(l.N, "", WhyAmbiguous, "", "")
			default:
				setFull(l.N, "", WhyNone, "", "")
			}
		}
	}
	return r
}

// otherMembers are the members that are not the user: a person entry whose name or account is the user's is the
// user's own entry at that source.
func otherMembers(ms []Person, o Owner) []Person {
	var out []Person
	for _, m := range ms {
		self := o.Is(m.Name)
		for _, h := range m.Handles {
			if o.Is(h) {
				self = true
			}
		}
		if !self {
			out = append(out, m)
		}
	}
	return out
}

type nameIndex map[string][]string // canonical name, alias or handle → member ids

func index(ms []Person) nameIndex {
	idx := nameIndex{}
	add := func(key, id string) {
		if key = norm.Q(key); key != "" && !slices.Contains(idx[key], id) {
			idx[key] = append(idx[key], id)
		}
	}
	for _, m := range ms {
		add(m.Name, m.ID)
		for _, a := range m.Aliases {
			add(a, m.ID)
		}
		for _, h := range m.Handles {
			add(h, m.ID)
		}
	}
	return idx
}

// find looks a speaker label up: the label itself, then a mail address inside it ("Name <a@b>").
func (idx nameIndex) find(speaker string) []string {
	if ids := idx[norm.Q(speaker)]; len(ids) > 0 {
		return ids
	}
	if a := mailAddr.FindString(speaker); a != "" {
		return idx[norm.Q(strings.ToLower(a))]
	}
	return nil
}

var mailAddr = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)

// Mail: where the sender's own words end. A forwarded message, a quoted older mail ("> …", "On … wrote:",
// "-----Original Message-----", "发件人：…") is by whoever wrote it, not by the outer sender.
var quoteStart = regexp.MustCompile(`(?im)^\s*(>|-{2,}\s*(forwarded message|original message|转发的邮件|原始邮件)\s*-{2,}|` +
	`begin forwarded message:|on .{4,120} wrote:|在 .{4,120}写道[：:]|(from|发件人)\s*[:：].{1,200}$)`)

// OwnText is the part of a message body the sender wrote: everything before the first quoted or forwarded part.
func OwnText(body string) string {
	if loc := quoteStart.FindStringIndex(body); loc != nil {
		return strings.TrimSpace(body[:loc[0]])
	}
	return body
}

// Quoted says whether quote, taken from body, lies in a quoted or forwarded part of it (not the sender's words).
// A quote found in the sender's own part is the sender's; one found only after the quote mark is not.
func Quoted(body, quote string) bool {
	own := OwnText(body)
	if own == body {
		return false
	}
	if ok, _ := norm.Match(quote, own); ok {
		return false
	}
	ok, _ := norm.Match(quote, body)
	return ok
}

// Group chats: a message that replies to or quotes another carries the other's words
// in a quote block: "> …" lines, the part after a "- - - -" separator (a WeChat reference), a "回复 X：…" / "引用 X：…"
// / "Reply to X: …" lead, a forwarded chat record. Only the rest is the sender's own.
var (
	groupQuoteLine = regexp.MustCompile(`(?m)^\s*>.*$`)
	groupSeparator = regexp.MustCompile(`(?m)^\s*-( -){3,}\s*$`)
	groupReplyLead = regexp.MustCompile(`(?m)^\s*(回复|引用|reply to|quote)\s*@?[^\n:：]{1,40}[:：].*$`)
	groupRecord    = regexp.MustCompile(`(?s)\[(聊天记录|chat history)\].*$`)
)

// GroupOwnText is the part of a group message the sender wrote: without quote lines, reply leads, a referenced
// message after a separator, or a forwarded chat record.
func GroupOwnText(body string) string {
	if loc := groupSeparator.FindStringIndex(body); loc != nil {
		body = body[:loc[0]]
	}
	body = groupRecord.ReplaceAllString(body, "")
	body = groupReplyLead.ReplaceAllString(body, "")
	return strings.TrimSpace(groupQuoteLine.ReplaceAllString(body, ""))
}

// QuotedIn says whether quote lies in a part of body the sender did not write: a quoted or forwarded older mail
// (Quoted) for mail, a quote block or a referenced message (GroupOwnText) for a group chat. Other kinds have none.
func QuotedIn(kind, body, quote string) bool {
	switch kind {
	case "mail":
		return Quoted(body, quote)
	case "group":
		own := GroupOwnText(body)
		if own == strings.TrimSpace(body) {
			return false
		}
		if ok, _ := norm.Match(quote, own); ok {
			return false
		}
		ok, _ := norm.Match(quote, body)
		return ok
	}
	return false
}

// pureForward: the message is nothing but a forwarded or quoted older mail.
func pureForward(body string) bool {
	return OwnText(body) == "" && quoteStart.MatchString(body)
}

// whoMark is a minutes line naming its speaker: "who: X", "（who：X）", "speaker: X", "发言人：X", "说话人: X".
var (
	whoBracketMark   = regexp.MustCompile(`(?i)[(（\[【]\s*(?:who|speaker|发言人|说话人)\s*[:：=]\s*((?:[^()（）\[\]【】\n]|[(（\[【][^()（）\[\]【】\n]+[)）\]】])+)\s*[)）\]】]`)
	whoMark          = regexp.MustCompile(`(?i)(?:\bwho|\bspeaker|发言人|说话人)\s*[:：=]\s*([^\s,，;；)）\]】]{1,40})`)
	multiSpeakerRe   = regexp.MustCompile(`(?i)[,，、;；/|&]|(?:\s+(?:\+|and)\s+)`)
	whoFollowMultiRe = regexp.MustCompile(`(?i)^(?:\s+[A-Za-z0-9._-]{1,24})?\s*(?:[,，、;；/|&]\s*\S|(?:\+|and)\s+\S)`)
	selfMarkerRe     = regexp.MustCompile(`(?i)[(（\[【]\s*(?:本人|self|me)\s*[)）\]】]`)
	roleAnnotRe      = regexp.MustCompile(`(?i)[(（\[【]\s*(?:主持人|组织者|记录人|主讲人|host|organizer|moderator|presenter)\s*[)）\]】]`)
	attendeeHeaderRe = regexp.MustCompile(`(?i)^\s*(?:参会人(?:员)?|出席人(?:员)?|与会人(?:员)?|attendees?|participants?)\s*[:：]\s*(.+)$`)
	attendeeSplitRe  = regexp.MustCompile(`[,，、;；/|]+`)
)

// IsAllDayRecording reports whether u is an all-day ambient/wearable recording unit.
// All-day recordings capture surrounding conversations from arbitrary people and must
// never be treated as a single-person voice memo (whole = true).
func IsAllDayRecording(u Unit) bool {
	if u.Entity != "" && u.Entity != "recordings" {
		return false
	}
	if isAllDayMarker(u.Kind) {
		return true
	}
	for _, tag := range u.Tags {
		if isAllDayMarker(tag) {
			return true
		}
	}
	switch strings.ToLower(strings.TrimSpace(u.Source)) {
	case "all_day", "all-day", "allday", "ambient", "wearable":
		return true
	}
	return false
}

func isAllDayMarker(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "day", "all_day", "all-day", "allday", "all day",
		"day_recap", "day-recap", "ambient", "wearable", "continuous",
		"全天", "全天录音", "日常录音", "环境录音", "随身录音":
		return true
	}
	return false
}

// memoWithMembers says whether a recording is a single-person voice memo: marked as one by its kind or tags, and
// with no member other than the user. All-day recordings are never treated as single-person voice memos.
func memoWithMembers(u Unit, others []Person) bool {
	if IsAllDayRecording(u) {
		return false
	}
	marked := slices.ContainsFunc(append([]string{u.Kind}, u.Tags...), func(t string) bool {
		t = strings.ToLower(strings.TrimSpace(t))
		return t == "memo" || t == "voice_memo" || t == "voice memo" || t == "语音备忘" || t == "语音备忘录" || t == "备忘录音"
	})
	return marked && len(others) == 0
}

// recordingMembers supplements u.Members with attendee names from minutes.json, u.Attendees, and attendee header
// lines in u.Lines. Any attendee explicitly tagged with a self marker (e.g. "发言人1（本人）") is returned as a local
// self-alias for this recording rather than a third-party member.
func recordingMembers(u Unit, o Owner) (members []Person, selfAliases []string) {
	members = slices.Clone(u.Members)
	existing := index(members)

	var rawAttendees []string
	rawAttendees = append(rawAttendees, u.Attendees...)
	rawAttendees = append(rawAttendees, parseMinutesAttendees(u.Minutes)...)
	for _, l := range u.Lines {
		if m := attendeeHeaderRe.FindStringSubmatch(strings.TrimSpace(l.Body)); m != nil {
			for _, part := range attendeeSplitRe.Split(m[1], -1) {
				if p := strings.TrimSpace(part); p != "" {
					rawAttendees = append(rawAttendees, p)
				}
			}
		}
	}
	for _, raw := range rawAttendees {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		clean, markedSelf := stripSelfMarker(raw)
		clean = strings.TrimSpace(roleAnnotRe.ReplaceAllString(clean, ""))
		if markedSelf {
			if clean != "" && !slices.ContainsFunc(selfAliases, func(a string) bool { return norm.Q(a) == norm.Q(clean) }) {
				selfAliases = append(selfAliases, clean)
			}
			continue
		}
		if clean == "" || o.Is(clean) || voice.Generic(clean) {
			continue
		}
		if len(existing.find(clean)) > 0 {
			continue
		}
		id := attendeeMemberID(clean)
		if id == "" {
			continue
		}
		p := Person{ID: id, Name: clean}
		members = append(members, p)
		existing = index(members)
	}
	return members, selfAliases
}

func parseMinutesAttendees(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var doc struct {
		Attendees []json.RawMessage `json:"attendees"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	var out []string
	for _, item := range doc.Attendees {
		var s string
		if json.Unmarshal(item, &s) == nil {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
			continue
		}
		var obj struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(item, &obj) == nil {
			if n := strings.TrimSpace(obj.Name); n != "" {
				out = append(out, n)
			}
		}
	}
	return out
}

func attendeeMemberID(name string) string {
	q := norm.Q(name)
	if q == "" {
		return ""
	}
	return "attendee-" + q
}

func hasSelfMarker(s string) bool {
	return selfMarkerRe.MatchString(s)
}

func stripSelfMarker(s string) (clean string, markedSelf bool) {
	if !selfMarkerRe.MatchString(s) {
		return strings.TrimSpace(s), false
	}
	return strings.TrimSpace(selfMarkerRe.ReplaceAllString(s, "")), true
}

func isSelfSpeaker(name string, o Owner, localAliases []string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	if name == norm.Me || name == "本人" || strings.EqualFold(name, "self") || strings.EqualFold(name, "me") {
		return true
	}
	if o.Is(name) {
		return true
	}
	q := norm.Q(name)
	for _, a := range localAliases {
		if norm.Q(a) == q {
			return true
		}
	}
	return false
}

func isMultiSpeaker(s string) bool {
	parts := multiSpeakerRe.Split(s, -1)
	nonEmpty := 0
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			nonEmpty++
			if nonEmpty >= 2 {
				return true
			}
		}
	}
	return false
}

func extractWhoMark(body string) (string, bool) {
	if m := whoBracketMark.FindStringSubmatch(body); m != nil {
		if s := strings.TrimSpace(m[1]); s != "" && utf8.RuneCountInString(s) <= 96 {
			return s, true
		}
	}
	if idx := whoMark.FindStringSubmatchIndex(body); idx != nil {
		if s := strings.TrimSpace(body[idx[2]:idx[3]]); s != "" {
			if rest := body[idx[1]:]; whoFollowMultiRe.MatchString(rest) {
				if end := strings.IndexAny(rest, "\n)）]】"); end >= 0 {
					rest = rest[:end]
				}
				return strings.TrimSpace(s + rest), true
			}
			return s, true
		}
	}
	return "", false
}

func leadingSpeakerPrefix(body string) string {
	idx := strings.IndexAny(body, ":：")
	if idx <= 0 {
		return ""
	}
	pre := strings.TrimSpace(body[:idx])
	if pre == "" || len([]rune(pre)) > 32 || strings.ContainsAny(pre, "\n\r\t") {
		return ""
	}
	return pre
}

func recordingSourceLabel(u Unit) string {
	if u.Entity != "" && u.ID != "" {
		return u.Entity + "/" + u.ID
	}
	if u.Source != "" {
		return u.Source
	}
	if u.Entity != "" {
		return u.Entity
	}
	return "recordings"
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// recording: a single-person voice memo is the user's whole; lines carrying explicit self markers ("（本人）",
// "who: <owner>", owner aliases) resolve to WhoSelf with AuthDirectSelfStatement; lines naming a meeting attendee
// resolve to that member with AuthReportedByOther; unattributed meeting minutes lines stay unresolved (Who="") and
// carry AuthReportedByOther with their source so world/people facts and commitments remain traceable without
// polluting persona or judgement.
func recording(u Unit, o Owner, set func(n int, who, why string, auth entry.SpeakerAuthority, reportedBy string)) {
	members, selfAliases := recordingMembers(u, o)
	others := otherMembers(members, o)
	namesByID := map[string]string{}
	for _, m := range others {
		if m.ID != "" && m.Name != "" {
			namesByID[m.ID] = m.Name
		}
	}
	whole := u.Entity == "recordings" && memoWithMembers(u, others)
	if IsAllDayRecording(u) {
		whole = false
	}
	idx := index(others)
	srcLabel := recordingSourceLabel(u)

	for _, l := range u.Lines {
		if sp := strings.TrimSpace(l.Speaker); sp == voice.Ghost || sp == voice.AI {
			auth := entry.AuthAutomatedDispatch
			if sp == voice.AI {
				auth = entry.AuthAIInferred
			}
			set(l.N, "", WhyNotPerson, auth, "")
			continue
		}
		if whole {
			set(l.N, entry.WhoSelf, WhySelf, entry.AuthDirectSelfStatement, "")
			continue
		}
		if attendeeHeaderRe.MatchString(strings.TrimSpace(l.Body)) {
			set(l.N, "", WhyNone, entry.AuthReportedByOther, srcLabel)
			continue
		}
		if rawName, ok := extractWhoMark(l.Body); ok {
			if isMultiSpeaker(rawName) {
				set(l.N, "", WhyNone, entry.AuthReportedByOther, strings.TrimSpace(rawName))
				continue
			}
			cleanName, markedSelf := stripSelfMarker(rawName)
			if markedSelf || isSelfSpeaker(cleanName, o, selfAliases) {
				set(l.N, entry.WhoSelf, WhySelf, entry.AuthDirectSelfStatement, "")
				continue
			}
			switch ids := idx.find(cleanName); {
			case len(ids) == 1:
				set(l.N, PersonRef(ids[0]), WhyUnique, entry.AuthReportedByOther, firstNonEmpty(namesByID[ids[0]], cleanName))
			case len(ids) > 1:
				set(l.N, "", WhyAmbiguous, entry.AuthReportedByOther, cleanName)
			default:
				set(l.N, "", WhyNone, entry.AuthReportedByOther, cleanName)
			}
			continue
		}
		if sp := strings.TrimSpace(l.Speaker); sp != "" {
			if isMultiSpeaker(sp) {
				set(l.N, "", WhyNone, entry.AuthReportedByOther, sp)
				continue
			}
			cleanSp, markedSelf := stripSelfMarker(sp)
			if markedSelf || isSelfSpeaker(cleanSp, o, selfAliases) {
				set(l.N, entry.WhoSelf, WhySelf, entry.AuthDirectSelfStatement, "")
				continue
			}
			switch ids := idx.find(cleanSp); {
			case len(ids) == 1:
				set(l.N, PersonRef(ids[0]), WhyUnique, entry.AuthReportedByOther, firstNonEmpty(namesByID[ids[0]], cleanSp))
			case len(ids) > 1:
				set(l.N, "", WhyAmbiguous, entry.AuthReportedByOther, cleanSp)
			default:
				set(l.N, "", WhyNone, entry.AuthReportedByOther, cleanSp)
			}
			continue
		}
		if pre := leadingSpeakerPrefix(l.Body); pre != "" {
			if isMultiSpeaker(pre) {
				set(l.N, "", WhyNone, entry.AuthReportedByOther, pre)
				continue
			}
			cleanPre, markedSelf := stripSelfMarker(pre)
			if markedSelf || isSelfSpeaker(cleanPre, o, selfAliases) {
				set(l.N, entry.WhoSelf, WhySelf, entry.AuthDirectSelfStatement, "")
				continue
			}
			switch ids := idx.find(cleanPre); {
			case len(ids) == 1:
				set(l.N, PersonRef(ids[0]), WhyUnique, entry.AuthReportedByOther, firstNonEmpty(namesByID[ids[0]], cleanPre))
				continue
			case len(ids) > 1:
				set(l.N, "", WhyAmbiguous, entry.AuthReportedByOther, cleanPre)
				continue
			}
		}
		if hasSelfMarker(l.Body) {
			set(l.N, entry.WhoSelf, WhySelf, entry.AuthDirectSelfStatement, "")
			continue
		}
		set(l.N, "", WhyNone, entry.AuthReportedByOther, srcLabel)
	}
}

// SelfOff says why the user's own lines of a unit may not teach ③④⑥, or "": with a weak kb.owner, groups and mail
// (5.0). The assistant's and agents' conversations, direct chats and the rest are used as usual.
func SelfOff(u Unit, o Owner) string {
	if !o.Weak || conversational(u) {
		return ""
	}
	if u.Kind == "group" || u.Kind == "mail" {
		return NoteWeakOwner
	}
	return ""
}

// NoteWeakOwner is the page's hint when kb.owner is too thin for groups and mail.
const NoteWeakOwner = "补上你在各来源的账号和别名后，能从群聊和邮件里学到更多"
