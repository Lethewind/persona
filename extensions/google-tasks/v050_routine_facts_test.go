package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func assertRoutineTextClean(t *testing.T, res wire.RoutineFactsResult) {
	t.Helper()
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal routine result: %v", err)
	}
	if err := wire.ValidateResult("routine_facts.collect", raw); err != nil {
		t.Fatalf("routine_facts.collect schema validation failed: %v\nraw=%s", err, string(raw))
	}
	if len(res.Facts) > 4 {
		t.Fatalf("too many facts: %d", len(res.Facts))
	}
	for _, f := range res.Facts {
		if utf8.RuneCountInString(f) == 0 || utf8.RuneCountInString(f) > 280 {
			t.Fatalf("invalid fact length: %q", f)
		}
		if strings.ContainsFunc(f, unicode.IsControl) {
			t.Fatalf("fact contains control char: %q", f)
		}
	}
	if len(res.Sections) > 2 {
		t.Fatalf("too many sections: %d", len(res.Sections))
	}
	for _, sec := range res.Sections {
		if utf8.RuneCountInString(sec.Title) == 0 || utf8.RuneCountInString(sec.Title) > 80 {
			t.Fatalf("invalid section title length: %q", sec.Title)
		}
		if strings.ContainsFunc(sec.Title, unicode.IsControl) {
			t.Fatalf("section title contains control char: %q", sec.Title)
		}
		if utf8.RuneCountInString(sec.Body) == 0 || utf8.RuneCountInString(sec.Body) > 1600 {
			t.Fatalf("invalid section body length: %d", utf8.RuneCountInString(sec.Body))
		}
		if strings.ContainsFunc(sec.Body, func(r rune) bool {
			return unicode.IsControl(r) && r != '\n' && r != '\t'
		}) {
			t.Fatalf("section body contains disallowed control char: %q", sec.Body)
		}
	}
}

