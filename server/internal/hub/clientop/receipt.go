// Package clientop defines how the Hub identifies a client operation and
// interprets the result it can replay after a retry.
//
//persona:layer library
package clientop

import (
	"bytes"
	"container/list"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Conversation-group writes are manager-owned mutations. A receipt is claimed only after the hub has resolved the
// effective manager, so a retry using a different selector still replays the same manager's answer while a selector
// that resolves elsewhere cannot reuse the operation id.
const (
	Groups      = "conversation_groups"
	Group       = "conversation_group"
	GroupRename = "conversation_group_rename"
)

func GroupKind(pattern string) string {
	switch pattern {
	case assistantwire.RouteConversationGroups:
		return Groups
	case assistantwire.RouteConversationGroup:
		return Group
	case assistantwire.RouteConversationGroupRename:
		return GroupRename
	default:
		return ""
	}
}

func IsGroup(kind string) bool {
	switch kind {
	case Groups, Group, GroupRename:
		return true
	default:
		return false
	}
}

// Prepare keeps the forwarded body and the receipt digest in sync. A send
// retried under the same operation ID must carry the same client message ID.
func Prepare(kind, id string, raw []byte) ([]byte, any) {
	params := normalizedParams(raw)
	object, _ := params.(map[string]any)
	if kind == "message" && (object != nil || len(bytes.TrimSpace(raw)) == 0) {
		if object == nil {
			object = map[string]any{}
		}
		object["client_msg_id"] = id
		params = object
		raw, _ = json.Marshal(object)
	}
	if kind == "clarify" && object != nil && len(bytes.TrimSpace(raw)) != 0 {
		if clientMsgID, _ := object["client_msg_id"].(string); strings.TrimSpace(clientMsgID) == "" {
			// A retry after uncertain delivery must keep the manager's dedupe ID even though its receipt was forgotten.
			object["client_msg_id"] = "approval-question-" + id
			params = object
			raw, _ = json.Marshal(object)
		}
	}

	return raw, digestParams(kind, raw, params)
}

// digestParams excludes the answers a person entered on a card. The Hub and
// manager decode field names case insensitively, so use the same decoder.
// A single value covers malformed resolutions without hashing sensitive input.
func digestParams(kind string, raw []byte, params any) any {
	if kind != "resolve" {
		return params
	}
	var r proto.Resolution
	if json.Unmarshal(raw, &r) != nil {
		return "not a resolution"
	}
	for k := range r.Values {
		r.Values[k] = k
	}
	return r
}

func normalizedParams(raw []byte) any {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value, extra any
	if dec.Decode(&value) == nil && errors.Is(dec.Decode(&extra), io.EOF) {
		return value
	}
	// Invalid JSON still gets a stable digest, allowing a deterministic 400 to be replayed.
	return raw
}

// State distinguishes a manager refusal from a possibly delivered write.
func State(kind string, status int, body []byte) string {
	var reply struct {
		Delivered string `json:"delivered"`
	}
	_ = json.Unmarshal(body, &reply)
	if reply.Delivered == "unknown" || reply.Delivered == "yes" && status >= 400 {
		return "unknown"
	}
	if status >= 200 && status < 300 {
		return "done"
	}
	if status == http.StatusBadRequest || status == http.StatusConflict ||
		IsGroup(kind) && (status == http.StatusNotFound || status == http.StatusGone) {
		return "failed"
	}
	return "unknown"
}

// LateFinish gives the previous Hub slot time to finish work that the new slot
// has recovered as unknown. It covers requests draining after a slot switch.
const LateFinish = 30 * time.Second

// MayStillFinish reports whether the original executor can still save a result.
func MayStillFinish(receipt *db.ClientOp, now time.Time) bool {
	return receipt.State == "unknown" && len(receipt.Result) == 0 && receipt.RecoveredAt != nil &&
		now.Sub(*receipt.RecoveredAt) < LateFinish
}

const (
	// OutboxTTL bounds how long a handed-over item and its result are remembered.
	OutboxTTL = 2 * time.Hour
	// OutboxMax bounds the number of manager item IDs remembered by one hub.
	OutboxMax = 4096
)

type outboxEntry struct {
	key    string
	at     time.Time
	result assistantwire.NotifyResult
	known  bool
}

// OutboxSeen is a bounded, expiring set of handed-over item IDs and their settled notification results.
// Its zero value is empty.
type OutboxSeen struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   list.List
}

// First records key and reports whether it is new. An item already accepted stays deduplicated while its result settles.
func (s *OutboxSeen) First(key string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = now.Round(0)
	if s.entries == nil {
		s.entries = map[string]*list.Element{}
	}
	for front := s.order.Front(); front != nil; front = s.order.Front() {
		e := front.Value.(outboxEntry)
		if now.Sub(e.at.Round(0)) <= OutboxTTL {
			break
		}
		s.remove(front)
	}
	if el, ok := s.entries[key]; ok {
		e := el.Value.(outboxEntry)
		if now.Sub(e.at.Round(0)) <= OutboxTTL {
			return false
		}
		s.remove(el)
	}
	for s.order.Len() >= OutboxMax {
		if front := s.order.Front(); front != nil {
			s.remove(front)
		} else {
			break
		}
	}
	s.entries[key] = s.order.PushBack(outboxEntry{key: key, at: now})
	return true
}

// Settle attaches the final result to an accepted key. An evicted or forgotten key has no result to settle.
func (s *OutboxSeen) Settle(key string, result assistantwire.NotifyResult) {
	s.mu.Lock()
	if el, ok := s.entries[key]; ok {
		e := el.Value.(outboxEntry)
		e.result, e.known = cloneOutboxResult(result), true
		el.Value = e
	}
	s.mu.Unlock()
}

// Result returns the settled result for a duplicate. False means the original result is unavailable, never that it was allowed.
func (s *OutboxSeen) Result(key string, now time.Time) (assistantwire.NotifyResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.entries[key]
	if !ok {
		return assistantwire.NotifyResult{}, false
	}
	e := el.Value.(outboxEntry)
	if now.Round(0).Sub(e.at.Round(0)) > OutboxTTL {
		s.remove(el)
		return assistantwire.NotifyResult{}, false
	}
	return cloneOutboxResult(e.result), e.known
}

// Forget drops a key and any result after a failed delivery.
func (s *OutboxSeen) Forget(key string) {
	s.mu.Lock()
	if el, ok := s.entries[key]; ok {
		s.remove(el)
	}
	s.mu.Unlock()
}

// Len reports the number of remembered keys.
func (s *OutboxSeen) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

func (s *OutboxSeen) remove(el *list.Element) {
	e := el.Value.(outboxEntry)
	s.order.Remove(el)
	delete(s.entries, e.key)
}

func cloneOutboxResult(result assistantwire.NotifyResult) assistantwire.NotifyResult {
	if result.Devices != nil {
		devices := *result.Devices
		result.Devices = &devices
	}
	return result
}

// UnknownOutboxResult is a duplicate acknowledgment that does not pretend the original notification was released.
func UnknownOutboxResult() assistantwire.NotifyResult {
	return assistantwire.NotifyResult{OK: true, Unknown: true}
}
