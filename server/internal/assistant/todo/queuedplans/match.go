// Package queuedplans matches durable plan-task JSON to to-do execution bindings without interpreting the queue.
//
//persona:layer library
package queuedplans

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// ReadKey names one projection-round queue snapshot. Bounded and full reads have different scan semantics, and the
// id digest prevents a later nested list from reusing a snapshot fetched for a different subset.
func ReadKey(bounded bool, ids []string) string {
	if !bounded {
		return "todo-queued-plans:full"
	}
	h := sha256.New()
	for _, id := range ids {
		_, _ = h.Write([]byte(id))
		_, _ = h.Write([]byte{0})
	}
	return "todo-queued-plans:bounded:" + hex.EncodeToString(h.Sum(nil))
}

// Unique resolves one queued task per to-do across distinct plans. raw exposes a plan row's task JSON and tasks
// decodes the same row into its task slice. A to-do matched by two distinct rows is ambiguous and maps to nil;
// repeated tasks within one row keep the first index from FirstByTodo.
func Unique[R any, T any](rows []R, ids []string, raw func(R) json.RawMessage, tasks func(R) []T) map[string]*T {
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	out := make(map[string]*T)
	for _, row := range rows {
		decoded := tasks(row)
		for id, index := range FirstByTodo(raw(row), wanted) {
			if index < 0 || index >= len(decoded) {
				continue
			}
			if _, found := out[id]; found {
				out[id] = nil
			} else {
				out[id] = &decoded[index]
			}
		}
	}
	return out
}

// FirstByTodo returns, for each requested to-do in ids, the first task index in raw that binds that to-do and holds
// a serialized queue object. Later matching tasks in the same plan do not make the plan ambiguous: the per-to-do
// store query counts plans, not repeated task entries. Malformed or non-array JSON matches nothing so the caller
// preserves the old no-plan display instead of failing a whole projection.
func FirstByTodo(raw json.RawMessage, ids map[string]bool) map[string]int {
	if len(raw) == 0 || len(ids) == 0 {
		return nil
	}
	var tasks []struct {
		TodoID string          `json:"todo_id"`
		Queue  json.RawMessage `json:"queue"`
	}
	if json.Unmarshal(raw, &tasks) != nil {
		return nil
	}
	out := make(map[string]int)
	for i, task := range tasks {
		if task.TodoID == "" || !ids[task.TodoID] || len(task.Queue) == 0 {
			continue
		}
		queue := bytes.TrimSpace(task.Queue)
		if len(queue) == 0 || queue[0] != '{' {
			continue
		}
		if _, found := out[task.TodoID]; !found {
			out[task.TodoID] = i
		}
	}
	return out
}
