package ownerwords

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
	"golang.org/x/text/unicode/norm"
)

const (
	// textMax is the most of one line kept, in characters (the table's check, utterance.Words).
	textMax = 8000
	// titleMax and dirMax are the most of a title and of a directory kept; replyMax the most of the reply before a
	// terminal line, in characters (the table's check is 4,000; the node sends at most 2 KiB).
	titleMax = 200
	dirMax   = 1000
	replyMax = 2048
	// principalFullDevice is who the hub authenticated for an app send that carries assistantwire.OwnerInputApp (the
	// hub's personSent: one of the owner's paired devices).
	principalFullDevice = "full_device"
	// atItem names an app send without a client message id by its time: "at:<RFC 3339, nanoseconds>".
	atItem = "at:"
)

// Host is what the queue reads of the manager that holds it: two of platform.Base's abilities, so the manager's
// service is its host as it is.
type Host interface {
	// Store is the manager's database; nil without one, and then the queue keeps nothing. The queue reads it through
	// its own interface (Store), which the database answers.
	Store() platform.Store
	// Logf writes a line to the manager's log. The queue never passes it the owner's words.
	Logf(format string, args ...any)
}

// storeTimeout bounds a deletion the manager waits for (DropConversation).
const storeTimeout = 30 * time.Second

// Store is owner_utterances (db/owner_utterances.go): only the manager reads and writes it.
type Store interface {
	PutOwnerUtterance(ctx context.Context, r db.OwnerUtteranceRow) (bool, error)
	OwnerUtterances(ctx context.Context, q db.OwnerUtteranceQuery) ([]db.OwnerUtteranceRow, error)
	SortOwnerUtterance(ctx context.Context, t db.OwnerUtteranceTriage) error
	DropOwnerUtterances(ctx context.Context, machine, session string) error
	PruneOwnerUtterances(ctx context.Context, before time.Time) error
	CorrectOwnerUtterance(ctx context.Context, c db.OwnerUtteranceCorrection) error
	TaskOwnerUtterances(ctx context.Context, task string) ([]db.OwnerUtteranceRow, error)
	SeeTaskWordsTask(ctx context.Context, task string, at time.Time) error
	ConversationOrigins(ctx context.Context) (map[string]db.ConversationOrigin, error)
	ConversationItemBodies(ctx context.Context, machine, session string, items []string) (map[string][]string, error)
	GuestConversations(ctx context.Context) (map[string]string, error)
}

var _ Store = (*db.DB)(nil)

// Words is the queue as the manager holds it: it keeps no state of its own, so the manager makes one when it needs it.
// The zero Words has no host and keeps nothing.
type Words struct{ host Host }

// New is the queue over host.
func New(host Host) Words { return Words{host: host} }

func (w Words) store() Store {
	if w.host == nil {
		return nil
	}
	st, _ := w.host.Store().(Store)
	return st
}

// ownerWordsLine is the owner's words in a user line the chat search index kept (its body, searchtext.IndexText), as
// the weekly review reads them (source.OwnerWords) and the queue keeps them: false for what source.NotOwnerWords leaves
// out (a command, a message Persona injected that the index's own reading let through). One rule for both.
func ownerWordsLine(body string) (string, bool) {
	text := strings.TrimSpace(body)
	if source.NotOwnerWords(text) {
		return "", false
	}
	return text, true
}

// maskText is raw as the queue keeps it: what looks like a secret or a token masked (the sharing scrubber, best effort),
// clipped to textMax characters. A text with nothing to mask is kept as written (the scrubber's normalization undone);
// false when it cannot be read (not UTF-8, or over the scrubber's 1 MiB) or is blank.
func maskText(raw string) (string, bool) {
	masked, err := transcript.SanitizeShareText(raw)
	if err != nil {
		return "", false
	}
	if masked == norm.NFKC.String(strings.ReplaceAll(raw, "\r\n", "\n")) {
		masked = raw // nothing masked: the owner's words exactly as they wrote them
	}
	masked = strings.TrimSpace(textfmt.Clip(strings.TrimSpace(masked), textMax-1))
	return masked, masked != ""
}

