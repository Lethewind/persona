package app

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/clean"
	"github.com/nwverse/persona/sdk/go/wire"
)

// ownerMsg is one thing the owner said to Persona, in their own words (not yet scrubbed).
type ownerMsg struct {
	ID   string
	At   time.Time
	Date string
	Text string
	Prev string // the head of Persona's reply just before, at most 300 characters
}

// toOwnerOrigins are the conversations whose user messages are the owner's own words to Persona: conversations the
// owner opened. Channel, Inbox, task, spawned, Lark /agent and extension conversations carry other people's or
// programs' words.
var toOwnerOrigins = []string{"user"}

// collectToOwner reads what the owner said to Persona since since (or, incremental, since each conversation's
// watermark) and keeps only what they wrote by hand: a message a voice call passed on is left out (its text is the
// voice assistant's wording), the pasted parts the hub marks are cut (the words without them stay), and quotes,
// code, forwards, slash commands, links alone and text copied back from Persona's reply go too.
func collectToOwner(ctx context.Context, s state, since time.Time, wm *watermarks, incremental bool, rep *scanReport) ([]ownerMsg, error) {
	convs, err := conversations(ctx, s.hub, since)
	if err != nil {
		return nil, err
	}
	var out []ownerMsg
	for _, c := range convs {
		if !slices.Contains(toOwnerOrigins, c.Origin) {
			rep.count("conversations_skipped_origin", 1)
			continue
		}
		from := since
		if incremental {
			if last, ok := wm.Assistant[c.ID]; ok && last.After(from) {
				from = last
			}
		}
		msgs, err := messages(ctx, s.hub, c.ID, from)
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			rep.count("conversations_unreadable", 1)
			continue
		}
		rep.count("conversations_read", 1)
		prev := ""
		last := wm.Assistant[c.ID]
		for _, m := range msgs {
			if m.Role == "assistant" {
				prev = m.Text
				continue
			}
			if m.Role != "user" || !m.At.After(from) && incremental {
				continue
			}
			if m.At.After(last) {
				last = m.At
			}
			rep.count("owner_messages_read", 1)
			text, why := ownerWords(m)
			if why == clean.Kept && clean.CopiedFrom(text, prev) {
				why = clean.CopiedBack
			}
			if why != clean.Kept {
				rep.count("dropped_"+string(why), 1)
				continue
			}
			out = append(out, ownerMsg{
				ID:   fmt.Sprintf("%s#%d", c.ID, m.Seq),
				At:   m.At,
				Date: s.day(m.At),
				Text: text,
				Prev: clean.Clip(prev, 300),
			})
		}
		if !last.IsZero() {
			wm.Assistant[c.ID] = last
		}
	}
	rep.count("owner_messages_kept", len(out))
	return out, nil
}

// ownerWords is the part of a message the owner typed, with the hub's marks first: any non-empty via means the owner
// did not write the text as it stands (via voice is the voice assistant's wording, and future via values are dropped
// too); pasted parts are cut, own_text being the rest.
func ownerWords(m wire.AssistantMessage) (string, clean.Reason) {
	if m.Via == wire.AssistantMessageViaVoice {
		return "", clean.Voice
	}
	if strings.TrimSpace(m.Via) != "" {
		return "", clean.Via
	}
	text := m.Text
	if len(m.Pasted) > 0 {
		if strings.TrimSpace(m.OwnText) == "" {
			return "", clean.Pasted
		}
		text = m.OwnText
	}
	return clean.OwnerText(text)
}

// ownerLine is one line the owner typed to someone (not yet scrubbed).
type ownerLine struct {
	Chat    string
	Source  string
	Kind    string // dm or group
	Setting string // familiar or formal (unknown is formal)
	Day     string
	Text    string
	Prev    string // the other side's line just before (context for the blind test)
}

