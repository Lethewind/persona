package codexhome

import (
	"container/list"
	"time"
)

// AssistantSource identifies the registry source a negative assistant-dir
// result belongs to. The node maps its private source record to this value.
type AssistantSource struct {
	home   string
	thread string
	path   string
}

// NewAssistantSource captures the source identity a negative result belongs to.
func NewAssistantSource(home, thread, path string) AssistantSource {
	return AssistantSource{home: home, thread: thread, path: path}
}

func (s AssistantSource) Home() string   { return s.home }
func (s AssistantSource) Thread() string { return s.thread }
func (s AssistantSource) Path() string   { return s.path }

// AssistantMiss is one negative offline-assistant directory verification.
// Fields stay private to keep the library's exported-record count at zero.
type AssistantMiss struct {
	source  AssistantSource
	manager *string
	until   time.Time
}

// NewAssistantMiss builds one negative verification.
func NewAssistantMiss(source AssistantSource, manager *string, until time.Time) AssistantMiss {
	return AssistantMiss{source: source, manager: manager, until: until}
}

func (m AssistantMiss) Source() AssistantSource { return m.source }
func (m AssistantMiss) Manager() *string        { return m.manager }
func (m AssistantMiss) Until() time.Time        { return m.until }

// AssistantMisses is the bounded LRU of recent negative verifications, keyed by
// public session id. The caller holds the codex registry lock, exactly as it
// did for the former generic LRU; the cache has no lock of its own.
type AssistantMisses struct {
	max   int
	items map[string]*list.Element
	order list.List
}

type assistantMissItem struct {
	id  string
	val AssistantMiss
}

// NewAssistantMisses starts the same 4096-entry negative cache.
func NewAssistantMisses() *AssistantMisses {
	return &AssistantMisses{max: 4096, items: map[string]*list.Element{}}
}

// Get returns id's cached miss and marks it recently used.
func (c *AssistantMisses) Get(id string) (AssistantMiss, bool) {
	el, ok := c.items[id]
	if !ok {
		return AssistantMiss{}, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*assistantMissItem).val, true
}

// peek returns id's cached miss without changing LRU order.
func (c *AssistantMisses) peek(id string) (AssistantMiss, bool) {
	el, ok := c.items[id]
	if !ok {
		return AssistantMiss{}, false
	}
	return el.Value.(*assistantMissItem).val, true
}

// Put remembers m and evicts the least recently used entry above the bound.
func (c *AssistantMisses) Put(id string, m AssistantMiss) {
	if c.items == nil {
		c.items = map[string]*list.Element{}
	}
	if c.max <= 0 {
		c.max = 4096
	}
	if el, ok := c.items[id]; ok {
		el.Value.(*assistantMissItem).val = m
		c.order.MoveToFront(el)
		return
	}
	el := c.order.PushFront(&assistantMissItem{id: id, val: m})
	c.items[id] = el
	for c.max > 0 && c.order.Len() > c.max {
		old := c.order.Back()
		if old == nil {
			break
		}
		item := old.Value.(*assistantMissItem)
		c.order.Remove(old)
		delete(c.items, item.id)
	}
}
