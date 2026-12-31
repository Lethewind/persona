package fleetinventory

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/sidebar"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// Computers is what ListsBot reads of the manager's connections to the computers (ports.Devices).
type Computers interface {
	List() []devices.Summary
	SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool)
}

// NameCardBot puts on ix, a card sent to clients, the bot whose chat its session is and what the chat is called now, by row,
// the session's: an older node's card names no bot, and either may have another name since the card was raised. A row that
// does not know the bot's id yet takes nothing from a card that does. A card of any other session is left to title.
//
// title is the manager's policy on what a card may call its session: it gives a card without a title one that clients may
// see. Nothing else puts a title on the card of a bot's chat (#50569), neither the row nor what the card was raised with, which
// may be the chat's title of then. Where the policy gives none, as it keeps the session's back or cannot tell yet, a generic
// title stays, since it names nothing, and any other goes.
func NameCardBot(ix proto.Interaction, row proto.Session, title func(proto.Interaction) proto.Interaction) (_ proto.Interaction, name ChatName) {
	if !row.IsBot() && ix.Bot == nil {
		return title(ix), ChatName{}
	}
	raised := ix.SessionTitle
	if ix = title(ix.WithOwnTitle("")); ix.Titles.SessionTodo == "" { // else it is a to-do's, lent to a chat that names nothing
		name.title = ix.SessionTitle
	}
	if ix.SessionTitle == "" && GenericTitle(raised) {
		ix.SessionTitle = raised
	}
	if !row.IsBot() {
		return ix, ChatName{} // not listed: the bot is the card's word
	}
	if name.bot = *row.Bot(); name.bot.ID != "" || ix.Bot == nil {
		ix.Bot = row.Bot().Clone()
	}
	return ix, name
}

// GenericTitle reports whether title is empty or a generic placeholder ("Persona", "Claude Code", "assistant") rather than
// the title of a real conversation, direction or task.
func GenericTitle(title string) bool {
	t := strings.TrimSpace(title)
	return t == "" || t == "." || strings.EqualFold(t, "persona") || strings.EqualFold(t, "claude code") || strings.EqualFold(t, "assistant")
}

// BlocksChat says whether session of machine, which runs in folder ("": not known), is a chat of a bot in a blocked folder, as far as
// folder and the lists of the computer tell, and whose chat it is, the zero bot when no list has said that.
type BlocksChat func(machine, session, folder string) (bot proto.BotRef, blocked bool)

// PlaceCard puts on ix, a card sent to clients, all that follows its session's row: the bot and the title within the policy
// title (NameCardBot), and where the row folds (Fold.Placement), whose chat shows the card. It answers what a bot's chat is
// called on it too, which cardbook keeps with a card that was told (Book.NoteNamed).
//
// Of a card of a bot whose folder is blocked only that something waits there is left, in the words of hint (waitingOnly). All that is
// sent to anybody is made from what PlaceCard answers. The card itself stays as it is with whoever has it.
func PlaceCard(ix proto.Interaction, row func(machine, session string) (proto.Session, bool), title func(proto.Interaction) proto.Interaction,
	fold func(machine, session string) (underMachine, under, as, side string), blocks BlocksChat, hint func() string) (proto.Interaction, ChatName) {
	sess, ok := row(ix.MachineID, ix.SessionID)
	if !ok {
		sess = proto.Session{}
	}
	ix, name := NameCardBot(ix, sess, title)
	if bot, blocked := blockedBot(ix, cmp.Or(ix.Cwd, sess.Cwd), blocks); blocked {
		ix, name.blocked = waitingOnly(ix, bot, hint()), true
	}
	ix.FoldedUnderMachineID, ix.FoldedUnder, ix.FoldedAs, ix.FoldedSide = fold(ix.MachineID, ix.SessionID)
	return ix, name
}

// blockedBot is the bot that ix, a card from a chat in folder, is of, when that is blocked. The card or its row says which bot it is. An
// older computer's card may not, and its row is gone from the list by then: the lists before had it. A card that was placed as a
// blocked bot's already stays one.
func blockedBot(ix proto.Interaction, folder string, blocks BlocksChat) (proto.BotRef, bool) {
	if ix.Bot != nil && ix.Bot.Blocked {
		return *ix.Bot, true
	}
	if blocks == nil {
		return proto.BotRef{}, false
	}
	bot, blocked := blocks(ix.MachineID, ix.SessionID, folder)
	if ix.Bot != nil {
		bot = *ix.Bot
	}
	return bot, blocked && bot != (proto.BotRef{})
}

