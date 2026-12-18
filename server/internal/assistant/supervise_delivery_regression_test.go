//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWorkerReportBookkeepsWhenAutomaticSupervisionIsOff(t *testing.T) {
	s, _, task := newSupervisedServiceOn(t, newContainerWorkspaceMemStore())
	setSettings(t, s, func(v *Settings) { v.AutoSupervisionMode = supervisionModeOff })
	now := time.Now()
	ctx := context.WithValue(t.Context(), queuedReportDeliveryKey{}, true)
	a := task.Agents[0]
	s.taskSpaces.mu.Lock()
	locksBefore := len(s.taskSpaces.locks)
	s.taskSpaces.mu.Unlock()
	args, _ := json.Marshal(map[string]any{"kind": upReportBlocked, "text": "blocked", "report_id": "11111111-1111-4111-8111-111111111111", "reported_at": now})
	if _, err := s.reportToSupervisor(ctx, a.MachineID, a.SessionID, args, now); err != nil {
		t.Fatalf("worker report rejected with supervision off: %v", err)
	}
	s.taskSpaces.mu.Lock()
	locksAfter := len(s.taskSpaces.locks)
	s.taskSpaces.mu.Unlock()
	if locksAfter != locksBefore {
		t.Fatalf("report UUID retained a task-space lock: before=%d after=%d", locksBefore, locksAfter)
	}
	if pending := storedSupervisePending(t, s); len(pending) != 0 {
		t.Fatalf("supervision-off report was spooled as a wake: %+v", pending)
	}
	current, _ := s.todoNow(task.ID)
	if progress := current.Supervision.Progress; progress == nil || progress.Kind != upReportBlocked {
		t.Fatalf("missing report progress: %+v", progress)
	}
	items, err := s.feedItems(ctx, task.Supervision.Supervisor, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Kind == feedReport && item.Ref == task.ID && strings.Contains(string(item.Body), "blocked") {
			return
		}
	}
	t.Fatal("report is missing from the supervisor's feed")
}

func TestRejectedWorkerReportDoesNotRepeatBlockedNotice(t *testing.T) {
	store := newContainerWorkspaceMemStore()
	s, _, todo := newSupervisedServiceOn(t, store)
	ctx := t.Context()
	now := time.Now().UTC()
	a := todo.Agents[0]
	args := map[string]any{
		"kind": "progress", "text": "Waiting for publication", "delivery_pr": "https://github.com/example/project/issues/42",
		"phase": "waiting", "reported_at": now, "report_id": "00000000-0000-4000-8000-000000000001",
		"wait_state": map[string]any{"waiting_on": "external", "wait_target": map[string]string{"ref": "Publisher"}, "reason": "Publisher is processing"},
	}
	for i := range 3 {
		if i == 2 {
			args["report_id"] = "00000000-0000-4000-8000-000000000002"
			args["reported_at"] = now.Add(time.Second)
		}
		raw, _ := json.Marshal(args)
		if _, err := s.reportToSupervisor(ctx, a.MachineID, a.SessionID, raw, now); err == nil || !strings.Contains(err.Error(), "delivery_pr must be a full pull request URL") {
			t.Fatalf("attempt %d rejection: %v", i, err)
		}
		items, err := s.feedItems(ctx, todo.Supervision.Supervisor, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, item := range items {
			if item.Kind == feedReport && item.Ref == todo.ID && strings.Contains(string(item.Body), "delivery_pr must be a full pull request URL") {
				n++
			}
		}
		if want := 1 + i/2; n != want {
			t.Fatalf("attempt %d: got %d blocked notices, want %d", i, n, want)
		}
	}
}

func TestAlreadyQueuedSupervisionSignalIsNotReservedAgain(t *testing.T) {
	s, _ := newQuietServiceOn(t, newContainerWorkspaceMemStore())
	ctx := t.Context()
	now := time.Now().UTC()
	g := superviseSignal{Todo: "todo", Kind: sigReport, Report: upReportBlocked, Key: "report-key", To: "conv1"}
	entry := prompts.SuperviseEntry{ID: g.Todo, Kind: g.Kind, Report: g.Report}
	_, kept, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now)
	if err != nil || len(kept) != 1 {
		t.Fatalf("initial reservation: %v, %v", kept, err)
	}
	if n, err := s.queueRelayDurable(g.To, digestRelayMsg(kept, now)); err != nil || n != 1 {
		t.Fatalf("queue admission: %d, %v", n, err)
	}
	s.updateSupervisePending(func(pending map[string]superviseSignal) { pending[g.id()] = g })
	g.At = now.Add(time.Minute)
	_, kept, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, g.At)
	if err != nil || len(kept) != 0 {
		t.Fatalf("already queued key reserved again: %v, %v", kept, err)
	}
	g.Key = "new-report-key"
	entry.Last = "Different report"
	_, kept, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, g.At)
	if err != nil || len(kept) != 1 {
		t.Fatalf("new key with a different report was dropped: %v, %v", kept, err)
	}
}

