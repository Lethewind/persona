package codexapptest

import (
	"encoding/json"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// Queue wires a fake app-server's queue protocol to an in-memory list. The list is
// mutated only through the scripted delete/add handlers so the test can observe the wire calls.
type Queue struct {
	mu      sync.Mutex
	entries []map[string]any
	deleted []string
	added   []map[string]any
	Steers  []map[string]any
	starts  []map[string]any

	// SteerFail/DeleteFail make the matching call fail without mutating the queue.
	SteerFail  string
	DeleteFail string
	ListFail   string
	// DeleteMutateFail removes the row but returns an error (lost reply).
	DeleteMutateFail bool
}

func NewQueue(texts ...string) *Queue {
	q := &Queue{}
	q.seed(texts...)
	return q
}

func (q *Queue) seed(texts ...string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.entries = nil
	for i, text := range texts {
		q.entries = append(q.entries, map[string]any{
			"id":                  queueID(i),
			"clientUserMessageId": "client-" + queueID(i),
			"input":               []map[string]any{{"type": "text", "text": text}},
		})
	}
}

// SeedInputs replaces the queue with entries carrying the exact raw input items.
func (q *Queue) SeedInputs(entries ...map[string]any) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.entries = append([]map[string]any(nil), entries...)
}

func queueID(i int) string { return "q" + string(rune('a'+i)) }

func QueueInputs(in []map[string]any) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

func (q *Queue) Handler(thread string) func(string, json.RawMessage) (any, *nodekit.CodexError, bool) {
	return func(method string, params json.RawMessage) (any, *nodekit.CodexError, bool) {
		q.mu.Lock()
		defer q.mu.Unlock()
		switch method {
		case "thread/queue/list":
			if q.ListFail != "" {
				return nil, &nodekit.CodexError{Code: -32000, Message: q.ListFail}, true
			}
			return map[string]any{"data": slices.Clone(q.entries)}, nil, true
		case "thread/queue/delete":
			var p struct {
				QueuedSubmissionID string `json:"queuedSubmissionId"`
			}
			_ = json.Unmarshal(params, &p)
			if q.DeleteFail != "" {
				return nil, &nodekit.CodexError{Code: -32000, Message: q.DeleteFail}, true
			}
			for i, e := range q.entries {
				if e["id"] == p.QueuedSubmissionID {
					q.entries = append(q.entries[:i], q.entries[i+1:]...)
					break
				}
			}
			if q.DeleteMutateFail {
				return nil, &nodekit.CodexError{Code: -32000, Message: "connection closed after delete"}, true
			}
			q.deleted = append(q.deleted, p.QueuedSubmissionID)
			return map[string]any{"deleted": true}, nil, true
		case "thread/queue/add":
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			q.added = append(q.added, p)
			id := "qnew" + string(rune('a'+len(q.added)))
			q.entries = append(q.entries, map[string]any{"id": id, "input": p["input"], "clientUserMessageId": p["clientUserMessageId"]})
			return map[string]any{"queuedSubmission": map[string]any{"id": id}}, nil, true
		case "turn/steer":
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			q.Steers = append(q.Steers, p)
			if q.SteerFail != "" {
				return nil, &nodekit.CodexError{Code: -32000, Message: q.SteerFail}, true
			}
			return map[string]any{"turnId": "turn-1"}, nil, true
		case "thread/queue/start":
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			q.starts = append(q.starts, p)
			return map[string]any{"turn": map[string]any{"id": "turn-2", "status": "inProgress"}}, nil, true
		case "thread/read":
			return map[string]any{"thread": map[string]any{
				"id":    thread,
				"turns": []map[string]any{{"id": "turn-old", "status": "interrupted"}},
			}}, nil, true
		}
		return nil, nil, false
	}
}

func (q *Queue) Snapshot() (entries []map[string]any, deleted []string, added, steers, starts []map[string]any) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.entries, q.deleted, q.added, q.Steers, q.starts
}

// RemoteQueue serves only the queue methods exercised on the remote fixture.
// All other calls continue through its normal app-server handler.
type RemoteQueue struct {
	Queue
	BeforeList, BeforeSteer func()
}

func (q *RemoteQueue) Answer(method string, params map[string]any) (any, bool) {
	switch method {
	case "thread/queue/list":
		if q.BeforeList != nil {
			q.BeforeList()
		}
	case "turn/steer":
		if q.BeforeSteer != nil {
			q.BeforeSteer()
		}
	case "thread/queue/delete":
	default:
		return nil, false
	}
	raw, _ := json.Marshal(params)
	out, _, ok := q.Handler("")(method, raw)
	return out, ok
}

func Revision(thread string, ids ...string) string {
	var entries []codexqueue.Entry
	for _, id := range ids {
		entries = append(entries, codexqueue.NewTextEntry(id, "visible"))
	}
	return codexqueue.Revision(thread, entries)
}
