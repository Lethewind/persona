package signals

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// Frame is what a day's gather read, without the words read: a re-run of the same day (a daily pass resumed after a
// stop) reads the hub again and keeps only what the first read had, so the requests it builds are the first ones
// even when the hub moved on meanwhile (messages after the first read, a session or card synced late, a memory or
// a ledger entry written).
type Frame struct {
	// Sessions are the sessions read, each with the highest item seq read: items past it and sessions not here are
	// left out.
	Sessions map[string]int `json:"sessions"`
	// Cards are the ids of the cards read; a card not here is left out.
	Cards []string `json:"cards,omitempty"`
	// Todos are the to-dos read, with only what the screen uses.
	Todos []FrameTodo `json:"todos,omitempty"`
	// Memories are the hand-written memories as the correction catalogue shows them.
	Memories []FrameMemory `json:"memories,omitempty"`
	// Ledger are the keys (quoteKey) of the relayed quotes the hub's ledger confirmed as the user's.
	Ledger []string `json:"ledger,omitempty"`
}

// FrameTodo is a to-do of a Frame.
type FrameTodo struct {
	ID       string `json:"id"`
	Reopened int    `json:"reopened,omitempty"`
}

// FrameMemory is a hand-written memory of a Frame: its name, the catalogue's line (at most catalogueMemoryRunes
// runes; Cut: the line was longer) and when it was made.
type FrameMemory struct {
	Name    string    `json:"name"`
	Text    string    `json:"text,omitempty"`
	Cut     bool      `json:"cut,omitempty"`
	Created time.Time `json:"created,omitempty"`
}

// catalogueMemoryRunes is how much of a memory's description the correction catalogue shows (ledger.catalogue).
const catalogueMemoryRunes = 120

// quoteKey identifies a relayed quote without keeping its words.
func quoteKey(q string) string {
	h := sha256.Sum256([]byte(norm.Q(q)))
	return hex.EncodeToString(h[:12])
}

// frame is what g read, for a later re-run of the same day.
func (g *gathered) frame() *Frame {
	f := &Frame{Sessions: map[string]int{}}
	for _, s := range g.Sessions {
		top := 0
		for _, it := range s.Items {
			top = max(top, it.Seq)
		}
		f.Sessions[s.Ref] = top
	}
	for _, c := range g.Cards {
		f.Cards = append(f.Cards, c.ID)
	}
	for _, t := range g.Todos {
		f.Todos = append(f.Todos, FrameTodo{ID: t.ID, Reopened: t.Reopened})
	}
	for _, m := range g.Memories {
		text := m.Description
		if text == "" {
			text = m.Name
		}
		r := []rune(strings.TrimSpace(text))
		fm := FrameMemory{Name: m.Name, Text: string(r), Created: m.Created}
		if len(r) > catalogueMemoryRunes {
			fm.Text, fm.Cut = string(r[:catalogueMemoryRunes]), true
		}
		f.Memories = append(f.Memories, fm)
	}
	g.ledgerSeen = map[string]bool{}
	_ = g.userMsgs() // notes which relayed quotes the ledger confirms
	for k := range g.ledgerSeen {
		f.Ledger = append(f.Ledger, k)
	}
	g.ledgerSeen = nil
	sort.Strings(f.Ledger)
	return f
}

// applyFrame keeps of g's cards, to-dos, memories and ledger only what f read (the sessions are cut while they are
// read, in gather).
func (g *gathered) applyFrame(f *Frame) {
	cards := map[string]bool{}
	for _, id := range f.Cards {
		cards[id] = true
	}
	kept := g.Cards[:0]
	for _, c := range g.Cards {
		if cards[c.ID] {
			kept = append(kept, c)
		}
	}
	g.Cards = kept
	g.Todos = nil
	for _, t := range f.Todos {
		g.Todos = append(g.Todos, hubapi.Todo{ID: t.ID, Reopened: t.Reopened})
	}
	g.Memories = nil
	for _, m := range f.Memories {
		desc := m.Text
		if m.Cut {
			desc += "…" // the catalogue cuts it again to the same line
		}
		g.Memories = append(g.Memories, hubapi.MemoryFile{Name: m.Name, Description: desc, Created: m.Created})
	}
	g.Ledger = nil
	g.ledgerFrozen = map[string]bool{}
	for _, k := range f.Ledger {
		g.ledgerFrozen[k] = true
	}
}