func TestRuntimeRejectionKeepsActualErrorAfterPRBinding(t *testing.T) {
	for _, reason := range []string{"permission", "CI"} {
		t.Run(reason, func(t *testing.T) {
			s, f := newQuietServiceOn(t, repositorystore.New(todoTestDB(t)))
			todo := artifactTask(t, s, f)
			s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			a := todo.Agents[0]
			nodeError := "permission denied by repository provider"
			if reason == "CI" {
				nodeError = "CI status service unavailable"
			}
			f.answerNode("git.pr", func(string, json.RawMessage) (any, error) { return nil, errors.New(nodeError) })
			args := map[string]any{"kind": "progress", "text": "Waiting for checks", "delivery_pr": artifactPR}
			want := nodeError
			raw, _ := json.Marshal(args)
			if _, err := s.reportToSupervisor(t.Context(), a.MachineID, a.SessionID, raw, time.Now()); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("actual rejection: %v", err)
			}
			pending := storedSupervisePending(t, s)
			var report superviseSignal
			for _, g := range pending {
				if g.Kind == sigReport {
					report = g
				}
			}
			if !strings.Contains(report.Detail, want) || strings.Contains(report.Detail, "todo_repository_links_add") || report.DeliveryAssociationPR != "" {
				t.Fatalf("misclassified rejection: %+v", report)
			}
			s.todos.mu.Lock()
			s.todos.todos[todo.ID].PRURL = artifactPR
			s.todos.mu.Unlock()
			s.superviseTimes = superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond}
			s.sendDigest(t.Context())
			if notice := strings.Join(f.noticesTo("conv1"), "\n"); !strings.Contains(notice, want) {
				t.Fatalf("binding swallowed %s error: %s", reason, notice)
			}
		})
	}
}

func TestRuntimeAssociationRecheckedBeforeDelivery(t *testing.T) {
	for _, binding := range []string{"same", "different", "none"} {
		t.Run(binding, func(t *testing.T) {
			s, f := newQuietServiceOn(t, repositorystore.New(todoTestDB(t)))
			todo := artifactTask(t, s, f)
			s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			a := todo.Agents[0]
			f.answerNode("git.pr", func(string, json.RawMessage) (any, error) { return map[string]any{}, nil })
			raw, _ := json.Marshal(map[string]any{"kind": "progress", "text": "Ready for review", "delivery_pr": artifactPR})
			if _, err := s.reportToSupervisor(t.Context(), a.MachineID, a.SessionID, raw, time.Now()); !errors.Is(err, errRuntimeDeliveryAssociation) || !strings.Contains(err.Error(), "todo_repository_links_add") || !strings.Contains(err.Error(), "acceptance or research") {
				t.Fatalf("expected association rejection with Agent repair hint: %v", err)
			}
			var report superviseSignal
			for _, g := range storedSupervisePending(t, s) {
				if g.Kind == sigReport {
					report = g
				}
			}
			if report.DeliveryAssociationPR != artifactPR || !strings.Contains(report.Detail, "todo_repository_links_add") {
				t.Fatalf("no durable exact-PR condition: %+v", report)
			}
			s.todos.mu.Lock()
			if binding == "same" {
				s.todos.todos[todo.ID].PRURL = artifactPR
			}
			if binding == "different" {
				s.todos.todos[todo.ID].PRURL = "https://github.com/example/app/pull/999"
			}
			s.todos.mu.Unlock()
			decoded, ok := decodeDigestSignals(encodeDigestSignals([]superviseSignal{report}))
			if !ok || len(decoded) != 1 || decoded[0].DeliveryAssociationPR != artifactPR {
				t.Fatal("queue lost exact association condition")
			}
			report = decoded[0]
			if binding == "same" {
				_, stale, keep := s.recheckQueuedDigestAt(t.Context(), "conv1", relayMsg{Tool: superviseTool, Text: report.Detail, Signals: encodeDigestSignals([]superviseSignal{report})}, false, nil)
				if !stale || keep {
					t.Fatalf("resolved queued report: stale=%v keep=%v", stale, keep)
				}
			}
			// Queue retry and fresh digest rendering must agree, including after a previous send attempt.
			for _, tried := range []bool{false, true} {
				if _, ok, _ := s.digestEntryRecheck(t.Context(), report, "", tried); ok != (binding != "same") {
					t.Fatalf("binding=%s tried=%v rendered=%v", binding, tried, ok)
				}
			}
			s.superviseTimes = superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond}
			s.sendDigest(t.Context())
			notice := strings.Join(f.noticesTo("conv1"), "\n")
			if strings.Contains(notice, "todo_repository_links_add") != (binding != "same") {
				t.Fatalf("final delivery binding=%s: %s", binding, notice)
			}
		})
	}
}

