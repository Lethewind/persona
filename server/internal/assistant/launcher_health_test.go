//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A round checks every launcher once per interval; one that fails a known way, with no repair configured, is blocked;
// agents_list shows it, and agent_start goes to a machine where it works (the directory follows the home).
func TestLauncherHealthRoundAndDetour(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.checks["server/work"] = proto.LauncherCheck{Error: "90 秒内没有回答"} // a first timeout: not repaired yet, not used either
	ctx := context.Background()
	s.models().HealthRound(ctx, true)
	r := healthState(s, "l4", "work")
	if r.State != models.HealthBlocked || r.Kind != models.ErrKindModelRoute || !strings.Contains(r.BlockedReason, "no repair agent") || r.Source != "check" {
		t.Fatalf("l4: %+v", r)
	}
	if ok := healthState(s, "box", "work"); ok.State != models.HealthOK || ok.Model != "m" {
		t.Fatalf("box: %+v", ok)
	}
	if r := healthState(s, "server", "work"); r.State != models.HealthFailing || r.Kind != models.ErrKindTimeout || len(f.starts) != 0 {
		t.Fatalf("server: %+v (starts %v)", r, f.starts)
	}
	n := len(f.checked)
	s.models().HealthRound(ctx, true)
	if len(f.checked) != n {
		t.Fatalf("checked again within the interval: %v", f.checked[n:])
	}
	if len(f.pushes) != 0 {
		t.Fatalf("pushed: %+v", f.pushes)
	}

	list := s.describeAgents(ctx, "all", "", "")
	if !strings.Contains(list, "machine=l4 launcher=work · blocked · model_route") || !strings.Contains(list, "machine=server launcher=work · failing · timeout") ||
		strings.Contains(list, "machine=box") {
		t.Fatalf("agents_list:\n%s", list)
	}
	res, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"l4","cwd":"/home/me/code/app","prompt":"修 CI"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.starts) != 1 || f.starts[0]["cwd"] != "/Users/me/code/app" || !strings.Contains(res, "runs on box instead") {
		t.Fatalf("start %v: %s", f.starts, res)
	}
	// `work` is the configured default, so it stays with its blocked record: the next Start uses it.
	var kept struct {
		Launchers []models.LauncherWithHealth `json:"launchers"`
	}
	if err := json.Unmarshal(getJSON(t, s, "/api/v1/machines/l4/launchers"), &kept); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(kept.Launchers, func(l models.LauncherWithHealth) bool { return l.Name == "work" })
	if i < 0 || kept.Launchers[i].Health == nil || kept.Launchers[i].Health.State != models.HealthBlocked {
		t.Fatalf("the configured default lost its reason: %+v", kept.Launchers)
	}
	if body := getJSON(t, s, "/api/v1/launchers/health?state=blocked"); !strings.Contains(string(body), `"machine":"l4"`) || strings.Contains(string(body), `"machine":"box"`) {
		t.Fatalf("health: %s", body)
	}

	// Fixed by hand: the next check (forced here) makes it usable again, and the picker offers it again.
	delete(f.checks, "l4/work")
	postJSON(t, s, "/api/v1/launchers/health/check?machine=l4&launcher=work")
	if r := healthState(s, "l4", "work"); r.State != models.HealthOK || r.BlockedReason != "" || r.Fails != 0 {
		t.Fatalf("after the fix: %+v", r)
	}
	if names := launcherNamesAt(t, s, "/api/v1/machines/l4/launchers"); !slices.Contains(names, "work") {
		t.Fatalf("picker still hides the fixed launcher: %v", names)
	}
}

// pointDefaultAt makes name the launcher Model settings › Agents runs with no pick, and makes sure the machine lists
// it: every other launcher is then one the pickers may hide.
func pointDefaultAt(t *testing.T, s *Service, f *fakeHub, name string) {
	t.Helper()
	f.mu.Lock()
	if !slices.ContainsFunc(f.launcherList, func(l proto.Launcher) bool { return l.Name == name }) {
		f.launcherList = append(f.launcherList, proto.Launcher{Name: name})
	}
	f.mu.Unlock()
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher." + name})
}

