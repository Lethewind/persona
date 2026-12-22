package taskworkspace

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

// The module runs the progress conversation (docs/assistant/owner-utterances.md "Progress"): it declares and adds the
// away setting, the loop's job, the four tools and the Progress button's route, each in its manifest; the job hands the
// loop the setting's meaning; the tools pass the calling session on and decode the write; the route starts a run.
func TestTaskWorkspaceRunsTheProgressConversation(t *testing.T) {
	words := &testWords{}
	h := &testHost{mux: http.NewServeMux(), words: words}
	if err := (Module{}).Register(h); err != nil {
		t.Fatal(err)
	}
	info := (Module{}).Info()
	if !slices.Contains(info.Settings, progressAwayKey) || !slices.ContainsFunc(h.settings, func(s modapi.Setting) bool { return s.Key == progressAwayKey }) {
		t.Fatalf("settings: manifest %v, added %d", info.Settings, len(h.settings))
	}
	if !slices.Contains(info.BackgroundJobs, ownerWordsProgressJob) || !slices.Contains(info.HubRoutes, "POST "+modapi.TaskWorkspacePath+"/progress") {
		t.Fatalf("the manifest lacks the job or the route: %+v", info)
	}
	var names []string
	for _, tool := range h.tools {
		names = append(names, tool.Name)
		if !slices.Contains(info.MCPTools, tool.Name) {
			t.Errorf("tool %s is not in the manifest", tool.Name)
		}
	}
	if want := []string{"workspace_progress", "workspace_progress_read", "workspace_progress_write", "workspace_progress_done",
		"workspace_sorting_items", "workspace_sorting_apply", "workspace_sorting_done"}; !slices.Equal(names, want) {
		t.Fatalf("tools %v, want %v", names, want)
	}

	if err := h.jobs[ownerWordsProgressJob](t.Context()); err != nil || words.progress.away == nil {
		t.Fatalf("the job did not run the loop: %v", err)
	}
	for stored, want := range map[string]time.Duration{"": 2 * time.Hour, "0": 0, "3.5": 3*time.Hour + 30*time.Minute, `"x"`: 2 * time.Hour, "99": 2 * time.Hour} {
		if got := words.progress.away(json.RawMessage(stored)); got != want {
			t.Errorf("away for stored %q = %v, want %v", stored, got, want)
		}
	}

	call := func(name, args string) string {
		t.Helper()
		i := slices.Index(names, name)
		res, err := h.tools[i].Run(t.Context(), modapi.ToolCall{Machine: "mac-hub", Session: "progress-1", Args: modapi.ToolArgs(args)})
		if err != nil {
			t.Fatal(err)
		}
		return res.Text
	}
	if text := call("workspace_progress", `{}`); !strings.Contains(text, "started") || words.progress.starts != 1 {
		t.Errorf("workspace_progress: %q", text)
	}
	words.progress.running = true
	if text := call("workspace_progress", `{}`); !strings.Contains(text, "already reading 3 tasks (1 more wait)") {
		t.Errorf("workspace_progress while running: %q", text)
	}
	call("workspace_progress_read", `{"task":"todo_a"}`)
	call("workspace_progress_write", `{"task":"todo_a","read":"tok","responses":[{"utterance":"7","summary":"Fixed.","kind":"answered"}],
		"progress":{"summary":"Done.","state":"done_for_review"},"decisions":[{"question":"Merge?","options":["Yes","No"]}]}`)
	call("workspace_progress_done", `{"note":"Told the owner."}`)
	// a sort's tools pass the call (its conversation) and the steps on
	if text := call("workspace_sorting_items", `{}`); text != "items" {
		t.Errorf("workspace_sorting_items: %q", text)
	}
	call("workspace_sorting_apply", `{"items":[{"item":"i2","do":"create","title":"Dentist","with":["i3"],"question":"Create it?","why":"you said yes"}]}`)
	call("workspace_sorting_done", `{}`)
	if s := words.progress.sorted; len(s) != 1 || s[0].Item != "i2" || s[0].Do != modapi.OwnerWordsSortCreate || s[0].With[0] != "i3" ||
		s[0].Question != "Create it?" || words.progress.sortCalls != 3 {
		t.Errorf("what the sort's tools passed on: %+v, %d calls", s, words.progress.sortCalls)
	}
	p := words.progress
	if len(p.read) != 1 || p.read[0].Task != "todo_a" || len(p.finished) != 1 || p.finished[0] != "Told the owner." || len(p.callers) != 6 ||
		p.callers[0].Session != "progress-1" {
		t.Fatalf("what the tools passed on: %+v", p)
	}
	w := p.written[0]
	if w.Task != "todo_a" || w.Read != "tok" || len(w.Responses) != 1 || w.Responses[0].Utterance != "7" ||
		w.Responses[0].Kind != modapi.OwnerWordsResponseAnswered || w.Progress.State != modapi.OwnerWordsTaskDoneForReview ||
		len(w.Decisions) != 1 || len(w.Decisions[0].Options) != 2 {
		t.Fatalf("the write: %+v", w)
	}
	if _, err := h.tools[slices.Index(names, "workspace_progress_write")].Run(t.Context(), modapi.ToolCall{Args: modapi.ToolArgs(`{"task":"a","extra":1}`)}); err == nil {
		t.Error("a write with a field the tool does not take was passed on")
	}

	route := func(device string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, modapi.TaskWorkspacePath+"/progress", nil)
		req.Header.Set("X-Persona-Role", device)
		w := httptest.NewRecorder()
		h.mux.ServeHTTP(w, req)
		return w
	}
	words.progress.running = false
	if w := route("full"); w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"started":true`) {
		t.Errorf("Progress: %d %s", w.Code, w.Body)
	}
	if w := route("readonly"); w.Code != http.StatusForbidden {
		t.Errorf("Progress from a read-only device: %d", w.Code)
	}
}

// The away setting takes 0 (off) or half an hour to a day, and null for its default.
func TestProgressAwaySetting(t *testing.T) {
	s := progressAwaySetting(testPrompts{})
	for proposed, want := range map[string]string{"1.5": "1.5", "0": "0", "24": "24", "null": ""} {
		got, err := s.Check(json.RawMessage(proposed))
		if err != nil || string(got) != want {
			t.Errorf("check %s = %s, %v; want %q", proposed, got, err, want)
		}
	}
	for _, bad := range []string{"0.25", "25", "-1", `"2"`, "{}"} {
		if _, err := s.Check(json.RawMessage(bad)); err == nil {
			t.Errorf("check %s passed", bad)
		}
	}
	if got := string(s.Value(nil)); got != "2" {
		t.Errorf("value in force with nothing stored = %s", got)
	}
	// The approval card's line is the catalog's, in the card's language (the words: assistant/settings).
	if got := s.Describe(json.RawMessage("0"), "zh-Hans"); got != "zh-Hans:assistant-settings_tool.progress_away_off" {
		t.Errorf("describe 0 = %q", got)
	}
	if got := s.Describe(json.RawMessage("1.5"), "ja"); got != "ja:assistant-settings_tool.progress_away_on{hours=1.5}" {
		t.Errorf("describe 1.5 = %q", got)
	}
}

func TestProgressAwaySettingNullUsesDefault(t *testing.T) {
	s := progressAwaySetting(testPrompts{})
	for _, raw := range []string{"null", " null "} {
		msg := json.RawMessage(raw)
		if _, err := parseProgressAway(msg); err == nil {
			t.Errorf("parseProgressAway(%s) succeeded; want error", raw)
		}
		if got := progressAwayAfter(msg); got != 2*time.Hour {
			t.Errorf("progressAwayAfter(%s) = %v; want 2h", raw, got)
		}
		if got := string(s.Value(msg)); got != "2" {
			t.Errorf("Value(%s) = %q; want %q", raw, got, "2")
		}
		if got, want := s.Describe(msg, "en"), "en:assistant-settings_tool.progress_away_on{hours=2}"; got != want {
			t.Errorf("Describe(%s) = %q; want %q", raw, got, want)
		}
	}
}

// refuseTarget is a workspace's manager check that refuses every request, as one for another manager is.
type refuseTarget struct{}

func (refuseTarget) CheckTarget(w http.ResponseWriter, _ *http.Request) bool {
	http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
	return false
}

// The Progress route checks the manager a request names before anything else, as the workspace's other routes do: a
// refused request starts no run, and is refused even while the progress is unavailable, where it would otherwise be
// answered 503 (the assistant's TestTaskWorkspaceRouteScopes).
func TestProgressRouteChecksTheTargetFirst(t *testing.T) {
	words := &testWords{}
	for _, port := range []modapi.OwnerWordsProgressPort{words.OwnerWordsProgress(), nil} {
		w := httptest.NewRecorder()
		progressRoute(port, refuseTarget{}, t.Logf)(w, httptest.NewRequest(http.MethodPost, modapi.TaskWorkspacePath+"/progress", nil))
		if w.Code != http.StatusForbidden || words.progress.starts != 0 {
			t.Errorf("progress available %v: %d, %d runs started; want 403 and none", port != nil, w.Code, words.progress.starts)
		}
	}
}
