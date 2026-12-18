package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/workspaceboard"
)

type stubTodoWrites interface {
	CreateTodo(context.Context, db.TodoRow) error
	UpdateTodo(context.Context, string, *string, *string, *bool, time.Time) (*db.TodoRow, error)
	EditTodo(context.Context, string, db.TodoEdit, time.Time) (*db.TodoRow, error)
	SeeTodo(context.Context, string, *time.Time) (*db.TodoRow, error)
	AutoSeeTodo(context.Context, string, time.Time, *time.Time, time.Time) (*db.TodoRow, bool, error)
	RestoreTodo(context.Context, string, time.Time) (*db.TodoRow, error)
	SetTodoSomeday(context.Context, string, *time.Time) (*db.TodoRow, error)
	ClaimTodoReminder(context.Context, string, time.Time, time.Time) (bool, error)
	RetitleTodo(context.Context, string, string, string, time.Time) (*db.TodoRow, bool, error)
	FailTodo(context.Context, string, string, time.Time, ...*db.TodoRun) (*db.TodoRow, error)
	AutoDoneTodo(context.Context, string, string, time.Time, time.Time, func() error, ...*db.TodoRun) (*db.TodoRow, bool, error)
	RetryTodo(context.Context, string, time.Time, ...time.Time) (*db.TodoRow, *db.TodoRun, error)
	DeleteTodo(context.Context, string) error
	LinkTodoSpace(context.Context, string, string, string, time.Time, db.KeptLinks) (string, error)
	UnlinkTodoSpace(context.Context, string, string, string, db.KeptLinks) error
	RenameTodoSpace(context.Context, string, string, string, db.KeptLinks) (bool, error)
	LinkTodoAgentWithSource(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error)
	LinkTodoAgentOfDoneTask(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error)
	AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error)
	UnlinkTodoAgent(context.Context, string, string, string) error
	UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error
	ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
	InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error)
	CommitTodoAnswer(context.Context, string, []db.TodoDecisionRow, map[string]any, time.Time) (*db.TodoRow, []db.TodoDecisionRow, error)
	SetTodoDecisionSupersedes(context.Context, string, string, string, time.Time) (*db.TodoDecisionRow, error)
	ReportConcern(context.Context, db.TodoDecisionRow, string) (*db.TodoRow, bool, error)
	SetTodoThread(context.Context, string, db.TodoThread, time.Time) error
	ClearTodoThread(context.Context, string, time.Time) (bool, error)
	SetTodoExternalRun(context.Context, string, assistantwire.TodoExternalRun, time.Time) (*db.TodoRow, error)
	CompareAndSetTodoExternalRun(context.Context, string, db.TodoExternalRunReview, time.Time, *db.TodoExternalRunFollowUp) (*db.TodoRow, error)
	GetTodo(context.Context, string) (*db.TodoRow, error)
	ClearTodoExternalRun(context.Context, string, time.Time) (*db.TodoRow, error)
	SetTodoSource(context.Context, string, db.TodoSource) error
	StopTodoSourceReport(context.Context, string, time.Time) (bool, error)
	PlanTodoSourceReport(context.Context, string, string, time.Time, bool, *time.Time) (bool, error)
	ClaimTodoSourceReport(context.Context, string, time.Time, int) (int, string, bool, bool, error)
	ReleaseTodoSourceReport(context.Context, string) error
	ClearTodoSourcePlan(context.Context, string) (bool, error)
	PutTodoSupervision(context.Context, db.TodoSupervisionRow) error
	ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error)
	LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error
	SaveWorkspaceBoard(context.Context, int64, workspaceboard.State) (workspaceboard.State, error)
	ListWorkspaceSnapshots(context.Context) ([]db.WorkspaceSnapshotRow, error)
	SaveWorkspaceSnapshot(context.Context, string, json.RawMessage) error
}

type stubHub struct {
	hello      assistant.Hello
	deviceCall func(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error)
}

