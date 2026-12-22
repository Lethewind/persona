package history

import (
	"context"
	"sort"
	"sync"
)

// fakeKB is an in-memory KBReader for history discovery unit tests. It records meta/day call order and
// can inject not-found or arbitrary errors. All fields are guarded by mu so the concurrent
// queue/discovery tests can race it safely.
type fakeKB struct {
	mu       sync.Mutex
	listErr  error
	chats    []KBChat
	metas    map[string]KBMeta
	days     map[string]map[string]KBDay // chat -> day -> page
	getErr   map[string]error
	dayErr   map[string]error
	gets     int
	getCalls []string
	dayCalls []string
}

func newFakeKB() *fakeKB {
	return &fakeKB{
		metas:  map[string]KBMeta{},
		days:   map[string]map[string]KBDay{},
		getErr: map[string]error{},
		dayErr: map[string]error{},
	}
}

func (f *fakeKB) ListChats(_ context.Context) ([]KBChat, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]KBChat, len(f.chats))
	copy(out, f.chats)
	return out, nil
}

func (f *fakeKB) GetChatMeta(_ context.Context, chatID string) (KBMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	f.getCalls = append(f.getCalls, chatID)
	if err, ok := f.getErr[chatID]; ok {
		return KBMeta{}, err
	}
	m, ok := f.metas[chatID]
	if !ok {
		return KBMeta{}, ErrKBChatNotFound
	}
	return m, nil
}

func (f *fakeKB) getCallsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.getCalls))
	copy(out, f.getCalls)
	return out
}

func (f *fakeKB) ReadDay(_ context.Context, chatID, day string) (KBDay, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dayCalls = append(f.dayCalls, chatID+"/"+day)
	if err, ok := f.dayErr[chatID+"/"+day]; ok {
		return KBDay{}, err
	}
	byDay, ok := f.days[chatID]
	if !ok {
		return KBDay{}, ErrDayNotFound
	}
	page, ok := byDay[day]
	if !ok {
		return KBDay{}, ErrDayNotFound
	}
	return page, nil
}

func (f *fakeKB) getCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets
}

func (f *fakeKB) dayCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.dayCalls)
}

func (f *fakeKB) dayCallsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.dayCalls))
	copy(out, f.dayCalls)
	return out
}

// setChain installs a day chain for one chat. days maps day -> canonical message texts in
// order; Prev links are wired to the immediately preceding chronological day.
func (f *fakeKB) setChain(chat string, days map[string][]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := make([]string, 0, len(days))
	for d := range days {
		all = append(all, d)
	}
	sort.Strings(all)
	if f.days[chat] == nil {
		f.days[chat] = map[string]KBDay{}
	}
	for i, d := range all {
		msgs := make([]KBMessage, 0, len(days[d]))
		for j, text := range days[d] {
			msgs = append(msgs, KBMessage{N: j + 1, Text: text})
		}
		page := KBDay{Day: d, Messages: msgs}
		if i > 0 {
			page.Prev = all[i-1]
		}
		f.days[chat][d] = page
	}
}

// addDay appends/replaces one day page after the chain was installed (used to simulate an
// appended message on a later scan).
func (f *fakeKB) addDay(chat, day string, texts []string, prev string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.days[chat] == nil {
		f.days[chat] = map[string]KBDay{}
	}
	msgs := make([]KBMessage, 0, len(texts))
	for j, text := range texts {
		msgs = append(msgs, KBMessage{N: j + 1, Text: text})
	}
	f.days[chat][day] = KBDay{Day: day, Prev: prev, Messages: msgs}
}