// waitingOnly is what is told of ix, a card of bot's whose folder is blocked: that something waits, since when and until when, whose it
// is, and that Orca alone takes the answer. Its question, options, plan, command, titles, folder and the rest are not. It names what
// stays, so that a field added to cards is left out until somebody decides otherwise. hint is in the place of the question, since an app
// from before shows what is there.
func waitingOnly(ix proto.Interaction, bot proto.BotRef, hint string) proto.Interaction {
	bot.Blocked = true
	told := proto.Interaction{ID: ix.ID, Manager: ix.Manager, MachineID: ix.MachineID, SessionID: ix.SessionID, TodoID: ix.TodoID, Bot: &bot, Agent: ix.Agent,
		AgentLabel: ix.AgentLabel, Kind: ix.Kind, CreatedAt: ix.CreatedAt, ExpiresAt: ix.ExpiresAt, SeenAt: ix.SeenAt, SeenTTLSeconds: ix.SeenTTLSeconds,
		Private: ix.Private, Resumable: ix.Resumable, Delegating: ix.Delegating, MirrorOf: ix.MirrorOf, MirrorMain: ix.MirrorMain,
		TerminalOnly: true, AnswerIn: proto.AnswerAppOrca}
	switch ix.Kind {
	case proto.IxQuestion:
		told.Questions = []proto.Question{{Question: hint, Options: []proto.QuestionOption{}}}
	case proto.IxPlan:
		told.Plan = hint
	case proto.IxScreen:
		told.Screen = hint
	default:
		told.Summary = hint
	}
	return told
}

// InOrcaOnly: ix, as PlaceCard has it, is the card of a bot in a blocked folder. Nobody is alerted to it, and no channel gets it.
func InOrcaOnly(ix proto.Interaction) bool { return ix.Bot != nil && ix.Bot.Blocked }

// Outgoing is ix, a card as it is held, for whoever gets one without place, how a card is told (PlaceCard): the card itself, and of a
// blocked bot's what is told of it.
func Outgoing(ix proto.Interaction, place func(proto.Interaction) (proto.Interaction, ChatName), blocks BlocksChat) proto.Interaction {
	if _, blocked := blockedBot(ix, ix.Cwd, blocks); blocked {
		ix, _ = place(ix)
	}
	return ix
}

// BlockedChats is how PlaceCard asks devices, the manager's connections to the computers. Nil for devices that do not know (tests).
func BlockedChats(devices any) BlocksChat {
	if d, ok := devices.(interface {
		BlockedBotChat(machine, session, folder string) (proto.BotRef, bool)
	}); ok {
		return d.BlockedBotChat
	}
	return nil
}

// BlockedBots are the keys of the chats of machine that nobody is given a row of: not in a list, not archived, and not by its id. They are
// those of bots in a blocked folder, and those that the archive has from Orca in a blocked folder of which nobody has said whether they are
// a bot's (devices.UnknownOwners). Their computer leaves a bot's out itself. This is for the moment before it does, for one that is away or
// older, and for the rows that are made here of what is kept of a chat. The devices know the chats that were ever listed, and a listed row
// says itself whether it is a bot's.
func BlockedBots(devices any, machine string, groups ...[]proto.Session) map[[2]string]bool {
	var keys map[[2]string]bool
	add := func(session string) {
		if keys == nil {
			keys = map[[2]string]bool{}
		}
		keys[[2]string{machine, session}] = true
	}
	if d, ok := devices.(interface{ BlockedBotChats(machine string) []string }); ok {
		for _, session := range d.BlockedBotChats(machine) {
			add(session)
		}
	}
	withheld := withholds(devices, machine)
	for _, rows := range groups {
		for i := range rows {
			if withheld(&rows[i]) {
				add(rows[i].SessionID)
			}
		}
	}
	return keys
}

// withholds says of a row of machine's whether its chat is one of BlockedBots, by the row itself.
func withholds(devices any, machine string) func(*proto.Session) bool {
	blocks, unknown := BlockedChats(devices), unknownOwners(devices, machine)
	return func(row *proto.Session) bool {
		if row.IsBot() {
			if blocks == nil {
				return false
			}
			_, blocked := blocks(machine, row.SessionID, row.Cwd)
			return blocked
		}
		return ofOrcasArchive(row) && unknown(row.SessionID, row.Cwd)
	}
}

