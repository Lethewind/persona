package bus

import (
	"bytes"
	"cmp"
	"encoding/json"
	"sync"
)

const (
	defaultBroadcastQueueItems = 64
	defaultBroadcastQueueBytes = 8 << 20
)

// BroadcastItem is one dequeued manager broadcast or a collapsed overflow gap marker.
type BroadcastItem struct {
	typ       string
	data      []byte
	trace     string
	lineage   string
	gap       bool
	dropped   int64
	inboxInv  bool
	healthInv bool
}

// Type is the broadcast event type for a normal item, or empty for a gap marker.
func (i BroadcastItem) Type() string { return i.typ }

// Data is the canonical JSON payload for a normal item.
func (i BroadcastItem) Data() []byte { return i.data }

// Trace returns the optional W3C traceparent captured when this broadcast was admitted.
func (i BroadcastItem) Trace() string { return i.trace }

// Lineage returns the optional causal lineage_id captured when this broadcast was admitted.
func (i BroadcastItem) Lineage() string { return i.lineage }

// IsGap reports whether this item represents one or more dropped broadcasts.
func (i BroadcastItem) IsGap() bool { return i.gap }

// Dropped is the number of overflowed broadcasts collapsed into this gap marker.
func (i BroadcastItem) Dropped() int64 { return i.dropped }

// InboxInvalidated reports whether at least one dropped broadcast was an inbox invalidation.
func (i BroadcastItem) InboxInvalidated() bool { return i.inboxInv }

// HealthInvalidated reports whether at least one dropped broadcast was a health intake/items invalidation.
func (i BroadcastItem) HealthInvalidated() bool { return i.healthInv }

type broadcastNode struct {
	prev, next *broadcastNode
	typ        string
	key        string
	data       []byte
	trace      string
	lineage    string
	weight     int64

	gap       bool
	dropped   int64
	inboxInv  bool
	healthInv bool
}

// BroadcastQueue decouples manager broadcast delivery from the RPC read loop.
// Enqueue is strictly non-blocking and O(1), coalescing latest-wins by key and collapsing
// overflow drops into a single bounded gap sentinel so memory and goroutines stay bounded.
type BroadcastQueue struct {
	mu       sync.Mutex
	notify   chan struct{}
	closedCh chan struct{}
	closed   bool
	maxItems int
	maxBytes int64

	head, tail *broadcastNode
	gapNode    *broadcastNode
	count      int
	bytes      int64
	byKey      map[string]*broadcastNode

	coalesced int64
	dropped   int64
	gaps      int64
}

// NewBroadcastQueue constructs a bounded coalescing broadcast queue.
func NewBroadcastQueue(maxItems int, maxBytes int64) *BroadcastQueue {
	if maxItems <= 0 {
		maxItems = defaultBroadcastQueueItems
	}
	if maxBytes <= 0 {
		maxBytes = defaultBroadcastQueueBytes
	}
	return &BroadcastQueue{
		notify:   make(chan struct{}, 1),
		closedCh: make(chan struct{}),
		maxItems: maxItems,
		maxBytes: maxBytes,
		byKey:    make(map[string]*broadcastNode),
	}
}

// Enqueue admits one broadcast without blocking. When key is non-empty and already queued,
// the newer payload replaces it in place. Overflowing items are tail-dropped into a single
// collapsed gap sentinel preserving inbox and health side-effect flags.
func (q *BroadcastQueue) Enqueue(typ, key string, data []byte, weight int64) (coalesced, overflowed bool) {
	return q.EnqueueTraced(typ, key, data, weight, "", "")
}

// EnqueueTraced is Enqueue with optional W3C traceparent and causal lineage_id preserved for async span links.
func (q *BroadcastQueue) EnqueueTraced(typ, key string, data []byte, weight int64, trace, lineage string) (coalesced, overflowed bool) {
	if n := int64(len(data)); n > weight {
		weight = n
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false, false
	}
	if key != "" {
		if node := q.byKey[key]; node != nil {
			delta := weight - node.weight
			if q.count == 1 || q.bytes+delta <= q.maxBytes {
				node.typ = typ
				node.data = data
				node.trace = trace
				node.lineage = lineage
				node.weight = weight
				q.bytes += delta
				q.coalesced++
				q.signalLocked()
				return true, false
			}
			// Replacement exceeds the byte budget alongside other queued items: evict old node and record gap.
			delete(q.byKey, key)
			q.unlinkLocked(node)
			q.count--
			q.bytes -= node.weight
			q.recordGapLocked(node.typ)
			q.recordGapLocked(typ)
			q.signalLocked()
			return false, true
		}
	}
	if q.count < q.maxItems && (q.count == 0 || q.bytes+weight <= q.maxBytes) {
		node := &broadcastNode{
			typ:     typ,
			key:     key,
			data:    data,
			trace:   trace,
			lineage: lineage,
			weight:  weight,
		}
		q.appendLocked(node)
		if key != "" {
			q.byKey[key] = node
		}
		q.count++
		q.bytes += weight
		q.signalLocked()
		return false, false
	}
	q.recordGapLocked(typ)
	q.signalLocked()
	return false, true
}

