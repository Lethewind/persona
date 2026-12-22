package signals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
)

// Item kinds of the hub's session items (hubapi.Item.Kind).
const (
	kUser       = "user"
	kAgent      = "agent"
	kToolUse    = "tool_use"
	kToolResult = "tool_result"
	kNotice     = "notice"
	kFold       = "fold"
)

// session is one session with activity on the day, and its folded page (the whole page: the day's items and the
// words before them, for context).
type session struct {
	hubapi.Session
	Ref                string             // "agents/<machine>/<session>"
	Source             string             // S1 for the assistant's own session, S3 for other agents
	SessionClass       entry.SessionClass // structural session class for S3 agent sessions
	SessionClassReason string
	FirstMsgOrigin     string
	FirstMsgRelay      string
	Items              []hubapi.Item
	start              time.Time
	end                time.Time
}

func (s *session) inDay(it hubapi.Item) bool { return !it.At.Before(s.start) && it.At.Before(s.end) }

func sessionRef(s hubapi.Session) string { return "agents/" + s.Machine + "/" + s.ID }

// contextSeqs: how far before the last day's end a folded page is read again, for the words around early hits.
const contextSeqs = 60

// gathered is a day's material: sessions with their folded pages, ask_user cards, to-dos.
type gathered struct {
	Day        string
	Start, End time.Time
	Sessions   []*session
	Cards      []hubapi.Interaction
	Todos      []hubapi.Todo
	Memories   []hubapi.MemoryFile
	// Ledger are the quotes of the hub's ledger entries by the user (empty on a hub without ledger support): what
	// verifies the user's words relayed in a task prompt (userMsgs).
	Ledger    []string
	FoldBytes int
	Missing   []string
	// ledgerFrozen, when set, is a Frame's confirmed relayed quotes (by quoteKey), in place of Ledger; ledgerSeen,
	// when set, collects the quotes Ledger confirms (Frame).
	ledgerFrozen map[string]bool
	ledgerSeen   map[string]bool

	// Content-free pagination diagnostics populated only when o.Hub implements
	// hubapi.ItemsPagedHub (0 means unavailable or zero pages read). Never persisted.
	rawItemsBytes   int
	maxSessRawBytes int
	maxPageRawBytes int
}