func unknownOwners(devices any, machine string) func(session, folder string) bool {
	if d, ok := devices.(interface {
		UnknownOwners(machine string) func(session, folder string) bool
	}); ok {
		if unknown := d.UnknownOwners(machine); unknown != nil {
			return unknown
		}
	}
	return func(string, string) bool { return false }
}

// ofOrcasArchive: the archive has a record of row, which ran in Orca.
func ofOrcasArchive(row *proto.Session) bool {
	return (row.Archived || row.ArchiveChangedAt != nil) && row.FromOrca() && !row.Assistant
}

// Withheld reports whether row, of machine's, is of one of BlockedBots.
func Withheld(devices any, machine string, row *proto.Session) bool {
	if !row.IsBot() && !ofOrcasArchive(row) {
		return false
	}
	if withholds(devices, machine)(row) {
		return true
	}
	blocks := BlockedChats(devices)
	if blocks == nil {
		return false
	}
	_, blocked := blocks(machine, row.SessionID, "") // a record from before records said whose chat it is
	return blocked
}

// TaskVisibility applies the same archive policy to task sessions and the titles
// saved separately on task and direction links.
type TaskVisibility struct {
	devices any
	archive *archiveread.Publication
	load    func(context.Context, string, string) (proto.Session, bool, error)
}

func NewTaskVisibility(devices any, archive *archiveread.Publication, load func(context.Context, string, string) (proto.Session, bool, error)) TaskVisibility {
	return TaskVisibility{devices, archive, load}
}

// VisibleTitles copies only when a title must be withheld. The original links,
// including their directories for space access checks, stay intact.
func VisibleTitles[T any](ctx context.Context, v TaskVisibility, links []T, fields func(*T) (machine, id string, title *string)) []T {
	var out []T
	for i := range links {
		machine, id, title := fields(&links[i])
		if *title == "" || !v.withheld(ctx, machine, id) {
			continue
		}
		if out == nil {
			out = slices.Clone(links)
		}
		_, _, dst := fields(&out[i])
		*dst = ""
	}
	if out == nil {
		return links
	}
	return out
}

// Directions is VisibleTitles for a direction's sessions: a filed one may still have a saved title, including in the last good tree.
func (v TaskVisibility) Directions(ctx context.Context, rows []sidebar.DirectionSession) []sidebar.DirectionSession {
	return VisibleTitles(ctx, v, rows, func(r *sidebar.DirectionSession) (string, string, *string) { return r.MachineID, r.SessionID, &r.Title })
}

// A journey or direction can be read before the first session list loads the archive.
func (v TaskVisibility) withheld(ctx context.Context, machine, id string) bool {
	if v.devices == nil {
		return false
	}
	if d, ok := v.devices.(interface{ BlocksAgentFolder(string, string) bool }); ok && !d.BlocksAgentFolder(machine, "") {
		return false
	}
	row, found, read := v.archive.Row(machine, id)
	if !read {
		var err error
		row, found, err = v.load(ctx, machine, id)
		if err != nil {
			todolist.RejectInput(ctx)
			return true
		}
	}
	if found && Withheld(v.devices, machine, &row) {
		return true
	}
	if blocks := BlockedChats(v.devices); blocks != nil {
		_, blocked := blocks(machine, id, "")
		return blocked
	}
	return false
}

// Select takes the requested rows from a remote list.
func (v TaskVisibility) Select(machine string, want map[string]bool, list []proto.Session, err error) ([]proto.Session, error) {
	if err != nil {
		return nil, err
	}
	kept := make([]proto.Session, 0, len(want))
	for i := range list {
		if want[list[i].SessionID] {
			kept = append(kept, TaskRow(v.devices, machine, list[i]))
		}
	}
	return kept, nil
}

