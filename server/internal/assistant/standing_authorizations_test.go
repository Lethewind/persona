//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStandingAuthorizationSettingStillRequiresApprovalWhenSwitchOn(t *testing.T) {
	database, f := taskRecoveryDatabase(t), newFakeHub().withMachine()
	f.hello.Assistant.AutoApproveReversibleSettings = true
	s := newServiceOn(t, f, database)
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "conv1", "server" })
	requireReversibleApproval(t, s, standingAuthorizationsKey, string(standingJSON(t, StandingAuthorizations{Authorizations: []StandingAuthorization{standingRegistryGrant()}})), false)
	if list, err := s.standingAuthorizations(context.Background()); err != nil || list.Revision != 0 || len(list.Authorizations) != 0 {
		t.Fatalf("declined standing authorization changed: %+v %v", list, err)
	}
}

func TestStandingAuthorizationRegistryDatabaseAndRoutes(t *testing.T) {
	ctx, database := context.Background(), taskRecoveryDatabase(t)
	s := newServiceOn(t, newFakeHub().withMachine(), database)
	if before, err := s.standingAuthorizations(ctx); err != nil || before.Revision != 0 || len(before.Authorizations) != 0 {
		t.Fatalf("fresh registry: %+v %v", before, err)
	}
	grant := standingRegistryGrant()
	grant.GrantedAt = time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC)
	start := time.Now().Add(-time.Second)
	change, err := s.setStandingAuthorizations(ctx, standingJSON(t, StandingAuthorizations{Authorizations: []StandingAuthorization{grant}}))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := change.apply(ctx); err != nil || !strings.Contains(out, `"revision":1`) {
		t.Fatalf("save: %s %v", out, err)
	}
	list, err := s.standingAuthorizations(ctx)
	if err != nil || len(list.Authorizations) != 1 || list.Revision != 1 {
		t.Fatalf("read after save: %+v %v", list, err)
	}
	if unchanged, err := s.setStandingAuthorizations(ctx, standingJSON(t, list)); err != nil || unchanged.apply != nil {
		t.Fatalf("unchanged list asks again: %+v %v", unchanged, err)
	}
	stored := list.Authorizations[0]
	if stored.ID == "" || stored.GrantedAt.Before(start) || stored.GrantedAt.Equal(grant.GrantedAt) {
		t.Fatalf("server identity/time: %+v", stored)
	}
	f := newFakeHub().withMachine()
	f.sessions["box"] = nil
	mockGitStatusRoot(f, "/code/example/server", "/code/example")
	s2 := newServiceOn(t, f, database)
	if got, err := s2.standingAuthorizations(ctx); err != nil || !reflect.DeepEqual(list, got) {
		t.Fatalf("restart: %+v %v", got, err)
	}
	for _, c := range []struct {
		machine, cwd string
		count        int
	}{{"box", "/code/example", 1}, {"box", "/code/example/server", 1}, {"box", "/code/example-copy", 0}, {"elsewhere", "/code/example", 0}, {"box", "/code/other", 0}, {"box", "~/code/example", 0}} {
		if got, err := s2.standingForDirectory(ctx, c.machine, c.cwd); err != nil || len(got) != c.count {
			t.Errorf("match %s %s: %+v %v", c.machine, c.cwd, got, err)
		}
	}
	base := "/api/v1/assistant/standing-authorizations"
	if w := serve(s2, "GET", base, ""); w.Code != 200 || !strings.Contains(w.Body.String(), stored.ID) {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	for _, req := range []struct{ method, uri string }{{"GET", base}, {"DELETE", base + "/" + stored.ID}} {
		r, w := httptest.NewRequest(req.method, req.uri, nil), httptest.NewRecorder()
		r.Header.Set(RoleHeader, "answer")
		s2.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("limited role %s: %d %s", req.method, w.Code, w.Body)
		}
	}
	for range 2 {
		if w := serve(s2, "DELETE", base+"/"+stored.ID, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"revision":2`) {
			t.Fatalf("revoke/retry: %d %s", w.Code, w.Body)
		}
	}
	if got, _ := s.standingForDirectory(ctx, "box", "/code/example"); len(got) != 0 {
		t.Fatal("old manager cached revoked grant")
	}
	if w := serve(s, "GET", base, ""); !strings.Contains(w.Body.String(), `"authorizations":[]`) {
		t.Fatalf("empty list: %s", w.Body)
	}
}

func TestStandingAuthorizationSettingRequiresUserApproval(t *testing.T) {
	ctx, yes, no := context.Background(), true, false
	for _, c := range []struct {
		name   string
		answer proto.Resolution
		saved  bool
	}{{"user approves", proto.Resolution{Allow: &yes}, true}, {"user refuses", proto.Resolution{Allow: &no}, false}, {"assistant cannot approve", proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}, false}, {"dismissed", proto.Resolution{Dismiss: true}, false}} {
		t.Run(c.name, func(t *testing.T) {
			s := newServiceOn(t, newFakeHub().withMachine(), taskRecoveryDatabase(t))
			setSettings(t, s, func(v *Settings) { v.Main = "main-1" })
			args := standingJSON(t, map[string]any{"action": "set", "key": standingAuthorizationsKey, "value": StandingAuthorizations{Authorizations: []StandingAuthorization{standingRegistryGrant()}}})
			for _, caller := range []struct{ machine, session string }{{"server", "worker-1"}, {"box", "main-1"}} {
				if r := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: caller.machine, SessionID: caller.session, Arguments: args}); !r.IsError || !strings.Contains(r.Content[0].Text, "only the main conversation") {
					t.Fatalf("non-main: %+v", r)
				}
			}
			done := make(chan proto.ToolResult, 1)
			go func() {
				done <- s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: args})
			}()
			card, ok := awaitCard(s)
			if !ok || card.Kind != proto.IxPermission || !strings.Contains(card.Summary, "/code/example") || !strings.Contains(card.Summary, standingRegistryGrant().Quote) || !strings.Contains(card.Summary, "ci_green") {
				t.Fatalf("missing grant card/details: ok=%v card=%+v", ok, card)
			}
			if list, _ := s.standingAuthorizations(ctx); len(list.Authorizations) != 0 {
				t.Fatal("grant active before approval")
			}
			if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, c.answer)}); err != nil {
				t.Fatal(err)
			}
			if res := recvWithin(t, done, 5*time.Second, "setting did not finish"); res.IsError {
				t.Fatalf("setting: %+v", res)
			}
			if list, err := s.standingAuthorizations(ctx); err != nil || (len(list.Authorizations) > 0) != c.saved {
				t.Fatalf("save: %+v %v", list, err)
			}
		})
	}
}

func seedPendingStandingSecondGrant(t *testing.T, s *Service) (StandingAuthorizations, StandingAuthorizations) {
	t.Helper()
	ctx := context.Background()
	first, err := s.setStandingAuthorizations(ctx, standingJSON(t, StandingAuthorizations{Authorizations: []StandingAuthorization{standingRegistryGrant()}}))
	if err == nil {
		_, err = first.apply(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	before, _ := s.standingAuthorizations(ctx)
	next := standingRegistryGrant()
	next.Directory = "/code/another"
	return before, StandingAuthorizations{Revision: before.Revision, Authorizations: append(slices.Clone(before.Authorizations), next)}
}

type standingAtomicStore struct {
	*planMemStore
	moved bool
	err   error
}

func (s *standingAtomicStore) UpdateTaskPlanWithSettingRevision(context.Context, string, string, string, json.RawMessage, time.Time, *time.Time, string, int64) (bool, error) {
	return s.moved, s.err
}

func TestStandingRevisionAtomicAttemptDoesNotFallBack(t *testing.T) {
	store := &standingAtomicStore{planMemStore: &planMemStore{memStore: &memStore{}}}
	service := withKnowledge(&Service{})
	service.setStore(func() Store { return store })
	plan := &TaskPlan{ID: "plan", State: planStarted}
	moved, err := service.movePlanWithStandingRevision(t.Context(), plan, planOpen, nil, 1)
	if moved || err != nil {
		t.Fatalf("not-moved attempt = %v, %v; want a direct false return", moved, err)
	}
	store.err = errors.New("atomic write failed")
	moved, err = service.movePlanWithStandingRevision(t.Context(), plan, planOpen, nil, 1)
	if moved || !errors.Is(err, store.err) {
		t.Fatalf("failed attempt = %v, %v; want the atomic error", moved, err)
	}
}

func TestStandingAuthorizationStaleApprovalCannotRestoreRevocation(t *testing.T) {
	ctx, s := context.Background(), newServiceOn(t, newFakeHub().withMachine(), taskRecoveryDatabase(t))
	before, pending := seedPendingStandingSecondGrant(t, s)
	change, err := s.setStandingAuthorizations(ctx, standingJSON(t, pending))
	if err != nil {
		t.Fatal(err)
	}
	if w := serve(s, "DELETE", "/api/v1/assistant/standing-authorizations/"+before.Authorizations[0].ID, ""); w.Code != 200 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if _, err := change.apply(ctx); !errors.Is(err, errStandingConflict) {
		t.Fatalf("stale phone approval: %v", err)
	}
	if list, _ := s.standingAuthorizations(ctx); len(list.Authorizations) != 0 || list.Revision != 2 {
		t.Fatalf("stale approval restored grant: %+v", list)
	}
	if _, err := s.setStandingAuthorizations(ctx, standingJSON(t, pending)); !errors.Is(err, errStandingConflict) {
		t.Fatalf("stale revision: %v", err)
	}
}

func TestStandingAuthorizationConflictReportsDefinitelyNotApplied(t *testing.T) {
	ctx, s := context.Background(), newServiceOn(t, newFakeHub().withMachine(), taskRecoveryDatabase(t))
	// main-1 is listed, so its card is the prepared approval whose stale Allow answers 410 (#35410), not a one-shot ask.
	s.hub.(*fakeHub).setSessions("server", proto.Session{MachineID: "server", SessionID: "main-1", Assistant: true})
	before, pending := seedPendingStandingSecondGrant(t, s)
	var setting ownSetting
	for _, o := range s.ownSettings(t.Context()) {
		if o.Key == standingAuthorizationsKey {
			setting = o
		}
	}
	done := make(chan directionSettingCall, 1)
	go func() {
		text, err := s.ownSettingAction(ctx, ToolCall{MachineID: "server", SessionID: "main-1"}, setting, "set", standingJSON(t, pending))
		done <- directionSettingCall{text: text, isErr: err != nil}
	}()
	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("the standing authorization change did not wait for approval")
	}
	if w := serve(s, "DELETE", "/api/v1/assistant/standing-authorizations/"+before.Authorizations[0].ID, ""); w.Code != 200 {
		t.Fatalf("revoke while the card waits: %d %s", w.Code, w.Body)
	}
	if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: new(true)})}); !errors.Is(err, errNotPending) {
		t.Fatalf("stale standing resolve err = %v, want errNotPending", err)
	}
	if got := recvWithin(t, done, 5*time.Second, "the stale standing authorization approval did not finish"); got.isErr || !strings.Contains(got.text, "Nothing was applied") || strings.Contains(got.text, "uncertain") {
		t.Fatalf("stale standing authorization outcome = %+v", got)
	}
	if list, _ := s.standingAuthorizations(ctx); len(list.Authorizations) != 0 || list.Revision != 2 {
		t.Fatalf("stale approval restored a revoked grant: %+v", list)
	}
}

func TestStandingAuthorizationRejectsBroadOrMutatedGrants(t *testing.T) {
	for _, dir := range []string{"/", "/code/*", "/code/example/"} {
		grant := standingRegistryGrant()
		grant.Directory = dir
		if _, err := prepareStandingChange(StandingAuthorizations{}, StandingAuthorizations{Authorizations: []StandingAuthorization{grant}}, time.Now()); err == nil {
			t.Errorf("broad/ambiguous: %q", dir)
		}
	}
	grant := standingRegistryGrant()
	grant.ID, grant.GrantedAt = "sa_existing", time.Now()
	before := StandingAuthorizations{Revision: 1, Authorizations: []StandingAuthorization{grant}}
	grant.Actions = []string{"merge", "deploy-production"}
	if _, err := prepareStandingChange(before, StandingAuthorizations{Revision: 1, Authorizations: []StandingAuthorization{grant}}, time.Now()); err == nil {
		t.Fatal("existing grant silently expanded")
	}
}
func TestGoldenStandingAuthorizationSettingsDescription(t *testing.T) {
	golden(t, "standing_authorizations.settings_description", prompts.Tool("persona_settings").Description)
}

type unavailableStandingStore struct{ Store }

func (st unavailableStandingStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == standingAuthorizationsKey {
		return false, errors.New("authorization registry unavailable")
	}
	return st.Store.Setting(ctx, key, out)
}

func TestStandingAuthorizationReadFailureIsNotEmptyRegistry(t *testing.T) {
	s := newServiceOn(t, newFakeHub().withMachine(), unavailableStandingStore{Store: taskRecoveryDatabase(t)})
	if _, err := s.standingForDirectory(context.Background(), "box", "/code/example"); err == nil {
		t.Fatal("failed registry read treated as no grants")
	}
	for _, r := range []struct{ method, path string }{{"GET", "/api/v1/assistant/standing-authorizations"}, {"DELETE", "/api/v1/assistant/standing-authorizations/sa_example"}} {
		if w := serve(s, r.method, r.path, ""); w.Code != 503 {
			t.Fatalf("%s failed read: %d %s", r.method, w.Code, w.Body)
		}
	}
}
