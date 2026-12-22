package rewind

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// fakeNode records what the handler asked the node, and answers like the hub's callNode would.
type fakeNode struct {
	calls       []string
	params      []map[string]any
	points      []checkpointEntry
	listErr     error // checkpoint.list's failure; onErr may answer it, otherwise a 502 as callNode writes
	convAnswer  map[string]any
	convCode    string
	restoreCode string
	restore     map[string]any
}

func (f *fakeNode) FullDevice(context.Context) bool { return true }

func (f *fakeNode) PaneAddress(id string) bool { return strings.HasPrefix(id, "pane:") }

func (f *fakeNode) Decode(_ http.ResponseWriter, r *http.Request, dst any, _ int64) error {
	return json.NewDecoder(r.Body).Decode(dst)
}

func (f *fakeNode) WriteErr(w http.ResponseWriter, status int, err error) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error()})
}

func (f *fakeNode) WriteBodyErr(w http.ResponseWriter, err, _ error) {
	f.WriteErr(w, http.StatusBadRequest, err)
}

func (f *fakeNode) WriteErrCode(w http.ResponseWriter, status int, code string, err error) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "error": err.Error()})
}

func (f *fakeNode) WriteRawJSON(w http.ResponseWriter, out json.RawMessage) { _, _ = w.Write(out) }

func (f *fakeNode) WriteJSON(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }

func (f *fakeNode) CallNode(w http.ResponseWriter, _ *http.Request, method string, params any, _ time.Duration, _ string, onErr func(error) bool) (json.RawMessage, bool) {
	f.calls = append(f.calls, method)
	if m, ok := params.(map[string]any); ok {
		f.params = append(f.params, m)
	}
	fail := func(code string) (json.RawMessage, bool) {
		err := errors.New(code)
		if onErr != nil {
			onErr(err)
		} else {
			f.WriteErrCode(w, http.StatusConflict, code, err)
		}
		return nil, false
	}
	switch method {
	case assistantwire.DeviceCheckpointList:
		if f.listErr != nil {
			if onErr == nil || !onErr(f.listErr) {
				f.WriteErr(w, http.StatusBadGateway, f.listErr)
			}
			return nil, false
		}
		points := f.points
		if points == nil {
			points = []checkpointEntry{{Turn: 1}, {Turn: 2}, {Turn: 3}}
		}
		out, _ := json.Marshal(checkpointList{Checkpoints: points})
		return out, true
	case assistantwire.DeviceSessionRewind:
		if f.convCode != "" {
			return fail(f.convCode)
		}
		out, _ := json.Marshal(f.convAnswer)
		return out, true
	case assistantwire.DeviceCheckpointRestore:
		if f.restoreCode != "" {
			return fail(f.restoreCode)
		}
		if f.restore != nil {
			out, _ := json.Marshal(f.restore)
			return out, true
		}
		out, _ := json.Marshal(restoreResult{Turn: 2, Hash: "cafe", BackupRef: "refs/persona/checkpoints/s/pre-restore-1",
			BackupHash: "beef", Restored: 2, Removed: 1, Files: []string{"+a.txt", "+b.txt", "-c.txt"}})
		return out, true
	}
	return json.RawMessage(`{}`), true
}

func post(t *testing.T, f *fakeNode, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/api/v1/sessions/m1/s1/rewind", strings.NewReader(body))
	r.SetPathValue("sid", "s1")
	w := httptest.NewRecorder()
	Handler(f)(w, r)
	return w
}

func checkpointBody() string {
	return `{"prompt":"fix it","occurrence":1,"restore":"code_and_conversation","checkpoint_turn":2}`
}

