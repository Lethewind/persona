package node

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// Antigravity CLI (agy) buffers follow-up prompts typed while busy in TUI memory and draws them above the prompt as
// `<preview>... (alt+m to send immediately)` without writing USER_INPUT to transcript.jsonl until consumed (#14871).
// agyQueues tracks both full prompts sent through Persona while busy (until consumed in transcript.jsonl or idle) and
// previews read off busy agy panes so Session.Queued stays populated and deduplicated.

// agyQueuePollEvery is how often a busy agy pane's screen is read in the background for queued lines. Tests shorten it.
var agyQueuePollEvery = 2 * time.Second

type agyQueuedItem struct {
	mu    sync.Mutex // guards watch (and serializes watch.took() / watch.lost outside agyQueues.mu)
	text  string
	watch *agySendWatch
	at    time.Time
}

type agyPaneQueue struct {
	session      string
	conversation string
	tracked      []*agyQueuedItem
	screenQueued []string
	screenAt     time.Time
	screenGen    uint64
	reading      bool
	repoll       bool
}

func (p *agyPaneQueue) matchesConversation(conversation string) bool {
	if p == nil {
		return false
	}
	return conversation == "" || p.conversation == "" || p.conversation == conversation
}

type agyQueues struct {
	mu     sync.Mutex
	byPane map[string]*agyPaneQueue
}

func (q *agyQueues) paneQueueLocked(pane, id, conversation string) *agyPaneQueue {
	if q.byPane == nil {
		q.byPane = map[string]*agyPaneQueue{}
	}
	p := q.byPane[pane]
	if p == nil || !p.matchesConversation(conversation) {
		p = &agyPaneQueue{session: id, conversation: conversation}
		q.byPane[pane] = p
		return p
	}
	p.session = id
	if conversation != "" {
		p.conversation = conversation
	}
	return p
}

// agyPreviewMatchesText reports whether a TUI queue preview (possibly truncated with "..." or "…") represents fullText.
func agyPreviewMatchesText(preview, fullText string) bool {
	return agy.PreviewMatchesText(preview, fullText)
}

func agyScreenShowsQueued(lines []string, text string, beforeCount int) bool {
	return agy.ScreenShowsQueued(lines, text, beforeCount)
}

// recordAgyQueued records a prompt accepted into agy's TUI queue while busy.
func (n *Node) recordAgyQueued(id, pane, text string, watch *agySendWatch, screenLines []string) {
	if pane == "" {
		return
	}
	conv := n.agyConversation(id, pane)
	q := &n.agyQueues
	q.mu.Lock()
	p := q.paneQueueLocked(pane, id, conv)
	p.tracked = append(p.tracked, &agyQueuedItem{
		text:  text,
		watch: watch,
		at:    time.Now(),
	})
	if screenLines != nil {
		p.screenQueued = slices.Clone(screenLines)
		p.screenAt = time.Now()
		p.screenGen++
		p.repoll = false
	}
	q.mu.Unlock()
}

