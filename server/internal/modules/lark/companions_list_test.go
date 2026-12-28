package lark

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const companionPath = "/api/v1/assistant/feishu/companions"

func companionMux(t *testing.T, initial []CompanionBot) http.Handler {
	t.Helper()
	s := newTestService(t, newFakeHub())
	if initial != nil {
		// Old registrations could contain multiple rows for the same app.
		s.layer.Book(t.Context(), func(b assistantwire.ChatBook) {
			if err := b.SetCompanions(initial); err != nil {
				t.Fatal(err)
			}
		})
	}
	return companionRoutes(t, s.layer)
}

func companionRoutes(t *testing.T, layer *Layer) http.Handler {
	t.Helper()
	h := &routeHost{routes: map[string]http.HandlerFunc{}}
	if err := NewModule(func(context.Context) *Layer { return layer }).Register(h); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	for pattern, fn := range h.routes {
		mux.HandleFunc(pattern, fn)
	}
	return mux
}

func callCompanions(mux http.Handler, method, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, companionPath, strings.NewReader(body))
	r.Header.Set(assistantwire.RoleHeader, roleFull)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func checkCompanions(t *testing.T, mux http.Handler, want ...CompanionBot) {
	t.Helper()
	rec := callCompanions(mux, http.MethodGet, "")
	var got struct {
		Bots []CompanionBot `json:"bots"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Bots == nil || !slices.Equal(got.Bots, want) {
		t.Fatalf("GET: %d %s, want %v", rec.Code, rec.Body.String(), want)
	}
}

func TestCompanionListCheckedReplacement(t *testing.T) {
	inbox := CompanionBot{Kind: CompanionInbox, Name: "Inbox", AppID: "cli_inboxbot01"}
	other := CompanionBot{Kind: CompanionOther, Name: "Other", AppID: "cli_helperbot1"}
	copy := CompanionBot{Kind: CompanionNotify, Name: "Also inbox", AppID: inbox.AppID}
	mux := companionMux(t, []CompanionBot{inbox, copy, other})
	put := func(expected, next []CompanionBot, want int) {
		t.Helper()
		body, err := json.Marshal(map[string][]CompanionBot{"expected_bots": expected, "bots": next})
		if err != nil {
			t.Fatal(err)
		}
		if rec := callCompanions(mux, http.MethodPut, string(body)); rec.Code != want {
			t.Fatalf("PUT: %d %s, want %d", rec.Code, rec.Body.String(), want)
		}
	}
	checkCompanions(t, mux, inbox, copy, other)
	edited := copy
	edited.Name = "Edited"
	put([]CompanionBot{inbox, copy, other}, []CompanionBot{inbox, edited, other}, http.StatusOK)
	checkCompanions(t, mux, inbox, edited, other)
	put([]CompanionBot{inbox, edited, other}, []CompanionBot{edited, other}, http.StatusOK)
	checkCompanions(t, mux, edited, other)
	collision := edited
	collision.AppID = other.AppID
	put([]CompanionBot{edited, other}, []CompanionBot{collision, other}, http.StatusBadRequest)
	put([]CompanionBot{edited, other}, []CompanionBot{edited, other, other}, http.StatusBadRequest)
	put([]CompanionBot{copy, other}, []CompanionBot{other}, http.StatusConflict)
	put([]CompanionBot{other, edited}, []CompanionBot{edited}, http.StatusConflict)
	put([]CompanionBot{}, []CompanionBot{inbox}, http.StatusConflict)
	checkCompanions(t, mux, edited, other)
	put([]CompanionBot{edited, other}, []CompanionBot{}, http.StatusOK)
	checkCompanions(t, mux)
}

type failingCompanionStore struct {
	*Service
	writes int
}

func (s *failingCompanionStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == botStateKey {
		s.writes++
		if s.writes == 1 {
			return errors.New("simulated storage failure")
		}
	}
	return s.Service.PutSetting(ctx, key, value)
}

func TestCompanionListSaveFailure(t *testing.T) {
	inbox := CompanionBot{Kind: CompanionInbox, Name: "Inbox", AppID: "cli_inboxbot01"}
	edited := inbox
	edited.Name = "Mail"
	for _, tc := range []struct {
		name string
		next []CompanionBot
	}{
		{"edit", []CompanionBot{edited}},
		{"remove", []CompanionBot{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestService(t, newFakeHub())
			old := []CompanionBot{inbox}
			if err := s.PutSetting(t.Context(), botStateKey, botState{Companions: old}); err != nil {
				t.Fatal(err)
			}
			store := &failingCompanionStore{Service: s}
			// Each new layer loads the same settings row into a fresh chat.
			restart := func() http.Handler { return companionRoutes(t, New(store, given(s))) }
			mux := restart()
			checkState := func(want []CompanionBot) {
				t.Helper()
				checkCompanions(t, mux, want...)
				var row botState
				ok, err := s.Setting(t.Context(), botStateKey, &row)
				if err != nil || !ok || !slices.Equal(row.Companions, want) {
					t.Fatalf("stored companions: %v, found %t, error %v, want %v", row.Companions, ok, err, want)
				}
				checkCompanions(t, restart(), want...)
			}
			body, err := json.Marshal(map[string][]CompanionBot{"bots": tc.next, "expected_bots": old})
			if err != nil {
				t.Fatal(err)
			}
			checkCompanions(t, mux, inbox)
			failed := callCompanions(mux, http.MethodPut, string(body))
			if store.writes != 1 || failed.Code != http.StatusServiceUnavailable || failed.Header().Get("Retry-After") == "" ||
				strings.Contains(failed.Body.String(), "simulated storage failure") {
				t.Fatalf("failed write: %d %s, writes %d", failed.Code, failed.Body.String(), store.writes)
			}
			checkState(old)
			retry := callCompanions(mux, http.MethodPut, string(body))
			if store.writes != 2 || retry.Code != http.StatusOK {
				t.Fatalf("retry: %d %s, writes %d", retry.Code, retry.Body.String(), store.writes)
			}
			checkState(tc.next)
		})
	}
}

func TestCompanionListConcurrentSaves(t *testing.T) {
	mux := companionMux(t, nil)
	checkCompanions(t, mux)
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, name := range []string{"First", "Second"} {
		go func() {
			<-start
			results <- callCompanions(mux, http.MethodPut, `{"expected_bots":[],"bots":[{"kind":"inbox","name":"`+name+`","app_id":"cli_inboxbot01"}]}`)
		}()
	}
	close(start)
	winner, other := <-results, <-results
	if other.Code == http.StatusOK {
		winner, other = other, winner
	}
	if winner.Code != http.StatusOK || other.Code != http.StatusConflict {
		t.Fatalf("two writes against the same snapshot: %d, %d", winner.Code, other.Code)
	}
	if got := callCompanions(mux, http.MethodGet, ""); got.Code != http.StatusOK || got.Body.String() != winner.Body.String() {
		t.Fatalf("GET after concurrent saves: %d %s, want %s", got.Code, got.Body.String(), winner.Body.String())
	}
	// Existing callers register without an expected list.
	if rec := callCompanions(mux, http.MethodPut, `{"bots":[]}`); rec.Code != http.StatusOK {
		t.Fatalf("unconditional replacement: %d %s", rec.Code, rec.Body.String())
	}
	checkCompanions(t, mux)
}
