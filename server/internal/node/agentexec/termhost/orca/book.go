package orca

import (
	"bytes"
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Orca bridge's book of chats: each chat it listed, under the Persona session id it gave it, with what a row of it
// needs once Orca no longer lists it. Kept in the node's private cache folder, so a node that restarts gives every
// chat the id it had and keeps listing the chats closed in Orca.
const (
	// bookMax bounds the book: the chats listed last.
	bookMax = 300
	// closedMax and closedWindow bound the closed chats listed: the latest 80 of the last 7 days.
	closedMax    = 80
	closedWindow = 7 * 24 * time.Hour
	// StartPrefix starts the Orca session id of a chat Persona started: the rest is its id.
	StartPrefix = "persona-"
)

// runtimeID is the Persona runtime/session id shape.
var runtimeID = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// questionsFile is where the bridge's questions of the bots are kept, next to the book (KeepBotQuestions).
const questionsFile = "bot-questions.json"

// BookPath is the book's file; "" keeps it in memory only (tests).
func BookPath() string {
	dir, err := localpath.PrivateCacheDir("orca")
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "chats.json")
}

// Entry is one chat the bridge listed; its JSON shape lives in the orcawire contract package so the application
// package declares no exported-field record.
type Entry = orcawire.BookEntry

// Book is the bridge's book, by Orca session id.
type Book struct {
	writeMu sync.Mutex // serializes disk flushes; lock order: writeMu -> mu
	mu      sync.Mutex
	path    string
	byOrca  map[string]*Entry
	dirty   bool
	savedAt time.Time
	// questions is questionsFile as last read or written; under writeMu.
	questions []byte
}

// OpenBook reads the book at path ("": an empty one kept in memory).
func OpenBook(path string) *Book {
	b := &Book{path: path, byOrca: map[string]*Entry{}}
	if path == "" {
		return b
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return b
	}
	var entries []Entry
	if json.Unmarshal(raw, &entries) != nil {
		return b
	}
	for i := range entries {
		e := entries[i]
		if e.Orca == "" || !runtimeID.MatchString(e.Persona) {
			continue
		}
		b.byOrca[e.Orca] = &e
	}
	return b
}

// BotQuestions is what the bridge kept of the bots' open questions (KeepBotQuestions), by a node before this one too.
func (b *Book) BotQuestions() []orcawire.BotQuestion {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if b.questions == nil && b.path != "" {
		b.questions, _ = os.ReadFile(filepath.Join(filepath.Dir(b.path), questionsFile))
	}
	var kept []orcawire.BotQuestion
	if json.Unmarshal(b.questions, &kept) != nil {
		return nil
	}
	return kept
}

// KeptBotQuestions is BotQuestions for a reader without the bridge's book, which is at path.
func KeptBotQuestions(path string) []orcawire.BotQuestion {
	return (&Book{path: path}).BotQuestions()
}

// KeepBotQuestions keeps what the bridge knows of the bots' open questions for a node that starts after this one,
// written at once: an answer of the owner's is in it before it is sent.
func (b *Book) KeepBotQuestions(kept []orcawire.BotQuestion) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	raw, err := json.Marshal(kept)
	if err != nil || bytes.Equal(raw, b.questions) || len(kept) == 0 && len(b.questions) == 0 {
		return
	}
	if b.path != "" && writeBookFile(filepath.Join(filepath.Dir(b.path), questionsFile), raw) != nil {
		return // tried again with the next change
	}
	b.questions = raw
}

// StartID validates a requested Persona chat session id for Orca chat start, falling back to fallback when the
// requested id is not a valid runtime id or cannot form a valid prefixed Orca chat id.
func StartID(requested string, fallback func() string) string {
	if !runtimeID.MatchString(requested) || !orcahost.ValidChatID(StartPrefix+requested) {
		return fallback()
	}
	return requested
}

// personaID is the Persona session id of a chat the book has no entry for.
func personaID(orca, agent, provider string) string {
	if rest, ok := strings.CutPrefix(orca, StartPrefix); ok && runtimeID.MatchString(rest) {
		return rest
	}
	if agent == "claude" && nodeclient.ValidSessionID(provider) {
		return provider
	}
	if runtimeID.MatchString(orca) {
		return orca
	}
	return "orca-" + strings.Trim(orca, "-_")
}