// collectAsOwner reads the lines the owner typed in the knowledge base's chats: the speaker "我", on days whose
// provenance the hub could match (sent_origin available, which needs sent.read), without any line a model wrote and
// Persona sent from the owner's account (sent_by), an agent's reply (its "AI 代答" footer), a forward, a voice
// message, an attachment, a pasted block or a line copied from someone else that day.
func collectAsOwner(ctx context.Context, s state, since time.Time, wm *watermarks, incremental bool, rep *scanReport) ([]ownerLine, error) {
	listed, err := kbListChats(ctx, s.hub, since, s.cfg.MaxChats, 0)
	if err != nil {
		return nil, err
	}
	// Entries that are neither dm nor group never count toward MaxChats: kbListChats pages past them.
	// chats_skipped_kind counts only rejected entries inspected before the walk stopped (quota met, list end or
	// the scan cap), not every rejected chat in the whole window: entries past the stopping point are never read.
	rep.count("chats_skipped_kind", listed.Skipped)
	rep.count("chats_duplicate_page", listed.Duplicates)
	if listed.Truncated {
		rep.count("chats_scan_truncated", 1)
	}
	sinceDay := s.day(since)
	var out []ownerLine
	for _, c := range listed.Chats {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		kind := chatKind(c)
		floor := sinceDay
		if incremental {
			if d := wm.Chats[c.ID]; d > floor {
				floor = d
			}
		}
		lines, newest, ownerDays := readChat(ctx, s, c, kind, floor, incremental, rep)
		if newest != "" && newest > wm.Chats[c.ID] {
			wm.Chats[c.ID] = newest
		}
		if len(lines) == 0 {
			continue
		}
		rep.count("chats_read", 1)
		setting := chatSetting(ctx, s, c, kind, ownerDays, rep)
		for i := range lines {
			lines[i].Setting = setting
		}
		out = append(out, lines...)
	}
	rep.count("owner_lines_kept", len(out))
	return out, nil
}

// chatKind is dm or group from a chat entry's extra, "" for what is neither (a bot, a channel, mail).
func chatKind(c wire.KBEntry) string {
	extra := strings.ToLower(c.Extra)
	switch {
	case strings.Contains(extra, "bot") || strings.Contains(extra, "official") || strings.Contains(extra, "system"):
		return ""
	case strings.Contains(extra, "dm") || strings.Contains(extra, "p2p") || strings.Contains(extra, "direct"):
		return "dm"
	case strings.Contains(extra, "group") || strings.Contains(extra, "topic"):
		return "group"
	}
	return ""
}

// chatList is the bounded, de-duplicated result of paging kb.list "chats".
type chatList struct {
	// Chats are unique dm/group entries in rank order, at most the requested want.
	Chats []wire.KBEntry
	// Rejected are unique entries chatKind rejects, retained in rank order up to keepRejected (0 retains none).
	// Only callers that want the old scrubber coverage (names of channels, mail, bots, …) use them.
	Rejected []wire.KBEntry
	// Scanned counts every inspected entry, including duplicates.
	Scanned int
	// Skipped counts unique inspected entries chatKind rejects, up to the stopping point.
	Skipped int
	// Duplicates counts inspected entries whose ID an earlier page already returned.
	Duplicates int
	// Truncated is true when maxChatEntriesScanned was reached while the hub still had another page.
	Truncated bool
}

// kbListChats pages kb.list "chats" and keeps dm/group entries. kb.list ranks by importance then relevance and
// offers no filter on a chat's kind/source and no order by last activity (wire.KBListParams has only kind, tag,
// limit, offset and since), so tracker entries such as issue/PR chats can fill the ranked head and crowd the
// real dm/group chats out of the first MaxChats. Those entries are skipped and do not consume want: paging
// continues until want dm/group chats are collected, the list is exhausted, or maxChatEntriesScanned entries
// have been inspected. The since window (a chat's last message) is passed unchanged on every page.
//
// Pages are not a snapshot, so IDs are de-duplicated across pages: a repeated entry counts toward Scanned and
// Duplicates but is not appended and does not satisfy want. keepRejected bounds how many rejected entries are
// retained for name scrubbing (collectAsOwner passes 0 and ignores them).
func kbListChats(ctx context.Context, h caller, since time.Time, want, keepRejected int) (chatList, error) {
	var out chatList
	if want <= 0 {
		return out, nil
	}
	seen := map[string]struct{}{}
	offset := 0
	for out.Scanned < maxChatEntriesScanned {
		limit := min(pageKB, maxChatEntriesScanned-out.Scanned)
		p := wire.KBListParams{Kind: "chats", Limit: limit, Offset: offset}
		if !since.IsZero() {
			p.Since = rfc3339(since)
		}
		var res wire.KBListResult
		if err := h.Call(ctx, "kb.list", p, &res); err != nil {
			return out, err
		}
		if len(res.Items) == 0 {
			break
		}
		for _, e := range res.Items {
			if out.Scanned >= maxChatEntriesScanned {
				break
			}
			out.Scanned++
			if e.ID != "" {
				if _, dup := seen[e.ID]; dup {
					out.Duplicates++
					continue
				}
				seen[e.ID] = struct{}{}
			}
			if chatKind(e) == "" {
				out.Skipped++
				if keepRejected > 0 && len(out.Rejected) < keepRejected {
					out.Rejected = append(out.Rejected, e)
				}
				continue
			}
			out.Chats = append(out.Chats, e)
			if len(out.Chats) >= want {
				return out, nil
			}
		}
		if out.Scanned >= maxChatEntriesScanned {
			// Stopped at the entry cap. The hub's next_offset says whether more pages existed.
			out.Truncated = res.NextOffset != nil
			return out, nil
		}
		if res.NextOffset == nil {
			break
		}
		next := *res.NextOffset
		if next <= offset {
			// A hub that does not advance the page must not make this walk spin; the entry cap is the backstop.
			break
		}
		offset = next
	}
	return out, nil
}