// maskReply is the reply before a terminal line as the queue keeps it: masked as the words are, its last replyMax
// characters (the end says what it asked); "" when it cannot be masked.
func maskReply(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	masked, err := transcript.SanitizeShareText(raw)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(textfmt.TailClip(strings.TrimSpace(masked), replyMax-1))
}

// errUnreadable: a line's text cannot be masked (not UTF-8, or over the scrubber's limit), so it is not kept.
var errUnreadable = errors.New("owner words: text cannot be masked")

// arrival is the line r, with the evidence its rule saw, as owner_utterances stores it: its text masked and clipped, its
// titles and directory cut, and checked by the core (utteranceadapt.Arrival). The writers at arrival and the backfill
// both go through it.
func arrival(r utteranceadapt.Record, evidence modapi.OwnerUtteranceEvidence) (db.OwnerUtteranceRow, error) {
	text, ok := maskText(r.Text)
	if !ok {
		return db.OwnerUtteranceRow{}, errUnreadable
	}
	r.Text = text
	r.Reply = maskReply(r.Reply)
	r.TabTitle = textfmt.Cut(strings.TrimSpace(r.TabTitle), titleMax)
	r.Directory = textfmt.Cut(r.Directory, dirMax)
	r.ConversationTitle = textfmt.Cut(strings.TrimSpace(r.ConversationTitle), titleMax)
	row, err := utteranceadapt.Arrival(r, evidence)
	if err != nil {
		return db.OwnerUtteranceRow{}, err
	}
	return storedRow(row), nil
}

// put stores one line, once (its place keeps it), on the caller's stack; a line the core refuses, one that cannot be
// masked, and a failed write are left out and logged by the computer only, never with the words: the queue never
// holds up what wrote it (the backfill can fill a gap).
func (w Words) put(ctx context.Context, st Store, r utteranceadapt.Record, evidence modapi.OwnerUtteranceEvidence) {
	row, err := arrival(r, evidence)
	if err != nil {
		w.host.Logf("assistant: owner words on %s: %v", r.Machine, err)
		return
	}
	if _, err := st.PutOwnerUtterance(ctx, row); err != nil {
		w.host.Logf("assistant: owner words on %s: store: %v", row.MachineID, err)
	}
}

// ConversationLines keeps the owner's lines among a page the chat search index just stored for the conversation c, on
// the caller's stack (the index's: one page at a time, under its write fence). rows are what the index kept of the page
// (searchtext.IndexText), items the page itself, for the client message id a line carries; title names the
// conversation, asked only when a line is kept. Lines from before since (the retention) and lines without a time are
// left out: the index reads a new conversation's whole history.
func (w Words) ConversationLines(ctx context.Context, c proto.Session, title func() string, rows []db.SearchItemRow, items []proto.Item, since time.Time) {
	st := w.store()
	if st == nil || source.ExtensionOpened(c.Origin, c.OpenedBy) {
		return // nothing of the owner's: a conversation an extension opened holds the extension's words
	}
	name := ""
	var sent map[string]string // item id → client message id
	var copied map[string]bool // items already present in an ancestor conversation
	for _, r := range rows {
		if r.Role != "user" || r.TS.IsZero() || r.TS.Before(since) {
			continue
		}
		text, ok := ownerWordsLine(r.Body)
		if !ok {
			continue
		}
		if sent == nil {
			// Who opened it and whether it is a guest, from the origins and guests books (the index's conversation list
			// carries neither), read once a page has a line to keep; a book that cannot be read keeps nothing of the
			// page, as a write that failed.
			origins, someoneElses, err := conversationBooks(ctx, st, c.SessionID)
			if err != nil || someoneElses {
				return
			}
			bodies := make(map[string]string, len(rows))
			for _, r := range rows {
				if r.ItemID != "" {
					bodies[r.ItemID] = r.Body
				}
			}
			copied, err = inheritedSideItems(ctx, origins, c.MachineID, c.SessionID, bodies, st.ConversationItemBodies)
			if err != nil {
				// A missing proof never removes an owner's words. The next index read or backfill can try again.
				w.host.Logf("assistant: owner words on %s: fork history: %v", c.MachineID, err)
				copied = nil
			}
			name = title()
			sent = make(map[string]string, len(items))
			for _, it := range items {
				if it.ClientMsgID != "" {
					sent[it.ID] = it.ClientMsgID
				}
			}
		}
		if copied[r.ItemID] {
			continue // history the side inherited, not something the owner said there
		}
		w.put(ctx, st, utteranceadapt.Record{
			At: r.TS, Channel: string(modapi.OwnerUtteranceChannelPersona), Source: string(modapi.OwnerUtteranceSourceOwnerApp),
			Machine: c.MachineID, Session: c.SessionID, Item: r.ItemID, ConversationTitle: name, Text: text,
		}, modapi.OwnerUtteranceEvidence{Rule: modapi.OwnerUtteranceRuleChatSearch, ClientMsgID: wireids.ClientMsgID(sent[r.ItemID])})
	}
}