// firstOf returns the first non-empty, non-"." , non-"/" value.
func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" && v != "." && v != "/" {
			return v
		}
	}
	return ""
}

// Note records a chat seen open in Orca now and returns its entry (a copy): the id it has, else the one it gets.
func (b *Book) Note(e Entry, now time.Time) Entry {
	b.mu.Lock()
	defer b.mu.Unlock()
	old := b.byOrca[e.Orca]
	if old != nil {
		e.Persona = old.Persona
		e.Provider = firstOf(e.Provider, old.Provider)
		e.Title, e.Named = firstOf(e.Title, old.Title), firstOf(e.Named, old.Named)
		if e.Bot == "" && e.BotID == "" { // not told whose chat it is (the bots are not read yet): what is known stands
			e.BotID, e.Bot, e.Home = old.BotID, old.Bot, old.Home
		} else {
			if e.BotID == "" { // worktree.ps may know the name before the bots' list supplies the id and authoritative Home
				e.BotID, e.Untitled = old.BotID, old.Untitled && e.Title == old.Title && e.Named == old.Named
				if !e.Home {
					e.Home = old.Home
				}
			}
			e.Bot = firstOf(e.Bot, old.Bot)
		}
		e.Updated = max(e.Updated, old.Updated)
	} else {
		e.Persona = personaID(e.Orca, e.Agent, e.Provider)
		if e.Updated == 0 { // a chat with no turn yet: it changed when it was opened, as far as anyone can tell
			e.Updated = now.UnixMilli()
		}
	}
	// Whose chat it was stands: that Orca names no bot for it now does not make it nobody's.
	wasNobody := old != nil && old.Nobodys
	e.Nobodys = (e.Nobodys || wasNobody && !e.OwnershipChecked) && e.BotID == "" && e.Bot == ""
	e.OwnershipChecked = false
	if e.Nobodys != wasNobody || e.BotID != "" && (old == nil || old.BotID != e.BotID) {
		b.savedAt = time.Time{} // written with the next Flush: the manager is told then to ask (chatsOfBots)
	}
	e.Seen = now.UnixMilli()
	if e.Home { // a bot has one Home Chat: the one it had before a reset is a chat like any other from now on
		for _, o := range b.byOrca {
			if o.Home && o.Orca != e.Orca && ((o.Space == e.Space && (e.Space != "" || e.BotID == "")) || (e.BotID != "" && o.BotID == e.BotID)) {
				*o, b.dirty = orcahost.NoLongerHome(*o), true
			}
		}
	}
	if old == nil || *old != e {
		// Seen alone moving is not worth a write: it only orders the closed chats, and an hour does not change that.
		if old == nil || old.Seen < e.Seen-int64(time.Hour/time.Millisecond) || entryChanged(*old, e) {
			b.dirty = true
		}
		c := e
		b.byOrca[e.Orca] = &c
	}
	return e
}

// OfBots takes back that a chat was seen to be nobody's when it is one of chats, those that Orca lists of its bots, by its Orca session: one
// can be given to a bot after it was closed too, and Note does not see it then. Any other entry stays. It calls tell when there was one, once
// that is written, and at once when no chats are given.
func (b *Book) OfBots(chats map[string]proto.BotRef, tell func()) {
	taken := chats == nil
	b.mu.Lock()
	for orca, e := range b.byOrca {
		if bot, ok := chats[orca]; ok && e.Nobodys {
			e.BotID, e.Bot, e.Nobodys = orcawire.BotID(bot.ID), bot.Name, false
			b.dirty, b.savedAt, taken = true, time.Time{}, true
		}
	}
	b.mu.Unlock()
	if taken {
		b.Flush(time.Now(), false)
		tell()
	}
}

// Name records the name somebody gave a chat in Persona. It stays the chat's after Orca has its title from it, so a
// title that reads like one Orca gives by itself is still known for a given one.
func (b *Book) Name(orca, name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.byOrca[orca]; e != nil && name != "" && (e.Title != name || e.Named != name) {
		e.Title, e.Named, b.dirty = name, name, true
	}
}

// entryChanged reports whether a and b differ in more than when they were last seen.
func entryChanged(a, b Entry) bool {
	a.Seen, b.Seen = 0, 0
	return a != b
}

