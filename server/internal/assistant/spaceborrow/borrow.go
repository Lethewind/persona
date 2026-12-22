// Package spaceborrow lets the owner's own turn in the main conversation read a private space's conversation once,
// read-only, after a fresh confirmation on the phone (#29609), and keeps what it read from spreading: memory dreaming
// and chat search skip the turn that holds it, and the shared knowledge base refuses writes in that turn.
//
// It is off unless the owner turns assistant.cross_space_borrow_enabled on. While it is off, or for any caller other
// than the owner's own live turn in the main conversation (a scheduled run, a supervision round, a side conversation,
// the Inbox, a leader, a worker, an extension, another conversation), Read leaves conversation_read to go on exactly
// as without this package: it refuses a cross-space read as before and shows no card. A borrow never reuses an
// earlier approval and offers no "always allow": every call asks the phone again, and a decline, an expired or a
// withdrawn card returns nothing from the space, not even a title.
//
// What was borrowed is marked twice: the result is wrapped in an envelope with a server-issued id (Envelope), and the
// ledger (ledger.go) records the borrow by conversation and by the owner's message that started its turn. Without
// skips a borrow's whole turn on either sign, so a turn whose envelope was cut or compacted away is still skipped
// while the ledger holds it; the envelope alone carries the mark across a restart. The root reaches this package
// through Read, KBWrite and Args; memory dreaming and chat search through Without.
//
//persona:layer application
package spaceborrow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Key is the setting that turns borrowing on; it is off unless the owner turns it on.
const Key = "assistant.cross_space_borrow_enabled"

// Arg is conversation_read's argument naming the space to borrow from.
const Arg = "borrow_space"

// MaxTurns is the most turns one borrow reads.
const MaxTurns = 6

// cardTTL is how long a borrow's card waits for the owner.
const cardTTL = 5 * time.Minute

// tool is the tool a borrow belongs to.
const tool = "conversation_read"

