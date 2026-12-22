package outboundvoice

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Who wrote a message Persona sent from the owner's own account (sent_as_user.authored and tone_card, #28305;
// docs/extensions/connectors.md "Sent as the user").

// The surfaces of a direct send (let_through kind "user_direct") where the owner types the text themselves: the
// conversation page's composer (extmgr's messaging outbound) and the Inbox reply box. The other direct surfaces
// (inbox_suggestion, handoff_card, task_draft) send a model's draft the owner confirmed.
const (
	SurfaceComposer   = "composer"
	SurfaceInboxReply = "inbox_reply"
)

// AuthoredBy says who wrote an outward write's text: the owner for a direct send from a surface they type on
// (SurfaceComposer, SurfaceInboxReply) with no model draft behind it, else the model; model_edited when draft, the
// model's text the owner saw, is given and differs from sent (DraftEdited). A draft given on a surface the owner types
// on is one the reply box was handed (MadeFrom): its send is the model's.
func AuthoredBy(kind, surface, draft, sent string) proto.SentAuthored {
	if kind == "user_direct" && (surface == SurfaceComposer || surface == SurfaceInboxReply) && strings.TrimSpace(draft) == "" {
		return proto.SentAuthoredOwner
	}
	if DraftEdited(draft, sent) {
		return proto.SentAuthoredModelEdited
	}
	return proto.SentAuthoredModel
}

// DraftEdited says whether the owner changed draft, a model's text, before sent went out: line endings and the space
// around it aside. An empty draft (none known) is not an edit.
func DraftEdited(draft, sent string) bool {
	d := strings.TrimSpace(normalizeLineEndings(draft))
	return d != "" && d != strings.TrimSpace(normalizeLineEndings(sent))
}

// EditedDraft is draft when the owner changed it before sending sent (DraftEdited), else "": an audited send's
// EditedFrom, compared again with the text as it went out.
func EditedDraft(draft, sent string) string {
	if DraftEdited(draft, sent) {
		return draft
	}
	return ""
}

// LedgerAuthored is who wrote row's text: the row's own word when it has one (a value from a newer peer included,
// which is not the model's to this side), else, for a row written before the column existed, what its let_through
// says (AuthoredBy of its kind, surface and edited_from).
func LedgerAuthored(row connectorwire.SentAsUser) proto.SentAuthored {
	if row.Authored != "" {
		return row.Authored
	}
	var through struct {
		Kind       string `json:"kind"`
		Surface    string `json:"surface"`
		EditedFrom string `json:"edited_from"`
	}
	_ = json.Unmarshal(row.LetThrough, &through)
	return AuthoredBy(through.Kind, through.Surface, through.EditedFrom, row.Text)
}

// IsOwnerAuthoredHumanSend reports whether row is a hand-typed owner message sent as the owner
// (not a model draft, not model-edited, and not a bot-identity send). Such rows remain eligible as
// pure human owner style samples and are never attributed as Persona-sent in factual history.
func IsOwnerAuthoredHumanSend(row connectorwire.SentAsUser) bool {
	return LedgerAuthored(row) == proto.SentAuthoredOwner && !IsBotIdentitySend(row)
}

// ExtractOptionAccount extracts a vendor-neutral account identifier from a connector option key.
// It supports both "acct:<account>" / "acct:<account>:..." and plain single-segment account keys
// (such as "1" or "work"), returning "" for generic identity/status keys ("user", "bot",
// "unavailable", "default") or unrelated colon-delimited keys.
func ExtractOptionAccount(optionKey string) string {
	key := strings.TrimSpace(optionKey)
	if key == "" {
		return ""
	}
	if strings.HasPrefix(key, "acct:") {
		rest := key[len("acct:"):]
		if acct, _, ok := strings.Cut(rest, ":"); ok {
			return strings.TrimSpace(acct)
		}
		return strings.TrimSpace(rest)
	}
	if strings.Contains(key, ":") {
		return ""
	}
	switch strings.ToLower(key) {
	case "user", "bot", "bot_invite", "unavailable", "default":
		return ""
	default:
		return key
	}
}