// unavailableAt is what GET path lists off (`unavailable`), by name, asked in lang.
func unavailableAt(t *testing.T, s *Service, path, lang string) map[string]models.UnavailableLauncher {
	t.Helper()
	var body struct {
		Unavailable []models.UnavailableLauncher `json:"unavailable"`
	}
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Accept-Language", lang)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	out := map[string]models.UnavailableLauncher{}
	for _, u := range body.Unavailable {
		out[u.Name] = u
	}
	return out
}

// Off unless hub.json turns it on: no checks, no repairs; a failed start still counts.
func TestLauncherHealthOffByDefault(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.hello.Agents.LauncherHealth.Enabled = nil
	f.hello.Agents.LauncherHealth.Repair.Skill = "agent-cli-setup"
	s.models().HealthRound(context.Background(), true)
	if len(f.checked) != 0 || len(f.starts) != 0 || len(s.models().HealthRecords(context.Background(), "", "")) != 0 {
		t.Fatalf("checked %v, starts %v", f.checked, f.starts)
	}
	f.mu.Lock()
	f.checks["box/work"] = proto.LauncherCheck{Error: "90 秒内没有回答"} // the follow-up check fails too
	f.failStart = errors.New("session.start: context deadline exceeded")
	f.mu.Unlock()
	if _, err := s.runTool(context.Background(), "server", "conv9", "agent_start", json.RawMessage(`{"machine":"box","cwd":"/Users/me/x","prompt":"hi"}`)); err == nil {
		t.Fatal("started")
	}
	if r := healthState(s, "box", "work"); r.Fails == 0 || r.State != models.HealthFailing {
		t.Fatalf("not recorded: %+v", r)
	}
}

// Without a node that can update it, and with a repair skill configured, an agent on the assistant's machine gets the
// broken launchers (on a quiet todo); once it stops they are checked again: fixed, or blocked with what it said.
func TestLauncherHealthRepairAgent(t *testing.T) {
	for _, fixed := range []bool{true, false} {
		s, f := launcherHealthHub(t)
		f.hello.Agents.LauncherHealth.Repair.Skill = "agent-cli-setup"
		ctx := context.Background()
		s.models().HealthRound(ctx, true)
		r := healthState(s, "l4", "work")
		if r.State != models.HealthRepairing || r.Repair == nil || r.Repair.Action != "agent" || len(f.starts) != 1 {
			t.Fatalf("repairing: %+v, starts %v", r, f.starts)
		}
		start := f.starts[0]
		prompt, _ := start["prompt"].(string)
		if start["cwd"] != "/home/me" || start["launcher"] != "work" || start["permission_mode"] != "bypassPermissions" || !strings.Contains(prompt, "agent-cli-setup") ||
			!strings.Contains(prompt, "Bare Claude model name") || !strings.Contains(prompt, "ssh l4-ssh") {
			t.Fatalf("repair start: %v", start)
		}
		todo := onlyTodo(s)
		if !todo.Quiet || todo.Origin != "" || len(todo.Agents) != 1 || todo.Agents[0].MachineID != "server" {
			t.Fatalf("todo: %+v", todo)
		}
		// Not before it has had a moment, nor while it works.
		f.mu.Lock()
		f.sessions["server"] = []proto.Session{{SessionID: "s1", MachineID: "server", State: proto.StateWorking, Status: proto.StatusWorking}}
		f.mu.Unlock()
		s.models().FollowRepairs(ctx, s.models().HealthConfig(ctx))
		if healthState(s, "l4", "work").State != models.HealthRepairing {
			t.Fatal("followed too early")
		}
		s.models().HealthState().Mu.Lock()
		s.models().HealthState().Repairs["l4"].StartedAt = time.Now().Add(-3 * time.Minute)
		s.models().HealthState().Mu.Unlock()
		s.models().FollowRepairs(ctx, s.models().HealthConfig(ctx))
		if healthState(s, "l4", "work").State != models.HealthRepairing {
			t.Fatal("followed while it works")
		}
		f.mu.Lock()
		f.sessions["server"] = []proto.Session{{SessionID: "s1", MachineID: "server", State: proto.StateUnread, Status: proto.StatusIdle, LastText: "reconfigured the gateway"}}
		if fixed {
			delete(f.checks, "l4/work")
		}
		f.mu.Unlock()
		s.models().FollowRepairs(ctx, s.models().HealthConfig(ctx))
		r = healthState(s, "l4", "work")
		if fixed && (r.State != models.HealthOK || r.Repair == nil || !r.Repair.OK) {
			t.Fatalf("fixed: %+v", r)
		}
		if !fixed && (r.State != models.HealthBlocked || !strings.Contains(r.BlockedReason, "reconfigured the gateway")) {
			t.Fatalf("not fixed: %+v", r)
		}
		if len(s.models().HealthState().Repairs) != 0 || len(f.pushes) != 0 {
			t.Fatalf("repairs left %v, pushes %v", s.models().HealthState().Repairs, f.pushes)
		}
	}
}

