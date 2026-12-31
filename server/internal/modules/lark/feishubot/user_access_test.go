package feishubot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var testUserScopes = []string{"offline_access", "docx:document:readonly", "wiki:wiki:readonly"}

const testRedirect = "https://hub.example.com/lark-oauth"

func TestGrantedUserScopes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_, _ = io.WriteString(w, `{"code":0,"tenant_access_token":"app-token","expire":3600}`)
		case "/open-apis/application/v6/scopes":
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer app-token" {
				t.Error("scope list must use GET with the tenant token")
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"scopes":[
				{"scope_name":"calendar:calendar:read","grant_status":1,"scope_type":"user"},
				{"scope_name":"calendar:calendar.event:read","grant_status":1,"scope_type":"user"},
				{"scope_name":"calendar:calendar:readonly","grant_status":2,"scope_type":"user"},
				{"scope_name":"calendar:calendar:readonly","grant_status":1,"scope_type":"tenant"}
			]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	got, err := New("cli_test", "test-secret", srv.URL).WithHTTP(srv.Client()).GrantedUserScopes(t.Context())
	want := []string{"calendar:calendar:read", "calendar:calendar.event:read"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("granted user scopes = %v, %v, want %v", got, err, want)
	}
}

func TestGrantedUserScopesDeadline(t *testing.T) {
	for _, stall := range []string{"token", "list"} {
		t.Run(stall, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				platform := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" && stall == "list" {
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r,
							Body: io.NopCloser(strings.NewReader(`{"code":0,"tenant_access_token":"app-token","expire":3600}`))}, nil
					}
					<-r.Context().Done()
					return nil, r.Context().Err()
				})}
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				start := time.Now()
				_, err := New("cli_test", "test-secret", "http://platform.test").WithHTTP(platform).GrantedUserScopes(ctx)
				if elapsed := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || elapsed != 3*time.Second {
					t.Fatalf("stalled %s returned %v after %s, want the client's 3-second deadline", stall, err, elapsed)
				}
			})
		})
	}
}

// The config call adds the scopes as user scopes and the redirect URL to the security settings, and nothing else;
// the publish follows.
func TestConfigureUserAccessAddsUserScopesAndRedirect(t *testing.T) {
	noBackoff(t)
	var sent map[string]any
	c, configHits, publishHits := configureSrv(t,
		func(in map[string]any) (int, string) { sent = in; return 0, "" },
		ok0)

	rep := c.ConfigureUserAccess(t.Context(), testRedirect, testUserScopes)

	if !rep.Configured || !rep.Published || rep.Issue != IssueNone || rep.VersionID != "oav_1" {
		t.Fatalf("report = %+v", rep)
	}
	if configHits.Load() != 1 || publishHits.Load() != 1 {
		t.Fatalf("config %d publish %d calls, want 1 and 1", configHits.Load(), publishHits.Load())
	}
	var names []string
	for _, s := range sent["scope"].(map[string]any)["add_scopes"].([]any) {
		m := s.(map[string]any)
		if m["token_type"] != "user" {
			t.Errorf("scope %v: token_type %v, want user", m["scope_name"], m["token_type"])
		}
		names = append(names, m["scope_name"].(string))
	}
	if !slices.Equal(names, testUserScopes) {
		t.Fatalf("add_scopes = %v, want %v", names, testUserScopes)
	}
	urls := sent["security"].(map[string]any)["add"].(map[string]any)["redirect_urls"].([]any)
	if len(urls) != 1 || urls[0] != testRedirect {
		t.Fatalf("redirect_urls = %v, want [%s]", urls, testRedirect)
	}
	if _, ok := sent["event"]; ok {
		t.Fatalf("the user access must not touch the events: %v", sent)
	}
}