// The checkpoint path proves the target exists, rewinds the conversation first, and restores files only after that
// succeeded. The answer carries the restored files and the safety ref.
func TestCheckpointIsAtomicAndConversationFirst(t *testing.T) {
	f := &fakeNode{convAnswer: map[string]any{"prompt": "fix it", "restore": "conversation", "branch_id": "br1"}}
	w := post(t, f, checkpointBody())
	if w.Code != http.StatusOK {
		t.Fatalf("checkpoint rewind: %d %s", w.Code, w.Body.String())
	}
	want := []string{assistantwire.DeviceCheckpointList, assistantwire.DeviceSessionRewind, assistantwire.DeviceCheckpointRestore}
	if strings.Join(f.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v (conversation before any restore)", f.calls, want)
	}
	if got := f.params[1]["restore"]; got != "conversation" {
		t.Fatalf("the conversation rewind was sent restore=%v", got)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["restore"] != "code_and_conversation" || got["conversation_rewound"] != true || got["code_restored"] != true ||
		got["backup_ref"] != "refs/persona/checkpoints/s/pre-restore-1" || got["checkpoint_turn"] != float64(2) ||
		got["branch_id"] != "br1" {
		t.Fatalf("answer = %v", got)
	}
	if files, _ := got["restored_files"].([]any); len(files) != 3 {
		t.Fatalf("restored_files = %v", got["restored_files"])
	}
}

// A missing checkpoint is refused before conversation or file changes, and so is any checkpoint of a session whose
// folder is outside Git (#35821): not a 502.
func TestCheckpointMissingTouchesNothing(t *testing.T) {
	for _, f := range []*fakeNode{
		{points: []checkpointEntry{{Turn: 1}}},
		{listErr: &rpc.Error{Code: proto.CodeNotGit, Message: "not a Git repository"}},
		{listErr: &rpc.Error{Code: proto.CodeNoFolder, Message: "folder is not there"}}, // #36558
	} {
		w := post(t, f, checkpointBody())
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"checkpoint_not_found"`) {
			t.Fatalf("missing checkpoint: %d %s", w.Code, w.Body.String())
		}
		if strings.Join(f.calls, ",") != assistantwire.DeviceCheckpointList {
			t.Fatalf("calls = %v, want only the existence check", f.calls)
		}
	}
}

// Git that cannot read the checkpoints stops the rewind before anything moves, and is not "no checkpoint": the
// refusal keeps its own code (#36558).
func TestCheckpointUnreadableTouchesNothing(t *testing.T) {
	f := &fakeNode{listErr: &rpc.Error{Code: proto.CodeCheckpointsUnreadable, Message: "could not read the checkpoints: for-each-ref failed"}}
	w := post(t, f, checkpointBody())
	if w.Code == http.StatusOK || strings.Contains(w.Body.String(), "checkpoint_not_found") {
		t.Fatalf("unreadable checkpoints: %d %s", w.Code, w.Body.String())
	}
	if strings.Join(f.calls, ",") != assistantwire.DeviceCheckpointList {
		t.Fatalf("calls = %v, want only the existence check", f.calls)
	}
}

// A failed conversation rewind stops there: no restore call, no file touched.
func TestCheckpointConversationFailureSkipsRestore(t *testing.T) {
	f := &fakeNode{convCode: "rewind_busy"}
	w := post(t, f, checkpointBody())
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"rewind_busy"`) {
		t.Fatalf("conversation refusal: %d %s", w.Code, w.Body.String())
	}
	want := assistantwire.DeviceCheckpointList + "," + assistantwire.DeviceSessionRewind
	if strings.Join(f.calls, ",") != want {
		t.Fatalf("calls = %v, want no restore", f.calls)
	}
}

// A restore failure after a successful conversation rewind says exactly that.
func TestCheckpointRestoreFailureReportsConversationRewound(t *testing.T) {
	f := &fakeNode{restoreCode: "checkpoint_restore_failed"}
	w := post(t, f, checkpointBody())
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"checkpoint_restore_failed"`) ||
		!strings.Contains(w.Body.String(), "conversation was rewound") {
		t.Fatalf("restore failure: %d %s", w.Code, w.Body.String())
	}
}

// checkpoint_turn goes only with a code-and-conversation restore, and only in range.
func TestCheckpointRequestValidation(t *testing.T) {
	for name, body := range map[string]string{
		"conversation only": `{"prompt":"x","occurrence":1,"restore":"conversation","checkpoint_turn":2}`,
		"negative":          `{"prompt":"x","occurrence":1,"restore":"code_and_conversation","checkpoint_turn":-1}`,
		"too large":         `{"prompt":"x","occurrence":1,"restore":"code_and_conversation","checkpoint_turn":100001}`,
	} {
		f := &fakeNode{}
		r := httptest.NewRequest("POST", "/rewind", strings.NewReader(body))
		w := httptest.NewRecorder()
		Handler(f)(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
		if len(f.calls) != 0 {
			t.Errorf("%s reached the node: %v", name, f.calls)
		}
	}
}
