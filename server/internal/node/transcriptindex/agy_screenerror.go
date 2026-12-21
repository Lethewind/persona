package transcriptindex

import (
	"container/list"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
)

// AgyScreenErrorEntry holds errors observed on an Antigravity pane screen for one conversation.
type AgyScreenErrorEntry struct {
	steps   []agytranscript.AgyStep
	version int
	input   int
	tries   int
	read    bool
}

type agyScreenLRUItem struct {
	key string
	val *AgyScreenErrorEntry
}

// AgyScreenErrorBook is a bounded thread-safe LRU of Antigravity screen errors by conversation cache key.
type AgyScreenErrorBook struct {
	mu    sync.Mutex
	cap   int
	order *list.List
	byKey map[string]*list.Element
}

func (b *AgyScreenErrorBook) initLocked(cap int) {
	if b.order == nil {
		b.cap = cap
		b.order = list.New()
		b.byKey = make(map[string]*list.Element, cap)
	}
}

func (b *AgyScreenErrorBook) peekLocked(key string) (*AgyScreenErrorEntry, bool) {
	if b.byKey == nil {
		return nil, false
	}
	el, ok := b.byKey[key]
	if !ok {
		return nil, false
	}
	return el.Value.(*agyScreenLRUItem).val, true
}

func (b *AgyScreenErrorBook) getOrCreateLocked(key string, cap int) *AgyScreenErrorEntry {
	b.initLocked(cap)
	if el, ok := b.byKey[key]; ok {
		b.order.MoveToFront(el)
		return el.Value.(*agyScreenLRUItem).val
	}
	if b.order.Len() >= b.cap {
		if tail := b.order.Back(); tail != nil {
			b.order.Remove(tail)
			delete(b.byKey, tail.Value.(*agyScreenLRUItem).key)
		}
	}
	e := &AgyScreenErrorEntry{}
	b.byKey[key] = b.order.PushFront(&agyScreenLRUItem{key: key, val: e})
	return e
}

// Due reports whether cacheKey has not yet been read for turn.InputSeq() and has no recorded error for it.
func (b *AgyScreenErrorBook) Due(cacheKey string, inputSeq, gap int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.peekLocked(cacheKey)
	if !ok {
		return true
	}
	if slices.ContainsFunc(e.steps, func(s agytranscript.AgyStep) bool { return s.Seq() > inputSeq && s.Seq()-inputSeq <= gap }) {
		return false
	}
	return e.input != inputSeq || !e.read
}

// Record updates the screen-read outcome for cacheKey and returns true when a new error step was added.
func (b *AgyScreenErrorBook) Record(cacheKey string, inputSeq int, readErr bool, found bool, step agytranscript.AgyStep, maxTries, maxKept, maxConvs int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.getOrCreateLocked(cacheKey, maxConvs)
	if e.input != inputSeq {
		e.input, e.tries, e.read = inputSeq, 0, false
	}
	if readErr {
		e.tries++
		e.read = e.tries >= maxTries
		return false
	}
	e.read = true
	if !found || slices.ContainsFunc(e.steps, func(s agytranscript.AgyStep) bool { return s.Seq() == step.Seq() }) {
		return false
	}
	e.steps = append(e.steps, step)
	slices.SortFunc(e.steps, func(a, c agytranscript.AgyStep) int { return a.Seq() - c.Seq() })
	if len(e.steps) > maxKept {
		e.steps = slices.Delete(e.steps, 0, len(e.steps)-maxKept)
	}
	e.version++
	return true
}

// Steps returns a copy of recorded screen errors and the monotonic version for cacheKey.
func (b *AgyScreenErrorBook) Steps(cacheKey string) ([]agytranscript.AgyStep, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.peekLocked(cacheKey)
	if !ok {
		return nil, 0
	}
	return slices.Clone(e.steps), e.version
}

// TurnWithScreenErrors merges recorded screen errors for cacheKey into turn.
func (b *AgyScreenErrorBook) TurnWithScreenErrors(cacheKey string, turn agytranscript.AgyTurnEvidence) (agytranscript.AgyTurnEvidence, int64) {
	errs, version := b.Steps(cacheKey)
	for _, e := range errs {
		turn = turn.WithScreenError(e)
	}
	return turn, int64(version)
}

// AgyScreenErrorStep constructs a deterministic ERROR_MESSAGE step from a screen-scraped error.
func AgyScreenErrorStep(conversation string, index int, message string, inputAt time.Time) agytranscript.AgyStep {
	var step agytranscript.AgyStep
	step.SetIndex(&index).SetType("ERROR_MESSAGE").SetStatus("DONE").SetError(message).SetSeq(index + 1)
	if !inputAt.IsZero() {
		step.SetCreatedAt(inputAt.UTC().Format(time.RFC3339Nano))
	}
	step.SetKey(strconv.Itoa(step.Seq()) + "@" + agytranscript.Digest(conversation+"\nscreen error\n"+strconv.Itoa(index)))
	step.SetRendered(step.RenderedHash())
	return step
}

// WithAgyScreenErrors merges screen-scraped error steps into transcript steps at unoccupied sequence indices.
func WithAgyScreenErrors(steps, errs []agytranscript.AgyStep) []agytranscript.AgyStep {
	for _, e := range errs {
		at, found := slices.BinarySearchFunc(steps, e.Seq(), func(s agytranscript.AgyStep, seq int) int { return s.Seq() - seq })
		if !found {
			steps = slices.Insert(steps, at, e)
		}
	}
	return steps
}

// OwnAgyUsageStrings detaches cached transcript summary strings from backing step buffers.
func OwnAgyUsageStrings(u *agytranscript.AgyTranscriptUsage) {
	u.SetFirst(strings.Clone(u.First()))
	u.SetSystemPrompt(strings.Clone(u.SystemPrompt()))
	turn := u.Turn()
	turn.SetLastText(strings.Clone(turn.LastText()))
	turn.SetActivity(strings.Clone(turn.Activity()))
	turn.SetActivityWords(strings.Clone(turn.ActivityWords()))
	turn.SetTurnError(strings.Clone(turn.TurnError()))
	u.SetTurn(turn)
}