func TestMissingDeliverySourceAcknowledgmentAcrossRestart(t *testing.T) {
	for _, acknowledged := range []bool{false, true} {
		t.Run(map[bool]string{false: "unconfirmed retries", true: "confirmed stops"}[acknowledged], func(t *testing.T) {
			st := &memStore{}
			s, _ := newQuietServiceOn(t, st)
			ctx, now := context.Background(), time.Now()
			e := prompts.SuperviseEntry{ID: "todo_legacy", Kind: sigReport, Last: "No delivery PR"}
			g := superviseSignal{Todo: e.ID, Kind: sigReport, Report: upReportBlocked, Key: "missing-delivery-pr:review", At: now}
			stopSupervisionTimers(s)
			s.signal(g)
			out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now)
			if err != nil || len(out) != 1 {
				t.Fatalf("reserve: %v %v", out, err)
			}
			if acknowledged {
				s.ackSupervisePending([]superviseSignal{g})
				s.supervise.dedupMu.Lock()
				key, _ := digestFingerprint(e, g)
				s.ackSupervisionDedupLocked(ctx, []superviseSignal{g}, map[[2]string]string{{g.id(), g.Key}: key})
				s.supervise.dedupMu.Unlock()
				var history map[string]superviseFingerprint
				if _, err := st.Setting(ctx, superviseDedupKey, &history); err != nil || history[key].Key != "" {
					t.Fatalf("ACK did not clear legacy reservation: %+v %v", history, err)
				}
			}
			if acknowledged {
				other := superviseSignal{Todo: e.ID, Kind: sigReport, Report: upReportBlocked, Key: "ci-error", At: now, Detail: "CI still failing"}
				s.signal(other)
				otherEntry := prompts.SuperviseEntry{ID: e.ID, Kind: sigReport, Last: other.Detail}
				if out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{otherEntry}, []superviseSignal{other}, now.Add(time.Minute)); err != nil || len(out) != 1 {
					t.Fatalf("unrelated error: %v %v", out, err)
				}
				s.ackSupervisePending([]superviseSignal{other})
				e.Last = "An unrelated later Agent update"
			}
			simulateSupervisionRestart(t, s)
			// Another watch recreates the same source; without ACK it remains a real retry.
			s.signal(g)
			out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(time.Hour))
			want := 1
			if acknowledged {
				want = 0
			}
			if err != nil || len(out) != want {
				t.Fatalf("after restart: got %d want %d err %v", len(out), want, err)
			}
		})
	}
}

