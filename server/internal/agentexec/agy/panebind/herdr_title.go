package panebind

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const maxAgyHerdrTitleRunes = 120

type agyHerdrTitleTarget struct {
	title, session, conv string
}

type agyHerdrTitleEntry struct {
	synced   agyHerdrTitleTarget
	inFlight bool
	active   agyHerdrTitleTarget
	pruned   bool
	pending  agyHerdrTitleTarget
	seq      uint64
}

// AgyHerdrTitleTracker deduplicates and serializes per-pane Herdr agent.rename syncs for Antigravity panes.
type AgyHerdrTitleTracker struct {
	mu      sync.Mutex
	nextSeq uint64
	panes   map[string]*agyHerdrTitleEntry
}

// NormalizeAgyHerdrTitle collapses whitespace and clips a resolved Antigravity title for Herdr display.
func NormalizeAgyHerdrTitle(title string) string {
	clean := strings.Join(strings.Fields(title), " ")
	if clean == "" {
		return ""
	}
	if r := []rune(clean); len(r) > maxAgyHerdrTitleRunes {
		return strings.TrimSpace(string(r[:maxAgyHerdrTitleRunes]))
	}
	return clean
}

// Claim reserves a sequential NameAgent sync for pane when (title, sessionID, conversation) differs from the last
// synced or in-flight target. If another sync is already in flight for pane, the new target is queued as the replacement.
func (t *AgyHerdrTitleTracker) Claim(pane, sessionID, conversation, title string) (normalized string, seq uint64, ok bool) {
	normalized = NormalizeAgyHerdrTitle(title)
	if t == nil || pane == "" || normalized == "" {
		return "", 0, false
	}
	want := agyHerdrTitleTarget{title: normalized, session: sessionID, conv: conversation}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.panes == nil {
		t.panes = map[string]*agyHerdrTitleEntry{}
	}
	e := t.panes[pane]
	if e == nil {
		e = &agyHerdrTitleEntry{}
		t.panes[pane] = e
	}
	if e.inFlight {
		wasPruned := e.pruned
		e.pruned = false
		if !wasPruned && e.active.title != "" && want == e.active {
			e.pending = agyHerdrTitleTarget{}
		} else {
			e.pending = want
		}
		return "", 0, false
	}
	e.pruned = false
	if e.synced == want {
		return "", 0, false
	}
	t.nextSeq++
	e.seq = t.nextSeq
	e.inFlight = true
	e.active = want
	e.pending = agyHerdrTitleTarget{}
	return normalized, e.seq, true
}

// Finish completes an in-flight sync for pane and returns a coalesced follow-up if a newer target arrived while running.
func (t *AgyHerdrTitleTracker) Finish(pane string, seq uint64, succeeded bool) (nextSession, nextConv, nextTitle string, nextSeq uint64, retry bool) {
	if t == nil || pane == "" {
		return "", "", "", 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.panes[pane]
	if e == nil || !e.inFlight || e.seq != seq {
		return "", "", "", 0, false
	}
	if succeeded && !e.pruned && e.active.title != "" {
		e.synced = e.active
	}
	e.inFlight = false
	e.active = agyHerdrTitleTarget{}
	if e.pruned {
		delete(t.panes, pane)
		return "", "", "", 0, false
	}
	if e.pending.title != "" && e.pending != e.synced {
		next := e.pending
		e.pending = agyHerdrTitleTarget{}
		t.nextSeq++
		e.seq = t.nextSeq
		e.inFlight = true
		e.active = next
		return next.session, next.conv, next.title, e.seq, true
	}
	e.pending = agyHerdrTitleTarget{}
	return "", "", "", 0, false
}

// Prune drops tracked panes that are no longer live, retaining in-flight entries until Finish so overlapping
// renames on a reused pane ID stay serialized.
func (t *AgyHerdrTitleTracker) Prune(live map[string]bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	for pane, e := range t.panes {
		if !live[pane] {
			if e.inFlight {
				e.pruned = true
				e.active = agyHerdrTitleTarget{}
				e.synced = agyHerdrTitleTarget{}
				e.pending = agyHerdrTitleTarget{}
			} else {
				delete(t.panes, pane)
			}
		}
	}
	t.mu.Unlock()
}

// AgyHerdrSyncTitle returns the normalized Herdr title to sync for s, or "" if it is an untitled stand-in.
func AgyHerdrSyncTitle(s proto.Session, standIn, agyAgent string, isStartScript func(string) bool) string {
	title := strings.TrimSpace(s.Title)
	if title == "" {
		return ""
	}
	if !s.TitleManual && (title == standIn || title == agyAgent || isStartScript(title) || (s.Cwd != "" && title == filepath.Base(s.Cwd))) {
		return ""
	}
	return title
}

// SyncAsync claims and runs sequential Herdr agent.rename syncs for pane in a background goroutine.
func (t *AgyHerdrTitleTracker) SyncAsync(pane, id, conversation, title string, stillLive func(id, conv string) bool, rename func(context.Context, string) error) {
	norm, seq, claimed := t.Claim(pane, id, conversation, title)
	if !claimed {
		return
	}
	go func(curID, curConv, curTitle string, curSeq uint64) {
		for {
			succeeded := false
			if stillLive(curID, curConv) {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				succeeded = rename(ctx, curTitle) == nil
				cancel()
			}
			nextID, nextConv, nextTitle, nextSeq, more := t.Finish(pane, curSeq, succeeded)
			if !more {
				return
			}
			curID, curConv, curTitle, curSeq = nextID, nextConv, nextTitle, nextSeq
		}
	}(id, conversation, norm, seq)
}
