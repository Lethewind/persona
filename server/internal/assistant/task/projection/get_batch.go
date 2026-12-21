package projection

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// TaskGetBatchMax caps task_get's ids (#36519); batchStateRunes bounds a row's prose.
const (
	TaskGetBatchMax = 20
	batchStateRunes = 240
)

// TaskGet answers task_get. With ids (1 to TaskGetBatchMax), get reads each task by its id as the single-id task_get
// does and the reply is {"tasks": [...]} with one compact row per id (taskGetRow) or {"id", "error"} for one it could
// not read; with id, get answers it unchanged (#36519).
func TaskGet(args json.RawMessage, get func(json.RawMessage) (string, error)) (string, error) {
	var top map[string]json.RawMessage
	if json.Unmarshal(args, &top) != nil {
		return get(args)
	}
	raw, ok := top["ids"]
	if !ok {
		return get(args)
	}
	for _, key := range []string{"id", "todo_id", "view"} {
		if _, both := top[key]; both {
			return "", fmt.Errorf("arguments: ids reads compact rows and takes no %s; send ids alone, or one id with view", key)
		}
	}
	if len(top) != 1 {
		return "", fmt.Errorf("arguments: ids takes no other parameter")
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil || len(ids) == 0 || len(ids) > TaskGetBatchMax {
		return "", fmt.Errorf("arguments: ids takes 1 to %d task ids", TaskGetBatchMax)
	}
	rows := make([]json.RawMessage, 0, len(ids))
	var seen []string
	for _, id := range ids {
		if id = strings.TrimSpace(id); id == "" || slices.Contains(seen, id) {
			continue
		}
		seen = append(seen, id)
		one, _ := json.Marshal(map[string]string{"id": id})
		out, err := get(one)
		if err != nil {
			row, _ := json.Marshal(map[string]string{"id": id, "error": err.Error()})
			rows = append(rows, row)
			continue
		}
		rows = append(rows, taskGetRow(id, []byte(out)))
	}
	reply, err := json.Marshal(map[string][]json.RawMessage{"tasks": rows})
	return string(reply), err
}

// taskGetRow is a task_get reply reduced to what a look over many tasks needs: id, title, phase and stage, its wait
// and supervisor, the delivery state, each criterion's text and state, and the review object when there is one.
func taskGetRow(id string, reply []byte) json.RawMessage {
	var full struct {
		Task struct {
			ID          string `json:"id"`
			Title       string `json:"title"`
			Phase       string `json:"phase"`
			Stage       string `json:"stage"`
			Wait        any    `json:"wait"`
			AskPending  bool   `json:"ask_pending"`
			DoneAt      string `json:"done_at"`
			Supervision *struct {
				Supervisor string `json:"supervisor"`
				State      string `json:"state"`
			} `json:"supervision"`
			Delivery *struct {
				State string `json:"state"`
				Gate  string `json:"gate"`
			} `json:"delivery"`
		} `json:"task"`
		Criteria []struct {
			Criterion string `json:"criterion"`
			State     string `json:"state"`
		} `json:"criteria"`
		Review json.RawMessage `json:"review"`
	}
	if json.Unmarshal(reply, &full) != nil {
		row, _ := json.Marshal(map[string]string{"id": id, "error": "unreadable task_get reply"})
		return row
	}
	t := full.Task
	row := map[string]any{"id": cmp.Or(t.ID, id), "title": t.Title, "phase": t.Phase}
	if t.Stage != "" {
		row["stage"] = t.Stage
	}
	if t.Wait != nil {
		row["wait"] = clipJSONTree(t.Wait, batchStateRunes)
	}
	if t.AskPending {
		row["ask_pending"] = true
	}
	if t.DoneAt != "" {
		row["done_at"] = t.DoneAt
	}
	if v := t.Supervision; v != nil {
		row["supervisor"] = v.Supervisor
		if v.State != "" {
			row["review_state"] = v.State
		}
	}
	if d := t.Delivery; d != nil && d.State != "" {
		row["delivery"] = strings.TrimSuffix(d.State+"/"+d.Gate, "/")
	}
	if len(full.Criteria) > 0 {
		criteria := make([]map[string]string, 0, len(full.Criteria))
		for _, c := range full.Criteria {
			criteria = append(criteria, map[string]string{"criterion": clipSummaryText(c.Criterion, batchStateRunes), "state": c.State})
		}
		row["criteria"] = criteria
	}
	if len(full.Review) > 0 {
		row["review"] = full.Review
	}
	out, _ := json.Marshal(row)
	return out
}