// StampSentAuthorship sets row's authorship for an audited outward write (AuthoredBy, against the first of drafts
// given: the model's text the owner saw) and the tone card the composing path used, with its version. Like the voice
// pipeline's fields (StampSentVoiceMeta), the tone card is never kept for a bot's send, and a card or version the
// ledger cannot keep is dropped (proto.ToneCardRef.Kept) rather than failing the send's record.
func StampSentAuthorship(row *connectorwire.SentAsUser, identity, kind, surface, sent string, card proto.ToneCardRef, drafts ...string) {
	StampSentAuthorshipWithMeta(row, identity, kind, surface, sent, card, nil, nil, drafts...)
}

// StampSentAuthorshipWithMeta is StampSentAuthorship with optional connector-declared handle prefixes
// and autolink prefixes applied to deterministic entity-observation scans.
func StampSentAuthorshipWithMeta(row *connectorwire.SentAsUser, identity, kind, surface, sent string, card proto.ToneCardRef, handlePrefixes, autolinks []string, drafts ...string) {
	if row == nil {
		return
	}
	draft := ""
	for _, d := range drafts {
		if draft == "" {
			draft = d
		}
	}
	row.Authored = AuthoredBy(kind, surface, draft, sent)
	isBot := IsBotIdentity(identity, row)
	scanText := sent
	if strings.TrimSpace(scanText) == "" {
		scanText = row.Text
	}
	row.ToneCard, row.ToneCardVersion = "", 0
	if isBot {
		status, includeObs, obs := scanBotObservations(row.Connector, scanText, handlePrefixes, autolinks)
		stampLetThroughChecker(row, status, includeObs, obs)
		return
	}
	if row.Authored == proto.SentAuthoredOwner {
		if row.LintHits != nil && len(row.LintHits.Observations) > 0 {
			cleared := CloneLintReport(row.LintHits)
			cleared.Observations = nil
			row.LintHits = CloneLintReport(cleared)
		}
		stampLetThroughChecker(row, CheckerStatusSkippedOwnerAuthored, false, nil)
	} else if row.Authored.ByModel() {
		if (row.LintHits == nil || len(row.LintHits.Observations) == 0) && strings.TrimSpace(scanText) != "" {
			row.LintHits = AttachObservationsWithMeta(row.LintHits, scanText, row.Connector, handlePrefixes, autolinks)
		}
		if strings.TrimSpace(scanText) == "" && row.LintHits == nil {
			stampLetThroughChecker(row, CheckerStatusSkippedEmpty, false, nil)
		} else {
			var obs []proto.VoiceLintObservation
			if row.LintHits != nil {
				obs = row.LintHits.Observations
			}
			stampLetThroughChecker(row, CheckerStatusChecked, true, obs)
		}
	}
	if kept := card.Kept(); kept.ID != "" {
		row.ToneCard, row.ToneCardVersion = kept.ID, kept.Version
	}
}

// ToneCardOf is the tone card res resolved with, as the ledger names the card a text was written with: its id and
// version, none when no block carries one (no card, or only the guardrail was asked for).
func ToneCardOf(res assistantwire.ToneResolution) proto.ToneCardRef {
	if res.Card == nil || res.Block == "" {
		return proto.ToneCardRef{}
	}
	return proto.ToneCardRef{ID: proto.ToneCardID(res.Card.ID), Version: proto.ToneCardVersion(res.Card.Version)}
}

// InboxDraftSent is what a reply that sends a model's draft with the default sender tells the hub for its ledger row
// (assistantwire.InboxDraftSent): surface where the draft came from, draft its text, sent what goes out, author the
// conversation that wrote it (nil: not known).
func InboxDraftSent(surface assistantwire.InboxDraftSurface, draft, sent string, card proto.ToneCardRef, author *assistantwire.SessionRef) *assistantwire.InboxDraftSent {
	d := &assistantwire.InboxDraftSent{Authored: AuthoredBy("", "", draft, sent), Surface: surface}
	if author != nil {
		d.MachineID, d.SessionID = wireids.MachineID(author.MachineID), wireids.SessionID(author.SessionID)
	}
	kept := card.Kept()
	d.ToneCard, d.ToneCardVersion = kept.ID, kept.Version
	return d
}