// gather reads the day from the hub: the sessions active that day, each as a folded page (fold_work=1: words, and
// every stretch of work as one line with counts), the cards, and the to-dos. A source the hub cannot give is noted
// in Missing and left out.
func gather(ctx context.Context, o Options, day string, sd *side) (*gathered, error) {
	if sd.Read == nil {
		sd.Read = map[string]Cursor{}
	}
	start, err := time.ParseInLocation("2006-01-02", day, o.loc())
	if err != nil {
		return nil, err
	}
	g := &gathered{Day: day, Start: start, End: start.AddDate(0, 0, 1)}
	if o.Hub == nil {
		g.Missing = append(g.Missing, "hub")
		return g, nil
	}
	missing := func(what string, err error) bool {
		if err == nil {
			return false
		}
		if ctx.Err() != nil {
			return true
		}
		g.Missing = append(g.Missing, what+": "+err.Error())
		if !errors.Is(err, hubapi.ErrNoScope) && !errors.Is(err, hubapi.ErrWaitingHub) {
			o.logf("signals: %s: %v", what, err)
		}
		return true
	}
	live, err := o.Hub.Sessions(ctx, g.Start)
	if !missing("sessions", err) {
		// The live list projects logical conversations at their root machine/session.
		// Keep its row when history repeats that address. History also lists archived
		// and inactive sessions, including physical segments with no root mapping.
		sessions := make([]hubapi.Session, 0, len(live))
		listed := make(map[string]int, len(live))
		for _, s := range live {
			ref := sessionRef(s)
			if i, seen := listed[ref]; seen {
				if s.Updated.After(sessions[i].Updated) {
					sessions[i] = s
				}
				continue
			}
			listed[ref] = len(sessions)
			sessions = append(sessions, s)
		}
		liveCount := len(sessions)
		if hh, ok := o.Hub.(hubapi.HistoryHub); ok {
			h, herr := hh.History(ctx, g.Start, time.Time{})
			switch {
			case herr != nil:
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				g.Missing = append(g.Missing, "history: "+herr.Error())
				o.logf("signals: history: %v", herr)
			default:
				for _, s := range h.Sessions {
					ref := sessionRef(s)
					if i, seen := listed[ref]; seen {
						// A switched root can inherit the active segment's start.
						// The history row at the same address can date it earlier.
						if sessions[i].ExecutionMachine != "" && !s.Started.IsZero() && s.Started.Before(sessions[i].Started) {
							sessions[i].Started = s.Started
						}
						continue
					}
					listed[ref] = len(sessions)
					sessions = append(sessions, s)
				}
			}
		}
		sort.Slice(sessions, func(i, j int) bool { return sessions[i].Started.Before(sessions[j].Started) })
		now := o.now()
		for _, s := range sessions {
			if s.Updated.Before(g.Start) || !s.Started.Before(g.End) {
				continue
			}
			ref := sessionRef(s)
			top, framed := 0, false
			if o.Frame != nil {
				if top, framed = o.Frame.Sessions[ref]; !framed {
					continue // not read the first time: it waits for the next day's pass
				}
			}
			fromLive := listed[ref] < liveCount // positions in listed describe the pre-sort merge
			what := "items " + ref
			if r := sd.ReadRefusals[ref]; r.shouldSkip(s, fromLive, now) {
				g.Missing = append(g.Missing, what+": "+r.Reason)
				continue
			}
			delete(sd.ReadRefusals, ref)
			q := hubapi.ItemsQuery{Fold: true}
			if c, ok := sd.Read[ref]; ok && c.Day < day {
				q.After = max(0, c.Seq-contextSeqs) // read on from the last day, with some words before for context
			}
			var items []hubapi.Item
			var err error
			if ph, ok := o.Hub.(hubapi.ItemsPagedHub); ok {
				var p hubapi.ItemsPage
				p, err = ph.ItemsPaged(ctx, s.Machine, s.ID, q)
				items = p.Items
				g.rawItemsBytes += p.RawBytes
				if p.RawBytes > g.maxSessRawBytes {
					g.maxSessRawBytes = p.RawBytes
				}
				if p.MaxPageBytes > g.maxPageRawBytes {
					g.maxPageRawBytes = p.MaxPageBytes
				}
			} else {
				items, err = o.Hub.Items(ctx, s.Machine, s.ID, q)
			}
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if reason, permanent := hubapi.ItemsFailure(err); reason != "" {
					sd.recordReadRefusal(ref, s, fromLive, reason, permanent, o.now())
					g.Missing = append(g.Missing, what+": "+reason)
					o.logf("signals: %s: %s", what, reason)
				} else {
					missing(what, err)
				}
				continue
			}
			g.FoldBytes += jsonItemsBytes(items)
			src := entry.SrcAgent
			if s.Assistant {
				src = entry.SrcAssistant
			}
			if framed {
				// What came after the first read (the session going on past midnight, a late message) is left out.
				items = slices.DeleteFunc(items, func(it hubapi.Item) bool { return it.Seq > top })
			}
			ss := &session{Session: s, Ref: ref, Source: src, Items: items, start: g.Start, end: g.End}
			sort.SliceStable(ss.Items, func(i, j int) bool { return ss.Items[i].Seq < ss.Items[j].Seq })
			if !s.Assistant {
				det := sources.ClassifyAgentSessionDetailed(s, ss.Items)
				ss.SessionClass = det.Class
				ss.SessionClassReason = det.Reason
				ss.FirstMsgOrigin = det.FirstMsgOrigin
				ss.FirstMsgRelay = det.FirstMsgRelay
			}
			g.Sessions = append(g.Sessions, ss)
			last := sd.Read[ref].Seq
			for _, it := range items {
				if it.At.Before(g.End) {
					last = max(last, it.Seq)
					if it.Fold != nil {
						last = max(last, it.Fold.To)
					}
				}
			}
			if c := sd.Read[ref]; day >= c.Day {
				sd.Read[ref] = Cursor{Seq: last, Day: day}
			}
		}
	}
	cards, err := o.Hub.Interactions(ctx, hubapi.InteractionsQuery{Since: g.Start, Before: g.End})
	if err != nil && !(errors.Is(err, hubapi.ErrWaitingHub) && len(cards) > 0) {
		missing("cards", err)
	}
	for _, c := range cards {
		if !c.Private && !c.At.Before(g.Start) && c.At.Before(g.End) {
			g.Cards = append(g.Cards, c)
		}
	}
	todos, err := o.Hub.Todos(ctx, g.Start)
	if !missing("todos", err) {
		for _, t := range todos {
			if !t.Updated.Before(g.Start) && t.Updated.Before(g.End) {
				g.Todos = append(g.Todos, t)
			}
		}
	}
	if lr, ok := o.Hub.(hubapi.LedgerReader); ok {
		if es, err := lr.Ledger(ctx, hubapi.LedgerQuery{By: "user"}); err == nil { // no ledger: nothing to verify by
			for _, e := range es {
				if e.By == "user" && e.Quote != "" && !e.Superseded() {
					g.Ledger = append(g.Ledger, e.Quote)
				}
			}
		}
	}
	mems, err := o.Hub.Memories(ctx, false)
	if !missing("memory", err) {
		g.Memories = mems
	}
	if o.Frame != nil {
		g.applyFrame(o.Frame)
	}
	return g, ctx.Err()
}