func (h *stubHub) Hello(context.Context) (assistant.Hello, error) { return h.hello, nil }
func (h *stubHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if h.deviceCall != nil {
		return h.deviceCall(ctx, p)
	}
	return nil, errors.New("device call not mocked")
}
func (h *stubHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (h *stubHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return nil, errors.New("app call not mocked")
}
func (h *stubHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (h *stubHub) Broadcast(context.Context, assistant.Broadcast) {}
func (h *stubHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (h *stubHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (h *stubHub) Tell(string, any) error                                   { return nil }

type integrationStore struct {
	*platformtest.MemStore
	stubTodoWrites

	todoRows   []db.TodoRow
	agentRows  []db.TodoAgentRow
	supRows    []db.TodoSupervisionRow
	listErr    error
	usageSpans []db.UsageSpan
	usageErr   error
	repoByTodo map[string][]repository.TaskRepository
	board      workspaceboard.State
	nsCards    []db.NorthStarCard
	workEvents []db.WorkEvent
}

func (s *integrationStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.todoRows, nil
}
func (s *integrationStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}
func (s *integrationStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return s.agentRows, nil
}
func (s *integrationStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	return s.supRows, nil
}
func (s *integrationStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return nil, nil
}
func (s *integrationStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return nil, nil
}
func (s *integrationStore) UsageSpans(_ context.Context, bounds []time.Time, by db.UsageBy) ([]db.UsageSpan, error) {
	if s.usageErr != nil {
		return nil, s.usageErr
	}
	if len(bounds) < 2 {
		return nil, nil
	}
	var out []db.UsageSpan
	for _, sp := range s.usageSpans {
		if by == db.UsageByMachine && sp.Machine != "" {
			out = append(out, sp)
		} else if by == db.UsageByAgent && sp.Agent != "" {
			out = append(out, sp)
		}
	}
	return out, nil
}
func (s *integrationStore) NorthStarCards(context.Context, time.Time, time.Time) ([]db.NorthStarCard, error) {
	return s.nsCards, nil
}
func (s *integrationStore) WorkEventsBetween(context.Context, time.Time, time.Time, []string) ([]db.WorkEvent, error) {
	return s.workEvents, nil
}
func (s *integrationStore) ListTodoRepositories(_ context.Context, ids []string) (map[string][]repository.TaskRepository, error) {
	out := map[string][]repository.TaskRepository{}
	for _, id := range ids {
		if rows, ok := s.repoByTodo[id]; ok {
			out[id] = rows
		}
	}
	return out, nil
}
func (s *integrationStore) WorkspaceBoard(context.Context) (workspaceboard.State, error) {
	return s.board, nil
}

func TestSelfCheckHTTPEfficiencyAndInstructionBloatIntegration(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	in24h := now.Add(-2 * time.Hour)
	in7d := now.Add(-72 * time.Hour)
	oldDone := now.Add(-10 * 24 * time.Hour)
	endedAt := now.Add(-48 * time.Hour)

	secretAssistant := "CONFIDENTIAL_ASSISTANT_SENTINEL_111"
	secretDirection := "CONFIDENTIAL_DIRECTION_SENTINEL_222"
	secretRepoFile := "CONFIDENTIAL_REPO_FILE_SENTINEL_333"

	assistantNotes := secretAssistant + strings.Repeat("x", int(selfcheck.AssistantNotesWarnBytes)-len(secretAssistant)+100)
	dirNotes := secretDirection + strings.Repeat("y", int(selfcheck.DirectionNotesCriticalBytes)-len(secretDirection)+100)
	agentsContent := secretRepoFile + "\n" + strings.Repeat("rule line\n", 2600) // ~26 KiB -> warn

	marshalAR := func(v map[string]any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	st := &integrationStore{
		MemStore: &platformtest.MemStore{},
		todoRows: []db.TodoRow{
			// 1. Completed in 24h with 2 PR URLs in notes -> 1 PR deliverable (deduped).
			{
				ID: "todo-24h-pr", Title: "Ship parser",
				Notes:     "Merged https://github.com/org/app/pull/101 and https://github.com/org/app/pull/102",
				DoneAt:    &in24h,
				CreatedAt: in24h.Add(-time.Hour), UpdatedAt: in24h,
			},
			// 2. Completed in 24h without PR URL.
			{
				ID: "todo-24h-plain", Title: "Update docs",
				Notes:     "Updated handbook",
				DoneAt:    &in24h,
				CreatedAt: in24h.Add(-time.Hour), UpdatedAt: in24h,
			},
			// 3. Completed in 7d (3d ago) with stored repository delivery PR link.
			{
				ID: "todo-7d-repo-pr", Title: "Fix cache",
				DoneAt:    &in7d,
				CreatedAt: in7d.Add(-time.Hour), UpdatedAt: in7d,
			},
			// 4. Completed in 24h in /tmp probeDir -> MUST be excluded!
			{
				ID: "todo-probe", Title: "Probe check",
				Notes:     "https://github.com/org/app/pull/999",
				DoneAt:    &in24h,
				CreatedAt: in24h.Add(-time.Hour), UpdatedAt: in24h,
			},
			// 5. Cancelled todo in 24h -> MUST NOT count as completed!
			{
				ID: "todo-cancelled", Title: "Dropped idea",
				DoneAt: &in24h, DoneBy: db.DoneByCancelled,
				CreatedAt: in24h.Add(-time.Hour), UpdatedAt: in24h,
			},
			// 6. Completed > 7d ago -> MUST be excluded!
			{
				ID: "todo-old", Title: "Old work",
				Notes:     "https://github.com/org/app/pull/5",
				DoneAt:    &oldDone,
				CreatedAt: oldDone.Add(-time.Hour), UpdatedAt: oldDone,
			},
			// 7. Open todo with terminal failed auto-review (StartedAt fallback, no EndedAt).
			{
				ID: "todo-open-review", Title: "Investigate timeout",
				CreatedAt: in24h.Add(-time.Hour), UpdatedAt: in24h,
			},
		},
		agentRows: []db.TodoAgentRow{
			{TodoID: "todo-24h-pr", MachineID: "m1", SessionID: "s1", Cwd: "/work/app", LinkedAt: in24h.Add(-time.Hour)},
			{TodoID: "todo-probe", MachineID: "m1", SessionID: "s-probe", Cwd: "/tmp/probe-run", LinkedAt: in24h.Add(-time.Hour)},
		},
		supRows: []db.TodoSupervisionRow{
			{
				TodoID:     "todo-24h-pr",
				AutoReview: marshalAR(map[string]any{"id": "rv_1", "state": "clean", "started_at": in24h.Add(-30 * time.Minute), "ended_at": in24h}),
			},
			{
				TodoID:     "todo-7d-repo-pr",
				AutoReview: marshalAR(map[string]any{"id": "rv_2", "state": "blocking", "blocking": 2, "started_at": in7d.Add(-30 * time.Minute), "ended_at": in7d}),
			},
			{
				TodoID:     "todo-open-review",
				AutoReview: marshalAR(map[string]any{"id": "rv_3", "state": "failed", "outcome": "timed_out", "started_at": in24h}),
			},
			{
				TodoID:     "todo-probe",
				AutoReview: marshalAR(map[string]any{"id": "rv_probe", "state": "clean", "cwd": "/tmp/probe-run", "started_at": in24h, "ended_at": in24h}),
			},
		},
		repoByTodo: map[string][]repository.TaskRepository{
			"todo-7d-repo-pr": {
				{
					RepoID: "repo_1",
					Links: []repository.TaskLink{
						{Kind: "pull_request", Number: "88", CanonicalURL: "https://gitlab.example.com/org/cache/-/merge_requests/88", Role: repositorywire.LinkRoleDelivery},
					},
				},
			},
		},
		usageSpans: []db.UsageSpan{
			{Span: 0, Machine: "m1", Input: 200_000, Output: 100_000, Requests: 30},
			{Span: 0, Agent: "claude", Input: 200_000, Output: 100_000, Requests: 30},
		},
		board: workspaceboard.State{
			Cards: []workspaceboard.Card{
				{ID: "c1", MachineID: "m1", Cwd: "/Users/owner/private-dir/service-a"},
				{ID: "c2", MachineID: "m1", Cwd: "/Users/owner/private-dir/huge-repo"},
				{ID: "c3", MachineID: "m-offline", Cwd: "/Users/owner/private-dir/offline-repo"},
				{ID: "c4", MachineID: "m1", Cwd: "/Users/owner/private-dir/archived-repo", Archived: true},
			},
		},
	}

	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "m1",
		"main":       "conv-main",
		"leaders":    []string{"conv-dir-active", "conv-dir-ended"},
		"notes":      assistantNotes,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, settings.DirectionsKey, map[string]any{
		"conv-dir-active": map[string]any{
			"machine_id": "m1",
			"name":       "Core Platform",
			"notes":      dirNotes,
			"at":         in7d,
		},
		"conv-dir-ended": map[string]any{
			"machine_id": "m1",
			"name":       "Ended Line",
			"notes":      strings.Repeat("z", int(selfcheck.DirectionNotesCriticalBytes)+500),
			"at":         oldDone,
			"ended_at":   endedAt,
		},
	}); err != nil {
		t.Fatal(err)
	}

	var hugeReadCalls atomic.Int32
	hub := &stubHub{
		hello: assistant.Hello{
			Owner:     "owner",
			Locale:    "en",
			Assistant: assistantwire.Placement{MachineID: "m1"},
		},
		deviceCall: func(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
			if p.Device == "m-offline" {
				return nil, errors.New("node offline")
			}
			switch p.Method {
			case "fs.stat":
				var req struct {
					Paths []string `json:"paths"`
				}
				_ = json.Unmarshal(p.Params, &req)
				type statEntry struct {
					Path             string `json:"path"`
					Kind             string `json:"kind"`
					Size             int64  `json:"size,omitempty"`
					MissingConfirmed bool   `json:"missing_confirmed,omitempty"`
				}
				var stats []statEntry
				for _, path := range req.Paths {
					switch path {
					case "/Users/owner/private-dir/service-a/AGENTS.md":
						stats = append(stats, statEntry{Path: path, Kind: "file", Size: int64(len(agentsContent))})
					case "/Users/owner/private-dir/huge-repo/CLAUDE.md":
						stats = append(stats, statEntry{Path: path, Kind: "file", Size: selfcheck.BloatMaxReadBytes + 1024})
					default:
						stats = append(stats, statEntry{Path: path, Kind: "missing", MissingConfirmed: true})
					}
				}
				return json.Marshal(map[string]any{"stats": stats})
			case "file.read":
				var req struct {
					Path string `json:"path"`
				}
				_ = json.Unmarshal(p.Params, &req)
				if strings.Contains(req.Path, "huge-repo") {
					hugeReadCalls.Add(1)
					return nil, errors.New("must not read oversized file")
				}
				if req.Path == "/Users/owner/private-dir/service-a/AGENTS.md" {
					return json.Marshal(map[string]any{
						"size": int64(len(agentsContent)),
						"text": agentsContent,
					})
				}
				return nil, errors.New("unexpected file.read")
			default:
				return json.Marshal(map[string]any{"ok": true})
			}
		},
	}

	svc := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return st },
		Logf:  func(string, ...any) {},
	})

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check?hours=24&lang="+string(lang), nil))
		if w.Code != http.StatusOK {
			t.Fatalf("[%s] status = %d: %s", lang, w.Code, w.Body.String())
		}
		var rep assistantwire.SelfCheckReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatalf("[%s] decode: %v", lang, err)
		}

		// Quiet semantics preserved: zero manual interventions / card bugs / failing purposes / stalled tasks -> Actionable() == false!
		if rep.Actionable() {
			t.Fatalf("[%s] healthy report with efficiency+bloat MUST NOT be Actionable: %+v", lang, rep.Recommendations)
		}

		// Efficiency assertions.
		if rep.Throughput == nil || rep.Throughput.Efficiency == nil {
			t.Fatalf("[%s] expected non-nil Throughput.Efficiency, got %+v", lang, rep.Throughput)
		}
		eff := rep.Throughput.Efficiency
		if eff.Unknown || eff.TodosCompleted24h != 2 || eff.TodosCompleted7d != 3 ||
			eff.PRDeliverables24h != 1 || eff.PRDeliverables7d != 2 ||
			eff.UniquePRDeliverables24h != 2 || eff.UniquePRDeliverables7d != 3 ||
			eff.AutoReviewClean7d != 1 || eff.AutoReviewBlocking7d != 1 || eff.AutoReviewFailed7d != 1 ||
			math.Abs(eff.AutoReviewCleanRate7d-0.5) > 1e-9 ||
			eff.AutoReviewEffectivePassRate7d == nil || math.Abs(*eff.AutoReviewEffectivePassRate7d-1.0/3.0) > 1e-9 ||
			eff.AutoReviewCoverage7d == nil || math.Abs(*eff.AutoReviewCoverage7d-1.0) > 1e-9 ||
			eff.TokensPerCompletedTodo7d != 100_000 {
			t.Fatalf("[%s] unexpected efficiency = %+v", lang, eff)
		}

		// Instruction bloat assertions.
		bloat := rep.InstructionBloat
		if bloat == nil || bloat.Unknown {
			t.Fatalf("[%s] expected known InstructionBloat, got %+v", lang, bloat)
		}
		if bloat.CriticalCount != 2 || bloat.WarnCount != 2 ||
			bloat.RepoFilesChecked != 2 || bloat.RepoFilesSkipped != 1 {
			t.Fatalf("[%s] unexpected bloat summary: %+v", lang, bloat)
		}
		if hugeReadCalls.Load() != 0 {
			t.Fatalf("oversized >512 KiB file triggered %d file.read RPCs, want 0", hugeReadCalls.Load())
		}

		// Verify ended direction is excluded and archived repo is excluded.
		for _, it := range bloat.Items {
			if strings.Contains(it.Target, "Ended Line") || strings.Contains(it.Target, "archived-repo") {
				t.Fatalf("[%s] ended direction or archived repo leaked into bloat items: %+v", lang, it)
			}
		}

		// Recommendations: healthy_day preserved AND instruction_bloat appended.
		var hasHealthy, hasBloat bool
		for _, rec := range rep.Recommendations {
			if rec.Code == assistantwire.SelfCheckRecHealthyDay {
				hasHealthy = true
			}
			if rec.Code == assistantwire.SelfCheckRecInstructionBloat {
				hasBloat = true
			}
		}
		if !hasHealthy || !hasBloat {
			t.Fatalf("[%s] expected both healthy_day and instruction_bloat recommendations, got %+v", lang, rep.Recommendations)
		}

		// Zero content leakage, zero full host path leakage, zero unexpanded placeholders.
		body := w.Body.String()
		for _, forbidden := range []string{secretAssistant, secretDirection, secretRepoFile, "/Users/", "private-dir"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("[%s] HTTP body leaked %q:\n%s", lang, forbidden, body)
			}
		}
		joined := strings.Join(rep.Lines, "\n")
		if strings.Contains(joined, "assistant-self_check.") || strings.Contains(joined, "{") || strings.Contains(joined, "}") {
			t.Fatalf("[%s] invalid localized lines:\n%s", lang, joined)
		}
		if !strings.Contains(joined, "100K") {
			t.Fatalf("[%s] expected efficiency summary line with 100K tokens/todo:\n%s", lang, joined)
		}
	}
}

