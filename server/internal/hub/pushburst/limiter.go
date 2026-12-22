// Package pushburst bounds bursts of distinct ordinary alert pushes and repeated
// pushes for the same pending card, and tracks keyless notify_user cooldowns.
//
//persona:layer library
package pushburst

import (
	"container/heap"
	"strings"
	"sync"
	"time"
)

const (
	// ReasonBurstCap is the held reason when a burst of distinct ordinary pushes
	// or repeated pushes for the same unresolved card exceeds the window cap.
	ReasonBurstCap = "burst_cap"

	// DefaultWindow is the sliding window over which burst caps are enforced.
	DefaultWindow = 10 * time.Minute

	// DefaultPerSubject caps distinct ordinary pushes for one (manager, subject) in DefaultWindow.
	DefaultPerSubject = 3

	// DefaultPerManager caps distinct ordinary pushes across all subjects for one manager in DefaultWindow.
	DefaultPerManager = 8

	// DefaultPerCard caps distinct pushes for the same unresolved pending card in DefaultWindow.
	DefaultPerCard = 2

	// DefaultMaxEntries bounds live burst records in memory across all managers, subjects and cards.
	DefaultMaxEntries = 4096
)

// Classify reports whether an alert push is subject to the ordinary burst cap and/or the per-card cap.
// Hub system alerts, explicit P0 alerts, reply reminders, distinct decision pushes, and distinct P0 pending
// cards are never counted against the ordinary burst cap. A level-less notification whose level was promoted
// by policy (derivedLevel == true, such as an owner-subscribed notify_user promoted to P0 under default push
// grading) remains bounded as ordinary so runaway loops cannot flood the phone.
func Classify(system, derivedLevel bool, kind, effectiveLevel, cardID string) (capOrdinary, capCard bool) {
	if system {
		return false, false
	}
	isUrgent := effectiveLevel == "P0" && !derivedLevel
	if kind == "input" && strings.TrimSpace(cardID) != "" {
		return !isUrgent, true
	}
	if isUrgent {
		return false, false
	}
	return true, false
}

// Subject derives the burst-grouping subject key for an ordinary alert push.
// Precedence: explicit relatedKey > session pair (machine+session) > extension > notification kind.
func Subject(kind, relatedKey, machineID, sessionID, extension string) string {
	if key := strings.TrimSpace(relatedKey); key != "" {
		return "key:" + key
	}
	machineID, sessionID = strings.TrimSpace(machineID), strings.TrimSpace(sessionID)
	if machineID != "" || sessionID != "" {
		return "session:" + machineID + "\x00" + sessionID
	}
	if ext := strings.TrimSpace(extension); ext != "" {
		return "ext:" + ext
	}
	if k := strings.TrimSpace(kind); k != "" {
		return "kind:" + k
	}
	return "kind:alert"
}

// Reservation names one atomic burst-cap claim held while delivery selection runs.
// Call Settle(res, delivered) once delivery selection completes; undelivered attempts release only this token.
type Reservation struct {
	token uint64
}

type subjectKey struct {
	manager, subject string
}

type cardKey struct {
	manager, card string
}

type burstEntry struct {
	token       uint64
	at          time.Time
	manager     string
	subject     string
	card        string
	hasOrdinary bool
	hasCard     bool
	index       int
}

type burstQueue []*burstEntry

func (q burstQueue) Len() int { return len(q) }
func (q burstQueue) Less(i, j int) bool {
	if q[i].at.Equal(q[j].at) {
		return q[i].token < q[j].token
	}
	return q[i].at.Before(q[j].at)
}
func (q burstQueue) Swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	q[i].index, q[j].index = i, j
}
func (q *burstQueue) Push(v any) {
	e := v.(*burstEntry)
	e.index = len(*q)
	*q = append(*q, e)
}
func (q *burstQueue) Pop() any {
	old := *q
	last := len(old) - 1
	e := old[last]
	old[last] = nil
	e.index = -1
	*q = old[:last]
	return e
}

// Limiter enforces sliding-window burst caps on distinct ordinary pushes and repeated pushes for one pending card.
// Its zero value is ready to use with the default window and caps.
type Limiter struct {
	mu            sync.Mutex
	window        time.Duration
	perSubject    int
	perManager    int
	perCard       int
	maxEntries    int
	nextToken     uint64
	byToken       map[uint64]*burstEntry
	queue         burstQueue
	managerCounts map[string]int
	subjectCounts map[subjectKey]int
	cardCounts    map[cardKey]int
	byCard        map[string]map[uint64]*burstEntry
	screen        screenBook
}

// NewLimiter returns a Limiter with explicit bounds; non-positive parameters fall back to defaults.
func NewLimiter(window time.Duration, perSubject, perManager, perCard, maxEntries int) *Limiter {
	l := &Limiter{
		window:     window,
		perSubject: perSubject,
		perManager: perManager,
		perCard:    perCard,
		maxEntries: maxEntries,
	}
	l.initLocked()
	return l
}