// Next blocks until an item or gap marker is ready, or until the queue is closed and fully drained.
func (q *BroadcastQueue) Next() (BroadcastItem, bool) {
	for {
		q.mu.Lock()
		if q.head != nil {
			n := q.head
			q.unlinkLocked(n)
			if n.gap {
				if q.gapNode == n {
					q.gapNode = nil
				}
				q.gaps++
				item := BroadcastItem{
					gap:       true,
					dropped:   n.dropped,
					inboxInv:  n.inboxInv,
					healthInv: n.healthInv,
				}
				q.mu.Unlock()
				return item, true
			}
			if n.key != "" && q.byKey[n.key] == n {
				delete(q.byKey, n.key)
			}
			q.count--
			q.bytes -= n.weight
			item := BroadcastItem{
				typ:     n.typ,
				data:    n.data,
				trace:   n.trace,
				lineage: n.lineage,
			}
			q.mu.Unlock()
			return item, true
		}
		if q.closed {
			q.mu.Unlock()
			return BroadcastItem{}, false
		}
		q.mu.Unlock()
		select {
		case <-q.notify:
		case <-q.closedCh:
		}
	}
}

// Close stops accepting new broadcasts and wakes waiting consumers after queued items drain.
func (q *BroadcastQueue) Close() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		close(q.closedCh)
	}
	q.mu.Unlock()
}

// Stats reports current queue depth and cumulative counters.
func (q *BroadcastQueue) Stats() (queued int, queuedBytes, coalesced, dropped, gaps int64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.count, q.bytes, q.coalesced, q.dropped, q.gaps
}

func (q *BroadcastQueue) signalLocked() {
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

func (q *BroadcastQueue) recordGapLocked(typ string) {
	q.dropped++
	inbox := typ == "inbox"
	health := typ == "health_intake" || typ == "health_items"
	if q.gapNode != nil {
		// Fold any post-gap nodes back into q.gapNode rather than moving q.gapNode toward tail,
		// so distance from head shrinks strictly on every Next() and resync is never starved.
		for post := q.gapNode.next; post != nil; {
			next := post.next
			q.unlinkLocked(post)
			if post.key != "" && q.byKey[post.key] == post {
				delete(q.byKey, post.key)
			}
			q.count--
			q.bytes -= post.weight
			q.dropped++
			q.gapNode.dropped++
			q.gapNode.inboxInv = q.gapNode.inboxInv || post.typ == "inbox"
			q.gapNode.healthInv = q.gapNode.healthInv || post.typ == "health_intake" || post.typ == "health_items"
			post = next
		}
		q.gapNode.dropped++
		q.gapNode.inboxInv = q.gapNode.inboxInv || inbox
		q.gapNode.healthInv = q.gapNode.healthInv || health
		return
	}
	g := &broadcastNode{
		gap:       true,
		dropped:   1,
		inboxInv:  inbox,
		healthInv: health,
	}
	q.gapNode = g
	q.appendLocked(g)
}

func (q *BroadcastQueue) appendLocked(n *broadcastNode) {
	n.prev = q.tail
	n.next = nil
	if q.tail != nil {
		q.tail.next = n
	} else {
		q.head = n
	}
	q.tail = n
}

func (q *BroadcastQueue) unlinkLocked(n *broadcastNode) {
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		q.head = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		q.tail = n.prev
	}
	n.prev = nil
	n.next = nil
}

