package assistant

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The inbox of a connector a plugin took over from the hub (the hub's connectors_migrate.go): its things carry the
// items' own blocks (connector.ThingExtra), so the items keep the shape the apps know (Feishu's lark / doc / moment
// block, no generic connector block), and the items the hub made itself before the move go on as the same items: a
// thread is found by the block (migratedThread), the same key the plugin uses.

// migratedConnectorID is the connector a migrated item's reply goes through: the plugin's that took Feishu over
// (the hub answers that it cannot be replied to while none did).
const migratedConnectorID = "lark"

// migratedThread is the thread of a Feishu item by its block: "chat:<feed>" ("chat:<account>:<feed>" for an account
// other than the primary one), "doc:<notice>" or "doc:<account>:<notice>", "moment:<post>"; "" for anything else.
func migratedThread(it *InboxItem) string {
	var buf [64]byte
	return string(appendMigratedThread(buf[:0], it))
}

func appendMigratedThread(b []byte, it *InboxItem) []byte {
	var larkAcc, docAcc int
	var larkFeed, docNotice, momentPost string
	if it.Lark != nil {
		larkAcc, larkFeed = it.Lark.AccountID, it.Lark.FeedID
	}
	if it.Doc != nil {
		docAcc, docNotice = it.Doc.AccountID, it.Doc.NoticeID
	}
	if it.Moment != nil {
		momentPost = it.Moment.PostID
	}
	return inboxview.AppendMigratedThread(b, it.Lark != nil, larkAcc, larkFeed, it.Doc != nil, docAcc, docNotice, it.ID, it.Moment != nil, momentPost)
}

// migratedKey is "<source>\x00<migratedThread>", what applyMigrated finds an item's thread by, built as one string: a
// collection keys every item of the inbox.
func migratedKey(it *InboxItem) string {
	var buf [96]byte
	return string(appendMigratedKey(buf[:0], it))
}

func appendMigratedKey(b []byte, it *InboxItem) []byte {
	return appendMigratedThread(append(append(b, it.Source...), 0), it)
}

func migratedDocumentIDAccount(it *InboxItem) int {
	if it.Doc == nil {
		return 0
	}
	return inboxview.MigratedDocumentIDAccount(it.ID, it.Doc.NoticeID)
}

// adoptMigratedDocumentAccount upgrades rows written before document blocks retained their account key. An old
// legacy id names its account directly; an old manager hash is recognized by recomputing it from the account-qualified
// thread and each stored row's own Last. The first upgraded collection may carry a newer version, so migration covers
// the notice's whole retained history, not just the current thing. Open history then converges on its newest activity.
func (b *inboxBook) adoptMigratedDocumentAccount(id string, t connector.InboxThing, now time.Time) []*InboxItem {
	if t.Extra == nil || len(t.Extra.Doc) == 0 {
		return nil
	}
	var block struct {
		NoticeID  string `json:"notice_id"`
		AccountID int    `json:"account_id"`
	}
	if json.Unmarshal(t.Extra.Doc, &block) != nil || block.AccountID <= 0 || block.NoticeID == "" ||
		t.Thread != fmt.Sprintf("doc:%d:%s", block.AccountID, block.NoticeID) {
		return nil
	}
	source := id
	if t.Extra.Source != "" {
		source = t.Extra.Source
	}
	var found []*InboxItem
	var changed []*InboxItem
	for _, it := range b.items {
		if it.Source != source || it.Doc == nil || it.Doc.NoticeID != block.NoticeID || it.Last == "" {
			continue
		}
		if it.Doc.AccountID != 0 {
			if it.Doc.AccountID == block.AccountID {
				found = append(found, it)
			}
			continue
		}
		sum := sha1.Sum([]byte(t.Thread + "\n" + it.Last))
		fallbackID := id + ":" + hex.EncodeToString(sum[:8])
		if migratedDocumentIDAccount(it) != block.AccountID &&
			!(it.ID == t.Extra.LegacyID && it.Last == t.Last) && it.ID != fallbackID {
			continue
		}
		b.roundWrite(it)
		it.Doc.AccountID = block.AccountID
		changed = append(changed, it)
		found = append(found, it)
	}
	// Convergence belongs to the collection that actually adopts pre-account rows. Already qualified rows may include
	// an older item its owner explicitly reopened; an ordinary later collection must leave that open history alone.
	if len(changed) == 0 {
		return nil
	}
	return b.mergeMigratedDocumentHistory(found, now, changed)
}

// mergeMigratedDocumentHistory keeps one survivor for the whole recovered notification history. Newer activity wins;
// within one version a handled row wins, then the extension's legacy id. Every other open row is filed directly into
// that survivor, so cross-version duplicates cannot remain open or form a chain of orphaned merges. Done history stays.
func (b *inboxBook) mergeMigratedDocumentHistory(found []*InboxItem, now time.Time, changed []*InboxItem) []*InboxItem {
	if len(found) < 2 {
		return changed
	}
	better := func(a, b *InboxItem) bool {
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.After(b.UpdatedAt)
		}
		if (a.DoneAt != nil) != (b.DoneAt != nil) {
			return a.DoneAt != nil // the user's handled state wins over a duplicate open row of the same version
		}
		if a.DoneAt != nil && !a.DoneAt.Equal(*b.DoneAt) {
			return a.DoneAt.After(*b.DoneAt)
		}
		aLegacy, bLegacy := migratedDocumentIDAccount(a) > 0, migratedDocumentIDAccount(b) > 0
		if aLegacy != bLegacy {
			return aLegacy
		}
		return a.ID < b.ID
	}
	var survivor *InboxItem
	for _, it := range found {
		if it.MergedInto != "" {
			continue
		}
		if survivor == nil || better(it, survivor) {
			survivor = it
		}
	}
	if survivor == nil {
		return changed
	}
	for _, it := range found {
		if it == survivor || !it.open() {
			continue
		}
		changed = b.mergeMigratedDocumentInto(survivor, it, now, changed)
	}
	return changed
}