// A start that fails counts against the launcher there (a check follows to confirm); a dropped link does not.
func TestLauncherHealthRecordsFailedStarts(t *testing.T) {
	s, f := launcherHealthHub(t)
	delete(f.checks, "l4/work")
	f.checks["box/work"] = proto.LauncherCheck{Error: "90 秒内没有回答"}
	f.failStart = errors.New("session.start: context deadline exceeded")
	ctx := context.Background()
	if _, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"box","cwd":"/Users/me/x","prompt":"hi"}`)); err == nil {
		t.Fatal("started")
	}
	waitFor(t, "the follow-up check", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.checked) > 0
	})
	waitFor(t, "the record", func() bool { r := healthState(s, "box", "work"); return r.Source == "check" && r.Fails == 2 })
	if r := healthState(s, "box", "work"); r.State != models.HealthFailing || r.Kind != models.ErrKindTimeout {
		t.Fatalf("%+v", r)
	}
	s.models().RecordStartFailure(ctx, "l4", "work", fmt.Errorf("session.start: %w", rpc.ErrClosed))
	if _, ok := s.models().LauncherHealth(ctx, "l4", "work"); ok {
		t.Fatal("a dropped link counted")
	}
}

// A task planned on a machine whose launcher does not work there is put on one where it does, and says why.
func TestLauncherHealthMovesPlannedTasks(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	f.checks["server/work"] = proto.LauncherCheck{Error: "90 秒内没有回答"}
	ctx := context.Background()
	s.models().HealthRound(ctx, true)
	res, err := s.toolTaskPlan(ctx, "conv9", json.RawMessage(`{"tasks":[{"title":"修 CI","permission":"bypassPermissions","prompt":"修 CI","machine":"l4","cwd":"~/code/app","launcher":"work",
		"readonly":false,"user_requested":false,"machine_policy":"flexible","why":"代码在那"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	id := regexp.MustCompile(`plan_[0-9a-f]+`).FindString(res)
	p, err := s.loadPlan(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if task := p.Tasks[0]; task.Machine != "box" || task.Cwd != "/Users/me/code/app" || !strings.Contains(task.Why, "failed its health check on l4") {
		t.Fatalf("task: %+v", task)
	}
}

// A refusal on the detour happens before any session starts, so the placement
// records the attempted detour target as failed with no confirmed choice.
func TestAgentStartRecordsRefusedHealthDetour(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.checks["server/work"] = proto.LauncherCheck{Error: "unavailable"}
	s.models().HealthRound(ctx, true)
	s.devs = &resourceDevs{
		fleetDevs: newFleetDevs(),
		machines:  map[string]*proto.Machine{"box": admissionMachine(8)},
		samples:   map[string]*proto.MetricSample{"box": admissionSample(99, 16<<30, 2<<30, 1)},
	}
	_, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"l4","cwd":"/home/me/code/app","prompt":"Check CI"}`))
	if !isAdmissionDenied(err) || len(f.starts) != 0 {
		t.Fatalf("expected admission refusal on the detour, got %v, starts %v", err, f.starts)
	}
	p := onlyStoredPlacement(t, s.store().(models.SettingsPrefixStore))
	checkPlacementGolden(t, &p, "v1 enforce l4 ->  (assistant-tasks.admission_load) | l4 launcher_unhealthy | server launcher_unhealthy | box assistant-tasks.admission_load health=0")
	if p.Status != placementStatusFailed || p.Target != "box" || p.Choice != "" || p.SessionID != "" || p.Error == "" {
		t.Fatalf("refused health detour placement = %+v, want failed targeting box with empty choice/session", p)
	}
}

func TestAgentStartDetourRecomputesLauncherPermission(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.zshrc = map[string][]proto.Launcher{
		"l4":     {{Name: "work", Agent: "claude"}},
		"server": {{Name: "work", Agent: "codex"}},
		"box":    {{Name: "work", Agent: "claude"}},
	}
	ctx := context.Background()
	s.models().HealthRound(ctx, true) // l4/work is blocked, so the start moves to box.
	res, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"l4","cwd":"/home/me/code/app","prompt":"修 CI"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res, "runs on server instead") || len(f.starts) != 1 {
		t.Fatalf("start was not detoured: %v, %s", f.starts, res)
	}
	if got := f.starts[0]["permission_mode"]; got != nil {
		t.Fatalf("detour to Codex inherited Claude permission %v", got)
	}
}

// A start aimed at a machine whose launcher has a failing record probes that machine once on the spot: when the
// launcher works now (fixed since the record), the record is cleared and the start stays on the asked machine (#2018).
func TestLauncherHealthRecheckClearsStaleRecord(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	s.models().HealthRound(ctx, true) // l4/work fails and is blocked
	if r := healthState(s, "l4", "work"); !r.Unusable() {
		t.Fatalf("seed record: %+v", r)
	}
	delete(f.checks, "l4/work") // the launcher was fixed after the record was written
	n := len(f.checked)
	res, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"l4","cwd":"/home/me/code/app","prompt":"修 CI"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.checked) != n+1 || f.checked[n] != "l4/work" {
		t.Fatalf("on-demand check: %v", f.checked[n:])
	}
	if r := healthState(s, "l4", "work"); r.State != models.HealthOK || r.Fails != 0 || r.Source != "check" {
		t.Fatalf("record not cleared: %+v", r)
	}
	if len(f.starts) != 1 || f.starts[0]["cwd"] != "/home/me/code/app" {
		t.Fatalf("the start did not stay on l4: %v", f.starts)
	}
	if strings.Contains(res, "runs on") {
		t.Fatalf("the start was rerouted: %s", res)
	}
}

// An on-demand probe that still fails leaves the record untouched and the start reroutes as before; a second start
// within healthRecheckThrottle trusts that answer and does not probe again. A machine that cannot answer the probe
// gives no result and reroutes the same way.
func TestLauncherHealthRecheckThrottleAndFailure(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.checks["server/work"] = proto.LauncherCheck{Error: "90 秒内没有回答"} // box is the only healthy alternative
	s.models().HealthRound(ctx, true)
	before := healthState(s, "l4", "work")
	n := len(f.checked)
	res, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"l4","cwd":"/home/me/code/app","prompt":"修 CI"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.checked) != n+1 || f.checked[n] != "l4/work" {
		t.Fatalf("on-demand check: %v", f.checked[n:])
	}
	if len(f.starts) != 1 || f.starts[0]["cwd"] != "/Users/me/code/app" || !strings.Contains(res, "runs on box instead") {
		t.Fatalf("not rerouted: starts %v, answer %s", f.starts, res)
	}
	if r := healthState(s, "l4", "work"); r.CheckedAt != before.CheckedAt || r.Fails != before.Fails || r.State != before.State {
		t.Fatalf("the failed probe changed the record: before %+v, after %+v", before, r)
	}

	// Throttled: the next start does not probe again but still reroutes.
	n = len(f.checked)
	if _, err := s.runTool(ctx, "server", "conv10", "agent_start", json.RawMessage(`{"machine":"l4","cwd":"/home/me/code/app","prompt":"再修"}`)); err != nil {
		t.Fatal(err)
	}
	if len(f.checked) != n {
		t.Fatalf("probed again within the throttle: %v", f.checked[n:])
	}
	if len(f.starts) != 2 {
		t.Fatalf("starts: %v", f.starts)
	}

	// The node can no longer answer: the probe gives no result and the detour still moves the start to a healthy one.
	l4 := f.devices[1]
	f.mu.Lock()
	delete(f.sessions, "l4")
	f.mu.Unlock()
	s.models().HealthState().Mu.Lock()
	delete(s.models().HealthState().RecheckAt, models.HealthKey("l4", "work"))
	s.models().HealthState().Mu.Unlock()
	if _, got, checked := s.models().RecheckLauncherNow(ctx, "l4", "work"); !checked || got {
		t.Fatalf("want no answer from the gone machine, got checked=%v got=%v", checked, got)
	}
	alt, _, moved := s.models().HealthDetour(ctx, l4, "work")
	if !moved || alt.ID != "box" {
		t.Fatalf("unreachable detour: moved=%v alt=%s", moved, alt.ID)
	}
}

func postJSON(t *testing.T, s *Service, path string) []byte {
	t.Helper()
	w := serve(s, "POST", path, "")
	if w.Code != 200 {
		t.Fatalf("POST %s: %d %s", path, w.Code, w.Body)
	}
	return w.Body.Bytes()
}

// A start the node turned down before running the launcher (a directory that is not there, a coded refusal of the
// request) says nothing about the launcher: it is not recorded, and a planned task is not moved off the machine for it
// (#3790). A failure of the run itself, or the machine not able to run it now, still counts.
func TestLauncherHealthIgnoresRefusedStarts(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	delete(f.checks, "l4/work")
	ctx := context.Background()
	for _, err := range []error{
		&rpc.Error{Message: "directory /home/me/nope does not exist"},
		fmt.Errorf("session.start: %w", &rpc.Error{Message: `unknown permission mode "yolo"`}),
		&rpc.Error{Message: "invalid model"},
		&rpc.Error{Code: "codex_needs_prompt", Message: "新建 Codex 会话要连第一条消息一起发"},
		&rpc.Error{Code: proto.CodeNodeOutdated, Message: "node too old"},
		&rpc.Error{Code: "ultracode_unsupported", Message: "Claude Code 版本太旧"},
		&rpc.Error{Code: "readonly_unsupported", Message: "This launcher cannot enforce read-only mode"},
		&rpc.Error{Code: proto.CodeDirectoryUntypable, Message: "a directory name with a tab"},
		&rpc.Error{Code: proto.CodeDirectoryMissing, Message: "missing directory"},
		&rpc.Error{Code: proto.CodeDirectoryUnavailable, Message: "unavailable directory"},
	} {
		s.models().RecordStartFailure(ctx, "l4", "work", err)
		if r, ok := s.models().LauncherHealth(ctx, "l4", "work"); ok {
			t.Fatalf("%v counted against the launcher: %+v", err, r)
		}
	}
	for _, err := range []error{
		&rpc.Error{Message: "wait for claude session: context deadline exceeded"},
		&rpc.Error{Code: "engine_missing", Message: "herdr is not running"},
		&rpc.Error{Code: "runtime_away", Message: "runtime not connected"},
		errors.New("session.start: context deadline exceeded"),
	} {
		if models.StartRefused(err) {
			t.Fatalf("%v read as a refused request", err)
		}
	}

	f.setFailStart(&rpc.Error{Message: "directory /home/me/nope does not exist"})
	s.startPlanTask("plan_x", "conv1", 0, PlanTask{Title: "修 CI", Prompt: "修 CI", Machine: "l4", Cwd: "/home/me/nope", Launcher: "work", Permission: "bypassPermissions"}, false)
	f.mu.Lock()
	starts := append([]map[string]any(nil), f.starts...)
	checked := len(f.checked)
	f.mu.Unlock()
	if len(starts) != 1 || checked != 0 {
		t.Fatalf("a bad directory was retried elsewhere or checked: starts %v, checks %d", starts, checked)
	}
	if r, ok := s.models().LauncherHealth(ctx, "l4", "work"); ok {
		t.Fatalf("recorded: %+v", r)
	}
}

// A launcher health save that the database does not answer gives up at historyTimeout: the health lock, which every
// start and readiness check takes, is not held for good (#5467).
func TestLauncherHealthSaveIsBounded(t *testing.T) {
	shortHistoryTimeout(t, 100*time.Millisecond)
	m := newFleetMem() // a database whose launcher health setting never answers a write
	ft := newFleetTestOn(t, &fleetOver{fleetMem: m, putSetting: func(ctx context.Context, key string, v any) error {
		if key == models.LaunchersHealthKey {
			<-ctx.Done()
			return ctx.Err()
		}
		return m.PutSetting(ctx, key, v)
	}})
	s := ft.s
	done := make(chan models.LauncherHealth, 1)
	go func() {
		done <- s.models().RecordHealth(context.Background(), "mac", "claude", models.HealthResult{Ok: true, Source: "check"})
	}()
	select {
	case r := <-done:
		if r.State != models.HealthOK {
			t.Fatalf("record = %+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("recording a launcher's health waits for the database for good")
	}
	got := make(chan bool, 1)
	go func() { _, ok := s.models().LauncherHealth(context.Background(), "mac", "claude"); got <- ok }()
	select {
	case ok := <-got:
		if !ok {
			t.Fatal("the record is not kept in memory when it could not be saved")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reading launcher health waits behind the stuck save")
	}
}

// #24277: a default launcher a sign-in check found signed out leaves New Agent's launchers for unavailable, a signed-in
// one of its kind is the default and any start that names none runs it, saying so; words alone hide nothing, a start
// that names it is refused, and with launcher health off the rounds still check it, so signing in brings it back.
func TestSignedOutDefaultLeavesThePickersUntilSignIn(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx, path := context.Background(), "/api/v1/machines/worker/launchers"
	f.mu.Lock()
	f.sessions["worker"], f.hello.Agents.LauncherHealth.Enabled = nil, nil
	f.devices = []Device{{ID: "worker", Name: "Worker", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.50"}}
	f.zshrc = map[string][]proto.Launcher{"worker": {{Name: "claude", Source: "builtin"}, {Name: "aster", Source: "path"}}}
	f.checks = map[string]proto.LauncherCheck{"worker/claude": {Agent: "claude", NotLoggedIn: true, Error: "not logged in"}}
	f.mu.Unlock()
	pointDefaultAt(t, s, f, "claude")
	shows := func(want string) {
		var body struct{ Default map[string]string }
		if err := json.Unmarshal(getJSON(t, s, path), &body); err != nil || body.Default["provider"] != want ||
			slices.Contains(launcherNamesAt(t, s, path), "claude") != (want == "claude") || (unavailableAt(t, s, path, "en")["claude"].Code == "") == (want == "aster") {
			t.Fatalf("want default %s: %v %v %v", want, body.Default, launcherNamesAt(t, s, path), err)
		}
	}
	s.models().RecordHealth(ctx, "worker", "claude", models.HealthResult{Agent: "claude", Err: "Not logged in · Please run /login", Source: models.HealthSourceStart})
	shows("claude") // the words alone
	editHealth(s, "worker", "claude", func(r *models.LauncherHealth) { r.CheckedAt = time.Now().Add(-models.HealthNotLoggedInRecheck) })
	s.models().HealthRound(ctx, true)
	probes := checkedCount(f, "worker/claude")
	shows("aster")
	nctx, note := models.WithLauncherNote(ctx)
	if params, err := s.AgentStartParams(nctx, AgentStartParams{MachineID: "worker", Params: map[string]any{"cwd": "/home/me", "launcher": ""}}); err != nil || params["launcher"] != "aster" || !strings.Contains(*note, "aster") {
		t.Fatalf("New Agent kept the default: %v %q %v", params, *note, err)
	}
	if res, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"worker","cwd":"/home/me","prompt":"hi"}`)); err != nil || startsOf(f)[0]["launcher"] != "aster" || !strings.Contains(res, "aster") {
		t.Fatalf("an agent's start ran %v, said %q (%v)", startsOf(f), res, err)
	}
	if _, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"worker","cwd":"/home/me","prompt":"hi","launcher":"claude"}`)); err == nil {
		t.Fatalf("an agent's start named the signed-out launcher and ran: %v", startsOf(f))
	}
	if s.models().HealthRound(ctx, true); checkedCount(f, "worker/claude") != probes {
		t.Fatal("checked again within healthNotLoggedInRecheck")
	}
	f.mu.Lock()
	f.checks["worker/claude"] = proto.LauncherCheck{OK: true, Agent: "claude", Model: "claude-opus-5-5"} // signed in
	f.mu.Unlock()
	editHealth(s, "worker", "claude", func(r *models.LauncherHealth) { r.CheckedAt = time.Now().Add(-models.HealthNotLoggedInRecheck) })
	s.models().HealthRound(ctx, true)
	shows("claude")
}

func TestMachinesListExcludesNotLoggedInFromFailingLaunchers(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.mu.Lock()
	f.devices = []Device{
		{ID: "worker", Name: "Worker", Home: "/home/me", Online: true, Reachable: true},
	}
	f.mu.Unlock()
	s.devs = newFleetDevs()

	s.models().RecordHealth(ctx, "worker", "claude", models.HealthResult{Agent: "claude", NotLoggedIn: true, Err: "not logged in", Source: models.HealthSourceCheck})
	snaps, _, _, err := s.collectMachineSnapshots(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 1 {
		t.Fatalf("snaps = %d", len(snaps))
	}
	if len(snaps[0].Summary().FailingLaunchers) != 0 {
		t.Fatalf("FailingLaunchers included not_logged_in: %+v", snaps[0].Summary().FailingLaunchers)
	}
	failed, _ := snaps[0].Facts().FailingLaunchers().Value().([]models.LauncherHealth)
	if len(failed) != 0 {
		t.Fatalf("facts.FailingLaunchers included not_logged_in: %+v", failed)
	}
}

// A Claude start whose pre-start auth probe authoritatively reported signed-out (node/claude_start_signin.go)
// is the launcher's sign-in, recorded as auth from its code, whatever language the node's words are in, never
// set aside as a stalled start; another launcher may still work, and a task keeps the code for the hub to word.
func TestClaudeSignInStartCountsAsAuth(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		release := make(chan struct{})
		f.onCheck = func(*fakeHub) { <-release } // the start's record, before the check it calls for replaces it
		err := fmt.Errorf("session.start: %w", &rpc.Error{Code: proto.CodeClaudeNotLoggedIn,
			Message: "这台电脑上的 Claude Code 启动入口「claude」还没有登录，Agent 没有启动。请在这台电脑的终端里使用该启动入口运行 `claude auth login` 登录，再重新启动 Agent。"}) // i18n-ignore: a node's words in its default language
		if models.StartStalled(err) || models.StartRefused(err) || !launcherSpecificFailure(err) {
			t.Fatalf("stalled %v, refused %v, launcher's %v", models.StartStalled(err), models.StartRefused(err), launcherSpecificFailure(err))
		}
		if code, _ := models.CodedStartRefusal(err); code != proto.CodeClaudeNotLoggedIn {
			t.Fatalf("task code %q", code)
		}
		s.models().RecordStartFailure(ctx, "l4", "work", err)
		synctest.Wait()
		if r := healthState(s, "l4", "work"); r.Kind != models.ErrKindAuth || r.Source != models.HealthSourceStart || r.State == models.HealthOK {
			t.Fatalf("recorded %+v", r)
		}
		close(release)
		synctest.Wait()
	})
}

// A Codex start that met its sign-in screen (node/codex_start.go) is the launcher's sign-in: recorded as auth from its
// code, whatever language the node's words are in, never set aside as a stalled start; another launcher may still work,
// and a task keeps the code for the hub to word.
func TestCodexSignInStartCountsAsAuth(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		release := make(chan struct{})
		f.onCheck = func(*fakeHub) { <-release } // the start's record, before the check it calls for replaces it
		err := fmt.Errorf("session.start: %w", &rpc.Error{Code: proto.CodeCodexNotLoggedIn,
			Message: "电脑上的 Codex 还没登录：它打开后停在登录界面，Agent 没有启动。\n› 1. Sign in with ChatGPT"}) // i18n-ignore: a node's words in its default language
		if models.StartStalled(err) || models.StartRefused(err) || !launcherSpecificFailure(err) {
			t.Fatalf("stalled %v, refused %v, launcher's %v", models.StartStalled(err), models.StartRefused(err), launcherSpecificFailure(err))
		}
		if code, _ := models.CodedStartRefusal(err); code != proto.CodeCodexNotLoggedIn {
			t.Fatalf("task code %q", code)
		}
		s.models().RecordStartFailure(ctx, "l4", "work", err)
		synctest.Wait()
		if r := healthState(s, "l4", "work"); r.Kind != models.ErrKindAuth || r.Source != models.HealthSourceStart || r.State == models.HealthOK {
			t.Fatalf("recorded %+v", r)
		}
		close(release)
		synctest.Wait()
	})
}

// An agy start whose bounded registration wait expired after the tab was opened and the command typed (#24107) is a
// failure of that launcher/runtime on the computer (the embedded Antigravity runtime package may be missing), not a
// pre-run request refusal: the code names a timeout for launcher health, the start is recorded against the launcher
// health, and another launcher on the same computer stays a retry suggestion. The task keeps the agy_start_timeout
// code for the hub to word in the user's language.
func TestAgyStartTimeoutCountsAsLauncherTimeout(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		release := make(chan struct{})
		f.onCheck = func(*fakeHub) { <-release } // the start's record, before the check it calls for replaces it
		err := fmt.Errorf("session.start: %w", &rpc.Error{Code: proto.CodeAgyStartTimeout,
			Message: "Antigravity opened a terminal tab on this computer and the start command was typed, but its agent did not register in time, so the start failed. Check the Antigravity runtime in that terminal, then try again.\nthis personad carries no Antigravity runtime package (built without go generate ./internal/runtimepkg)"})
		if models.StartStalled(err) || models.StartRefused(err) {
			t.Fatalf("agy start timeout must be a launcher/runtime failure, not a stalled or pre-run refusal: stalled=%v refused=%v", models.StartStalled(err), models.StartRefused(err))
		}
		if kind := models.CodedLauncherErrorKind(err); kind != models.ErrKindTimeout {
			t.Fatalf("CodedLauncherErrorKind = %q, want %q", kind, models.ErrKindTimeout)
		}
		if !launcherSpecificFailure(err) {
			t.Fatal("agy start timeout must count as a launcher-specific failure so another launcher is suggested")
		}
		if code, _ := models.CodedStartRefusal(err); code != proto.CodeAgyStartTimeout {
			t.Fatalf("task code %q, want %q", code, proto.CodeAgyStartTimeout)
		}
		s.models().RecordStartFailure(ctx, "l4", "work", err)
		synctest.Wait()
		if r := healthState(s, "l4", "work"); r.Kind != models.ErrKindTimeout {
			t.Fatalf("recorded kind = %q, want %q (full %+v)", r.Kind, models.ErrKindTimeout, r)
		}
		if r := healthState(s, "l4", "work"); r.Source != models.HealthSourceStart || r.State == models.HealthOK {
			t.Fatalf("recorded source/state = %v/%v", r.Source, r.State)
		}
		close(release)
		synctest.Wait()
	})
}