// Closed is the chats of the book not open in Orca now (open: their Orca ids) seen within closedWindow, newest first,
// at most closedMax, skipping those whose Persona id an open chat has.
func (b *Book) Closed(open map[string]bool, taken map[string]string, now time.Time) []Entry {
	b.mu.Lock()
	defer b.mu.Unlock()
	since := now.Add(-closedWindow).UnixMilli()
	var out []Entry
	for orca, e := range b.byOrca {
		if open[orca] || e.Seen < since || taken[e.Persona] != "" {
			continue
		}
		out = append(out, *e)
	}
	slices.SortFunc(out, func(x, y Entry) int {
		if d := cmp.Compare(max(y.Updated, y.Seen), max(x.Updated, x.Seen)); d != 0 {
			return d
		}
		return strings.Compare(x.Orca, y.Orca)
	})
	if len(out) > closedMax {
		out = out[:closedMax]
	}
	return out
}

// Forget drops a chat from the book (closed from Persona, or Orca no longer has it).
func (b *Book) Forget(orca string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.byOrca[orca]; ok {
		delete(b.byOrca, orca)
		b.dirty = true
	}
}

// Entry returns the book's entry of a chat (a copy), ok false when it has none.
func (b *Book) Entry(orca string) (Entry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.byOrca[orca]; e != nil {
		return *e, true
	}
	return Entry{}, false
}

// ChatOf is the Orca session id of the chat a Persona session is, "" when none is known: one the bridge lists now
// (listed: Orca session id → Persona session id), else one of the book at path; of several, as when a chat was closed and
// its agent's session opened again in another, the one seen last. ids are the session's id and, where it has one, its
// agent's own: a chat no longer listed is found by its agent's session too, which is what its transcript goes by then.
func ChatOf(listed map[string]string, path string, ids ...string) string {
	book := OpenBook(path).byOrca
	mine := func(id string) bool { return id != "" && slices.Contains(ids, id) }
	best, last := "", int64(0)
	take := func(chat string) {
		seen := int64(0)
		if e := book[chat]; e != nil {
			seen = e.Seen
		}
		if best == "" || seen > last || seen == last && chat > best {
			best, last = chat, seen
		}
	}
	for chat, persona := range listed {
		if mine(persona) {
			take(chat)
		}
	}
	if best != "" {
		return best
	}
	for chat, e := range book {
		if mine(e.Persona) || mine(e.Provider) {
			take(chat)
		}
	}
	return best
}

// Flush writes the book when it changed, at most every few seconds (any time when force), keeping the BookMax chats
// seen last. Disk writes are serialized through writeMu and staged through a unique 0600 temp file so concurrent
// flushes cannot corrupt chats.json or reorder snapshots, and failed writes keep dirty set for retry.
func (b *Book) Flush(now time.Time, force bool) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()

	b.mu.Lock()
	elapsed := now.Sub(b.savedAt)
	if !b.dirty || (!force && !b.savedAt.IsZero() && elapsed >= 0 && elapsed < 5*time.Second) {
		b.mu.Unlock()
		return
	}
	entries := make([]Entry, 0, len(b.byOrca))
	for _, e := range b.byOrca {
		entries = append(entries, *e)
	}
	slices.SortFunc(entries, func(x, y Entry) int {
		if x.Seen != y.Seen {
			if x.Seen > y.Seen {
				return -1
			}
			return 1
		}
		return strings.Compare(x.Orca, y.Orca)
	})
	if len(entries) > bookMax {
		for _, e := range entries[bookMax:] {
			delete(b.byOrca, e.Orca)
		}
		entries = entries[:bookMax]
	}
	b.dirty = false
	path := b.path
	b.mu.Unlock()
	if path == "" {
		b.mu.Lock()
		b.savedAt = now
		b.mu.Unlock()
		return
	}
	raw, err := json.Marshal(entries)
	if err == nil {
		err = writeBookFile(path, raw)
	}
	if err != nil {
		b.mu.Lock()
		b.dirty = true
		b.mu.Unlock()
		return
	}
	b.mu.Lock()
	b.savedAt = now
	b.mu.Unlock()
}

func writeBookFile(path string, raw []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	renamed = true
	return nil
}