// agyQueuedFor returns the currently queued messages for a busy agy pane, pruning any tracked prompts already consumed
// in transcript.jsonl and polling the pane screen in the background without blocking sessionListIn.
func (n *Node) agyQueuedFor(id, pane string) []string {
	if pane == "" {
		return nil
	}
	conv := n.agyConversation(id, pane)
	q := &n.agyQueues
	q.mu.Lock()
	p := q.paneQueueLocked(pane, id, conv)
	trackedSnap := slices.Clone(p.tracked)
	q.mu.Unlock()

	// Check transcript consumption outside q.mu because watch.took reads the transcript file.
	var consumed []*agyQueuedItem
	for _, item := range trackedSnap {
		item.mu.Lock()
		if item.watch == nil {
			if w := n.watchAgySend(id, pane, item.text, item.at); w != nil {
				w.off, w.info, w.rest = 0, nil, nil
				w.requireTime = true
				item.watch = w
			}
		}
		done := item.watch != nil && (item.watch.lost || item.watch.took() || item.watch.lost)
		item.mu.Unlock()
		if done {
			consumed = append(consumed, item)
		}
	}

	q.mu.Lock()
	defer q.mu.Unlock()
	cur := q.byPane[pane]
	if cur != p {
		if cur != nil && cur.matchesConversation(conv) {
			return combineAgyQueued(cur.tracked, cur.screenQueued)
		}
		return nil
	}
	needPollNow := false
	if len(consumed) > 0 {
		consumedSet := make(map[*agyQueuedItem]bool, len(consumed))
		for _, item := range consumed {
			consumedSet[item] = true
		}
		kept := p.tracked[:0]
		var removed []*agyQueuedItem
		for _, item := range p.tracked {
			if consumedSet[item] {
				removed = append(removed, item)
			} else {
				kept = append(kept, item)
			}
		}
		clear(p.tracked[len(kept):])
		p.tracked = kept
		if len(removed) > 0 {
			// Drop matching stale screen previews immediately so a consumed prompt does not flash back before the next poll.
			if len(p.screenQueued) > 0 {
				for _, item := range removed {
					for i, preview := range p.screenQueued {
						if agyPreviewMatchesText(preview, item.text) {
							p.screenQueued = slices.Delete(p.screenQueued, i, i+1)
							break
						}
					}
				}
			}
			p.screenGen++
			needPollNow = true
		}
	}

	if needPollNow && p.reading {
		p.repoll = true
	}
	if !p.reading && (needPollNow || p.screenAt.IsZero() || time.Since(p.screenAt) >= agyQueuePollEvery) {
		p.reading = true
		p.repoll = false
		p.screenAt = time.Now()
		gen := p.screenGen
		go n.pollAgyPaneQueue(pane, p, gen)
	}
	return combineAgyQueued(p.tracked, p.screenQueued)
}

func combineAgyQueued(tracked []*agyQueuedItem, screenQueued []string) []string {
	texts := make([]string, len(tracked))
	for i, item := range tracked {
		texts[i] = item.text
	}
	return agy.CombineQueued(texts, screenQueued)
}

func (n *Node) pollAgyPaneQueue(pane string, p *agyPaneQueue, gen uint64) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	screen, err := n.readPane(ctx, pane, "visible", 80)
	cancel()

	var lines []string
	if err == nil {
		lines = nodekit.ParseAgyQueuedLines(screen)
	}

	q := &n.agyQueues
	q.mu.Lock()
	var changed, repoll bool
	var nextGen uint64
	if q.byPane[pane] == p {
		if err == nil && p.screenGen == gen {
			before := combineAgyQueued(p.tracked, p.screenQueued)
			p.screenQueued = lines
			after := combineAgyQueued(p.tracked, p.screenQueued)
			changed = !slices.Equal(before, after)
		}
		if p.repoll {
			p.repoll = false
			p.screenAt = time.Now()
			nextGen = p.screenGen
			repoll = true
		} else {
			p.reading = false
		}
	}
	q.mu.Unlock()

	if repoll {
		go n.pollAgyPaneQueue(pane, p, nextGen)
	}
	if changed {
		n.notifySessionsSoon()
	}
}

func (n *Node) hasAgyQueued(id, pane string) bool {
	conv := ""
	if id != "" && pane != "" {
		conv = n.agyConversation(id, pane)
	}
	q := &n.agyQueues
	q.mu.Lock()
	defer q.mu.Unlock()
	if pane != "" {
		if p := q.byPane[pane]; p != nil && (id == "" || p.session == "" || p.session == id) && p.matchesConversation(conv) && (len(p.tracked) > 0 || len(p.screenQueued) > 0) {
			return true
		}
	}
	if id != "" {
		for _, p := range q.byPane {
			if p.session == id && p.matchesConversation(conv) && (len(p.tracked) > 0 || len(p.screenQueued) > 0) {
				return true
			}
		}
	}
	return false
}

func (n *Node) clearAgyQueue(id, pane string) {
	q := &n.agyQueues
	q.mu.Lock()
	defer q.mu.Unlock()
	if pane != "" {
		delete(q.byPane, pane)
	}
	if id != "" {
		for k, p := range q.byPane {
			if p.session == id {
				delete(q.byPane, k)
			}
		}
	}
}

func (n *Node) forgetAgyQueues(live map[string]bool) {
	q := &n.agyQueues
	q.mu.Lock()
	defer q.mu.Unlock()
	for pane, p := range q.byPane {
		if !live[pane] && !p.reading {
			delete(q.byPane, pane)
		}
	}
}