// conversationBooks says whether conversation session holds someone else's words, from the origins and guests books:
// one an extension opened (source.ExtensionOpened), or a guest that answers someone else (source.AnswersSomeoneElse).
// It returns the origins too, so the same read can prove which of a side chat's items are inherited history.
func conversationBooks(ctx context.Context, st Store, session string) (map[string]db.ConversationOrigin, bool, error) {
	origins, err := st.ConversationOrigins(ctx)
	if err != nil {
		return nil, false, err
	}
	guests, err := st.GuestConversations(ctx)
	if err != nil {
		return nil, false, err
	}
	return origins, conversationOfSomeoneElse(origins, guests, session), nil
}

type conversationPlace struct{ machine, session string }

// sideAncestors are the conversations a side chat can have inherited items from, nearest first. Missing or cyclic
// lineage ends the walk. A missing parent origin assumes the parent's machine is the child's; the parent item lookup
// still has to prove the copy. No clock is compared: hubs and nodes need not share one.
func sideAncestors(origins map[string]db.ConversationOrigin, machine, session string) []conversationPlace {
	var out []conversationPlace
	seen := map[string]bool{session: true}
	for {
		o, ok := origins[session]
		if !ok || o.Origin != conversationhistory.OriginAside || o.Ref == "" || seen[o.Ref] {
			return out
		}
		parentMachine := origins[o.Ref].MachineID
		if parentMachine == "" {
			parentMachine = machine
		}
		out = append(out, conversationPlace{machine: parentMachine, session: o.Ref})
		seen[o.Ref] = true
		machine, session = parentMachine, o.Ref
	}
}

// inheritedSideItems finds which items already belong to an ancestor of session. read gets the whole page in one call
// per ancestor. A positional id is only a transcript-local fallback, so its indexed body must match too; a native id is
// enough by itself. Any failed read returns no copy proof, so the caller keeps every line.
func inheritedSideItems(ctx context.Context, origins map[string]db.ConversationOrigin, machine, session string, items map[string]string,
	read func(context.Context, string, string, []string) (map[string][]string, error)) (map[string]bool, error) {
	out := map[string]bool{}
	if len(items) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(items))
	for item := range items {
		ids = append(ids, item)
	}
	for _, ancestor := range sideAncestors(origins, machine, session) {
		present, err := read(ctx, ancestor.machine, ancestor.session, ids)
		if err != nil {
			return nil, err
		}
		for item, bodies := range present {
			wanted, ok := items[item]
			if ok && (!proto.PositionalItemID(item) || samePositionalBody(bodies, wanted)) {
				out[item] = true
			}
		}
	}
	return out, nil
}

// samePositionalBody is order-independent proof that every stored version of a positional item is the side's line.
// An empty answer or even one different historical body is no copy proof, so the line stays.
func samePositionalBody(bodies []string, wanted string) bool {
	if len(bodies) == 0 {
		return false
	}
	for _, body := range bodies {
		if body != wanted {
			return false
		}
	}
	return true
}