// mergeMigratedDocumentInto files one old open row into survivor and moves any members it already had to the same
// survivor. The rows remain available as merged history rather than being deleted.
func (b *inboxBook) mergeMigratedDocumentInto(survivor, it *InboxItem, now time.Time, changed []*InboxItem) []*InboxItem {
	b.roundWrite(it)
	b.roundWrite(survivor)
	addRef := func(ref InboxMergeRef) {
		for _, old := range survivor.MergedFrom {
			if old.ID == ref.ID {
				return
			}
		}
		survivor.MergedFrom = append(survivor.MergedFrom, ref)
	}
	for _, ref := range it.MergedFrom {
		member := b.items[ref.ID]
		if member == nil || member.MergedInto != it.ID {
			continue
		}
		b.roundWrite(member)
		member.MergedInto = survivor.ID
		addRef(ref)
		if !containsItem(changed, member) {
			changed = append(changed, member)
		}
	}
	it.MergedFrom = nil
	it.MergedInto = survivor.ID
	if it.DoneAt == nil {
		b.file(it, now, "superseded")
	}
	addRef(InboxMergeRef{ID: it.ID, Source: it.Source, AccountName: it.AccountName, Title: it.Title})
	if !containsItem(changed, it) {
		changed = append(changed, it)
	}
	if !containsItem(changed, survivor) {
		changed = append(changed, survivor)
	}
	return changed
}

// inMigratedThread says whether an item's migratedKey is key, without making the string: openFor asks it of each item
// filed under a thread it looks up.
func inMigratedThread(it *InboxItem, key string) bool {
	var buf [96]byte
	return it.Connector == nil && string(appendMigratedKey(buf[:0], it)) == key
}

