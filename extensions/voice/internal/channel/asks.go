package channel

import (
	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/transcript"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Ask is something asked in a channel as text, waiting for the owner's reply.
type Ask struct {
	ID        string           `json:"id"`
	Channel   string           `json:"channel"`
	MachineID string           `json:"machine_id"`
	SessionID string           `json:"session_id"`
	Kind      string           `json:"kind"`
	Title     string           `json:"title,omitempty"`
	Questions []proto.Question `json:"questions,omitempty"`
	// Answers so far, a question at a time (Step is the one asked now).
	Answers map[string]string `json:"answers,omitempty"`
	Step    int               `json:"step,omitempty"`
	// Options are a terminal dialog's option keys, in the order they were numbered.
	Options []string  `json:"options,omitempty"`
	At      time.Time `json:"at"`
	// CreatedAt identifies the interaction occurrence. Older persisted asks have
	// no timestamp and retain legacy ID-only behavior.
	CreatedAt time.Time `json:"created_at,omitempty"`
	// Later: the assistant's ask_user raised with wait false (proto.Interaction.AskedWithoutWaiting). No turn waits on
	// it, so only a reply that reads as its answer (ReadsAsAnswer) is one; other words are an ordinary message.
	Later bool `json:"later,omitempty"`
}

// NewAsk is ix as something to ask in channel.
func NewAsk(channel string, ix proto.Interaction, now time.Time) *Ask {
	return &Ask{ID: ix.ID, Channel: channel, MachineID: ix.MachineID, SessionID: ix.SessionID, Kind: ix.Kind, Title: askTitle(ix),
		Questions: ix.Questions, At: now, CreatedAt: ix.CreatedAt, Later: ix.AskedWithoutWaiting()}
}

// askTitle is the bracketed title (full-width lenticular brackets) an ask starts with: its conversation's title without the blocks a first message starts with
// (stripped before anything clips it), else the project.
func askTitle(ix proto.Interaction) string {
	if t := transcript.Title(ix.SessionTitle); t != "" || ix.SessionTitle == "" || ix.Cwd == "" {
		return t
	}
	return path.Base(ix.Cwd)
}

// The words a reply answers with, in any of the three languages whatever the user's is now (the texts asking say the
// user's language's, but someone may answer in another): compared lowercased, without trailing punctuation.
var (
	yes = []string{"允许", "同意", "确认", "可以", "好", "好的", "好了", "好吧", "行", "行吧", "批准",
		"y", "yes", "ok", "okay", "yeah", "yep", "approved", "allow", "sure", "approve",
		"許可", "はい", "承認", "いいよ", "いいです"}
	no = []string{"拒绝", "不批准", "不允许", "不同意", "不行", "不要", "取消", "n", "no", "deny",
		"reject", "cancel", "拒否", "いいえ", "だめ", "ダメ", "キャンセル", "却下"}
	planRun     = []string{"批准并自动执行", "批准并运行", "批准运行", "自动执行", "approve and run", "run", "auto", "承認して自動実行", "自動実行"}
	planApprove = []string{"批准", "approve", "承認"}
)

// trailing is the punctuation a reply may end with, ignored when reading it: sentence stops, commas, a wave; not a
// word of the answer itself.
const trailing = "。.．,，、!！?？~～"

func is(text string, words []string) bool {
	t := strings.ToLower(strings.TrimRight(strings.TrimSpace(text), trailing))
	return slices.Contains(words, t)
}

// IsApprovalWord says whether text is only a word that approves or refuses a card (yes, no, the plan's approve), in
// any of the three languages: a voice conversation does not send it on while its conversation waits on such a card,
// since a card is answered on the screen (docs/assistant/voice.md "Sending, gates, and 409").
func IsApprovalWord(text string) bool {
	return is(text, yes) || is(text, no) || is(text, planApprove)
}

// numberEnd is the punctuation an option number may end with (a full stop, an enumeration comma, !); not ? — "1?"
// asks what 1 is.
const numberEnd = "。.．、!！"

// circledOne is ①; circled digits run ①…⑳ (U+2460…U+2473), the shapes a phone's keyboard offers for a list number.
const (
	circledOne = '①'
	circledMax = 20
)

// numberWrappers are the paired brackets a phone puts around a typed number, whole: (1) and [1] in
// half- and full-width forms, and the CJK corner and lenticular brackets. A right parenthesis after the bare digits,
// 1) in half- or full-width, is stripped below.
var numberWrappers = [][2]rune{
	{'（', '）'}, {'(', ')'}, {'【', '】'}, {'[', ']'}, {'「', '」'}, {'『', '』'},
}

// number reads text as an option number: full-width digits (a Chinese or Japanese keyboard's) count, a trailing full
// stop too, and so do the shapes phones type a number in: a circled digit ①, a paired bracket around the whole
// number, or a trailing right parenthesis. A leading zero is no number, and a question mark stays a question ("1?",
// "①?").
func number(text string) (int, bool) {
	t := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(text), numberEnd))
	if t == "" {
		return 0, false
	}
	if r := []rune(t); len(r) == 1 {
		if n := int(r[0]) - int(circledOne) + 1; n >= 1 && n <= circledMax {
			return n, true
		}
	}
	t = unwrappedNumber(t)
	var b strings.Builder
	for _, r := range t {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r >= '０' && r <= '９':
			b.WriteRune('0' + r - '０')
		default:
			return 0, false
		}
	}
	if d := b.String(); d != "" && d[0] != '0' {
		n, err := strconv.Atoi(d)
		return n, err == nil
	}
	return 0, false
}