func TestSelfCheckHTTPUniquePRDedupAndCrossTodoCoverageIntegration(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	in24h := now.Add(-2 * time.Hour)
	in7d := now.Add(-48 * time.Hour)
	marshalAR := func(v map[string]any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	st := &integrationStore{
		MemStore: &platformtest.MemStore{},
		todoRows: []db.TodoRow{
			// 3 completed todos referencing the SAME canonical GitLab MR via stored CanonicalURL, notes, and PRURL.
			{ID: "t-mr-stored", Title: "MR via stored link", DoneAt: &in24h, CreatedAt: in24h.Add(-time.Hour), UpdatedAt: in24h},
			{ID: "t-mr-notes", Title: "MR via notes", Notes: "Merged https://gitlab.example.com/Team/App/merge_requests/12/diffs", DoneAt: &in24h, CreatedAt: in24h.Add(-time.Hour), UpdatedAt: in24h},
			{ID: "t-mr-prurl", Title: "MR via DoneReason", DoneReason: "http://gitlab.example.com/team/app/-/merge_requests/12?w=1", DoneAt: &in7d, CreatedAt: in7d.Add(-time.Hour), UpdatedAt: in7d},
			// 1 completed todo with GitHub PR #42 and a failed review -> covered ONLY because open sibling reviewed #42 cleanly.
			{ID: "t-gh-42", Title: "Ship PR 42", Notes: "https://github.com/org/repo/pull/42", DoneAt: &in24h, CreatedAt: in24h.Add(-time.Hour), UpdatedAt: in24h},
			// Open sibling todo with stored delivery PR #42 link and clean review -> credits coverage for #42!
			{ID: "t-gh-42-open-review", Title: "Review PR 42", CreatedAt: in24h.Add(-time.Hour), UpdatedAt: in24h},
			// Completed todo with only a LinkRoleReference PR repeated in Notes -> MUST NOT count as a deliverable.
			{ID: "t-ref-only", Title: "Docs referencing PR 88", Notes: "See https://github.com/org/repo/pull/88", DoneAt: &in24h, CreatedAt: in24h.Add(-time.Hour), UpdatedAt: in24h},
			// Unlinked open todo with clean review casually mentioning MR 12 in Notes -> MUST NOT credit coverage for MR 12!
			{ID: "t-open-mention-mr12", Title: "Unrelated open task", Notes: "Mentions https://gitlab.example.com/team/app/-/merge_requests/12", CreatedAt: in24h.Add(-time.Hour), UpdatedAt: in24h},
		},
		supRows: []db.TodoSupervisionRow{
			{TodoID: "t-gh-42", AutoReview: marshalAR(map[string]any{"id": "rv_fail", "state": "failed", "outcome": "timed_out", "started_at": in24h, "ended_at": in24h})},
			{TodoID: "t-gh-42-open-review", AutoReview: marshalAR(map[string]any{"id": "rv_clean", "state": "clean", "started_at": in24h, "ended_at": in24h})},
			{TodoID: "t-open-mention-mr12", AutoReview: marshalAR(map[string]any{"id": "rv_clean2", "state": "clean", "started_at": in24h, "ended_at": in24h})},
		},
		repoByTodo: map[string][]repository.TaskRepository{
			"t-mr-stored": {{
				RepoID: "repo_gl",
				Links:  []repository.TaskLink{{Kind: "pull_request", Number: "12", CanonicalURL: "https://gitlab.example.com/team/app/-/merge_requests/12", Role: repositorywire.LinkRoleDelivery}},
			}},
			"t-gh-42-open-review": {{
				RepoID: "repo_gh",
				Links:  []repository.TaskLink{{Kind: "pull_request", Number: "42", CanonicalURL: "https://www.github.com/Org/Repo/pull/42/files", Role: repositorywire.LinkRoleDelivery}},
			}},
			"t-ref-only": {{
				RepoID: "repo_gh",
				Links:  []repository.TaskLink{{Kind: "pull_request", Number: "88", CanonicalURL: "https://github.com/org/repo/pull/88", Role: repositorywire.LinkRoleReference}},
			}},
		},
	}
	svc := assistant.New(assistant.Options{
		Hub:   &stubHub{hello: assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistantwire.Placement{MachineID: "m1"}}},
		Store: func() assistant.Store { return st },
		Logf:  func(string, ...any) {},
	})
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check?hours=24&lang=en", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var rep assistantwire.SelfCheckReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode: %v", err)
	}
	eff := rep.Throughput.Efficiency
	if eff == nil || eff.PRDeliverables7d != 4 || eff.UniquePRDeliverables7d != 2 || eff.UniquePRDeliverables24h != 2 {
		t.Fatalf("unexpected PR dedup efficiency: %+v", eff)
	}
	if eff.AutoReviewEffectivePassRate7d == nil || math.Abs(*eff.AutoReviewEffectivePassRate7d-2.0/3.0) > 1e-9 {
		t.Fatalf("effective pass rate = %v, want 2/3 (2 clean / 3 total)", eff.AutoReviewEffectivePassRate7d)
	}
	if eff.AutoReviewCoverage7d == nil || math.Abs(*eff.AutoReviewCoverage7d-0.5) > 1e-9 {
		t.Fatalf("coverage = %v, want 0.5 (PR 42 covered by open sibling, MR 12 uncovered)", eff.AutoReviewCoverage7d)
	}
}

