package inboxcontext

import (
	"encoding/json"
	"math/big"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	// SettledReplied indicates the owner answered the item in the source conversation.
	SettledReplied = "replied"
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