// BroadcastCoalesceKey returns the latest-wins coalescing key for a canonical manager broadcast,
// or "" when the event carries partial-patch, delta, append, or third-party extension semantics
// and must never be silently overwritten.
func BroadcastCoalesceKey(typ string, canonical []byte) string {
	switch typ {
	case "todos", "directions", "assistant_pages", "assistant_saved_prompts", "assistant_starred",
		"assistant_schedule", "assistant_notifications", "assistant_watches", "kb_selection",
		"health_intake", "health_strength", "health_items", "saved_agent_searches",
		"workspace_board", "workspace_board_settings", "assistant_labs_seen", "model_profile",
		"resources", "agents.prefs", "agents.triage", "mail_accounts",
		"text_lookup_changed", "code_intelligence_changed", "inbox":
		return typ
	case "assistant_settings", "assistant_tray", "conversation_topics", "timeline_highlights", "direction_offer",
		"assistant_view", "assistant_view_block", "assistant_view_action", "task_plan", "file_transfer",
		"held_start", "extension_operation", "extension_auth", "extension_ui", "plugin_ui",
		"subscription", "urgent_call", "launcher_health", "persona_session_filter":
	default:
		return ""
	}
	var p struct {
		Sidebar      json.RawMessage `json:"sidebar"`
		Conversation string          `json:"conversation"`
		ID           string          `json:"id"`
		Key          string          `json:"key"`
		Extension    string          `json:"extension"`
		Plugin       string          `json:"plugin"`
		Invalidate   bool            `json:"invalidate"`
		MachineID    string          `json:"machine_id"`
		View         struct {
			ID string `json:"id"`
		} `json:"view"`
		Action struct {
			Key string `json:"key"`
			ID  string `json:"id"`
		} `json:"action"`
		Plan struct {
			ID string `json:"id"`
		} `json:"plan"`
		Transfer struct {
			ID string `json:"id"`
		} `json:"transfer"`
		HeldStart struct {
			OpID string `json:"op_id"`
			ID   string `json:"id"`
		} `json:"held_start"`
		Operation struct {
			ID string `json:"id"`
		} `json:"operation"`
		Record struct {
			Machine  string `json:"machine"`
			Channel  string `json:"channel"`
			Launcher string `json:"launcher"`
		} `json:"record"`
	}
	if json.Unmarshal(canonical, &p) != nil {
		return ""
	}
	switch typ {
	case "assistant_settings":
		sb := bytes.TrimSpace(p.Sidebar)
		if len(sb) > 0 && !bytes.Equal(sb, []byte("null")) {
			return "assistant_settings:sidebar"
		}
		return "assistant_settings:general"
	case "assistant_tray", "conversation_topics", "timeline_highlights", "direction_offer":
		if p.Conversation != "" {
			return typ + "\x00" + p.Conversation
		}
	case "assistant_view":
		if id := cmp.Or(p.ID, p.View.ID); p.Conversation != "" && id != "" {
			return typ + "\x00" + p.Conversation + "\x00" + id
		}
	case "assistant_view_block":
		if p.Conversation != "" && p.Key != "" {
			return typ + "\x00" + p.Conversation + "\x00" + p.Key
		}
	case "assistant_view_action":
		if id := cmp.Or(p.Action.Key, p.Action.ID); p.Conversation != "" && id != "" {
			return typ + "\x00" + p.Conversation + "\x00" + id
		}
	case "task_plan":
		if p.Plan.ID != "" {
			return typ + "\x00" + p.Plan.ID
		}
	case "file_transfer":
		if p.Transfer.ID != "" {
			return typ + "\x00" + p.Transfer.ID
		}
	case "held_start":
		if id := cmp.Or(p.HeldStart.OpID, p.HeldStart.ID); id != "" {
			return typ + "\x00" + id
		}
	case "extension_operation":
		if p.Operation.ID != "" {
			return typ + "\x00" + p.Operation.ID
		}
	case "extension_auth":
		if p.Extension != "" {
			return typ + "\x00" + p.Extension
		}
	case "extension_ui", "plugin_ui":
		if ext := cmp.Or(p.Extension, p.Plugin); ext != "" {
			if p.Invalidate {
				return typ + "\x00" + ext + "\x00" + p.ID + "\x00invalidate"
			}
			if p.ID != "" {
				return typ + "\x00" + ext + "\x00" + p.ID + "\x00badge"
			}
		}
	case "subscription", "urgent_call":
		if p.ID != "" {
			return typ + "\x00" + p.ID
		}
	case "launcher_health":
		if target := cmp.Or(p.Record.Channel, p.Record.Launcher); p.Record.Machine != "" && target != "" {
			return typ + "\x00" + p.Record.Machine + "\x00" + target
		}
	case "persona_session_filter":
		return typ + "\x00" + p.MachineID
	}
	return ""
}
