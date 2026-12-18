package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func quotaStrPtr(s string) *string { return &s }

func TestAutopullQuotaIsolationAndSelfCheckDiagnostics(t *testing.T) {
	ctx := t.Context()
	base := time.Now().UTC().Truncate(time.Second)
	resetAt := base.Add(2 * time.Hour)
	now := base

	const (
		deprecatedModel = "provider/deprecated-model"
		healthyModel    = "provider/healthy-model"
		dirDeprecated   = "conv-dir-deprecated"
		dirHealthy      = "conv-dir-healthy"
	)

	st := &integrationStore{
		MemStore: &platformtest.MemStore{},
		todoRows: []db.TodoRow{
			{ID: "todo-dep", Title: "Clean deprecated helper", DirectionID: dirDeprecated, CreatedAt: base.Add(-time.Hour), UpdatedAt: base},
			{ID: "todo-ok", Title: "Add unit coverage", DirectionID: dirHealthy, CreatedAt: base.Add(-time.Hour), UpdatedAt: base},
		},
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":               "m1",
		"main":                     "conv-main",
		"launcher":                 "relay",
		"timezone":                 "UTC",
		"leaders":                  []string{dirDeprecated, dirHealthy},
		"orchestration_policy":     "autonomous",
		"auto_supervision_mode":    "all",
		"autopull_idle_directions": true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{
			Name:    "relay",
			Agent:   "claude",
			Channel: "ch-relay",
			BaseURL: "https://relay.example/v1",
			Model:   healthyModel,
			Models:  []proto.ProviderModel{{ID: deprecatedModel}, {ID: healthyModel}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, models.ModelPicksKey, map[string]models.ModelPick{
		dirDeprecated: {MachineID: "m1", Launcher: "relay", Model: deprecatedModel, At: base},
		dirHealthy:    {MachineID: "m1", Launcher: "relay", Model: healthyModel, At: base},
	}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var woken []string
	sessions := []proto.Session{
		{SessionID: "conv-main", MachineID: "m1", Assistant: true, Agent: "claude", Launcher: "relay", Model: healthyModel, Status: proto.StatusIdle},
		{SessionID: dirDeprecated, MachineID: "m1", Assistant: true, Agent: "claude", Launcher: "relay", Model: deprecatedModel, Status: proto.StatusIdle, Title: "Deprecated Dir"},
		{SessionID: dirHealthy, MachineID: "m1", Assistant: true, Agent: "claude", Launcher: "relay", Model: healthyModel, Status: proto.StatusIdle, Title: "Healthy Dir"},
		{
			SessionID: "sess-429", MachineID: "m1", Agent: "claude", Launcher: "relay",
			Model: "<synthetic>", RequestedModel: quotaStrPtr(deprecatedModel),
			Status: proto.StatusIdle, UpdatedAt: base.Add(-2 * time.Minute),
			TurnErrorKind:     proto.TurnErrorUsageLimit,
			TurnError:         "API Error: Request rejected (429) · model quota exhausted · sensitive-error-token",
			TurnErrorResetsAt: &resetAt,
		},
	}

	hub := &stubHub{
		hello: assistant.Hello{
			Owner:     "owner",
			Locale:    "en",
			Assistant: assistantwire.Placement{MachineID: "m1"},
		},
		deviceCall: func(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
			var params map[string]any
			_ = json.Unmarshal(p.Params, &params)
			switch p.Method {
			case assistant.DeviceDevicesList:
				return json.Marshal(map[string]any{
					"devices": []assistant.Device{{ID: "m1", Name: "m1", Reachable: true}},
				})
			case assistant.DeviceSessionsList:
				mu.Lock()
				cp := slices.Clone(sessions)
				mu.Unlock()
				return json.Marshal(map[string]any{"sessions": cp})
			case assistant.DeviceSessionGet:
				sid, _ := params["session_id"].(string)
				mu.Lock()
				defer mu.Unlock()
				for _, s := range sessions {
					if s.SessionID == sid {
						return json.Marshal(map[string]any{"ok": true, "session": s})
					}
				}
				return json.Marshal(map[string]any{"ok": false})
			case assistant.DeviceLaunchersList:
				return json.Marshal(map[string]any{
					"launchers": []proto.Launcher{
						{Name: "claude", Agent: "claude", Source: "zshrc"},
						{Name: "relay", Agent: "claude", Source: "persona"},
					},
				})
			case assistantwire.DeviceLaunchersCheck:
				return json.Marshal(proto.LauncherCheck{
					OK: true, Agent: "claude", Model: deprecatedModel,
				})
			case assistant.DeviceSessionSend, assistant.DeviceSessionSendOnce, assistant.DeviceAssistantSend:
				sid, _ := params["session_id"].(string)
				mu.Lock()
				woken = append(woken, sid)
				mu.Unlock()
				return json.Marshal(map[string]any{"ok": true})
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
	svc.SetAutopullNow(func() time.Time { return now })
	t.Cleanup(svc.Close)

	readSelfCheck := func() assistantwire.SelfCheckReport {
		t.Helper()
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/self-check?hours=24&lang=en", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("self-check status = %d: %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "sensitive-error-token") {
			t.Fatalf("self-check leaked raw error text: %s", w.Body.String())
		}
		var rep assistantwire.SelfCheckReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatalf("decode self-check: %v", err)
		}
		return rep
	}
	hasRec := func(rep assistantwire.SelfCheckReport, code assistantwire.SelfCheckRecCode) bool {
		return slices.ContainsFunc(rep.Recommendations, func(r assistantwire.SelfCheckRecommendation) bool { return r.Code == code })
	}

	// Before tick 1 (not_yet_swept): dirHealthy is live-wakeable while dirDeprecated is quota-blocked ->
	// partial limit must NOT falsely emit global quota_limit_detail or recommendation (P1-6).
	rep0 := readSelfCheck()
	if rep0.AutopullStatus == nil || rep0.AutopullStatus.LastSweepOutcome != assistantwire.SelfCheckAutopullNotYetSwept {
		t.Fatalf("rep0 autopull status = %+v, want not_yet_swept", rep0.AutopullStatus)
	}
	if rep0.AutopullStatus.QuotaLimitDetail != nil || hasRec(rep0, assistantwire.SelfCheckRecAutopullQuotaLimit) {
		t.Fatalf("rep0 partial-limit false global pause: detail=%+v recs=%+v", rep0.AutopullStatus.QuotaLimitDetail, rep0.Recommendations)
	}

	// Tick 1: healthy sibling model wakes while deprecated-model direction is blocked by quota_limit.
	if got := svc.AutopullTick(ctx); got != 1 {
		t.Fatalf("tick 1 woken = %d, want 1", got)
	}
	mu.Lock()
	gotWoken := slices.Clone(woken)
	mu.Unlock()
	if !slices.Equal(gotWoken, []string{dirHealthy}) {
		t.Fatalf("tick 1 woke %v, want [%s]", gotWoken, dirHealthy)
	}

	// Verify per-direction outcomes after tick 1.
	rep1 := readSelfCheck()
	if rep1.AutopullStatus == nil || rep1.AutopullStatus.LastSweepOutcome != assistantwire.SelfCheckAutopullWoken {
		t.Fatalf("rep1 autopull status = %+v, want last_sweep_outcome=woken", rep1.AutopullStatus)
	}
	outcomes := map[string]assistantwire.SelfCheckAutopullOutcome{}
	for _, d := range rep1.AutopullStatus.Directions {
		outcomes[string(d.DirectionID)] = d.LastOutcome
	}
	if outcomes[dirHealthy] != assistantwire.SelfCheckAutopullWoken || outcomes[dirDeprecated] != assistantwire.SelfCheckAutopullQuotaLimit {
		t.Fatalf("rep1 direction outcomes = %+v", outcomes)
	}

	// Tick 2 (1m later): dirHealthy is in cooldown while dirDeprecated stays quota-blocked ->
	// overall outcome becomes quota_limit with secret-free QuotaLimitDetail and recommendation, Actionable() stays false.
	now = base.Add(time.Minute)
	if got := svc.AutopullTick(ctx); got != 0 {
		t.Fatalf("tick 2 woken = %d, want 0", got)
	}
	rep2 := readSelfCheck()
	if rep2.AutopullStatus == nil || rep2.AutopullStatus.LastSweepOutcome != assistantwire.SelfCheckAutopullQuotaLimit {
		t.Fatalf("rep2 autopull status = %+v, want quota_limit", rep2.AutopullStatus)
	}
	qd := rep2.AutopullStatus.QuotaLimitDetail
	if qd == nil || qd.Launcher != "relay" || qd.Model != deprecatedModel || !qd.ResetAt.Equal(resetAt) {
		t.Fatalf("rep2 quota_limit_detail = %+v", qd)
	}
	if rep2.Actionable() {
		t.Fatalf("rep2 must remain non-actionable for quiet daily digest: %+v", rep2.Recommendations)
	}
	hasQuotaRec := false
	for _, rec := range rep2.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecAutopullQuotaLimit {
			hasQuotaRec = true
		}
	}
	if !hasQuotaRec {
		t.Fatalf("rep2 missing autopull_quota_limit recommendation: %+v", rep2.Recommendations)
	}

	// Quiet daily push (includeThroughput=false) leaves AutopullStatus nil and emits no autopull recommendation.
	quietRep := rep2
	quietRep.AutopullStatus = nil
	quietRecs := selfcheck.BuildRecommendations(i18n.En, &quietRep, nil, 0, "", 10, 1, 5)
	if len(quietRecs) != 1 || quietRecs[0].Code != assistantwire.SelfCheckRecHealthyDay {
		t.Fatalf("quiet digest recs should contain only healthy_day, got %+v", quietRecs)
	}

	// Passing POST /api/v1/launchers/health/check for relay recovers the idle 429 session immediately:
	// self-check clears quota_limit_detail and suppresses the stale generic recommendation BEFORE the next tick (P1-2, P1-6).
	chkW := httptest.NewRecorder()
	svc.ServeHTTP(chkW, httptest.NewRequest(http.MethodPost, "/api/v1/launchers/health/check?machine=m1&launcher=relay", nil))
	if chkW.Code != http.StatusOK || !strings.Contains(chkW.Body.String(), `"relay"`) {
		t.Fatalf("health check status = %d: %s", chkW.Code, chkW.Body.String())
	}
	repRecovered := readSelfCheck()
	if repRecovered.AutopullStatus.QuotaLimitDetail != nil {
		t.Fatalf("expected nil quota_limit_detail after passing health/check, got %+v", repRecovered.AutopullStatus.QuotaLimitDetail)
	}
	if hasRec(repRecovered, assistantwire.SelfCheckRecAutopullQuotaLimit) {
		t.Fatalf("stale autopull_quota_limit recommendation leaked after passing health/check: %+v", repRecovered.Recommendations)
	}

	// Tick 3 (still before resetAt, idle 429 session still listed): deprecated direction wakes via HealthOK recovery!
	now = base.Add(2 * time.Minute)
	if got := svc.AutopullTick(ctx); got < 1 {
		t.Fatalf("tick 3 after health/check woken = %d, want >= 1", got)
	}
	mu.Lock()
	gotWoken = slices.Clone(woken)
	mu.Unlock()
	if !slices.Contains(gotWoken, dirDeprecated) {
		t.Fatalf("tick 3 did not wake recovered %s; woken=%v", dirDeprecated, gotWoken)
	}
	rep3 := readSelfCheck()
	if rep3.AutopullStatus.QuotaLimitDetail != nil {
		t.Fatalf("rep3 expected cleared quota_limit_detail, got %+v", rep3.AutopullStatus.QuotaLimitDetail)
	}
}

func TestAutopullInactiveGuidedRecommendationNotActionable(t *testing.T) {
	ctx := t.Context()
	st := &integrationStore{MemStore: &platformtest.MemStore{}}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":               "m1",
		"main":                     "conv-main",
		"leaders":                  []string{"conv-dir-1"},
		"orchestration_policy":     "guided",
		"auto_supervision_mode":    "all",
		"autopull_idle_directions": true,
	}); err != nil {
		t.Fatal(err)
	}
	hub := &stubHub{
		hello: assistant.Hello{
			Owner:     "owner",
			Locale:    "en",
			Assistant: assistantwire.Placement{MachineID: "m1"},
		},
		deviceCall: func(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
			switch p.Method {
			case assistant.DeviceDevicesList:
				return json.Marshal(map[string]any{"devices": []assistant.Device{}})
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
	t.Cleanup(svc.Close)

	w := httptest.NewRecorder()
	svc.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/self-check?hours=24&lang=en", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var rep assistantwire.SelfCheckReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if rep.AutopullStatus == nil || !rep.AutopullStatus.Enabled || rep.AutopullStatus.Active {
		t.Fatalf("expected enabled=true active=false, got %+v", rep.AutopullStatus)
	}
	if rep.Actionable() {
		t.Fatalf("autopull_inactive must not make report actionable: %+v", rep.Recommendations)
	}
	found := false
	for _, rec := range rep.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecAutopullInactive {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing autopull_inactive recommendation: %+v", rep.Recommendations)
	}
}

type blockedTodoStore struct {
	*integrationStore
	blockers map[string][]db.TodoBlockerRow
	plans    map[string]db.TaskPlanRow
}

func (s *blockedTodoStore) TodoDispatchBlockers(_ context.Context, todoID string, _ db.TodoDispatchGate) ([]db.TodoBlockerRow, error) {
	return s.blockers[todoID], nil
}

func (s *blockedTodoStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	if row, ok := s.plans[id]; ok {
		cp := row
		return &cp, nil
	}
	return nil, db.ErrTaskPlanNotFound
}

func TestAutopullQuotaOverrideBlockedTodoAndResetExpiry(t *testing.T) {
	ctx := t.Context()
	base := time.Now().UTC().Truncate(time.Second)
	resetAt := base.Add(2 * time.Hour)
	now := base

	const (
		deprecatedModel = "provider/deprecated-model"
		healthyModel    = "provider/healthy-model"
		dirOverride     = "conv-dir-override"
		dirBlocked      = "conv-dir-blocked"
		dirExpiry       = "conv-dir-expiry"
	)

	planTasks, err := json.Marshal([]map[string]any{
		{"id": "t-blocked", "todo_id": "todo-blocked", "launcher": "relay", "model": deprecatedModel},
	})
	if err != nil {
		t.Fatal(err)
	}
	baseStore := &integrationStore{
		MemStore: &platformtest.MemStore{},
		todoRows: []db.TodoRow{
			{ID: "todo-override", Title: "Wake override dir", DirectionID: dirOverride, CreatedAt: base.Add(-time.Hour), UpdatedAt: base},
			{ID: "todo-blocked", Title: "Blocked task", DirectionID: dirBlocked, Origin: dirBlocked, PlanID: "plan-b", CreatedAt: base.Add(-time.Hour), UpdatedAt: base},
			{ID: "todo-expiry", Title: "Wait for reset", DirectionID: dirExpiry, CreatedAt: base.Add(-time.Hour), UpdatedAt: base},
		},
	}
	st := &blockedTodoStore{
		integrationStore: baseStore,
		blockers: map[string][]db.TodoBlockerRow{
			"todo-blocked": {{ID: "blk-1", TodoID: "todo-blocked", Kind: "after", TargetRef: "todo-prereq"}},
		},
		plans: map[string]db.TaskPlanRow{
			"plan-b": {ID: "plan-b", Conversation: dirBlocked, State: "started", Tasks: planTasks, CreatedAt: base, UpdatedAt: base},
		},
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":               "m1",
		"main":                     "conv-main",
		"launcher":                 "relay",
		"timezone":                 "UTC",
		"leaders":                  []string{dirOverride, dirBlocked, dirExpiry},
		"orchestration_policy":     "autonomous",
		"auto_supervision_mode":    "all",
		"autopull_idle_directions": true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay", Kind: "api", Agent: "claude", Channel: "ch-relay", BaseURL: "https://relay.example/v1", Model: healthyModel}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-alt", Kind: "api", Agent: "claude", Channel: "ch-relay-alt", BaseURL: "https://relay-alt.example/v1", Model: healthyModel}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, models.ModelPicksKey, map[string]models.ModelPick{
		// P2-2: launcher override to relay-alt with empty model must NOT inherit leader's stale deprecatedModel.
		dirOverride: {MachineID: "m1", Launcher: "relay-alt", Model: "", At: base},
		dirBlocked:  {MachineID: "m1", Launcher: "relay", Model: healthyModel, At: base},
		dirExpiry:   {MachineID: "m1", Launcher: "relay", Model: deprecatedModel, At: base},
	}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var woken []string
	sessions := []proto.Session{
		{SessionID: "conv-main", MachineID: "m1", Assistant: true, Agent: "claude", Launcher: "relay", Model: healthyModel, Status: proto.StatusIdle},
		{SessionID: dirOverride, MachineID: "m1", Assistant: true, Agent: "claude", Launcher: "relay", Model: deprecatedModel, Status: proto.StatusIdle, Title: "Override Dir"},
		{SessionID: dirBlocked, MachineID: "m1", Assistant: true, Agent: "claude", Launcher: "relay", Model: healthyModel, Status: proto.StatusIdle, Title: "Blocked Dir"},
		{SessionID: dirExpiry, MachineID: "m1", Assistant: true, Agent: "claude", Launcher: "relay", Model: deprecatedModel, Status: proto.StatusIdle, Title: "Expiry Dir"},
		{
			SessionID: "sess-429-relay", MachineID: "m1", Agent: "claude", Launcher: "relay",
			Model: deprecatedModel, Status: proto.StatusIdle, UpdatedAt: base.Add(-time.Minute),
			TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "429", TurnErrorResetsAt: &resetAt,
		},
		{
			SessionID: "sess-429-alt", MachineID: "m1", Agent: "claude", Launcher: "relay-alt",
			Model: deprecatedModel, Status: proto.StatusIdle, UpdatedAt: base.Add(-time.Minute),
			TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "429", TurnErrorResetsAt: &resetAt,
		},
	}

	hub := &stubHub{
		hello: assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistantwire.Placement{MachineID: "m1"}},
		deviceCall: func(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
			var params map[string]any
			_ = json.Unmarshal(p.Params, &params)
			switch p.Method {
			case assistant.DeviceDevicesList:
				return json.Marshal(map[string]any{"devices": []assistant.Device{{ID: "m1", Name: "m1", Reachable: true}}})
			case assistant.DeviceSessionsList:
				return json.Marshal(map[string]any{"sessions": slices.Clone(sessions)})
			case assistant.DeviceSessionGet:
				sid, _ := params["session_id"].(string)
				for _, s := range sessions {
					if s.SessionID == sid {
						return json.Marshal(map[string]any{"ok": true, "session": s})
					}
				}
				return json.Marshal(map[string]any{"ok": false})
			case assistant.DeviceLaunchersList:
				return json.Marshal(map[string]any{"launchers": []proto.Launcher{
					{Name: "relay", Agent: "claude", Source: "persona"},
					{Name: "relay-alt", Agent: "claude", Source: "persona"},
				}})
			case assistant.DeviceSessionSend, assistant.DeviceSessionSendOnce, assistant.DeviceAssistantSend:
				sid, _ := params["session_id"].(string)
				mu.Lock()
				woken = append(woken, sid)
				mu.Unlock()
				return json.Marshal(map[string]any{"ok": true})
			default:
				return json.Marshal(map[string]any{"ok": true})
			}
		},
	}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})
	svc.SetAutopullNow(func() time.Time { return now })
	t.Cleanup(svc.Close)

	// Tick 1: dirOverride wakes (no stale model leak); dirBlocked reports no_ready_todos (not quota_limit);
	// dirExpiry reports quota_limit.
	if got := svc.AutopullTick(ctx); got != 1 {
		t.Fatalf("tick 1 woken = %d, want 1", got)
	}
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/self-check?hours=24&lang=en", nil))
	var rep1 assistantwire.SelfCheckReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep1); err != nil {
		t.Fatal(err)
	}
	outcomes := map[string]assistantwire.SelfCheckAutopullOutcome{}
	for _, d := range rep1.AutopullStatus.Directions {
		outcomes[string(d.DirectionID)] = d.LastOutcome
	}
	if outcomes[dirOverride] != assistantwire.SelfCheckAutopullWoken {
		t.Fatalf("dirOverride outcome = %q, want woken (all=%+v)", outcomes[dirOverride], outcomes)
	}
	if outcomes[dirBlocked] == assistantwire.SelfCheckAutopullQuotaLimit {
		t.Fatalf("blocked todo must not be reported as quota_limit (all=%+v)", outcomes)
	}
	if outcomes[dirExpiry] != assistantwire.SelfCheckAutopullQuotaLimit {
		t.Fatalf("dirExpiry outcome = %q, want quota_limit (all=%+v)", outcomes[dirExpiry], outcomes)
	}

	// Clearing blocker on todo-blocked exposes its quota_limit; advancing clock past resetAt auto-unblocks dirExpiry & dirBlocked.
	delete(st.blockers, "todo-blocked")
	now = base.Add(time.Minute)
	_ = svc.AutopullTick(ctx)
	w = httptest.NewRecorder()
	svc.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/self-check?hours=24&lang=en", nil))
	var rep2 assistantwire.SelfCheckReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep2); err != nil {
		t.Fatal(err)
	}
	for _, d := range rep2.AutopullStatus.Directions {
		outcomes[string(d.DirectionID)] = d.LastOutcome
	}
	if outcomes[dirBlocked] != assistantwire.SelfCheckAutopullQuotaLimit {
		t.Fatalf("unblocked todo-blocked outcome = %q, want quota_limit (all=%+v)", outcomes[dirBlocked], outcomes)
	}

	now = resetAt.Add(time.Minute)
	mu.Lock()
	woken = nil
	mu.Unlock()
	if got := svc.AutopullTick(ctx); got < 2 {
		t.Fatalf("tick after resetAt woken = %d, want >= 2", got)
	}
	mu.Lock()
	gotWoken := slices.Clone(woken)
	mu.Unlock()
	if !slices.Contains(gotWoken, dirExpiry) || !slices.Contains(gotWoken, dirBlocked) {
		t.Fatalf("expected dirExpiry and dirBlocked to wake after resetAt, got %v", gotWoken)
	}
}