// A version already under review is published but waits for the admin: the report keeps saying so.
func TestConfigureUserAccessUnderReviewAwaits(t *testing.T) {
	noBackoff(t)
	c, _, publishHits := configureSrv(t, ok0, func(map[string]any) (int, string) { return 210302, "under review" })

	rep := c.ConfigureUserAccess(t.Context(), testRedirect, testUserScopes)

	if !rep.Configured || !rep.Published || rep.Issue != IssueUnderReview {
		t.Fatalf("report = %+v, want configured, published and under review", rep)
	}
	if publishHits.Load() != 1 {
		t.Fatalf("publish called %d times", publishHits.Load())
	}
}

// Without application:application:patch the config API refuses (230002 / 230003, or the gateway's 99991672 / 99991676):
// nothing is published and the report names the missing scope.
func TestConfigureUserAccessWithoutPatchScope(t *testing.T) {
	for _, code := range []int{230002, 230003, 99991672, 99991676} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			noBackoff(t)
			c, _, publishHits := configureSrv(t, func(map[string]any) (int, string) { return code, "no permission" }, ok0)

			rep := c.ConfigureUserAccess(t.Context(), testRedirect, testUserScopes)

			if rep.Configured || rep.Published || rep.Issue != IssuePatchScope {
				t.Fatalf("%d: report = %+v, want the patch scope issue", code, rep)
			}
			if publishHits.Load() != 0 {
				t.Fatalf("%d: publish called %d times after a refused config", code, publishHits.Load())
			}
		})
	}
	// Feishu's gateway returns HTTP 400 with code 99991672 when application:application:patch is missing:
	// the call must not retry and must still map to IssuePatchScope.
	t.Run("http400_99991672", func(t *testing.T) {
		noBackoff(t)
		var configHits, publishHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				okJSON(w, map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
			case "/open-apis/application/v7/applications/cli_x/config":
				configHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 99991672,
					"msg":  "Access denied. One of the following scopes is required: [application:application:patch]",
				})
			case "/open-apis/application/v7/applications/cli_x/publish":
				publishHits.Add(1)
				okJSON(w, map[string]any{"code": 0})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		c := New("cli_x", "secret", srv.URL).WithConsole(ConsoleURL("feishu"))
		rep := c.ConfigureUserAccess(t.Context(), testRedirect, testUserScopes)
		if rep.Configured || rep.Published || rep.Issue != IssuePatchScope {
			t.Fatalf("HTTP 400 / 99991672: report = %+v, want IssuePatchScope", rep)
		}
		if configHits.Load() != 1 || publishHits.Load() != 0 {
			t.Fatalf("config %d publish %d calls, want 1 and 0", configHits.Load(), publishHits.Load())
		}
	})
}

func TestConfigureUserAccessSkips(t *testing.T) {
	if rep := New("cli_x", "secret", "https://feishu.example.internal").ConfigureUserAccess(t.Context(), testRedirect, testUserScopes); !rep.Skipped || rep.Issue != IssueNone {
		t.Fatalf("private: report = %+v, want skipped without an issue", rep)
	}
	if rep := New("", "", "feishu").ConfigureUserAccess(t.Context(), testRedirect, testUserScopes); !rep.Skipped || rep.Issue != IssueNoApp {
		t.Fatalf("no app id: report = %+v, want skipped no_app", rep)
	}
}

// WithConsole lets a client whose calls go to another address still configure an app of one of the two clouds.
func TestWithConsole(t *testing.T) {
	srv := httptest.NewServer(nil)
	defer srv.Close()
	c := New("cli_x", "secret", srv.URL)
	if c.consoleURL() != "" {
		t.Fatalf("console of a test server = %q, want \"\"", c.consoleURL())
	}
	if got := c.WithConsole(ConsoleURL("feishu") + "/").consoleURL(); got != DomainFeishu+"/app" {
		t.Fatalf("console = %q, want %q", got, DomainFeishu+"/app")
	}
	if got := c.WithConsole("").consoleURL(); got != "" {
		t.Fatalf("an empty console = %q, want the domain's (\"\")", got)
	}
}