func TestDeliveryAssociationResolutionUsesExactDeliveryRole(t *testing.T) {
	for _, role := range []string{repository.LinkRoleDelivery, repository.LinkRoleReference} {
		t.Run(role, func(t *testing.T) {
			st := newContainerWorkspaceMemStore()
			s, _ := newQuietServiceOn(t, st)
			_, link, err := repository.ParseTaskLink(artifactPR)
			if err != nil {
				t.Fatal(err)
			}
			link.Role = role
			st.memRepoStore.mu.Lock()
			st.memRepoStore.sets["todo_example"] = repository.TaskSet{TodoID: "todo_example", Repositories: []repository.TaskRepository{{RepoID: "repo_example", Links: []repository.TaskLink{link}}}}
			st.memRepoStore.mu.Unlock()
			task := Todo{ID: "todo_example"}
			if resolved := s.deliveryAssociationResolved(t.Context(), task, artifactPR); resolved != (role == repository.LinkRoleDelivery) {
				t.Fatalf("role=%s resolved=%v", role, resolved)
			}
			if s.deliveryAssociationResolved(t.Context(), task, "https://github.com/example/project/pull/8") {
				t.Fatal("another PR resolved the rejection")
			}
		})
	}
}

func TestReportingAssociationNoticeRecheckedBeforeDrain(t *testing.T) {
	for _, attempt := range []string{"unsent", "tried", "doubted", "tried and doubted"} {
		for _, bound := range []bool{false, true} {
			t.Run(attempt+"/"+map[bool]string{false: "unresolved delivers", true: "resolved withdraws"}[bound], func(t *testing.T) {
				s, f := reportingWithTask(t)
				agentTasksOn(t, s)
				task := onlyTodo(s)
				task.Supervision = &Supervision{Supervisor: task.Origin}
				g := superviseSignal{Todo: task.ID, Kind: sigReport, Report: upReportBlocked, Key: "association-rejected", At: time.Now(), DeliveryAssociationPR: artifactPR, Detail: "Association repair required"}
				if !s.deliverReportingReport(t.Context(), task, g) {
					t.Fatal("reporting route not used")
				}
				s.relays.mu.Lock()
				queue := append([]relayMsg(nil), s.relays.st.Queue[task.Origin]...)
				s.relays.mu.Unlock()
				if len(queue) != 1 || queue[0].Signals == "" {
					t.Fatal("reporting queue lost association condition")
				}
				// A restored queue entry retains its uncertain attempt identity. Once transcript reconciliation is
				// exhausted, an unresolved condition must still retry under that identity; a resolved one must leave.
				s.relays.mu.Lock()
				msg := s.relays.st.Queue[task.Origin][0]
				msg.OnceID = relayMsgID(task.Origin, msg)
				if attempt == "tried" || attempt == "tried and doubted" {
					msg.TriedAt = time.Now().Add(-time.Minute)
				}
				if attempt == "doubted" || attempt == "tried and doubted" {
					msg.DoubtedAt = time.Now().Add(-time.Minute)
				}
				msg.Looks = relayLookLimit
				s.relays.st.Queue[task.Origin][0] = msg
				s.relays.mu.Unlock()
				if bound {
					s.todos.mu.Lock()
					s.todos.todos[task.ID].PRURL = artifactPR
					s.todos.mu.Unlock()
				}
				idle := proto.Session{SessionID: task.Origin, MachineID: "server", Assistant: true, Status: proto.StatusIdle}
				f.setSessions("server", idle)
				drainRelayTest(t, s, idle)
				stopRelayTimer(s, task.Origin)
				notices := strings.Join(f.noticesTo(task.Origin), "\n")
				if strings.Contains(notices, g.Detail) == bound {
					t.Fatalf("bound=%v notices=%s", bound, notices)
				}
				if n := s.queuedFor(task.Origin); n != 0 {
					t.Fatalf("association notice left queued: %d", n)
				}
			})
		}

	}
}