// msg is one message of the user's: a session's user text, or an answer on a card.
type msg struct {
	Source       string
	Ref          string
	Session      string // the session's ref, for "in different sessions"
	Seq          int
	At           time.Time
	Text         string
	Prior        string // the AI's line before it, or the card's question
	Card         bool
	Relayed      bool // the user's words relayed in a task prompt, verified by the hub's ledger
	SessionClass entry.SessionClass
	Authority    entry.SpeakerAuthority
}

// userMsgs lists the day's messages by the user. Texts the hub marks as not the user's (injected, relayed,
// Persona's own notices) come as notices and are not here. A user-role text that is not the user's either is left
// out too (0.2.0-beta.38: the speaker in three values): every one in a session Persona started (a
// task, a relay), and elsewhere one with a task prompt's or a relay's marks or a test probe's shape (internal/relay);
// pasted material is taken out of what is left. The user's words such a text relays count only when the hub's ledger
// has them by the user and they are not among the day's own messages already (Relayed: counted once).
func (g *gathered) userMsgs() []msg {
	var out []msg
	type claim struct {
		s     *session
		it    hubapi.Item
		prior string
		q     string
	}
	var claims []claim
	for _, s := range g.Sessions {
		prior := ""
		autoSession := s.ByPersona || s.SessionClass == entry.SessionDispatchedTask || s.SessionClass == entry.SessionScheduled
		for _, it := range s.Items {
			switch it.Kind {
			case kAgent:
				prior = it.Text
			case kUser:
				if !s.inDay(it) || strings.TrimSpace(it.Text) == "" {
					continue
				}
				rc := relay.Classify(it.Text)
				if autoSession || rc != relay.None {
					if s.ByPersona || s.SessionClass == entry.SessionDispatchedTask || rc == relay.Persona {
						for _, q := range relay.Quotes(it.Text) {
							claims = append(claims, claim{s, it, cut(prior, 300), q})
						}
					}
					continue
				}
				own, _ := relay.SplitPaste(it.Text)
				if own == "" {
					continue
				}
				out = append(out, msg{
					Source:       s.Source,
					Ref:          s.Ref,
					Session:      s.Ref,
					Seq:          it.Seq,
					At:           it.At,
					Text:         own,
					Prior:        cut(prior, 300),
					SessionClass: s.SessionClass,
				})
			}
		}
	}
	if len(claims) > 0 && (len(g.Ledger) > 0 || g.ledgerFrozen != nil) {
		has := func(list []string, q string) bool {
			nq := norm.Q(q)
			for _, x := range list {
				if nx := norm.Q(x); nq != "" && (nx == nq || utf8.RuneCountInString(nq) >= 4 && strings.Contains(nx, nq)) {
					return true
				}
			}
			return false
		}
		var ownTexts []string
		for _, m := range out {
			ownTexts = append(ownTexts, m.Text)
		}
		confirmed := func(q string) bool {
			if g.ledgerFrozen != nil {
				return g.ledgerFrozen[quoteKey(q)]
			}
			ok := has(g.Ledger, q)
			if ok && g.ledgerSeen != nil {
				g.ledgerSeen[quoteKey(q)] = true
			}
			return ok
		}
		for _, c := range claims {
			if confirmed(c.q) && !has(ownTexts, c.q) {
				out = append(out, msg{
					Source:       c.s.Source,
					Ref:          c.s.Ref,
					Session:      c.s.Ref,
					Seq:          c.it.Seq,
					At:           c.it.At,
					Text:         c.q,
					Prior:        c.prior,
					Relayed:      true,
					SessionClass: c.s.SessionClass,
					Authority:    entry.AuthAutomatedDispatch,
				})
				ownTexts = append(ownTexts, c.q)
			}
		}
	}
	for _, c := range g.Cards {
		if c.AnsweredBy != "user" || len(c.Answers) == 0 {
			continue
		}
		text := strings.TrimSpace(strings.Join(c.Answers, "\n"))
		if text == "" {
			continue
		}
		sess := "asks/" + c.ID
		if c.Session != "" {
			sess = "agents/" + c.Machine + "/" + c.Session
		}
		out = append(out, msg{Source: entry.SrcAsk, Ref: "asks/" + g.Day, Session: sess, At: c.At, Text: text, Prior: cut(c.Question, 300), Card: true})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// asks counts the questions the AI put to the user on the day: cards, and AI lines with a question answered by the
// user's next line (the denominator of R2).
func (g *gathered) asks() int {
	n := len(g.Cards)
	for _, s := range g.Sessions {
		for i, it := range s.Items {
			if it.Kind != kAgent || !s.inDay(it) || !containsAny(it.Text, []string{"?", "？"}) {
				continue
			}
			for _, nx := range s.Items[i+1:] {
				if nx.Kind == kUser {
					n++
					break
				}
				if nx.Kind == kAgent {
					break
				}
			}
		}
	}
	return n
}

// foldsUnknown counts the day's folds without an error count (a hub without fold-metadata support).
func (g *gathered) foldsUnknown() int {
	n := 0
	for _, s := range g.Sessions {
		for _, it := range s.Items {
			if it.Kind == kFold && it.Fold != nil && !it.Fold.Known && s.inDay(it) {
				n++
			}
		}
	}
	return n
}

func (g *gathered) session(ref string) *session {
	for _, s := range g.Sessions {
		if s.Ref == ref {
			return s
		}
	}
	return nil
}

// jsonItemsBytes returns the exact byte length of json.Marshal(items) without
// allocating a full serialized buffer for the entire slice.
func jsonItemsBytes(items []hubapi.Item) int {
	if items == nil {
		return len("null")
	}
	if len(items) == 0 {
		return len("[]")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	total := 2 + (len(items) - 1) // '[' + ']' + commas
	for i := range items {
		buf.Reset()
		if err := enc.Encode(&items[i]); err != nil {
			return 0
		}
		// json.Encoder.Encode appends a single trailing '\n' beyond json.Marshal output.
		total += buf.Len() - 1
	}
	return total
}

// nofoldFoldBytes returns the total JSON byte length (via jsonItemsBytes) of
// gathered sessions that have no folded work stretches. It runs outside the
// gather loop as a pure read-only pass over g.Sessions.
func nofoldFoldBytes(sessions []*session) int {
	total := 0
	for _, s := range sessions {
		if len(folds(s)) == 0 {
			total += jsonItemsBytes(s.Items)
		}
	}
	return total
}