// conversationOfSomeoneElse is conversationBooks's privacy decision on books already read.
func conversationOfSomeoneElse(origins map[string]db.ConversationOrigin, guests map[string]string, session string) bool {
	o := origins[session]
	kind, guest := guests[session]
	return source.ExtensionOpened(o.Origin, o.Ext) || guest && source.AnswersSomeoneElse(kind)
}

// AgentSend keeps a message the owner's app sent an Agent, as the owner-input record kept it (source.OwnerInput), within
// db.BackgroundWriteTimeout: send holds the Agent (Machine, Session), the hub's time (At), the words (Text) and, when the manager knows the Agent,
// its TabTitle, Directory and ConversationTitle. The client message id names the line (the transcript line it becomes
// does not exist yet), else the hub's time does.
func (w Words) AgentSend(ctx context.Context, send utteranceadapt.Record, clientMsgID string) {
	st := w.store()
	if st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, db.BackgroundWriteTimeout)
	defer cancel()
	send.Channel, send.Source = string(modapi.OwnerUtteranceChannelPersona), string(modapi.OwnerUtteranceSourceOwnerApp)
	send.Item = agentSendItem(clientMsgID, send.At)
	w.put(ctx, st, send, modapi.OwnerUtteranceEvidence{Rule: modapi.OwnerUtteranceRuleOwnerInput,
		Route: assistantwire.OwnerInputApp, Principal: principalFullDevice, ClientMsgID: wireids.ClientMsgID(clientMsgID)})
}

// agentSendItem names an app send in its Agent's session: its client message id, else the hub's time.
func agentSendItem(clientMsgID string, at time.Time) string {
	if clientMsgID != "" {
		return clientMsgID
	}
	return atItem + at.UTC().Format(time.RFC3339Nano)
}

// DropConversation deletes the lines kept from a conversation the owner deleted, waiting at most storeTimeout.
func (w Words) DropConversation(ctx context.Context, machine, session string) error {
	st := w.store()
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	return st.DropOwnerUtterances(ctx, machine, session)
}

// Prune deletes the lines that arrived before before (the retention, which the manager shares with its work events).
func (w Words) Prune(ctx context.Context, before time.Time) {
	if st := w.store(); st != nil {
		if err := st.PruneOwnerUtterances(ctx, before); err != nil {
			w.host.Logf("assistant: owner words: prune: %v", err)
		}
	}
}

// storedRow is r as owner_utterances stores it.
func storedRow(r utteranceadapt.Record) db.OwnerUtteranceRow {
	return db.OwnerUtteranceRow{
		ID: r.ID, At: r.At, Channel: r.Channel, MachineID: r.Machine, SessionID: r.Session, ItemID: r.Item,
		TabTitle: r.TabTitle, Directory: r.Directory, ConversationTitle: r.ConversationTitle, Text: r.Text, Reply: r.Reply,
		Source: r.Source, Evidence: r.Evidence, TriageState: r.State, Triage: r.Triage, TriageReason: r.Reason,
		TriageModel: r.Model, TriagePromptVersion: r.PromptVersion, TriagedAt: r.TriagedAt, Corrected: r.Corrected,
		CorrectedAt: r.CorrectedAt,
	}
}

// record is a stored row as the adapter reads it.
func record(r db.OwnerUtteranceRow) utteranceadapt.Record {
	return utteranceadapt.Record{
		ID: r.ID, At: r.At, Channel: r.Channel, Machine: r.MachineID, Session: r.SessionID, Item: r.ItemID,
		TabTitle: r.TabTitle, Directory: r.Directory, ConversationTitle: r.ConversationTitle, Text: r.Text, Reply: r.Reply,
		Source: r.Source, Evidence: r.Evidence, State: r.TriageState, Triage: r.Triage, Reason: r.TriageReason,
		Model: r.TriageModel, PromptVersion: r.TriagePromptVersion, TriagedAt: r.TriagedAt, Corrected: r.Corrected,
		CorrectedAt: r.CorrectedAt,
	}
}