// applyMigrated is applyConnector for the things with Extra of a migrated connector, under b.mu.
func (b *inboxBook) applyMigrated(id string, things []connector.InboxThing, now time.Time) []*InboxItem {
	var changed []*InboxItem
	for _, t := range things {
		changed = append(changed, b.adoptMigratedDocumentAccount(id, t, now)...)
	}
	index := b.threads(func(it *InboxItem) (string, bool) {
		if it.Connector != nil {
			return "", false
		}
		return migratedKey(it), true
	})
	index.in = inMigratedThread
	for _, t := range things {
		source := id
		if t.Extra.Source != "" {
			source = t.Extra.Source
		}
		open, done := index.openFor(source + "\x00" + t.Thread)
		if t.Done != "" {
			if open != nil {
				// The user's reply is evidence for the settle pass, not a filing (inbox_owner_response.go).
				if deferred, moved := b.deferOwnerReply(open, t, now); deferred {
					if moved && !containsItem(changed, open) {
						changed = append(changed, open)
					}
					continue
				}
			}
			if open != nil && b.settleThing(open, t, now) {
				if len(open.ExternalPath) == 0 {
					b.setConnectorExternalPath(open, t)
				}
				index.note(open)
				if !containsItem(changed, open) {
					changed = append(changed, open)
				}
			}
			if b.batch == nil || b.batch.only == nil {
				changed = b.applyConnectorTerminalEntityLocked(source, open, done, t, now, changed)
			}
			continue
		}
		if open != nil {
			wrote := false
			switch {
			case open.Last != t.Last:
				prev := seenOf(open)
				b.roundWrite(open)
				wrote = true
				fillMigrated(open, t)
				b.setConnectorExternalPath(open, t)
				b.noteReceived(open, prev, nil)
				if t.Tier != "" {
					b.noteTriaged(open)
				}
				open.Read = false
				changed = append(changed, open)
			case blocksDiffer(open, t.Extra):
				// The same move, read further (a chat's read position) or read again (a document's rows): blocks and a
				// renamed chat, not a new move.
				b.roundWrite(open)
				wrote = true
				setBlocks(open, t.Extra)
				if where := whereOf(t.Tags); where != "" {
					open.Where = where
				}
				changed = append(changed, open)
			}
			if t.Tier != "" && (open.Tier != string(t.Tier) || open.Reason != t.Why) {
				// The connector's rules decide this one (a new move, or the rules changed since it was tiered): it is
				// tiered here, not by the model, as a generic connector item is (fillMigrated, applyConnector).
				if !wrote {
					b.roundWrite(open)
				}
				setRuleTier(open, t)
				b.noteTriaged(open)
				if !containsItem(changed, open) {
					changed = append(changed, open)
				}
			}
			index.note(open) // its blocks may be another thread's now
			// The user's reaction (or its absence) is evidence about the item's newest move only.
			if (t.At.IsZero() || !t.At.Before(open.UpdatedAt)) && b.takeOwnerResponse(open, t) && !containsItem(changed, open) {
				changed = append(changed, open)
			}
			if t.Read && !open.Read {
				b.roundWrite(open)
				open.Read, open.Count = true, t.Extra.Count
				if open.Tier != "" && open.Tier != TierAction { // untriaged ones are settled by triage
					b.file(open, now, "read")
				}
				if !containsItem(changed, open) {
					changed = append(changed, open)
				}
			}
			continue
		}
		if t.Read || now.Sub(t.At) > inboxWindow || done != nil && (done.Last == t.Last || !t.At.After(done.UpdatedAt)) {
			continue
		}
		itemID := t.Extra.LegacyID
		if itemID == "" || b.has(itemID) {
			sum := sha1.Sum([]byte(t.Thread + "\n" + t.Last))
			itemID = id + ":" + hex.EncodeToString(sum[:8])
		}
		it := &InboxItem{ID: itemID, Source: source, Account: t.Extra.Account, AccountName: t.Extra.AccountName, StartedAt: t.Extra.StartedAt}
		if it.StartedAt.IsZero() {
			it.StartedAt = t.At
		}
		fillMigrated(it, t)
		b.setConnectorExternalPath(it, t)
		initOwnerResponse(it, t.OwnerResponse)
		b.noteReceived(it, inboxSeen{}, nil)
		if t.Tier != "" {
			b.noteTriaged(it)
		}
		b.add(id, it)
		b.roundNew(it)
		index.note(it)
		changed = append(changed, it)
	}
	if b.batch == nil || b.batch.only == nil {
		changed = b.reconcileExternalEntityStateItemsLocked(changed, nil, now, true, b.roundEntityRecon())
	}
	return changed
}

// fillMigrated sets an item from a thing with Extra; an open chat item keeps where it started. A thing whose
// connector's rules decided its tier gets it here, as a generic connector item does (fillConnectorItem): the item is
// tiered without the model, and a rule the connector sends again as the tier changes re-tiers it (applyMigrated).
func fillMigrated(it *InboxItem, t connector.InboxThing) {
	it.Kind, it.Title, it.Sender, it.Preview, it.Context = t.Kind, t.Title, t.Sender, t.Preview, t.Context
	it.UpdatedAt, it.Last, it.Rules = t.At, t.Last, t.Rules
	it.lastText, it.lastTextOf = cleanExternalText(t.LastText, inboxLastTextMax), t.Last
	it.Avatar, it.Count = t.Extra.Avatar, max(t.Extra.Count, 1)
	setBlocks(it, t.Extra)
	if where := whereOf(t.Tags); where != "" {
		it.Where = where
	}
	if t.Tier != "" {
		setRuleTier(it, t)
	}
}