// readChat walks one chat's days back from its last message to floor (exclusive when incremental), at most
// maxChatDays days, and keeps the owner's own lines. ownerDays is how many of the last 30 days the owner wrote there.
func readChat(ctx context.Context, s state, c wire.KBEntry, kind, floor string, incremental bool, rep *scanReport) (lines []ownerLine, newest string, ownerDays int) {
	day := s.day(c.Updated)
	if c.Updated.IsZero() {
		day = s.day(time.Now())
	}
	recent := s.day(c.Updated.AddDate(0, 0, -30))
	written := map[string]bool{}
	for n := 0; n < maxChatDays && day != "" && (day > floor || !incremental && day == floor); n++ {
		res, err := kbDay(ctx, s.hub, c.ID, day)
		if err != nil {
			rep.count("days_unreadable", 1)
			break
		}
		if res.Day != "" {
			day = res.Day
		}
		if newest == "" && len(res.Messages) > 0 {
			newest = day
		}
		if len(res.Messages) > 0 {
			rep.count("days_read", 1)
			if res.SentOrigin != "available" {
				// Without provenance a line a model wrote cannot be told from the owner's: the day is left out.
				rep.count("days_without_provenance", 1)
			} else {
				kept := ownerLines(res, c, kind, day, rep)
				if len(kept) > 0 && day >= recent {
					written[day] = true
				}
				lines = append(lines, kept...)
			}
		}
		if res.Prev == "" || res.Prev >= day {
			break
		}
		day = res.Prev
	}
	return lines, newest, len(written)
}

// ownerLines keeps a day's lines the owner typed.
func ownerLines(res wire.KBDayResult, c wire.KBEntry, kind, day string, rep *scanReport) []ownerLine {
	type parsed struct {
		line clean.DayLine
		msg  wire.KBDayMessage
	}
	var all []parsed
	for _, m := range res.Messages {
		if l, ok := clean.ParseDayLine(m.Text); ok {
			all = append(all, parsed{l, m})
		}
	}
	var out []ownerLine
	prev := ""
	for i, p := range all {
		if p.line.Speaker != clean.OwnerSpeaker {
			prev = p.line.Text
			continue
		}
		rep.count("owner_lines_read", 1)
		if p.msg.SentBy != "" || p.msg.Authored == "model" || p.msg.Authored == "model_edited" {
			rep.count("dropped_"+string(clean.AIWritten), 1)
			continue
		}
		text, why := clean.OwnerText(p.line.Text)
		if why == clean.Kept {
			for j, o := range all {
				if j != i && o.line.Speaker != clean.OwnerSpeaker && clean.CopiedFrom(text, o.line.Text) {
					why = clean.CopiedBack
					break
				}
			}
		}
		if why != clean.Kept {
			rep.count("dropped_"+string(why), 1)
			continue
		}
		out = append(out, ownerLine{Chat: c.ID, Source: c.Source, Kind: kind, Day: day, Text: text, Prev: clean.Clip(prev, 200)})
	}
	return out
}

var channelRe = regexp.MustCompile(`^[a-z0-9._-]{1,64}$`)

// channelOf folds a knowledge-base source to the channel family the tone cards bind (lark, wechat, mail, …).
func channelOf(source string) string {
	s := strings.ToLower(strings.TrimSpace(source))
	switch {
	case strings.HasPrefix(s, "lark") || strings.HasPrefix(s, "feishu"):
		return "lark"
	case strings.HasPrefix(s, "wechat") || strings.HasPrefix(s, "wecom"):
		return "wechat"
	case strings.Contains(s, "mail") || strings.HasPrefix(s, "imap"):
		return "mail"
	}
	if channelRe.MatchString(s) {
		return s
	}
	return ""
}