// unwrappedNumber takes the phone shapes off a number typed whole: a paired bracket around it (full-width or not), or a right
// parenthesis after it 1). Anything that is not exactly the wrapper around the digits is returned as it was.
func unwrappedNumber(text string) string {
	r := []rune(text)
	if len(r) >= 3 {
		for _, w := range numberWrappers {
			if r[0] == w[0] && r[len(r)-1] == w[1] {
				return string(r[1 : len(r)-1])
			}
		}
	}
	if len(r) >= 2 && (r[len(r)-1] == ')' || r[len(r)-1] == '）') {
		return string(r[:len(r)-1])
	}
	return text
}

// ReadAnswer reads text as the answer to a: the resolution once complete (done), or what to say in l when text does
// not answer it (again). A question of several takes one answer per message: a.Step moves on, and the caller asks
// QuestionText(l, a, a.Step) next.
func ReadAnswer(l i18n.Lang, a *Ask, text string) (r proto.Resolution, done bool, again string) {
	t, f := true, false
	switch a.Kind {
	case proto.IxPermission:
		switch {
		case is(text, yes):
			r.Allow = &t
		case is(text, no):
			r.Allow = &f
		default:
			return r, false, i18n.T(l, "channel-asks.again_permission")
		}
		return r, true, ""
	case proto.IxPlan:
		n, numbered := number(text)
		switch {
		case numbered && n == 1 || is(text, planRun):
			r.Approve, r.Mode = &t, "bypassPermissions"
		case numbered && n == 2 || is(text, planApprove) || is(text, yes):
			r.Approve, r.Mode = &t, "acceptEdits"
		case is(text, no):
			r.Approve = &f
		default:
			r.Approve, r.Feedback = &f, text
		}
		return r, true, ""
	case proto.IxScreen:
		n, ok := number(text)
		if !ok || n < 1 || n > len(a.Options) {
			return r, false, i18n.T(l, "channel-asks.again_screen", i18n.Args{"max": len(a.Options)})
		}
		r.Option = a.Options[n-1]
		return r, true, ""
	case proto.IxQuestion:
		if a.Step >= len(a.Questions) {
			return r, false, i18n.T(l, "channel-asks.again_question")
		}
		q := a.Questions[a.Step]
		if a.Answers == nil {
			a.Answers = map[string]string{}
		}
		a.Answers[q.Question] = optionAnswer(q, text)
		a.Step++
		if a.Step < len(a.Questions) {
			return r, false, ""
		}
		r.Answers = a.Answers
		return r, true, ""
	}
	return r, false, i18n.T(l, "channel-asks.again_app")
}

// optionAnswer is text as an answer to q: the options it names (MatchOption: numbers, ordinals, labels; several for a
// multi-select) become their labels, anything else is the answer itself.
func optionAnswer(q proto.Question, text string) string {
	if label, ok := MatchOption(q, text); ok {
		return label
	}
	return strings.TrimSpace(text)
}