// whereOf is the chat tag's display name, or else the repository tag's name or value, trimmed.
func whereOf(tags []connector.Tag) string {
	for _, tag := range tags {
		if tag.Key == connector.TagChat {
			if name := strings.TrimSpace(tag.Name); name != "" {
				return name
			}
		}
	}
	for _, tag := range tags {
		if tag.Key == connector.TagRepo {
			if name := strings.TrimSpace(tag.Name); name != "" {
				return name
			}
			if value := strings.TrimSpace(tag.Value); value != "" {
				return value
			}
		}
	}
	return ""
}

func setBlocks(it *InboxItem, x *connector.ThingExtra) {
	it.Lark, it.Doc, it.Moment = thingBlocks(it, x)
}

// thingBlocks are the blocks a thing's extra carries, as setBlocks sets them on it: a chat's block keeps the item's
// start position.
func thingBlocks(it *InboxItem, x *connector.ThingExtra) (lark *InboxLark, doc *InboxDoc, moment *InboxMoment) {
	start := ""
	if it.Lark != nil {
		start = it.Lark.StartPosition
	}
	if len(x.Lark) > 0 && json.Unmarshal(x.Lark, &lark) == nil && lark != nil && start != "" {
		lark.StartPosition = start
	}
	if len(x.Doc) > 0 {
		_ = json.Unmarshal(x.Doc, &doc)
	}
	if len(x.Moment) > 0 {
		_ = json.Unmarshal(x.Moment, &moment)
	}
	return lark, doc, moment
}

// blocksDiffer: the thing's block says something else than the item's (a chat's start position aside: the item keeps
// its own), as their JSON tells. A collection asks it of every open item its things name, which mostly say the same
// again: blocks with the same values (sameBlocks) encode alike, so only the others are encoded to compare.
func blocksDiffer(it *InboxItem, x *connector.ThingExtra) bool {
	lark, doc, moment := thingBlocks(it, x)
	if sameLark(it.Lark, lark) && sameDoc(it.Doc, doc) && sameMoment(it.Moment, moment) {
		return false
	}
	enc := func(lark *InboxLark, doc *InboxDoc, moment *InboxMoment) []byte {
		b, _ := json.Marshal([]any{lark, doc, moment})
		return b
	}
	return !bytes.Equal(enc(it.Lark, it.Doc, it.Moment), enc(lark, doc, moment))
}

// sameLark, sameDoc and sameMoment say two blocks hold the same values, so their JSON is the same. They can say
// false of two whose JSON is the same all the same (a nil list and an empty one, a time on two zones' clocks, invalid
// UTF-8): blocksDiffer then compares the JSON. A field added to a block's types is compared here too
// (TestBlocksDifferAsJSON finds one left out).
func sameLark(a, b *InboxLark) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameDoc(a, b *InboxDoc) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.URL == b.URL && a.Link == b.Link && a.Type == b.Type && a.Notice == b.Notice && a.NoticeID == b.NoticeID && a.AccountID == b.AccountID && a.Quote == b.Quote &&
		a.Error == b.Error && sameTime(a.ReadAt, b.ReadAt) && (a.Reply == nil) == (b.Reply == nil) &&
		(a.Reply == nil || *a.Reply == *b.Reply) && sameList(a.Rows, b.Rows, sameRow)
}

func sameRow(a, b *DocRow) bool {
	return a.Ref == b.Ref && a.Table == b.Table && a.Title == b.Title && sameValues(a.Fields, b.Fields) &&
		sameList(a.Status, b.Status, func(a, b *DocStatus) bool {
			return a.Field == b.Field && a.Name == b.Name && a.Value == b.Value && sameValues(a.Options, b.Options)
		})
}

func sameMoment(a, b *InboxMoment) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.PostID == b.PostID && a.Notice == b.Notice && a.ReplyTo == b.ReplyTo && a.MyPost == b.MyPost &&
		a.PostText == b.PostText && a.Anonymous == b.Anonymous && sameValues(a.Notices, b.Notices) &&
		sameTime(a.ReadAt, b.ReadAt)
}