func TestResolvedDeliveryConditionsDoNotConsumeOtherReports(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "association first", true: "other errors first"}[reverse], func(t *testing.T) {
			s, f, task := newSupervisedService(t)
			s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			now := time.Now()
			association := superviseSignal{Todo: task.ID, Kind: sigReport, Report: upReportBlocked, Key: "rejected-association", At: now, DeliveryAssociationPR: artifactPR, Detail: "Obsolete association repair"}
			missing := superviseSignal{Todo: task.ID, Kind: sigReport, Report: upReportBlocked, Key: "missing-delivery-pr:review", At: now.Add(time.Millisecond), Detail: "Obsolete missing PR"}
			other := superviseSignal{Todo: task.ID, Kind: sigReport, Report: upReportBlocked, Key: "other-errors", At: now.Add(2 * time.Millisecond), Detail: "CI failed; permission denied; explicit recheck time required"}
			signals := []superviseSignal{association, missing, other}
			if reverse {
				signals = []superviseSignal{other, missing, association}
			}
			for _, g := range signals {
				s.signal(g)
			}
			s.supervise.mu.Lock()
			pending := 0
			for _, g := range s.supervise.pending {
				if g.Todo == task.ID && g.Kind == sigReport {
					pending++
				}
			}
			s.supervise.mu.Unlock()
			if pending != 3 {
				t.Fatalf("conditional and unrelated facts joined into %d slots", pending)
			}
			s.todos.mu.Lock()
			s.todos.todos[task.ID].PRURL = artifactPR
			s.todos.mu.Unlock()
			s.superviseTimes = superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond}
			s.sendDigest(t.Context())
			notice := strings.Join(f.noticesTo("conv1"), "\n")
			if !strings.Contains(notice, other.Detail) || strings.Contains(notice, "Obsolete") {
				t.Fatalf("mixed report withdrawal: %s", notice)
			}
		})
	}
}

func TestLegacyMissingDeliveryPendingRestoresSourceSlot(t *testing.T) {
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	g := superviseSignal{Todo: "todo_legacy", Kind: sigReport, Report: upReportBlocked, Key: "missing-delivery-pr:review", At: time.Now(), Detail: "No delivery PR"}
	oldID := g.Todo + "|" + g.Kind + ":" + g.Report
	if oldID == g.id() {
		t.Fatal("source still shares the generic report slot")
	}
	if err := st.PutSetting(t.Context(), relayKey, relayState{SupervisePending: map[string]superviseSignal{oldID: g}}); err != nil {
		t.Fatal(err)
	}
	s.relays.mu.Lock()
	s.relays.loaded = false
	s.relays.mu.Unlock()
	s.supervise.mu.Lock()
	s.supervise.pendingLoaded = false
	s.supervise.pending = nil
	s.supervise.mu.Unlock()
	s.restoreSupervisePending(t.Context())
	s.supervise.mu.Lock()
	restored := s.supervise.pending[g.id()]
	_, legacy := s.supervise.pending[oldID]
	s.supervise.mu.Unlock()
	if restored.Key != g.Key || legacy {
		t.Fatalf("legacy source not restored: %+v legacy=%v", restored, legacy)
	}
	s.ackSupervisePending([]superviseSignal{g})
	if pending := storedSupervisePending(t, s); len(pending) != 0 {
		t.Fatalf("legacy outbox not acknowledged: %+v", pending)
	}
}

func TestMissingDeliverySourceHonorsLegacyAcknowledgment(t *testing.T) {
	for _, acknowledged := range []bool{false, true} {
		t.Run(map[bool]string{false: "reserved retries", true: "acknowledged suppresses"}[acknowledged], func(t *testing.T) {
			st := &memStore{}
			s, _ := newQuietServiceOn(t, st)
			stopSupervisionTimers(s)
			now := time.Now()
			e := prompts.SuperviseEntry{ID: "todo_legacy", Kind: sigReport, Last: "No delivery PR"}
			g := superviseSignal{Todo: e.ID, Kind: sigReport, Report: upReportBlocked, Key: "missing-delivery-pr:review", At: now}
			legacy := g
			legacy.Key = ""
			key, hash := digestFingerprint(e, legacy)
			seen := superviseFingerprint{Hash: hash, At: now, Todo: g.Todo, Key: g.Key}
			if acknowledged {
				seen.Key = ""
			}
			if err := st.PutSetting(t.Context(), superviseDedupKey, map[string]superviseFingerprint{key: seen}); err != nil {
				t.Fatal(err)
			}
			s.signal(g)
			out, _, _, err := s.reserveSupervision(t.Context(), []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(time.Hour))
			want := 1
			if acknowledged {
				want = 0
			}
			if err != nil || len(out) != want {
				t.Fatalf("legacy ACK=%v: got %d want %d err %v", acknowledged, len(out), want, err)
			}
		})
	}
}