// chatSetting is the register the hub resolves for a chat (style.resolve derives it without a model from the chat's
// shape, size, reach and how often the owner writes there, the same derivation that later picks the card): familiar,
// or formal for large_group and public_professional. The knowledge base does not say whether a chat stays inside the
// owner's organisation, so its reach is internal only for a source the owner named in the internal_sources setting;
// an unknown reach is public_professional. A group's size comes from its meta.json members (the owner counted on top,
// which only ever errs toward the formal side). A setting that cannot be resolved (no tone cards on the hub, an error,
// no setting in the answer) is formal: the casual card learns only from history known to be familiar.
func chatSetting(ctx context.Context, s state, c wire.KBEntry, kind string, ownerDays int, rep *scanReport) string {
	if !s.styleOK || !s.granted["style.read"] {
		return "formal"
	}
	days := min(ownerDays, 30)
	signals := &wire.StyleSignals{Chat: "group", OwnerDays: &days}
	place := wire.StylePlace{Surface: "inbox_draft", Audience: "group", Signals: signals}
	if kind == "dm" {
		place.Audience, signals.Chat = "contact", "direct"
	} else if n, ok := memberCount(ctx, s, c.ID); ok {
		signals.Members = &n
	}
	ch := channelOf(c.Source)
	if ch != "" {
		place.Channel = wire.StyleChannel(ch)
	}
	if ch != "" && slices.Contains(s.cfg.InternalSources, ch) {
		signals.Reach = "internal"
		rep.count("chats_reach_internal", 1)
	} else {
		rep.count("chats_reach_unknown", 1)
	}
	res, err := styleResolve(ctx, s.hub, place)
	if err != nil || res.Setting != "familiar" {
		return "formal"
	}
	return "familiar"
}

// memberCount is a group's size from its meta.json members, the owner counted on top.
func memberCount(ctx context.Context, s state, id string) (int, bool) {
	none := 0
	var res wire.KBGetResult
	if err := s.hub.Call(ctx, "kb.get", wire.KBGetParams{Kind: "chats", ID: id, RecentChars: &none}, &res); err != nil {
		return 0, false
	}
	var meta struct {
		Members json.RawMessage `json:"members"`
	}
	if json.Unmarshal(res.Detail.Meta, &meta) != nil || len(meta.Members) == 0 {
		return 0, false
	}
	var list []json.RawMessage
	if json.Unmarshal(meta.Members, &list) == nil {
		return len(list) + 1, true
	}
	var n int
	if json.Unmarshal(meta.Members, &n) == nil && n > 0 {
		return n + 1, true
	}
	return 0, false
}

// heldOut says whether a line is kept back from drafting for the blind test (about one in ten, the same every run).
func heldOut(text string) bool {
	h := fnv.New32a()
	h.Write([]byte(clean.Normalize(text)))
	return h.Sum32()%10 == 0
}

// scrubberFor is a scrubber knowing the owner's names, the people's, the groups' and the projects' the knowledge base
// has. Without kb.read it still scrubs numbers, links and addresses.
func scrubberFor(ctx context.Context, s state) *clean.Scrubber {
	var people, groups, projects []string
	if s.granted["kb.read"] {
		if o, err := kbOwner(ctx, s.hub); err == nil {
			people = append(people, o.Name)
			people = append(people, o.Aliases...)
		}
		if es, err := kbList(ctx, s.hub, "people", time.Time{}, maxPeopleForScrubber); err == nil {
			for _, e := range es {
				people = append(people, e.Name)
			}
		}
		// Same crowding as collectAsOwner: page past tracker entries so the dm/group chats are reached instead of
		// spending the whole name budget on the ranked head. The pre-paging scrubber also put every non-dm chat
		// name (channels, mail, bots, …) into the group list; keep that coverage for inspected rejected names,
		// but under a separate bounded budget so a tracker-heavy list cannot register thousands of titles.
		if listed, err := kbListChats(ctx, s.hub, time.Time{}, maxPeopleForScrubber, maxOtherChatNamesForScrubber); err == nil {
			for _, e := range listed.Chats {
				if chatKind(e) == "dm" {
					people = append(people, e.Name)
				} else {
					groups = append(groups, e.Name)
				}
			}
			for _, e := range listed.Rejected {
				groups = append(groups, e.Name)
			}
		}
		if es, err := kbList(ctx, s.hub, "projects", time.Time{}, maxPeopleForScrubber); err == nil {
			for _, e := range es {
				projects = append(projects, e.Name)
			}
		}
	}
	return clean.NewScrubber(string(s.lang), people, groups, projects)
}
