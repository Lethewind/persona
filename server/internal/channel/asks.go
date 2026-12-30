package channel

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

const maxQuestionBodyBytes = 800

// A channel without buttons (asks: text) gets what an agent asks — a question, a permission, a plan, a terminal
// dialog — as text, and the owner's next message answers it: a number, "allow" / "deny", "approve" (in Chinese), or words. The latest one
// asked is the one a reply answers; one answered somewhere else (the app) is let go, and the reply is then an
// ordinary message (docs/extensions/channels.md "Questions and approvals").

// Ask is something asked in a channel as text, waiting for the owner's reply.
type Ask struct {
	// OwnerGeneration binds a saved message to one tenure of a replaceable provider.
	OwnerGeneration int64            `json:"owner_generation,omitempty"`
	ID              string           `json:"id"`
	Channel         string           `json:"channel"`
	MachineID       string           `json:"machine_id"`
	SessionID       string           `json:"session_id"`
	Kind            string           `json:"kind"`
	Title           string           `json:"title,omitempty"`
	Questions       []proto.Question `json:"questions,omitempty"`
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
	// AwayAt is since when its card is put away, because the terminal that asks cannot be read (proto.DismissedUnreadable).
	// The ask waits for the card to come back, and takes no answer meanwhile. Zero: the card is up.
	AwayAt time.Time `json:"away_at,omitzero"`
	// Text is what was sent to ask it, to say it again. Empty on an ask kept from before.
	Text string `json:"text,omitempty"`
	// Refused: the core takes no yes to its card from a channel (ReplyRefused), so it is answered elsewhere: refusedInApp
	// or refusedInTerminal, or in the channel but by its buttons alone (RefusedTyped). It waits all the same, with Later, so that a yes, a no or a number meant for it reaches no
	// earlier question; ReadAnswer then says where to go. Empty: a reply answers it.
	Refused string `json:"refused,omitempty"`
	// MessageID is the message with this ask's buttons, which says how the question ended once it is over. Empty: it was
	// asked in text alone.
	MessageID string `json:"message_id,omitempty"`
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

// CanSubmitPermissionFields guards both the form and the live interaction at submission.
// Older senders may name a password without setting Secret. Never collect part of a mixed form.
func CanSubmitPermissionFields(ch string, ix proto.Interaction) bool {
	if ch != Feishu || ix.Kind != proto.IxPermission || ix.Private || ix.Secret || len(ix.Fields) == 0 {
		return false
	}
	for _, f := range ix.Fields {
		if f.Secret || proto.SecretKey(f.Key) || proto.SecretKey(f.Label) {
			return false
		}
	}
	return true
}

// AskHead is what a text about a starts with, so that the owner knows which conversation asks; "" without a title.
func AskHead(l i18n.Lang, a *Ask) string {
	if t := FirstLine(transcript.Title(a.Title)); t != "" { // an ask kept from before NewAsk cleaned it
		return i18n.T(l, "channel-asks.head", i18n.Args{"title": t})
	}
	return ""
}

// AskText is the text asking ix in l (it fills in a's options); false when a does not wait for a reply in the channel
// (the text then says where it is answered). A card ReplyRefused also says where, but waits (Ask.Refused).
func AskText(l i18n.Lang, ix proto.Interaction, a *Ask) (string, bool) {
	head := AskHead(l, a)
	reply := func(key string) string { // how to answer, unless the buttons under the text say it
		if a.Refused == RefusedTyped {
			return ""
		}
		return i18n.T(l, "channel-asks."+key)
	}
	switch {
	case ix.AnswerIn == proto.AnswerAppOrca: // a card to read: what it asks, without the words that say how to reply
		return head + ToReadText(ix) + "\n\n" + i18n.T(l, "card-answer_in.orca"), false
	case len(ix.Fields) > 0:
		return head + i18n.T(l, "channel-asks.fields_in_app", i18n.Args{"summary": FirstLine(ix.Summary)}), false
	case ReplyRefused(ix):
		return head + refuse(l, ix, a), true
	case ix.Kind == proto.IxPermission:
		what := strings.TrimSpace(ix.Summary)
		if what == "" {
			what = toolBrief(ix.ToolInput)
		}
		if ix.Reason != "" {
			what += i18n.T(l, "channel-asks.reason", i18n.Args{"reason": ix.Reason})
		}
		return head + i18n.T(l, "channel-asks.permission", i18n.Args{"tool": toolName(l, ix), "what": Clip(what, maxPermissionText)}) + reply("reply_permission"), true
	case ix.Kind == proto.IxPlan:
		return head + i18n.T(l, "channel-asks.plan", i18n.Args{"plan": Clip(ix.Plan, 3000)}) + reply("reply_plan"), true
	case ix.Kind == proto.IxQuestion && len(ix.Questions) > 0:
		return head + QuestionText(l, a, 0), true
	case ix.Kind == proto.IxScreen && ix.Dialog != nil && len(ix.Dialog.Options) > 0 && !ix.Dialog.Multi:
		a.numberOptions(ix)
		var lines []string
		for i, o := range ix.Dialog.Options {
			lines = append(lines, fmt.Sprintf("%d. %s", i+1, o.Label))
		}
		q := strings.TrimSpace(ix.Dialog.Question)
		if ix.Dialog.Detail != "" {
			q = strings.TrimSpace(ix.Dialog.Detail) + "\n" + q
		}
		return head + i18n.T(l, "channel-asks.screen", i18n.Args{"question": Clip(q, 1500), "options": strings.Join(lines, "\n")}) + reply("reply_screen"), true
	}
	return head + i18n.T(l, "channel-asks.other", i18n.Args{"summary": FirstLine(ix.Summary)}), false
}

// numberOptions keeps the keys of ix's dialog's options, in the order a reply numbers them.
func (a *Ask) numberOptions(ix proto.Interaction) {
	a.Options = nil
	if ix.Dialog != nil {
		for _, o := range ix.Dialog.Options {
			a.Options = append(a.Options, o.Key)
		}
	}
}

// ToReadText is what ix, a card to read, asks: its question with the choices under it, its plan, or what it wants to run.
func ToReadText(ix proto.Interaction) string {
	switch {
	case ix.Kind == proto.IxPlan:
		return Clip(ix.Plan, 3000)
	case ix.Kind == proto.IxQuestion && len(ix.Questions) > 0:
		text := ix.Questions[0].Question
		for _, o := range ix.Questions[0].Options {
			text += "\n• " + o.Label
			if o.Description != "" {
				text += " — " + o.Description
			}
		}
		return Clip(text, 3000)
	}
	what := cmp.Or(strings.TrimSpace(ix.Summary), toolBrief(ix.ToolInput))
	return Clip(strings.TrimSpace(ix.ToolName+"\n"+what), 1500)
}

// QuestionText asks a's question i in l.
func QuestionText(l i18n.Lang, a *Ask, i int) string {
	q := a.Questions[i]
	var b strings.Builder
	if len(a.Questions) > 1 {
		b.WriteString(i18n.T(l, "channel-asks.question_step", i18n.Args{"n": i + 1, "total": len(a.Questions)}))
	}
	b.WriteString(i18n.T(l, "channel-asks.question_asks"))
	if q.Header != "" && q.Header != q.Question {
		b.WriteString(i18n.T(l, "channel-asks.question_header", i18n.Args{"header": q.Header}))
	}
	b.WriteString(q.Question)
	body := strings.TrimSpace(q.Body)
	if q.BodyFormat == "markdown" {
		body = textfmt.PlainDisplayMarkdown(body)
	}
	if body != "" {
		b.WriteString("\n\n")
		b.WriteString(textfmt.ClipBytes(body, maxQuestionBodyBytes))
		b.WriteByte('\n')
	}
	for j, o := range q.Options {
		fmt.Fprintf(&b, "\n%d. %s", j+1, o.Label)
		if o.Description != "" {
			b.WriteString(" — " + o.Description)
		}
	}
	switch {
	case len(q.Options) > 0 && q.MultiSelect:
		b.WriteString(i18n.T(l, "channel-asks.reply_numbers"))
	case len(q.Options) > 0:
		b.WriteString(i18n.T(l, "channel-asks.reply_number"))
	default:
		b.WriteString(i18n.T(l, "channel-asks.reply_free"))
	}
	return b.String()
}

// StillAsks says again what a waits for, as it was asked: the question it is at now, or its card's text. For an ask kept
// from before Text, no more than which conversation asks; "" when that is not known either, or no reply answers it.
func StillAsks(l i18n.Lang, a *Ask) string {
	if a.Refused != "" { // no reply answers it
		return ""
	}
	if step := min(a.Step, len(a.Questions)-1); a.Kind == proto.IxQuestion && step >= 0 {
		return AskHead(l, a) + QuestionText(l, a, step)
	}
	return cmp.Or(a.Text, AskHead(l, a))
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
// question mark ("allow?", "批准？" ask about the card rather than approve or refuse it).
const trailing = "。.．,，、!！~～"

func is(text string, words []string) bool {
	t := strings.ToLower(strings.TrimRight(strings.TrimSpace(text), trailing))
	return slices.Contains(words, t)
}

// denyWithReason reads text as a deny word followed by a colon (half- or full-width) and a non-empty reason. Spaces
// may sit before the colon and around the reason. Only a colon separates the word from its reason: a comma, a space
// or a newline after the word is ordinary speech ("no, use the other file", "不要，换一个方案"), so it is not an answer.
// The reason is text for the agent, never parsed as a command.
func denyWithReason(text string) (reason string, ok bool) {
	t := strings.TrimSpace(text)
	lower := strings.ToLower(t)
	runes := []rune(t)
	for _, word := range no {
		w := []rune(word)
		if len(runes) < len(w) || !strings.HasPrefix(lower, word) {
			continue
		}
		i := len(w)
		for i < len(runes) && (runes[i] == ' ' || runes[i] == '\t') {
			i++
		}
		if i >= len(runes) || (runes[i] != ':' && runes[i] != '：') {
			continue
		}
		reason = strings.TrimSpace(string(runes[i+1:]))
		if reason == "" { // "deny:" asks for the reason but gives none: it is not an answer, as before
			return "", false
		}
		return reason, true
	}
	return "", false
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

// TypedAnswerKinds are the kinds of card ReadAnswer takes a channel's text answer for: what an owner's message in a
// channel may answer (the hub's owner action for the message, extmgr/owneraction Ledger.Message).
var TypedAnswerKinds = []string{proto.IxPermission, proto.IxPlan, proto.IxScreen, proto.IxQuestion}

// ReadAnswer reads text as the answer to a: the resolution once complete (done), or what to say in l when text does
// not answer it (again). A question of several takes one answer per message: a.Step moves on, and the caller asks
// QuestionText(l, a, a.Step) next.
func ReadAnswer(l i18n.Lang, a *Ask, text string) (r proto.Resolution, done bool, again string) {
	denyReason, denyWith := denyWithReason(text)
	if a.Refused != "" &&
		!(a.Refused == RefusedTyped && a.Kind == proto.IxPermission && denyWith) {
		// A button channel answers a permission with its buttons, but the owner may still type "deny: reason": only
		// that one case passes. Bare words and every other refusal keep pointing to the buttons or the app.
		return r, false, AskHead(l, a) + refusedWhere(l, a)
	}
	t, f := true, false
	switch a.Kind {
	case proto.IxPermission:
		switch {
		case is(text, yes):
			r.Allow = &t
		case is(text, no):
			r.Allow = &f
		case denyWith:
			r.Allow = &f
			r.Message = denyReason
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

// ReadsAsAnswer says whether text reads as a reply to a, not an ordinary message: Allow / Deny, a plan's numbers or
// approve words, a terminal dialog's option number, or one of the current question's options. Free words do not: they
// may be a new message. It is used for an ask that ended elsewhere, whose late reply must not go into the conversation.
func ReadsAsAnswer(a *Ask, text string) bool {
	switch a.Kind {
	case proto.IxPermission:
		_, denyWith := denyWithReason(text)
		return is(text, yes) || is(text, no) || denyWith
	case proto.IxPlan:
		n, numbered := number(text)
		return numbered && (n == 1 || n == 2) || is(text, planRun) || is(text, planApprove) || is(text, yes) || is(text, no)
	case proto.IxScreen:
		n, ok := number(text)
		return ok && n >= 1 && n <= len(a.Options)
	case proto.IxQuestion:
		step := min(a.Step, len(a.Questions)-1)
		if step < 0 || len(a.Questions[step].Options) == 0 {
			return false
		}
		_, ok := MatchOption(a.Questions[step], text)
		return ok
	}
	return false
}

// optionAnswer is text as an answer to q: the options it names (MatchOption: numbers, ordinals, labels; several for a
// multi-select) become their labels, anything else is the answer itself.
func optionAnswer(q proto.Question, text string) string {
	if label, ok := MatchOption(q, text); ok {
		return label
	}
	return strings.TrimSpace(text)
}

// Answered is the line in l saying what a reply did.
func Answered(l i18n.Lang, r proto.Resolution) string {
	key := "answered"
	switch {
	case r.Allow != nil && *r.Allow:
		key = "allowed"
	case r.Allow != nil:
		key = "denied"
	case r.Approve != nil && *r.Approve:
		key = "approved"
	case r.Approve != nil && r.Feedback != "":
		key = "sent_back_with_note"
	case r.Approve != nil:
		key = "sent_back"
	}
	return i18n.T(l, "channel-asks."+key)
}

func toolName(l i18n.Lang, ix proto.Interaction) string {
	if ix.ToolTitle != "" { // the manager's own tools, by their name for people
		return ix.ToolTitle
	}
	if ix.ToolName != "" {
		return ix.ToolName
	}
	return i18n.T(l, "channel-asks.an_action")
}

// toolBrief is a tool call's input in a line or two: its command, file or URL when it has one, else its first other
// text argument, else the input with every argument named like a credential masked (#4734).
func toolBrief(input json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(input, &m) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "path", "url", "pattern", "query"} {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	if s := proto.ArgGist(input); s != "" {
		return Clip(s, 300)
	}
	return Clip(proto.RedactArgs(input), 300)
}

// FirstLine is s's first line, clipped.
func FirstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return Clip(line, 200)
}

// Clip is s cut to n runes, with an ellipsis when cut.
func Clip(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}