func TestBotChatsUsesTenantTokenAndStopsAtThreePages(t *testing.T) {
	var pages atomic.Int32
	tokens := []string{"", "second + page", "third / page", "fourth"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_, _ = io.WriteString(w, `{"code":0,"tenant_access_token":"app-token","expire":3600}`)
		case "/open-apis/im/v1/chats":
			page := int(pages.Add(1)) - 1
			q := r.URL.Query()
			if page >= 3 {
				t.Error("fetched beyond third page")
				http.NotFound(w, r)
				return
			}
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer app-token" ||
				q.Get("page_token") != tokens[page] || q.Get("page_size") != "100" || q.Get("user_id_type") != "open_id" {
				t.Error("wrong bot chat list request")
			}
			const prefix = "oc_test_"
			rows := make([]map[string]string, 100)
			for i := range rows {
				rows[i] = map[string]string{"chat_id": prefix + strconv.Itoa(page*100+i), "owner_id": "ou_owner", "name": "Example group"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"items": rows, "has_more": true, "page_token": tokens[page+1],
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	got, err := New("cli_test", "test-secret", srv.URL).WithHTTP(srv.Client()).BotChats(t.Context())
	if err != nil || len(got) != 300 || pages.Load() != 3 {
		t.Fatalf("listed %d chats in %d pages, err=%v", len(got), pages.Load(), err)
	}
	if last := got[299]; last.ChatID() != "oc_test_299" || last.OwnerID() != "ou_owner" || last.Name() != "Example group" {
		t.Fatalf("unexpected group projection: %+v", last)
	}
}

func TestGroupMessagesAsUserNormalizesEveryPage(t *testing.T) {
	for _, numPages := range []int{1, 3} {
		t.Run(strconv.Itoa(numPages), func(t *testing.T) {
			start := time.UnixMilli(1_700_000_000_816)
			end := start.Add(30 * time.Second)
			var pages atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page := int(pages.Add(1))
				q := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != "/open-apis/im/v1/messages" ||
					r.Header.Get("Authorization") != "Bearer owner-token" || q.Get("container_id") != "oc_test" ||
					q.Get("container_id_type") != "chat" || q.Get("user_id_type") != "open_id" ||
					q.Get("start_time") != strconv.FormatInt(start.Unix()-1, 10) ||
					q.Get("end_time") != strconv.FormatInt(end.Unix()+1, 10) || q.Get("page_size") != "50" {
					t.Errorf("unexpected group history query: %v", q)
				}
				if page > 1 && q.Get("page_token") != strconv.Itoa(page-1) {
					t.Errorf("wrong page token on page %d", page)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
					"items": []map[string]any{
						{"message_id": "om_" + strconv.Itoa(page), "create_time": strconv.FormatInt(start.UnixMilli(), 10),
							"mentions": []map[string]string{
								{"id": "ou_bot"}, {"id": "cli_test"},
								{"id": "ou_explicit", "id_type": "user_id"},
							}},
						{"chat_id": "oc_explicit", "message_id": "om_explicit"},
					},
					"has_more": page < numPages, "page_token": strconv.Itoa(page),
				}})
			}))
			defer srv.Close()
			items, err := New("cli_test", "test-secret", srv.URL).WithHTTP(srv.Client()).
				GroupMessagesAsUser(t.Context(), "owner-token", "oc_test", start, end)
			if err != nil || len(items) != 2*numPages || int(pages.Load()) != numPages {
				t.Fatalf("items=%d pages=%d err=%v", len(items), pages.Load(), err)
			}
			for page := range numPages {
				item := items[2*page]
				if item.ChatID != "oc_test" || !item.At().Equal(start) || item.MessageID != "om_"+strconv.Itoa(page+1) ||
					len(item.Mentions) != 3 || item.Mentions[0].IDType != "open_id" ||
					item.Mentions[1].IDType != "" || item.Mentions[2].IDType != "user_id" ||
					items[2*page+1].ChatID != "oc_explicit" {
					t.Errorf("page %d: unexpected normalization: %+v", page+1, item)
				}
			}
		})
	}
}