// TestDeliveryPRRepairRootWiringMem is the Postgres-independent root wiring test for m5 and S1. It
// drives the real reportToSupervisor on the in-memory repository store with a fresh service per case so
// queued signals cannot merge across reports.
func TestReportToSupervisorDeliveryPRRepairMem(t *testing.T) {
	setup := func(t *testing.T, seedReference bool) (*Service, *fakeHub, Todo, TodoAgent) {
		t.Helper()
		mem := newMemRepoStore()
		s, f := newQuietServiceOn(t, mem)
		todo := artifactTask(t, s, f)
		s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
		a := todo.Agents[0]
		f.answerNode("git.pr", func(string, json.RawMessage) (any, error) { return map[string]any{}, nil })
		if seedReference {
			mem.sets[todo.ID] = repository.TaskSet{SchemaVersion: 1, TodoID: todo.ID, Revision: 1,
				Repositories: []repository.TaskRepository{{RepoID: "repo-mem-1", Links: []repository.TaskLink{{
					Kind: "pull_request", CanonicalURL: artifactPR, Role: repository.LinkRoleReference,
				}}}}}
		}
		return s, f, todo, a
	}
	raw, _ := json.Marshal(map[string]any{"kind": "progress", "text": "Ready for review", "delivery_pr": artifactPR})

	t.Run("unbound carries decodable command to agent and detail", func(t *testing.T) {
		s, _, todo, a := setup(t, false)
		_, err := s.reportToSupervisor(t.Context(), a.MachineID, a.SessionID, raw, time.Now())
		if !errors.Is(err, errRuntimeDeliveryAssociation) {
			t.Fatalf("want association error: %v", err)
		}
		msg := err.Error()
		i := strings.Index(msg, "todo_repository_links_add ")
		if i < 0 {
			t.Fatalf("Agent error lacks repair command: %v", err)
		}
		var args json.RawMessage
		if decErr := json.NewDecoder(strings.NewReader(msg[i+len("todo_repository_links_add "):])).Decode(&args); decErr != nil {
			t.Fatalf("repair JSON not parseable: %v", decErr)
		}
		var in struct {
			ID   string   `json:"id"`
			Role string   `json:"role"`
			URLs []string `json:"urls"`
		}
		if decErr := decodeTaskRepositoryInput(args, &in); decErr != nil || in.ID != todo.ID || in.Role != "delivery" || len(in.URLs) != 1 || in.URLs[0] != artifactPR {
			t.Fatalf("repair JSON rejected or wrong target: %+v %v", in, decErr)
		}
		var detail string
		for _, g := range storedSupervisePending(t, s) {
			if g.Kind == sigReport {
				detail += g.Detail + "\n"
			}
		}
		if !strings.Contains(detail, "todo_repository_links_add") {
			t.Fatalf("unbound supervisor detail should carry the repair command: %q", detail)
		}
	})

	t.Run("reference omits command from agent and detail", func(t *testing.T) {
		s, _, _, a := setup(t, true)
		_, err := s.reportToSupervisor(t.Context(), a.MachineID, a.SessionID, raw, time.Now())
		if !errors.Is(err, errRuntimeDeliveryAssociation) {
			t.Fatalf("want reference association error: %v", err)
		}
		if strings.Contains(err.Error(), "todo_repository_links_add") || !strings.Contains(err.Error(), "acceptance or research") {
			t.Fatalf("reference Agent error must omit the add command but keep role guidance: %v", err)
		}
		var detail string
		for _, g := range storedSupervisePending(t, s) {
			if g.Kind == sigReport {
				detail += g.Detail + "\n"
			}
		}
		if !strings.Contains(detail, "recorded as a reference") {
			t.Fatalf("reference detail should record the reference role: %q", detail)
		}
		if strings.Contains(detail, "todo_repository_links_add") {
			t.Fatalf("reference supervisor detail must not append a delivery add command: %q", detail)
		}
	})
}