func (l *Limiter) initLocked() {
	if l.window <= 0 {
		l.window = DefaultWindow
	}
	if l.perSubject <= 0 {
		l.perSubject = DefaultPerSubject
	}
	if l.perManager <= 0 {
		l.perManager = DefaultPerManager
	}
	if l.perCard <= 0 {
		l.perCard = DefaultPerCard
	}
	if l.maxEntries <= 0 {
		l.maxEntries = DefaultMaxEntries
	}
	if l.byToken == nil {
		l.byToken = map[uint64]*burstEntry{}
		l.managerCounts = map[string]int{}
		l.subjectCounts = map[subjectKey]int{}
		l.cardCounts = map[cardKey]int{}
		l.byCard = map[string]map[uint64]*burstEntry{}
	}
}

// Reserve atomically checks applicable burst caps at now and reserves a slot if allowed.
// When neither capOrdinary nor capCard is set, Reserve succeeds immediately without recording state.
func (l *Limiter) Reserve(now time.Time, manager, subject, cardID string, capOrdinary, capCard bool) (Reservation, bool) {
	if l == nil || (!capOrdinary && !capCard) {
		return Reservation{}, true
	}
	manager = strings.TrimSpace(manager)
	subject = strings.TrimSpace(subject)
	cardID = strings.TrimSpace(cardID)
	if !capOrdinary && cardID == "" {
		return Reservation{}, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.initLocked()
	l.pruneLocked(now)

	if capCard && cardID != "" {
		if l.cardCounts[cardKey{manager: manager, card: cardID}] >= l.perCard {
			return Reservation{}, false
		}
	}
	if capOrdinary {
		if subject != "" && l.subjectCounts[subjectKey{manager: manager, subject: subject}] >= l.perSubject {
			return Reservation{}, false
		}
		if l.managerCounts[manager] >= l.perManager {
			return Reservation{}, false
		}
	}
	for len(l.byToken) >= l.maxEntries && len(l.queue) > 0 {
		l.removeLocked(l.queue[0])
	}
	l.nextToken++
	if l.nextToken == 0 {
		l.nextToken++
	}
	e := &burstEntry{
		token:       l.nextToken,
		at:          now,
		manager:     manager,
		subject:     subject,
		card:        cardID,
		hasOrdinary: capOrdinary,
		hasCard:     capCard && cardID != "",
	}
	heap.Push(&l.queue, e)
	l.byToken[e.token] = e
	if e.hasOrdinary {
		l.managerCounts[e.manager]++
		if e.subject != "" {
			l.subjectCounts[subjectKey{manager: e.manager, subject: e.subject}]++
		}
	}
	if e.hasCard {
		l.cardCounts[cardKey{manager: e.manager, card: e.card}]++
		if l.byCard[e.card] == nil {
			l.byCard[e.card] = map[uint64]*burstEntry{}
		}
		l.byCard[e.card][e.token] = e
	}
	return Reservation{token: e.token}, true
}

// Settle keeps res in the burst window when delivered is true, or releases res otherwise.
func (l *Limiter) Settle(res Reservation, delivered bool) {
	if l == nil || delivered || res.token == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if e := l.byToken[res.token]; e != nil {
		l.removeLocked(e)
	}
}

// ClearCard releases per-card burst counts for cardID once that pending card is resolved or withdrawn.
func (l *Limiter) ClearCard(cardID string) {
	if l == nil {
		return
	}
	cardID = strings.TrimSpace(cardID)
	if cardID == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	entries := l.byCard[cardID]
	if len(entries) == 0 {
		return
	}
	list := make([]*burstEntry, 0, len(entries))
	for _, e := range entries {
		list = append(list, e)
	}
	for _, e := range list {
		if !e.hasOrdinary {
			l.removeLocked(e)
			continue
		}
		l.decCardLocked(e)
		e.hasCard = false
		e.card = ""
	}
}

func (l *Limiter) pruneLocked(now time.Time) {
	for len(l.queue) > 0 && now.Sub(l.queue[0].at) >= l.window {
		l.removeLocked(l.queue[0])
	}
}

func (l *Limiter) removeLocked(e *burstEntry) {
	if l.byToken[e.token] != e {
		return
	}
	delete(l.byToken, e.token)
	heap.Remove(&l.queue, e.index)
	if e.hasOrdinary {
		if n := l.managerCounts[e.manager] - 1; n <= 0 {
			delete(l.managerCounts, e.manager)
		} else {
			l.managerCounts[e.manager] = n
		}
		if e.subject != "" {
			sk := subjectKey{manager: e.manager, subject: e.subject}
			if n := l.subjectCounts[sk] - 1; n <= 0 {
				delete(l.subjectCounts, sk)
			} else {
				l.subjectCounts[sk] = n
			}
		}
	}
	if e.hasCard {
		l.decCardLocked(e)
	}
}

func (l *Limiter) decCardLocked(e *burstEntry) {
	if e.card == "" {
		return
	}
	ck := cardKey{manager: e.manager, card: e.card}
	if n := l.cardCounts[ck] - 1; n <= 0 {
		delete(l.cardCounts, ck)
	} else {
		l.cardCounts[ck] = n
	}
	if set := l.byCard[e.card]; set != nil {
		delete(set, e.token)
		if len(set) == 0 {
			delete(l.byCard, e.card)
		}
	}
}