func TestSelfCheckHTTPEfficiencyFailOpenOnTodoStoreError(t *testing.T) {
	st := &integrationStore{
		MemStore: &platformtest.MemStore{},
		listErr:  errors.New("todos table unavailable"),
		usageSpans: []db.UsageSpan{
			{Span: 0, Machine: "m1", Input: 1000, Requests: 5},
			{Span: 0, Agent: "claude", Input: 1000, Requests: 5},
		},
	}
	hub := &stubHub{
		hello: assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistantwire.Placement{MachineID: "m1"}},
	}
	svc := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return st },
		Logf:  func(string, ...any) {},
	})

	w := httptest.NewRecorder()
	svc.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	var rep assistantwire.SelfCheckReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if rep.Throughput == nil || rep.Throughput.Efficiency == nil || !rep.Throughput.Efficiency.Unknown {
		t.Fatalf("expected Throughput.Efficiency.Unknown=true on todo store failure, got %+v", rep.Throughput)
	}
	if rep.Throughput.Efficiency.TokensPerCompletedTodo7d != 0 || rep.Throughput.Efficiency.AutoReviewCleanRate7d != 0 {
		t.Fatalf("expected zero metrics on fail-open unknown efficiency, got %+v", rep.Throughput.Efficiency)
	}
}

