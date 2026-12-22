package schedule

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/channel"
)

// POST / PUT / GET /api/v1/assistant/tasks validate, preserve and clear optional delivery anchors.
func TestTaskDeliveryAPIValidationAndBackwardCompatibility(t *testing.T) {
	s, do := routesL4(t, newFakeHubL4().withMachine(), &platformtest.MemStore{})
	setTasks(s)
	for _, body := range []string{
		`{"title":"Daily","prompt":"Check","repeat":"daily","time":"09:00","enabled":true,"delivery":{"channel":"slack","chat_id":"oc_1","thread_id":"omt_1"}}`,
		`{"title":"Daily","prompt":"Check","repeat":"daily","time":"09:00","enabled":true,"delivery":{"channel":"feishu","chat_id":"","thread_id":"omt_1"}}`,
		`{"title":"Daily","prompt":"Check","repeat":"daily","time":"09:00","enabled":true,"delivery":{"channel":"feishu","chat_id":"oc_1","thread_id":"om bad"}}`,
		`{"title":"Daily","prompt":"Check","repeat":"daily","time":"09:00","enabled":true,"delivery":{"channel":"feishu","chat_id":"oc bad","thread_id":"omt_1"}}`,
	} {
		if w := do("POST", "/api/v1/assistant/tasks", body); w.Code != 400 {
			t.Fatalf("bad delivery %s: status %d body %s", body, w.Code, w.Body.String())
		}
	}
	w := do("POST", "/api/v1/assistant/tasks",
		`{"title":"Daily standup","prompt":"Summarize progress","repeat":"daily","time":"09:00","enabled":true,"delivery":{"channel":"feishu","chat_id":"oc_team","thread_id":"omt_standup"}}`)
	if w.Code != 200 {
		t.Fatalf("POST task: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Task Task `json:"task"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if d := created.Task.Delivery; d == nil || d.Channel != channel.Feishu || d.ChatID != "oc_team" || d.ThreadID != "omt_standup" {
		t.Fatalf("created delivery = %+v", d)
	}
	// Legacy PUT omitting delivery preserves the saved anchor.
	w = do("PUT", "/api/v1/assistant/tasks/"+created.Task.ID,
		`{"title":"Daily standup v2","prompt":"Summarize progress","repeat":"daily","time":"09:30","enabled":true}`)
	if w.Code != 200 {
		t.Fatalf("PUT legacy: %d %s", w.Code, w.Body.String())
	}
	var updated struct {
		Task Task `json:"task"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &updated)
	if d := updated.Task.Delivery; d == nil || d.ThreadID != "omt_standup" {
		t.Fatalf("legacy PUT dropped delivery: %+v", updated.Task.Delivery)
	}
	// Replacing a topic with a group must remove the old thread even on the wire.
	for _, raw := range []string{`{"channel":" FEISHU ","chat_id":" oc_team "}`, `{"channel":"feishu","chat_id":"oc_team","thread_id":""}`, `{"channel":"feishu","chat_id":"oc_team","thread_id":"  "}`} {
		w = do("PUT", "/api/v1/assistant/tasks/"+created.Task.ID,
			`{"title":"Daily standup","prompt":"Summarize progress","repeat":"daily","time":"09:30","enabled":true,"delivery":`+raw+`}`)
		updated.Task = Task{}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &updated) != nil {
			t.Fatalf("PUT group: %d %s", w.Code, w.Body.String())
		}
		if d := updated.Task.Delivery; !IsFeishuDelivery(d) || d.ChatID != "oc_team" || d.ThreadID != "" {
			t.Fatalf("group delivery = %+v", d)
		}
	}
	// PUT with delivery: null clears it.
	w = do("PUT", "/api/v1/assistant/tasks/"+created.Task.ID,
		`{"title":"Daily standup v2","prompt":"Summarize progress","repeat":"daily","time":"09:30","enabled":true,"delivery":null}`)
	if w.Code != 200 {
		t.Fatalf("PUT clear: %d %s", w.Code, w.Body.String())
	}
	updated.Task = Task{}
	_ = json.Unmarshal(w.Body.Bytes(), &updated)
	if updated.Task.Delivery != nil {
		t.Fatalf("PUT null did not clear delivery: %+v", updated.Task.Delivery)
	}
}