func TestRoutineFactsTrilingualSummaryAndSanitization(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"SYNTH_AT_RF","expires_in":3600}`))
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/users/@me/lists":
			_, _ = w.Write([]byte(`{"items":[{"id":"work","title":"Work\r\nList"},{"id":"home","title":"Home"}]}`))
		case "/lists/work/tasks":
			_, _ = w.Write([]byte(`{"items":[
				{"id":"t-overdue","title":"Pay\trent\r\nnow\u0000","status":"needsAction","due":"2026-11-26T00:00:00.000Z"},
				{"id":"t-today","title":"Submit weekly report","status":"needsAction","due":"2026-11-29T00:00:00.000Z"},
				{"id":"t-future","title":"Future task","status":"needsAction","due":"2026-12-03T00:00:00.000Z"},
				{"id":"t-nodue","title":"Someday task","status":"needsAction"},
				{"id":"t-done","title":"Done task","status":"completed","due":"2026-11-29T00:00:00.000Z"}
			]}`))
		case "/lists/home/tasks":
			_, _ = w.Write([]byte(`{"items":[
				{"id":"t-home-today","title":"Buy milk","status":"needsAction","due":"2026-11-29T00:00:00.000Z"}
			]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tasksSrv.Close()

	ts := newTestTokenSource(t, t.TempDir(), "cid.apps.googleusercontent.com", "SYNTH_CS", "SYNTH_RT", "", oauthSrv.URL)
	ts.http = oauthSrv.Client()
	a := &app{
		client:          newClient(tasksSrv.URL, ts),
		receipts:        newWriteStore(""),
		reminders:       newReminderStore(""),
		defaultTaskList: "@default",
		timezone:        "Asia/Shanghai",
	}
	a.client.http = tasksSrv.Client()

	cases := []struct {
		lang      string
		wantTitle string
		wantFact  string
		wantBody  []string
	}{
		{
			lang:      "zh-Hans",
			wantTitle: "Google Tasks 任务摘要",
			wantFact:  "今日到期 2 项，逾期 1 项",
			wantBody:  []string{"Pay rent now", "已逾期 3 天", "Submit weekly report", "Buy milk", "Work List", "Home"},
		},
		{
			lang:      "en",
			wantTitle: "Google Tasks Summary",
			wantFact:  "2 due today, 1 overdue",
			wantBody:  []string{"Pay rent now", "3d overdue", "Submit weekly report", "Buy milk"},
		},
		{
			lang:      "ja",
			wantTitle: "Google Tasks タスク要約",
			wantFact:  "本日期限 2 件、期限超過 1 件",
			wantBody:  []string{"Pay rent now", "3日超過", "Submit weekly report", "Buy milk"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.lang, func(t *testing.T) {
			res, err := a.collectRoutineFacts(context.Background(), wire.RoutineFactsParams{
				Contribution: routineFactsID,
				Date:         "2026-11-29",
				Language:     tc.lang,
			})
			if err != nil {
				t.Fatalf("collectRoutineFacts(%s): %v", tc.lang, err)
			}
			assertRoutineTextClean(t, res)
			if len(res.Facts) < 3 || !strings.Contains(res.Facts[0], tc.wantFact) {
				t.Fatalf("unexpected facts for %s: %+v", tc.lang, res.Facts)
			}
			if len(res.Sections) != 1 || res.Sections[0].Title != tc.wantTitle {
				t.Fatalf("unexpected section title for %s: %+v", tc.lang, res.Sections)
			}
			body := res.Sections[0].Body
			for _, sub := range tc.wantBody {
				if !strings.Contains(body, sub) {
					t.Errorf("%s body missing %q:\n%s", tc.lang, sub, body)
				}
			}
			for _, excluded := range []string{"Future task", "Someday task", "Done task"} {
				if strings.Contains(body, excluded) {
					t.Errorf("%s body should not include %q:\n%s", tc.lang, excluded, body)
				}
			}
		})
	}
}

func TestRoutineFactsGracefulEmptyAndErrorHandling(t *testing.T) {
	ctx := context.Background()

	// 1. Not configured / not signed in -> empty, no error.
	unconf := newApp()
	res, err := unconf.collectRoutineFacts(ctx, wire.RoutineFactsParams{
		Contribution: routineFactsID,
		Date:         "2026-11-29",
		Language:     "en",
	})
	if err != nil || len(res.Facts) != 0 || len(res.Sections) != 0 {
		t.Fatalf("expected graceful empty when not signed in, got %+v err=%v", res, err)
	}
	assertRoutineTextClean(t, res)

	// 2. Auth expired (400 invalid_grant) -> empty, no error.
	expiredOAuth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`))
	}))
	defer expiredOAuth.Close()

	tsExpired := newTestTokenSource(t, t.TempDir(), "cid.apps.googleusercontent.com", "SYNTH_CS", "SYNTH_RT", "", expiredOAuth.URL)
	tsExpired.http = expiredOAuth.Client()
	aExpired := &app{client: newClient(defaultTasksBase, tsExpired), receipts: newWriteStore(""), reminders: newReminderStore("")}
	res, err = aExpired.collectRoutineFacts(ctx, wire.RoutineFactsParams{
		Contribution: routineFactsID,
		Date:         "2026-11-29",
		Language:     "zh-Hans",
	})
	if err != nil || len(res.Facts) != 0 || len(res.Sections) != 0 {
		t.Fatalf("expected graceful empty on expired auth, got %+v err=%v", res, err)
	}

	// 3. Zero due/overdue tasks (only future/completed/no-due) -> empty, no error.
	oauthOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"SYNTH_AT_EMPTY","expires_in":3600}`))
	}))
	defer oauthOK.Close()

	tasksEmpty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/@me/lists" {
			_, _ = w.Write([]byte(`{"items":[{"id":"@default","title":"My Tasks"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"id":"f1","title":"Next week","status":"needsAction","due":"2026-12-06T00:00:00.000Z"}]}`))
	}))
	defer tasksEmpty.Close()

	tsOK := newTestTokenSource(t, t.TempDir(), "cid.apps.googleusercontent.com", "SYNTH_CS", "SYNTH_RT", "", oauthOK.URL)
	tsOK.http = oauthOK.Client()
	aEmpty := &app{client: newClient(tasksEmpty.URL, tsOK), receipts: newWriteStore(""), reminders: newReminderStore("")}
	aEmpty.client.http = tasksEmpty.Client()
	res, err = aEmpty.collectRoutineFacts(ctx, wire.RoutineFactsParams{
		Contribution: routineFactsID,
		Date:         "2026-11-29",
		Language:     "ja",
	})
	if err != nil || len(res.Facts) != 0 || len(res.Sections) != 0 {
		t.Fatalf("expected graceful empty with 0 relevant tasks, got %+v err=%v", res, err)
	}

	// 4. Invalid date and unknown contribution return typed errors.
	_, err = aEmpty.collectRoutineFacts(ctx, wire.RoutineFactsParams{
		Contribution: routineFactsID,
		Date:         "not-a-date",
		Language:     "en",
	})
	var extErr *ext.Error
	if !errors.As(err, &extErr) || extErr.Code != "invalid" {
		t.Fatalf("expected invalid error for bad date, got %v", err)
	}

	_, err = aEmpty.collectRoutineFacts(ctx, wire.RoutineFactsParams{
		Contribution: "other",
		Date:         "2026-11-29",
		Language:     "en",
	})
	if !errors.As(err, &extErr) || extErr.Code != wire.ErrorCodeNoContribution {
		t.Fatalf("expected no_contribution error, got %v", err)
	}
}
