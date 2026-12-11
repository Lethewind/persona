package inboxcontext

import (
	"encoding/json"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	// SettledReplied indicates the owner answered the item in the source conversation.
	SettledReplied = "replied"
	// SettledOver indicates the matter is over for another reason.
	SettledOver = "over"
	// SettledCommitted indicates the owner took on follow-up work.
	SettledCommitted = "committed"
	// RecalledMessageText is how the Lark plugin writes a recalled message: it says nothing.
	RecalledMessageText = "(撤回了一条消息)" // i18n-ignore: the connector's own words, matched, never shown
)

var contextIDsRe = lazyre.New(`\(id=([^,()\s]+)`)

// SettleMessage is one message decoded from a connector group tool response.
type SettleMessage struct {
	id      string
	pos     string
	at      string
	sender  string
	text    string
	replyTo string
	thread  string
	mine    bool
}

type rawSettleMessage struct {
	ID      string `json:"id"`
	Pos     string `json:"pos"`
	At      string `json:"at"`
	Sender  string `json:"sender"`
	Text    string `json:"text"`
	ReplyTo string `json:"reply_to"`
	Thread  string `json:"thread"`
	Mine    bool   `json:"mine"`
}

// NewSettleMessage constructs a SettleMessage for verdict evaluation.
func NewSettleMessage(id, pos, at, sender, text, replyTo, thread string, mine bool) SettleMessage {
	return SettleMessage{id: id, pos: pos, at: at, sender: sender, text: text, replyTo: replyTo, thread: thread, mine: mine}
}

func (m SettleMessage) ID() string      { return m.id }
func (m SettleMessage) Pos() string     { return m.pos }
func (m SettleMessage) At() string      { return m.at }
func (m SettleMessage) Sender() string  { return m.sender }
func (m SettleMessage) Text() string    { return m.text }
func (m SettleMessage) ReplyTo() string { return m.replyTo }
func (m SettleMessage) Thread() string  { return m.thread }
func (m SettleMessage) Mine() bool      { return m.mine }

// ParseSettleMessages reads as many whole messages from a group tool's JSON answer as fit
// before any hub 8 KB truncation.
func ParseSettleMessages(result string) []SettleMessage {
	dec := json.NewDecoder(strings.NewReader(result))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	var out []SettleMessage
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return out
		}
		if key != "messages" {
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return out
			}
			continue
		}
		if t, err := dec.Token(); err != nil || t != json.Delim('[') {
			return out
		}
		for dec.More() {
			var m rawSettleMessage
			if dec.Decode(&m) != nil {
				return out
			}
			out = append(out, SettleMessage{
				id: m.ID, pos: m.Pos, at: m.At, sender: m.Sender,
				text: m.Text, replyTo: m.ReplyTo, thread: m.Thread, mine: m.Mine,
			})
		}
		return out
	}
	return out
}

// PositionAfter reports whether decimal message position a comes strictly after b; returns false
// when either is not a decimal integer.
func PositionAfter(a, b string) bool {
	x, ok1 := new(big.Int).SetString(a, 10)
	y, ok2 := new(big.Int).SetString(b, 10)
	return ok1 && ok2 && x.Cmp(y) > 0
}

// ExtractLastContextID returns the newest message id named in an event's context ("… (id=<id>…)").
func ExtractLastContextID(contextText string) string {
	matches := contextIDsRe.FindAllStringSubmatch(contextText, -1)
	if len(matches) == 0 {
		return ""
	}
	return strings.TrimSpace(matches[len(matches)-1][1])
}

// SettleFloor returns the position after which messages count as settlement evidence.
func SettleFloor(settledOf, last string) string {
	if PositionAfter(settledOf, last) {
		return settledOf
	}
	return last
}