// Complete joins the listed rows with those found only in the archive. A cached
// row can already be present, so apply the policy after filling the gaps.
func (v TaskVisibility) Complete(ctx context.Context, machine string, want map[string]bool, list []proto.Session, err error, logf func(string, ...any)) ([]proto.Session, error) {
	if err != nil {
		todolist.RejectInput(ctx)
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			if !errors.Is(err, context.Canceled) && !errors.Is(ctx.Err(), context.Canceled) {
				logf("load agent archives: %v", err)
			}
			return nil, cmp.Or(ctx.Err(), err)
		}
		logf("load agent archives: %v", err)
	}
	list, err = todolist.CollectMissingArchivedRows(ctx, list, want, func(callCtx context.Context, sid string) (proto.Session, bool, error) {
		return v.load(callCtx, machine, sid)
	}, logf)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i] = TaskRow(v.devices, machine, list[i])
	}
	return list, nil
}

// TaskRow retains state and access metadata without disclosing a withheld chat.
func TaskRow(devices any, machine string, row proto.Session) proto.Session {
	if Withheld(devices, machine, &row) {
		row = wordless(row)
	}
	return row
}

// Rows is TaskRow for rows of several computers, which are the caller's own.
func (v TaskVisibility) Rows(rows []proto.Session) []proto.Session {
	for i := range rows {
		rows[i] = TaskRow(v.devices, rows[i].MachineID, rows[i])
	}
	return rows
}

// Unworded applies TaskRow to a successful archive lookup.
func Unworded(devices any, machine string) func(proto.Session, bool, error) (proto.Session, bool, error) {
	return func(row proto.Session, ok bool, err error) (proto.Session, bool, error) {
		if ok && err == nil {
			row = TaskRow(devices, machine, row)
		}
		return row, ok, err
	}
}

// WithoutBlockedBots is list, machine's sessions, without those (BlockedBots). list is not changed.
func WithoutBlockedBots(machine string, list []proto.Session, devices any) []proto.Session {
	return FilterVisibleSessions(machine, list, BlockedBots(devices, machine, list), nil)
}

// ArchivedBots are the rows BlockedBots has to look at among those that machine's archive alone has, which are made only when they are told
// (archiveread.Part.Keys): a bot's chats, and those from Orca that nobody knows the owner of. None while no folder is blocked there. A record from before records said
// whose chat it is does not: devices ask machine about those that they do not know (devices.LearnBotChats).
func ArchivedBots(devices any, machine string, part archiveread.Part) (rows []proto.Session) {
	if d, ok := devices.(interface {
		LearnBotChats(machine string, of any, kept func() []string)
	}); ok {
		d.LearnBotChats(machine, part.Of, func() (sessions []string) {
			defer part.Read()()
			for _, rec := range part.Records {
				if kept := &rec.Session; kept.MachineID == machine && ofOrca(kept) {
					sessions = append(sessions, kept.SessionID)
				}
			}
			return sessions
		})
	}
	d, ok := devices.(interface{ BlocksAgentFolder(id, folder string) bool })
	if !ok || !d.BlocksAgentFolder(machine, "") {
		return nil
	}
	unknown := unknownOwners(devices, machine)
	defer part.Read()()
	for _, key := range part.Keys {
		if rec := part.Records[key]; rec.OfBot() || ofOrca(&rec.Session) && unknown(rec.Session.SessionID, rec.Session.Cwd) {
			rows = append(rows, archiveread.Row(rec))
		}
	}
	return rows
}

func ofOrca(kept *archiveread.StoredSession) bool {
	return kept.SourceKind == proto.SourceRuntime && kept.SourceInstanceID == proto.EngineOrca
}

// ChatName is what a card calls the bot's chat it is in: the chat's own title, "" where the title policy gives the card none,
// what the chat's row says of the bot, and whether the bot is blocked. It is comparable. The zero ChatName is that of a card in any
// other session, or in one that is not listed.
type ChatName struct {
	title   string
	bot     proto.BotRef
	blocked bool
}

// Blocked: the card was told as one that only Orca takes the answer to, as its bot's folder is blocked.
func (n ChatName) Blocked() bool { return n.blocked }

// ListsBot reports whether one of the computers lists a session of a bot (Session.Bot): it has bots, and Persona uses
// the engine they run in. The rows are read in place and none is copied out. A computer that is away counts with the
// sessions it listed last. Nil computers list nothing.
func ListsBot(computers Computers) bool {
	return computers != nil && slices.ContainsFunc(computers.List(), func(computer devices.Summary) bool {
		found := false
		computers.SessionsWhere(computer.ID, func(sess *proto.Session) bool {
			found = found || sess.IsBot()
			return false
		})
		return found
	})
}