// HandedDraftsMost is how many of the drafts POST /draft handed an Inbox item's composer the item keeps (HandDraft).
const HandedDraftsMost = 3

// HandDraft is drafts with text, a draft POST /draft handed the composer, kept as the latest: once, at most
// HandedDraftsMost of them, the oldest dropped (#28305).
func HandDraft(drafts []string, text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return drafts
	}
	out := make([]string, 0, len(drafts)+1)
	for _, d := range drafts {
		if d != text {
			out = append(out, d)
		}
	}
	out = append(out, text)
	return out[max(0, len(out)-HandedDraftsMost):]
}

// HandedCards are the tone cards the drafts POST /draft handed an Inbox item's composer were written with, each by a
// digest of its draft's text (#28985). They are kept beside the drafts (InboxItem.HandedDrafts), not in them, so the
// drafts' stored shape stays what an older manager reads, and a list an older manager changed never pairs a card with
// another draft. A draft with no entry was written with no card.
type HandedCards []handedCard

// handedCard is one draft's card: the draft by draftSum.
type handedCard struct {
	Sum  string            `json:"sum"`
	Card proto.ToneCardRef `json:"card"`
}

// draftSum is a short digest of a handed draft's text, trimmed as HandDraft keeps it.
func draftSum(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(text)))
	return hex.EncodeToString(sum[:12])
}

// HandDraftWith is HandDraft that also keeps card, the tone card text was written with (none: no card), in cards: the
// cards of the drafts kept, and only theirs.
func HandDraftWith(drafts []string, cards HandedCards, text string, card proto.ToneCardRef) ([]string, HandedCards) {
	drafts = HandDraft(drafts, text)
	kept, sum := map[string]bool{}, draftSum(text)
	for _, d := range drafts {
		kept[draftSum(d)] = true
	}
	var out HandedCards
	for _, c := range cards {
		if kept[c.Sum] && (c.Sum != sum || strings.TrimSpace(text) == "") {
			out = append(out, c)
		}
	}
	if strings.TrimSpace(text) != "" && card.Kept().ID != "" {
		out = append(out, handedCard{Sum: sum, Card: card.Kept()})
	}
	return drafts, out
}

// of is the card handed draft text was written with; none for no card, or a text that is none of the drafts'.
func (cs HandedCards) of(text string) proto.ToneCardRef {
	sum := draftSum(text)
	for _, c := range cs {
		if c.Sum == sum {
			return c.Card
		}
	}
	return proto.ToneCardRef{}
}

// ModelDraft is a model's text an Inbox reply box was handed (#28305): where it came from, the text, the conversation
// that wrote it (nil: not known) and the tone card it was written with (#28985). Only ReplyDraft reads where it came
// from and who wrote it; the zero ModelDraft is none.
type ModelDraft struct {
	surface assistantwire.InboxDraftSurface
	text    string
	author  *assistantwire.SessionRef
	card    proto.ToneCardRef
}

// Text is the draft's text; "" for none.
func (d ModelDraft) Text() string { return d.text }

// Card is the tone card the draft was written with; none for no card.
func (d ModelDraft) Card() proto.ToneCardRef { return d.card }

// TextCard is the draft's Text and Card together.
func (d ModelDraft) TextCard() (string, proto.ToneCardRef) { return d.text, d.card }

// ReplyBoxDrafts are the model's texts an Inbox item's reply box was handed, latest last: its reply suggestion
// (suggestion, by author, written with card; "" for none), which old clients show as agent.draft too, then the drafts
// POST /draft handed the composer (handed, HandDraft, with their cards, HandDraftWith).
func ReplyBoxDrafts(suggestion string, author *assistantwire.SessionRef, card proto.ToneCardRef, handed []string, cards HandedCards) []ModelDraft {
	var out []ModelDraft
	if strings.TrimSpace(suggestion) != "" {
		out = append(out, ModelDraft{surface: assistantwire.InboxDraftSuggestion, text: suggestion, author: author, card: card})
	}
	for _, d := range handed {
		out = append(out, ModelDraft{surface: assistantwire.InboxDraftOnDemand, text: d, card: cards.of(d)})
	}
	return out
}