// sameTime: the same instant on the same zone offset, which JSON writes alike.
func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	_, ao := a.Zone()
	_, bo := b.Zone()
	return a.Equal(*b) && ao == bo
}

// sameValues and sameList: lists of the same elements, both nil or neither.
func sameValues[T comparable](a, b []T) bool {
	return (a == nil) == (b == nil) && slices.Equal(a, b)
}

func sameList[T any](a, b []T, same func(a, b *T) bool) bool {
	if len(a) != len(b) || (a == nil) != (b == nil) {
		return false
	}
	for i := range a {
		if !same(&a[i], &b[i]) {
			return false
		}
	}
	return true
}

// replyMigrated sends the reply (and a document's status moves) of a Feishu item through the plugin. The client id
// is the one the hub would have used itself, so a retry across the move is still dropped by the Lark gateway.
func (s *Service) replyMigrated(ctx context.Context, r inboxReplyReq) (bool, error) {
	it := r.item
	b := &s.inbox
	clientID := ""
	if it.Lark != nil {
		clientID = r.clientID
		if !validClientID(clientID) {
			clientID = namedClientID(r.id + "\n" + r.text)
		}
		b.mu.Lock()
		sent := !suggestionSendOnly(ctx) && r.once.repeated(r.live, clientID)
		b.mu.Unlock()
		if sent {
			return true, nil
		}
	}
	var changes []connector.StatusChange
	for _, ch := range r.changes {
		changes = append(changes, connector.StatusChange{Ref: ch.Ref, Field: ch.Field, Value: ch.Value})
	}
	if len(changes) > 0 && it.Doc == nil {
		return false, i18n.ErrEnglish("inbox-errors.document_only")
	}
	if err := s.deliverInboxReply(ctx, r, func(ctx context.Context) error {
		_, err := s.connectorReply(ctx, migratedConnectorID, connector.InboxReply{Thread: migratedThread(&it), ItemID: it.ID, Last: it.Last,
			Text: r.text, Mentions: r.mentions, ClientID: clientID, Changes: changes}, r.sendID)
		return err
	}); err != nil {
		return false, err
	}
	if clientID != "" {
		r.once.clientID = clientID
	}
	return false, nil
}

// migratedDocStatus moves a document row's status through the plugin; the item's rows come back with its next things.
func (s *Service) migratedDocStatus(ctx context.Context, it *InboxItem, ch DocChange) (InboxItem, error) {
	b := &s.inbox
	b.mu.Lock()
	thread, itemID, last := migratedThread(it), it.ID, it.Last
	b.mu.Unlock()
	if _, err := s.connectorReply(ctx, migratedConnectorID, connector.InboxReply{Thread: thread, ItemID: itemID, Last: last,
		Changes: []connector.StatusChange{{Ref: ch.Ref, Field: ch.Field, Value: ch.Value}}}, ""); err != nil {
		return InboxItem{}, err
	}
	b.mu.Lock()
	out := it.listed()
	b.mu.Unlock()
	return out, nil
}

// The client ids a Feishu reply goes with (the same the plugin, and the hub before it, derive): the Lark gateway drops a
// repeat with the same id.
// clientIDNamespace is the UUIDv5 namespace of namedClientID. Fixed forever: changing it would let a retry of an
// already delivered message post again.
var clientIDNamespace = [16]byte{0xa5, 0x1e, 0x3f, 0x21, 0xe1, 0xd7, 0x4c, 0xcd, 0x89, 0xbf, 0xcb, 0x02, 0x7f, 0x8c, 0xb8, 0xdc}

// namedClientID is a UUIDv5 clientId derived from name: the same name always gives the same id, so the same
// message sent again (after a timeout, from another device, after a restart) posts once.
func namedClientID(name string) string {
	h := sha1.New()
	h.Write(clientIDNamespace[:])
	h.Write([]byte(name))
	b := h.Sum(nil)[:16]
	b[6], b[8] = b[6]&0x0f|0x50, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// validClientID reports whether s is a UUID the Lark gateway accepts as a clientId (version 1-8, RFC variant, any case).
func validClientID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if ch != '-' {
				return false
			}
		case !('0' <= ch && ch <= '9' || 'a' <= ch && ch <= 'f' || 'A' <= ch && ch <= 'F'):
			return false
		}
	}
	return '1' <= s[14] && s[14] <= '8' && strings.ContainsRune("89abAB", rune(s[19]))
}