// EvalSettleVerdict decides from messages after the event's newest position what can be determined
// without a model, returning how ("replied" or ""), the owner's reply position, and the newest later
// message position.
func EvalSettleVerdict(anchor, contextText, last, start, settledOf string, group bool, others []string, msgs []SettleMessage) (how, at, newest string) {
	ours := map[string]bool{anchor: true}
	for _, m := range contextIDsRe.FindAllStringSubmatch(contextText, -1) {
		ours[m[1]] = true
	}
	named := len(ours) > 1
	floor := SettleFloor(settledOf, last)
	var later []SettleMessage
	for _, m := range msgs {
		switch {
		case PositionAfter(m.pos, floor):
			if !m.mine || m.text != RecalledMessageText {
				later = append(later, m)
			}
		case PositionAfter(m.pos, last):
		case !named && !m.mine && (start == "" || !PositionAfter(start, m.pos)):
			ours[m.id] = true
		}
	}
	if len(later) == 0 {
		return "", "", ""
	}
	newest = later[len(later)-1].pos
	for _, m := range later {
		if !m.mine {
			continue
		}
		targeted := ours[m.replyTo] || m.thread != "" && ours[m.thread]
		between := slices.ContainsFunc(others, func(o string) bool { return PositionAfter(o, last) && PositionAfter(m.pos, o) })
		if targeted || !group && !between {
			how, at = SettledReplied, m.pos
		}
	}
	return how, at, newest
}

// BuildSettlePromptLines converts messages strictly after floor (excluding owner recalls) into
// settle prompt lines, returning the newest later position and the owner's first later position.
func BuildSettlePromptLines(floor string, msgs []SettleMessage) (later []prompts.InboxSettledLine, newestPos, firstMinePos string) {
	for _, m := range msgs {
		if !PositionAfter(m.pos, floor) || m.mine && m.text == RecalledMessageText {
			continue
		}
		line := prompts.InboxSettledLine{Sender: m.sender, Text: m.text, Mine: m.mine, ReplyTo: m.replyTo, Thread: m.thread}
		if t, err := time.Parse(time.RFC3339, m.at); err == nil {
			line.At = t.Format("01-02 15:04")
		}
		later = append(later, line)
		newestPos = m.pos
		if m.mine && firstMinePos == "" {
			firstMinePos = m.pos
		}
	}
	return later, newestPos, firstMinePos
}

// MapSettledVerdict normalizes a model settle verdict against observed positions so "replied"
// and "committed" only apply when the owner actually wrote a later message.
func MapSettledVerdict(state, why, todo, firstMinePos, newestPos string) (how, outWhy, outTodo, at string) {
	switch {
	case state == SettledReplied && firstMinePos != "":
		return SettledReplied, why, "", firstMinePos
	case state == SettledReplied || state == SettledOver:
		return SettledOver, why, "", newestPos
	case state == SettledCommitted && firstMinePos != "":
		return SettledCommitted, why, todo, firstMinePos
	default:
		return "", "", "", ""
	}
}

// SelectSettleBatch prunes stale settleAsked/settleSeen keys, collects due candidates, sorts by oldest asked
// then newest updated, caps to limit, and stamps settleAsked with now.
func SelectSettleBatch[I any](
	items map[string]I,
	settleAsked map[string]time.Time,
	settleSeen map[string]string,
	now time.Time,
	every time.Duration,
	limit int,
	idOf func(I) string,
	openOf func(I) bool,
	updatedOf func(I) time.Time,
	isCandidate func(I) bool,
	isDueEvidence func(I) bool,
) []I {
	for id := range settleAsked {
		it, ok := items[id]
		if !ok || !isCandidate(it) {
			delete(settleAsked, id)
		}
	}
	for id := range settleSeen {
		it, ok := items[id]
		if !ok || !openOf(it) {
			delete(settleSeen, id)
		}
	}
	var todo []I
	for _, it := range items {
		if isDueEvidence(it) && now.Sub(settleAsked[idOf(it)]) >= every {
			todo = append(todo, it)
		}
	}
	slices.SortFunc(todo, func(x, y I) int {
		if c := settleAsked[idOf(x)].Compare(settleAsked[idOf(y)]); c != 0 {
			return c
		}
		return updatedOf(y).Compare(updatedOf(x))
	})
	todo = todo[:min(len(todo), limit)]
	for _, it := range todo {
		settleAsked[idOf(it)] = now
	}
	return todo
}