// madeFromPairsLeast is how many distinct pairs of adjacent characters a send's own words must share with a draft
// before its text alone says it was made from that draft (MadeFrom): about a sentence. Short replies ("OK", "Thanks,
// will do.", a laugh) and repeated acknowledgements fall below it: the owner may well have typed them, and a line
// taken for the model's leaves the owner's own words (kbsent marks it, and the owner-style samples skip it), so a
// missed short draft is the lesser fault.
const madeFromPairsLeast = 16

// MadeFrom is the one of drafts (latest last) that sent was made from (#28305), judged by the text alone, so only on
// enough evidence: their own words (ownWords: without what either quotes or forwards) share at least
// madeFromPairsLeast distinct pairs of characters, and then the latest draft sent's own words are as it was, else the
// latest one whose pairs sent keeps at least half of (pairsKept). The zero ModelDraft when there is none: sent is the
// owner's own, whatever the reply box was handed before. A confirmed suggestion, a card and a handoff name their draft
// themselves and never come here.
func MadeFrom(drafts []ModelDraft, sent string) ModelDraft {
	own := ownWords(sent)
	pairs := charPairs(own)
	if len(pairs) < madeFromPairsLeast {
		return ModelDraft{}
	}
	for i := len(drafts) - 1; i >= 0; i-- {
		if ownWords(drafts[i].text) == own {
			return drafts[i]
		}
	}
	for i := len(drafts) - 1; i >= 0; i-- {
		if pairsKept(charPairs(ownWords(drafts[i].text)), pairs) {
			return drafts[i]
		}
	}
	return ModelDraft{}
}

// pairsKept says whether sent, as its distinct pairs of characters, keeps at least half of draft's and shares at least
// madeFromPairsLeast of them: the Dice coefficient of the two sets is 0.5 or more. Deterministic, and blind to meaning:
// an owner who rewrote a draft in their own words is not taken for the model, and a pair repeated ("哈哈哈") counts once.
func pairsKept(draft, sent map[[2]rune]bool) bool {
	common := 0
	for p := range draft {
		if sent[p] {
			common++
		}
	}
	return common >= madeFromPairsLeast && 4*common >= len(draft)+len(sent)
}

// charPairs is the set of adjacent pairs of characters of s, lower-cased, without whitespace.
func charPairs(s string) map[[2]rune]bool {
	var rs []rune
	for _, r := range strings.ToLower(s) {
		if !unicode.IsSpace(r) {
			rs = append(rs, r)
		}
	}
	out := map[[2]rune]bool{}
	for i := 1; i < len(rs); i++ {
		out[[2]rune{rs[i-1], rs[i]}] = true
	}
	return out
}

// What a reply quotes or forwards rather than says, by the rules ownerwords/pasted reads the owner's words with, and
// the ways mail apps open the history under a reply: a line quoted with ">" anywhere; and from its first line to the
// end, a forwarded message, the history a mail app's attribution line introduces ("On … wrote:", quoted with ">" or
// not), and the history an Outlook-style header block opens (a From line followed by Sent, Date, To, Cc or Subject).
var (
	quotedLine = lazyre.New(`^ {0,3}>`)
	// i18n-ignore: the attribution lines mail apps write
	quoteHeadLine = lazyre.New(`^\s*(?:On\s.+\swrote:|在.+写道[:：]|.+が書きました[:：])\s*$`)
	// i18n-ignore: the headers mail apps write
	forwardLine = lazyre.New(`^\s*(?:-{2,}\s*(?:Forwarded message|Original Message|转发的(?:邮件|消息)|原始邮件|転送されたメッセージ|元のメッセージ)\s*-{2,}|Begin forwarded message:)`)
	// i18n-ignore: the header names mail apps write
	headerFromLine = lazyre.New(`^\s*\**\s*(?:From|发件人|寄件者|差出人)\s*\**\s*[:：]`)
	// i18n-ignore: the header names mail apps write
	headerFieldLine = lazyre.New(`^\s*\**\s*(?:Sent|Date|To|Cc|Subject|发送时间|发送日期|日期|时间|收件人|收件者|抄送|主题|主旨|寄件日期|送信日時|日時|宛先|件名)\s*\**\s*[:：]`)
)