var (
	// ErrDeclined is a borrow the owner did not allow: declined, expired, withdrawn or answered by anyone else.
	ErrDeclined = errors.New("the user did not allow reading that space on the phone (declined, or the card expired): nothing from it was read")
	// ErrNotFound is an approved borrow that found no conversation to read.
	ErrNotFound = errors.New("that space has no such conversation: nothing was read")
	// ErrKBBorrow is a shared knowledge base write in a turn that holds a borrow.
	ErrKBBorrow = errors.New("this turn holds a one-time read of a private space: nothing is written to the shared knowledge base " +
		"until the user's next message. Nothing was saved")
	spaceRe = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// Host is what borrowing takes from the rest of the assistant. The root's adapter (conversations.go) implements it.
type Host interface {
	// Call asks a computer (platform.Base.Call).
	Call(ctx context.Context, device, method string, params, out any) error
	// Lang is the owner's language, for the card.
	Lang(ctx context.Context) i18n.Lang
	// Enabled is assistant.cross_space_borrow_enabled: false unless the owner turned it on.
	Enabled(ctx context.Context) bool
	// MainCaller is the computer that holds conversation self when self is the main conversation called from its own
	// turn: not through a side conversation, the Inbox, a narrowed tool set (a supervision round), an outward reader or
	// a guest. ok is false for every other caller.
	MainCaller(ctx context.Context, self string) (machine string, ok bool)
	// Isolated says whether space keeps its conversations from the main conversation (its track's DenyMainRead).
	Isolated(ctx context.Context, space string) bool
	// Conversations are space's own conversations.
	Conversations(ctx context.Context, space string) []proto.Session
	// Ask shows the owner card ix and waits for its answer.
	Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
}

// Borrow is borrowing on its Host. The zero Borrow has no Host and is never used.
type Borrow struct {
	host Host
	now  func() time.Time
}

// New is borrowing on h.
func New(h Host) Borrow { return Borrow{host: h, now: time.Now} }

// Args is withArgs with the Host's switch: tools with borrow_space added to conversation_read while borrowing is on.
func (b Borrow) Args(ctx context.Context, tools []proto.Tool) []proto.Tool {
	return withArgs(tools, b.host.Enabled(ctx))
}

type readArgs struct {
	Segment      string `json:"segment"`
	Query        string `json:"query"`
	Space        string `json:"borrow_space"`
	ID           string `json:"id"`
	Turns        int    `json:"turns"`
	Mode         string `json:"mode"`
	IncludeTools bool   `json:"include_tools"`
	MaxBytes     int    `json:"max_bytes"`
	Offset       *int   `json:"offset"`
}

// Read answers conversation_read when its arguments borrow from a space. handled is false when this is no borrow this
// package takes: no space named, the switch off, a caller other than the owner's own main turn, or a space not kept
// from the main conversation. conversation_read then goes on as without this package, and no card is shown.
func (b Borrow) Read(ctx context.Context, self string, args json.RawMessage) (text string, handled bool, err error) {
	var a readArgs
	if json.Unmarshal(args, &a) != nil {
		return "", false, nil
	}
	space := strings.ToLower(strings.TrimSpace(a.Space))
	if space != "" && (a.Segment != "" || a.Query != "") {
		return "", true, errors.New("borrow_space only supports recent turns, without segment or query")
	}
	if space == "" || !spaceRe.MatchString(space) || !b.host.Enabled(ctx) {
		return "", false, nil
	}
	machine, ok := b.host.MainCaller(ctx, self)
	if !ok || !b.host.Isolated(ctx, space) {
		return "", false, nil
	}
	start, ok := b.ownerTurn(ctx, machine, self)
	if !ok {
		return "", false, nil
	}
	if _, err := textfmt.NormalizeTranscriptMode(a.Mode); err != nil {
		return "", true, err
	}
	turns := ClampTurns(a.Turns)
	id := strings.TrimSpace(a.ID)
	if !b.confirm(ctx, machine, self, space, id, turns) {
		return "", true, ErrDeclined
	}
	if !b.host.Enabled(ctx) { // turned off while the card waited
		return "", true, ErrDeclined
	}
	c, ok := pick(b.host.Conversations(ctx, space), space, id)
	if !ok {
		return "", true, ErrNotFound
	}
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := b.host.Call(ctx, c.MachineID, assistantwire.DeviceSessionItems,
		map[string]any{"session_id": c.SessionID, "turns": turns}, &res); err != nil {
		return "", true, errors.New("that space's conversation could not be read: nothing was read")
	}
	head := conversationTitle(c) + " " + c.SessionID
	body := textfmt.FormatTranscriptRead(head, res.Items, a.IncludeTools, a.MaxBytes, textfmt.TranscriptOffset(a.Offset), a.Mode, nil, nil)
	ref := newID()
	book.add(record{id: ref, session: self, machine: machine, space: space, start: start.Seq, at: b.now()})
	return Envelope(ref, space, turns, body), true, nil
}

// ClampTurns is a borrow's turn count: 2 when none is asked, never above MaxTurns.
func ClampTurns(n int) int {
	if n <= 0 {
		return 2
	}
	return min(n, MaxTurns)
}

// Envelope is body wrapped as a borrow's result. A closing tag inside body is broken so it cannot end the envelope
// early.
func Envelope(id, space string, turns int, body string) string {
	body = strings.ReplaceAll(body, closeTag, "</persona-ephemeral-borrow_>")
	return prompts.RenderSpaceBorrow(prompts.SpaceBorrow{ID: id, Space: space, Turns: turns, Body: body})
}

// confirm asks the phone with a fresh card: no cached approval, no "always allow". Only the owner's own valid
// approval lets the borrow go on.
func (b Borrow) confirm(ctx context.Context, machine, self, space, id string, turns int) bool {
	l := b.host.Lang(ctx)
	scope := i18n.T(l, "assistant-health.borrow_scope_recent", i18n.Args{"turns": turns})
	if id != "" {
		scope = i18n.T(l, "assistant-health.borrow_scope_chosen", i18n.Args{"turns": turns})
	}
	input, _ := json.Marshal(map[string]any{Arg: space, "id": id, "turns": turns, "read_only": true})
	now := b.now().UTC()
	ix := proto.Interaction{ID: "ix_" + newID(), MachineID: machine, SessionID: self, Kind: proto.IxPermission,
		ToolName: tool, ToolInput: input, SessionTitle: "Persona", OwnerProposal: true,
		Summary:   i18n.T(l, "assistant-health.borrow_card", i18n.Args{"space": space, "scope": scope}),
		Reason:    "only_owner_knows: a one-time, read-only read of a private space from the main conversation",
		CreatedAt: now, ExpiresAt: now.Add(cardTTL)}
	r, err := b.host.Ask(ctx, ix)
	return err == nil && cardpolicy.ValidInternalAnswer(ix, r, b.now())
}

// ownerTurn is the owner's message that started conversation self's current turn, read from its last turn; ok is false
// when the turn was started by anything else (a schedule, a supervision round, a notice, another conversation, an
// extension) or cannot be read.
func (b Borrow) ownerTurn(ctx context.Context, machine, self string) (proto.Item, bool) {
	items, err := b.lastTurn(ctx, machine, self)
	if err != nil {
		return proto.Item{}, false
	}
	it, ok := latestInput(items)
	if !ok || !OwnerInput(it) {
		return proto.Item{}, false
	}
	return it, true
}

func (b Borrow) lastTurn(ctx context.Context, machine, self string) ([]proto.Item, error) {
	var res struct {
		Items []proto.Item `json:"items"`
	}
	err := b.host.Call(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": self, "turns": 1}, &res)
	return res.Items, err
}

// KBWrite is nil unless conversation self's latest borrow is in a turn the owner has not moved on from: then writing
// the shared knowledge base is refused (ErrKBBorrow), and so it is when the turn cannot be read.
func (b Borrow) KBWrite(ctx context.Context, self string) error {
	r, ok := book.open(self)
	if !ok {
		return nil
	}
	items, err := b.lastTurn(ctx, r.machine, self)
	if err != nil {
		return ErrKBBorrow
	}
	if it, ok := latestInput(items); ok && OwnerInput(it) && it.Seq > r.start {
		book.closeAt(self, it.Seq)
		return nil
	}
	return ErrKBBorrow
}

// latestInput is the last user message among items that is not a queued one absorbed mid-turn: what started the turn.
func latestInput(items []proto.Item) (proto.Item, bool) {
	for i := len(items) - 1; i >= 0; i-- {
		if it := items[i]; userBlock(it) && !it.Queued {
			return it, true
		}
	}
	return proto.Item{}, false
}

func userBlock(it proto.Item) bool {
	return it.Role == "user" && it.ToolUseID == "" && (it.Kind == proto.KindText || it.Kind == proto.KindImage)
}

// OwnerInput says whether it is the owner's own message: a user message no schedule, notice, supervision round,
// other conversation, bot or extension wrote, and not a /loop run. Besides its own checks it asks the timeline's turn
// classification (transcript.UserInputPositionsWithHighlights), which must place it as a user's turn with no other
// origin.
func OwnerInput(it proto.Item) bool {
	if !userBlock(it) || it.Queued || it.From != "" || it.Wake || it.SupervisionUser || it.Task != nil ||
		it.Compact != nil || it.Injected != nil || prompts.ItemSource(it) != nil {
		return false
	}
	if it.Kind == proto.KindText && prompts.ParseInjected(it.Text) != nil {
		return false
	}
	if strings.HasPrefix(strings.TrimSpace(it.Text), "/loop") {
		return false
	}
	pos := transcript.UserInputPositionsWithHighlights([]proto.Item{it}, true, nil, nil)
	return len(pos) == 1 && pos[0].Origin == ""
}

// pick is the conversation of space a borrow reads: the one id names (exactly, or by a prefix of at least 8
// characters that matches one), else the most recently updated one.
func pick(list []proto.Session, space, id string) (proto.Session, bool) {
	list = slices.DeleteFunc(slices.Clone(list), func(c proto.Session) bool {
		return !c.Assistant || c.IsDeleted() || spaceOf(c) != space
	})
	if id == "" {
		if len(list) == 0 {
			return proto.Session{}, false
		}
		return slices.MaxFunc(list, func(x, y proto.Session) int { return x.UpdatedAt.Compare(y.UpdatedAt) }), true
	}
	var found []proto.Session
	for _, c := range list {
		if c.SessionID == id {
			return c, true
		}
		if len(id) >= 8 && strings.HasPrefix(c.SessionID, id) {
			found = append(found, c)
		}
	}
	if len(found) == 1 {
		return found[0], true
	}
	return proto.Session{}, false
}

// conversationTitle is how a borrowed conversation is named in the result.
func conversationTitle(c proto.Session) string {
	if t := strings.TrimSpace(c.Title); t != "" {
		return "「" + t + "」" // i18n-ignore: the transcript read's title marks, as conversation_read writes them
	}
	return "conversation"
}

// newID is a borrow's or a card's random id.
func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