func TestSelfCheckHTTPInstructionBloatHardeningCases(t *testing.T) {
	// 1. Unresolved machine == "" MUST NOT read Hub local disk; increments RepoFilesSkipped instead.
	t.Run("empty machine fails open without reading local disk", func(t *testing.T) {
		localDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(localDir, "AGENTS.md"), []byte(strings.Repeat("x", int(selfcheck.RepoInstructionCriticalBytes)+100)), 0o600); err != nil {
			t.Fatal(err)
		}
		st := &integrationStore{
			MemStore: &platformtest.MemStore{},
			board: workspaceboard.State{
				Cards: []workspaceboard.Card{
					{ID: "c-empty-machine", MachineID: "", Cwd: localDir},
				},
			},
		}
		hub := &stubHub{hello: assistant.Hello{Owner: "owner", Locale: "en"}}
		svc := assistant.New(assistant.Options{
			Hub:   hub,
			Store: func() assistant.Store { return st },
			Logf:  func(string, ...any) {},
		})
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		var rep assistantwire.SelfCheckReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if rep.InstructionBloat == nil || rep.InstructionBloat.RepoFilesChecked != 0 || rep.InstructionBloat.RepoFilesSkipped != 1 {
			t.Fatalf("expected local disk skipped (checked=0, skipped=1), got %+v", rep.InstructionBloat)
		}
	})

	// 2. Non-empty machine with s.hub == nil (including KB + unhidden deleted leader tombstone with empty machine_id)
	// MUST NOT panic and MUST fail open cleanly.
	t.Run("nil hub fails open without panicking", func(t *testing.T) {
		ctx := context.Background()
		st := &integrationStore{
			MemStore: &platformtest.MemStore{},
			board: workspaceboard.State{
				Cards: []workspaceboard.Card{
					{ID: "c-nil-hub", MachineID: "m1", Cwd: "/work/app"},
				},
			},
		}
		if err := st.PutSetting(ctx, "assistant", map[string]any{
			"leaders": []string{"conv-deleted-tombstone"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, settings.DirectionsKey, map[string]any{
			"conv-deleted-tombstone": map[string]any{
				"machine_id": "",
				"name":       "Deleted Track",
				"at":         time.Now().UTC().Add(-time.Hour),
			},
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, db.ConversationDeletionsKey, map[string]any{
			"m1:conv-deleted-tombstone": map[string]any{
				"machine_id": "m1",
				"session_id": "conv-deleted-tombstone",
				"at":         time.Now().UTC().Add(-30 * time.Minute),
			},
		}); err != nil {
			t.Fatal(err)
		}
		svc := assistant.New(assistant.Options{
			Hub:   nil,
			Store: func() assistant.Store { return st },
			Logf:  func(string, ...any) {},
			KB:    &knowledge.Options{Dir: t.TempDir()},
		})
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		var rep assistantwire.SelfCheckReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if rep.InstructionBloat == nil || rep.InstructionBloat.RepoFilesSkipped != 1 {
			t.Fatalf("expected RepoFilesSkipped=1 with nil hub, got %+v", rep.InstructionBloat)
		}
	})

	// 3. When fs.stat succeeds for AGENTS.md (34 KiB) and CLAUDE.md (200 B) but file.read fails on AGENTS.md,
	// degrade AGENTS.md to stat-only critical measurement (Bytes=34KiB, Lines=0) and still read CLAUDE.md.
	t.Run("file.read failure degrades to stat-only without dropping bloated file or sibling", func(t *testing.T) {
		critBytes := selfcheck.RepoInstructionCriticalBytes + 2048
		claudeText := "# Claude\nline 2\nline 3\n"
		st := &integrationStore{
			MemStore: &platformtest.MemStore{},
			board: workspaceboard.State{
				Cards: []workspaceboard.Card{
					{ID: "c-stat-degrade", MachineID: "m1", Cwd: "/work/degrade-repo"},
				},
			},
		}
		hub := &stubHub{
			hello: assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistantwire.Placement{MachineID: "m1"}},
			deviceCall: func(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
				switch p.Method {
				case "fs.stat":
					return json.Marshal(map[string]any{
						"stats": []map[string]any{
							{"path": "/work/degrade-repo/AGENTS.md", "kind": "file", "size": critBytes},
							{"path": "/work/degrade-repo/CLAUDE.md", "kind": "file", "size": int64(len(claudeText))},
						},
					})
				case "file.read":
					var req struct {
						Path string `json:"path"`
					}
					_ = json.Unmarshal(p.Params, &req)
					if strings.HasSuffix(req.Path, "AGENTS.md") {
						return nil, errors.New("file.read timed out")
					}
					return json.Marshal(map[string]any{"size": int64(len(claudeText)), "text": claudeText})
				default:
					return json.Marshal(map[string]any{"ok": true})
				}
			},
		}
		svc := assistant.New(assistant.Options{
			Hub:   hub,
			Store: func() assistant.Store { return st },
			Logf:  func(string, ...any) {},
		})
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		var rep assistantwire.SelfCheckReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatalf("decode: %v", err)
		}
		bloat := rep.InstructionBloat
		if bloat == nil || bloat.RepoFilesChecked != 2 || bloat.RepoFilesSkipped != 0 || bloat.CriticalCount != 1 {
			t.Fatalf("expected both files checked with 1 critical stat-only degradation, got %+v", bloat)
		}
		if len(bloat.Items) != 2 ||
			bloat.Items[0].Target != "degrade-repo/AGENTS.md" || bloat.Items[0].Bytes != critBytes || bloat.Items[0].Lines != 0 || bloat.Items[0].Severity != assistantwire.SelfCheckBloatCritical ||
			bloat.Items[1].Target != "degrade-repo/CLAUDE.md" || bloat.Items[1].Lines != 3 || bloat.Items[1].Severity != assistantwire.SelfCheckBloatOK {
			t.Fatalf("unexpected degraded bloat items: %+v", bloat.Items)
		}
	})

	// 4. Merged KB project bound to a remote direction is deduplicated by resolved target Slug
	// so it is NOT re-added on the default cfg.MachineID.
	t.Run("merged KB project deduplicated by resolved target slug", func(t *testing.T) {
		ctx := context.Background()
		kbDir := t.TempDir()
		kbs, err := kb.NewStore(kbDir)
		if err != nil {
			t.Fatal(err)
		}
		if err := kbs.PutProject(&kb.Project{
			Slug:   "proj-active",
			Name:   "Active Target",
			Status: "active",
			Dirs:   []string{"/work/merged-svc"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := kbs.PutProject(&kb.Project{
			Slug:       "proj-merged",
			Name:       "Merged Alias",
			Status:     "merged",
			MergedInto: "proj-active",
		}); err != nil {
			t.Fatal(err)
		}

		st := &integrationStore{MemStore: &platformtest.MemStore{}}
		if err := st.PutSetting(ctx, "assistant", map[string]any{
			"machine_id": "m-default",
			"leaders":    []string{"conv-remote"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, settings.DirectionsKey, map[string]any{
			"conv-remote": map[string]any{
				"machine_id": "m-remote",
				"name":       "Remote Track",
				"project":    "proj-merged",
				"at":         time.Now().UTC().Add(-time.Hour),
			},
		}); err != nil {
			t.Fatal(err)
		}

		var probedMachines []string
		hub := &stubHub{
			hello: assistant.Hello{
				Owner:     "owner",
				Locale:    "en",
				Assistant: assistantwire.Placement{MachineID: "m-default"},
				KB:        &assistantwire.KBSettings{},
			},
			deviceCall: func(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
				if p.Method == "fs.stat" {
					probedMachines = append(probedMachines, p.Device)
					return json.Marshal(map[string]any{
						"stats": []map[string]any{
							{"path": "/work/merged-svc/AGENTS.md", "kind": "missing", "missing_confirmed": true},
							{"path": "/work/merged-svc/CLAUDE.md", "kind": "missing", "missing_confirmed": true},
						},
					})
				}
				return json.Marshal(map[string]any{"ok": true})
			},
		}
		svc := assistant.New(assistant.Options{
			Hub:   hub,
			Store: func() assistant.Store { return st },
			Logf:  func(string, ...any) {},
			KB:    &knowledge.Options{Dir: kbDir},
		})
		stopAssistant(t, svc)

		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
		}
		if len(probedMachines) != 1 || probedMachines[0] != "m-remote" {
			t.Fatalf("expected fs.stat only on m-remote (resolved merged slug deduped), got probedMachines=%v", probedMachines)
		}
	})

	// 5. When d.MachineID == "" and cfg.MachineID is non-empty, s.directionMachine (conversation host)
	// MUST take precedence over cfg.MachineID when probing the direction's KB project repos.
	t.Run("directionMachine takes precedence over cfg.MachineID when direction machine_id is empty", func(t *testing.T) {
		ctx := context.Background()
		kbDir := t.TempDir()
		kbs, err := kb.NewStore(kbDir)
		if err != nil {
			t.Fatal(err)
		}
		if err := kbs.PutProject(&kb.Project{
			Slug:   "proj-conv",
			Name:   "Conv Hosted Project",
			Status: "active",
			Dirs:   []string{"/work/conv-svc"},
		}); err != nil {
			t.Fatal(err)
		}

		st := &integrationStore{MemStore: &platformtest.MemStore{}}
		if err := st.PutSetting(ctx, "assistant", map[string]any{
			"machine_id": "m-default",
			"leaders":    []string{"conv-hosted"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, settings.DirectionsKey, map[string]any{
			"conv-hosted": map[string]any{
				"machine_id": "",
				"name":       "Conv Track",
				"project":    "proj-conv",
				"at":         time.Now().UTC().Add(-time.Hour),
			},
		}); err != nil {
			t.Fatal(err)
		}

		var probedMachines []string
		hub := &stubHub{
			hello: assistant.Hello{
				Owner:     "owner",
				Locale:    "en",
				Assistant: assistantwire.Placement{MachineID: "m-default"},
				KB:        &assistantwire.KBSettings{},
			},
			deviceCall: func(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
				switch p.Method {
				case assistant.DeviceDevicesList:
					return json.Marshal(map[string]any{
						"devices": []assistant.Device{
							{ID: "m-default"},
							{ID: "m-conv"},
						},
					})
				case assistant.DeviceSessionGet:
					if p.Device == "m-conv" {
						return json.Marshal(map[string]any{
							"ok": true,
							"session": map[string]any{
								"id":        "conv-hosted",
								"assistant": true,
							},
						})
					}
					return json.Marshal(map[string]any{"ok": false})
				case "fs.stat":
					probedMachines = append(probedMachines, p.Device)
					return json.Marshal(map[string]any{
						"stats": []map[string]any{
							{"path": "/work/conv-svc/AGENTS.md", "kind": "missing", "missing_confirmed": true},
							{"path": "/work/conv-svc/CLAUDE.md", "kind": "missing", "missing_confirmed": true},
						},
					})
				default:
					return json.Marshal(map[string]any{"ok": true})
				}
			},
		}
		svc := assistant.New(assistant.Options{
			Hub:   hub,
			Store: func() assistant.Store { return st },
			Logf:  func(string, ...any) {},
			KB:    &knowledge.Options{Dir: kbDir},
		})
		stopAssistant(t, svc)

		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
		}
		if len(probedMachines) != 1 || probedMachines[0] != "m-conv" {
			t.Fatalf("expected fs.stat only on conversation host m-conv (overriding cfg.MachineID m-default), got probedMachines=%v", probedMachines)
		}
	})
}

// stopAssistant stops svc when the test ends, before kbDir is removed: cleanups run last-registered first, and this
// one is registered after kbDir's t.TempDir(). The knowledge base holds <kbDir>/.lock open while it is open, and
// Windows does not let t.TempDir()'s cleanup delete an open file (#33275). It is the manager's own shutdown:
// BusHub.Serve stops the service's modules as it returns, and the knowledge module's stop hook ends the knowledge
// base. The context has ended already, so Serve dials nothing and returns at once.
func stopAssistant(t *testing.T, svc *assistant.Service) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := assistant.NewBusHub(assistant.BusOptions{}).Serve(ctx, svc); !errors.Is(err, context.Canceled) {
			t.Errorf("stop the assistant: Serve = %v, want context.Canceled", err)
		}
	})
}