// ownWords is s without what it quotes or forwards, line endings "\n" and the space around it trimmed: two answers to
// one quoted message share the quote, not each other's words. An answer written under the quoted history is cut off
// with it, so it is never taken for a draft's: a miss, the lesser fault (madeFromPairsLeast).
func ownWords(s string) string {
	lines := strings.Split(normalizeLineEndings(s), "\n")
	var keep []string
	for i, line := range lines {
		if historyStarts(lines, i) {
			break
		}
		if i > 0 && !quotedLine.MatchString(lines[i-1]) && quoteHeadLine.MatchString(lines[i-1]+" "+line) {
			keep = keep[:len(keep)-1] // an attribution line the mail app wrapped onto two: the line before was kept
			break
		}
		if !quotedLine.MatchString(line) {
			keep = append(keep, line)
		}
	}
	return strings.TrimSpace(strings.Join(keep, "\n"))
}

// historyStarts says whether lines[i] opens the history under a reply: a forwarded message's header, an attribution
// line, or a From line whose next line with words is another header (Sent, Date, To, Cc, Subject).
func historyStarts(lines []string, i int) bool {
	if forwardLine.MatchString(lines[i]) || quoteHeadLine.MatchString(lines[i]) {
		return true
	}
	if !headerFromLine.MatchString(lines[i]) {
		return false
	}
	for _, next := range lines[i+1:] {
		if strings.TrimSpace(next) != "" {
			return headerFieldLine.MatchString(next)
		}
	}
	return false
}

// HandedDraftSent is the draft an audited send's authorship (StampSentAuthorship) is told of for a send from the reply
// box: handed, the model's draft the box was handed that sent (the request's text) was made from (MadeFrom), when the
// owner changed it; audited, the text as the ledger keeps it, when they did not (the model's, as it was); "" for none.
func HandedDraftSent(handed, sent, audited string) string {
	switch {
	case handed == "":
		return ""
	case DraftEdited(handed, sent):
		return handed
	}
	return audited
}

// SentDraft is the model's draft a reply sends (ReplyDraft): what the hub is told of it for its ledger row (Sent),
// and the draft as the owner saw it (Text) with the tone card it was written with (Card), which a send with a chosen
// sender is told as the text it was made from. A nil SentDraft is none.
type SentDraft struct {
	sent *assistantwire.InboxDraftSent
	text string
	card proto.ToneCardRef
}

// Sent is what the hub is told of the draft (inbox.reply's draft); nil for none.
func (d *SentDraft) Sent() *assistantwire.InboxDraftSent {
	if d == nil {
		return nil
	}
	return d.sent
}

// Text is the draft as the owner saw it; "" for none.
func (d *SentDraft) Text() string {
	if d == nil {
		return ""
	}
	return d.text
}

// Card is the tone card the draft was written with; none for no card or no draft.
func (d *SentDraft) Card() proto.ToneCardRef {
	if d == nil {
		return proto.ToneCardRef{}
	}
	return d.card
}

// ReplyDraft is the model's draft a reply sends (#28305): a message card's (fromCard: cardDraft, as it was or
// edited), else the one of drafts, the model's texts the item's reply box was handed (ReplyBoxDrafts), that text was
// made from (MadeFrom); nil for the owner's own words. A message card's draft is the item's reply suggestion as the AI
// twin wrote it (mirrored into its agent's draft), so it carries that suggestion's tone card while drafts still hold
// the same text, and none otherwise.
func ReplyDraft(fromCard bool, cardDraft string, drafts []ModelDraft, text string) *SentDraft {
	d := ModelDraft{surface: assistantwire.InboxDraftTaskCard, text: cardDraft}
	if !fromCard {
		d = MadeFrom(drafts, text)
	}
	for i := len(drafts) - 1; fromCard && i >= 0; i-- {
		if drafts[i].surface == assistantwire.InboxDraftSuggestion && strings.TrimSpace(drafts[i].text) == strings.TrimSpace(cardDraft) {
			d.card = drafts[i].card
			break
		}
	}
	if strings.TrimSpace(d.text) == "" {
		return nil
	}
	return &SentDraft{sent: InboxDraftSent(d.surface, d.text, text, d.card, d.author), text: d.text, card: d.card}
}
