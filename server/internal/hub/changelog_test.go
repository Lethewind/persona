package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/changelogwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
)

func TestHubChangelogFallbackAndPreferencePersistence(t *testing.T) {
	h := newTestHubWithDeployCtx(t, t.Context())
	store := &settingsStore{vals: map[string][]byte{}}
	h.store = store
	h.cfg.Token = "test-credential"
	head, previous := strings.Repeat("a", 40), strings.Repeat("b", 40)
	h.build.Commit = head
	manifest := update.DeployedCommitsHeader + "\n# repo: nwverse/persona\n" + head + " feat: Show new features (#23)\n" + previous + " fix: Older change (#22)\n"
	if err := os.WriteFile(filepath.Join(h.cfg.dir, update.DeployedCommitsName), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	api := h.routes()
	get := func(path string) changelogwire.Response {
		t.Helper()
		return readChangelogResponse(t, changelogRequest(api, http.MethodGet, path, h.cfg.Token, ""))
	}
	path := "/api/v1/hub/changelog?since=" + previous[:12] + "&lang=ja-JP"
	if w := changelogRequest(api, http.MethodGet, path, "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, body = %s", w.Code, w.Body)
	}
	got := get(path)
	if got.HeadSHA != head || got.SinceSHA != previous || got.Locale != string(i18n.Ja) || !got.HasUserFacingChanges ||
		got.Truncated || got.SummaryStatus != changelogwire.Fallback || got.Highlights == nil || !got.AutoPopupEnabled ||
		len(got.Changes) != 1 || got.Changes[0].PRURL != "https://github.com/nwverse/persona/pull/23" {
		t.Fatalf("first read with offline manager = %+v", got)
	}
	if w := changelogRequest(api, http.MethodPut, "/api/v1/hub/changelog", h.cfg.Token, `{}`); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("changelog accepts a write: %d %s", w.Code, w.Body)
	}
	const settingsPath = "/api/v1/hub/changelog/settings"
	if w := changelogRequest(api, http.MethodPut, settingsPath, h.cfg.Token, `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("missing preference value = %d %s", w.Code, w.Body)
	}
	if w := changelogRequest(api, http.MethodPut, settingsPath, h.cfg.Token, `{"auto_popup_enabled":false}`); w.Code != http.StatusOK {
		t.Fatalf("save preference = %d %s", w.Code, w.Body)
	}
	if enabled := get(path).AutoPopupEnabled; enabled {
		t.Fatal("changelog did not read the saved opt-out")
	}

	restarted := newTestHubWithDeployCtx(t, t.Context())
	restarted.store = store
	settings := http.NewServeMux()
	restarted.changelogRoutes(settings)
	read := httptest.NewRequest(http.MethodGet, settingsPath, nil)
	read = read.WithContext(context.WithValue(read.Context(), principalKey{}, principal{Role: roleFull}))
	w := httptest.NewRecorder()
	settings.ServeHTTP(w, read)
	if got := readChangelogResponse(t, w); got.AutoPopupEnabled || store.puts != 1 {
		t.Fatalf("preference was not read from durable settings: %+v, writes=%d", got, store.puts)
	}
	if w := changelogRequest(api, http.MethodPut, settingsPath, h.cfg.Token, `{"auto_popup_enabled":true}`); w.Code != http.StatusOK || !get(path).AutoPopupEnabled {
		t.Fatalf("cannot opt back in: %d %s", w.Code, w.Body)
	}
	if got := get("/api/v1/hub/changelog?since=" + head); got.HasUserFacingChanges || got.Truncated || got.SummaryStatus != changelogwire.Empty {
		t.Fatalf("same build = %+v", got)
	}
	h.build.Commit = strings.Repeat("c", 40)
	if got := get(path); got.HasUserFacingChanges || !got.Truncated || got.SummaryStatus != changelogwire.Empty || got.Changes == nil {
		t.Fatalf("stale history = %+v", got)
	}
}

func TestHubChangelogCachedSettingsAndPRsAreValidated(t *testing.T) {
	h := newTestHubWithDeployCtx(t, t.Context())
	h.store = &settingsStore{vals: map[string][]byte{}}
	h.cfg.Token = "test-credential"
	h.build.Commit = strings.Repeat("a", 40)
	previous := strings.Repeat("b", 40)
	manifest := update.DeployedCommitsHeader + "\n# repo: nwverse/persona\n" + h.build.Commit + " feat: New settings (#23)\n" +
		strings.Repeat("c", 40) + " fix: A syntax issue\n" + strings.Repeat("d", 40) + " feat: An automation setting\n" +
		strings.Repeat("e", 40) + " feat: A communication setting\n" + previous + " fix: Older change\n"
	if err := os.WriteFile(filepath.Join(h.cfg.dir, update.DeployedCommitsName), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	path := update.ChangelogSummaryPath(h.cfg.dir, previous, h.build.Commit, i18n.En)
	if err := update.Save(path, assistantwire.ChangelogSummaryDraft{Highlights: []assistantwire.ChangelogHighlightDraft{
		{Title: "New preferences", Description: "Replay updates when you want them.", SettingKey: "unlisted.setting", PRNumber: 999},
		{Title: "Read on your terms", Description: "Keep conversations unread until you choose.", SettingKey: readSettingsKey, PRNumber: 23},
		{Title: "Choose your level of automation", Description: "Decide how much help you want.", SettingKey: assistantwire.OrchestrationPolicySettingKey},
		{Title: "Communication grants", Description: "Review how your agents can communicate.", SettingKey: assistantwire.AgentCommunicationSettingKey},
	}}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.changelogRoutes(mux)
	api := h.auth(mux)
	get := func() changelogwire.Response {
		t.Helper()
		return readChangelogResponse(t, changelogRequest(api, http.MethodGet, "/api/v1/hub/changelog?since="+previous+"&lang=en", h.cfg.Token, ""))
	}
	got := get()
	if got.SummaryStatus != changelogwire.Cached || got.SummaryPending || len(got.Highlights) != 4 {
		t.Fatalf("cached response = %+v", got)
	}
	if item := got.Highlights[0]; item.TryIt != nil || item.PRNumber != 0 || item.PRURL != "" {
		t.Fatalf("model invented metadata was returned: %+v", item)
	}
	if item := got.Highlights[1]; item.PRNumber != 23 || item.PRURL != "https://github.com/nwverse/persona/pull/23" ||
		item.TryIt == nil || item.TryIt.Action != changelogwire.Toggle || item.TryIt.SettingKey != readSettingsKey || item.TryIt.Enabled != changelogwire.SettingStateDisabled {
		t.Fatalf("safe action = %+v", item)
	}
	for i, path := range []string{"/settings/automation#orchestration-policy", "/settings/safety#outbound-messages"} {
		if action := got.Highlights[i+2].TryIt; action == nil || action.Action != changelogwire.OpenSettings || action.SettingsPath != path || action.Enabled != changelogwire.SettingStateUnset {
			t.Fatalf("high-impact action = %+v", action)
		}
	}
	if err := h.store.PutSetting(t.Context(), readSettingsKey, readSettings{Manual: true}); err != nil {
		t.Fatal(err)
	}
	if action := get().Highlights[1].TryIt; action == nil || action.Enabled != changelogwire.SettingStateEnabled {
		t.Fatalf("cache returned a stale setting value: %+v", action)
	}
}

func TestHubChangelogPreferenceSurvivesPostgresReconnect(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip("test Postgres is not configured")
	}
	ctx := t.Context()
	store, err := db.Open(ctx, dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	h := newTestHubWithDeployCtx(t, ctx)
	h.store, h.cfg.Token = store, "test-credential"
	mux := http.NewServeMux()
	h.changelogRoutes(mux)
	const path = "/api/v1/hub/changelog/settings"
	if w := changelogRequest(h.auth(mux), http.MethodPut, path, h.cfg.Token, `{"auto_popup_enabled":false}`); w.Code != http.StatusOK {
		t.Fatalf("persist preference = %d %s", w.Code, w.Body)
	}
	store.Close()
	reopened, err := db.Open(ctx, dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopened.Close)
	var enabled bool
	if found, err := reopened.Setting(ctx, changelogAutoPopupKey, &enabled); err != nil || !found || enabled {
		t.Fatalf("persisted opt-out: found=%t enabled=%t err=%v", found, enabled, err)
	}
}

func TestChangelogCacheSharesInFlightAndDiskByVersionAndLocale(t *testing.T) {
	dir := t.TempDir()
	path := update.ChangelogSummaryPath(dir, "old", "new", i18n.En)
	synctest.Test(t, func(t *testing.T) {
		var cache update.ChangelogSummaryCache
		var calls atomic.Int32
		release := make(chan struct{})
		summarize := func(ctx context.Context) (assistantwire.ChangelogSummaryDraft, error) {
			calls.Add(1)
			select {
			case <-release:
				return changelogDraft(5), nil
			case <-ctx.Done():
				return assistantwire.ChangelogSummaryDraft{}, ctx.Err()
			}
		}
		var clients sync.WaitGroup
		for range 12 {
			clients.Go(func() {
				draft, pending := cache.Lookup(path, 8, true, t.Context(), summarize, nil)
				if len(draft.Highlights) != 0 || !pending {
					t.Error("cold client did not get the pending fallback")
				}
			})
		}
		clients.Wait()
		synctest.Wait()
		if got := calls.Load(); got != 1 {
			t.Fatalf("%d concurrent model calls, want one", got)
		}
		close(release)
		synctest.Wait()
		var restarted update.ChangelogSummaryCache
		if draft, pending := restarted.Lookup(path, 8, true, t.Context(), summarize, nil); pending || len(draft.Highlights) != 5 {
			t.Fatalf("restart did not read disk: %+v pending=%t", draft, pending)
		}
		for _, other := range []string{
			update.ChangelogSummaryPath(dir, "old", "new", i18n.ZhHans),
			update.ChangelogSummaryPath(dir, "older", "new", i18n.En),
			update.ChangelogSummaryPath(dir, "old", "newer", i18n.En),
		} {
			if draft, _ := restarted.Lookup(other, 8, false, t.Context(), summarize, nil); len(draft.Highlights) != 0 {
				t.Fatalf("key reused results for another release or language: %+v", draft)
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("disk hit went to the model: %d calls", calls.Load())
		}
	})
}

func TestChangelogCacheLogsFailuresAndRetriesAfterCooldown(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
	}{
		{"unavailable", "summarize_error"},
		{"canceled", "summarize_error detail=canceled"},
		{"timeout", "timeout"},
		{"invalid structure", "invalid_draft detail=empty_description"},
		{"incomplete list", "invalid_draft detail=too_few_highlights"},
		{"save failure", "save_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := update.ChangelogSummaryPath(t.TempDir(), "old", "new", i18n.En)
			if tc.name == "save failure" {
				requireNoError(t, os.MkdirAll(path, 0o700)) // a cache file cannot replace a directory
			}
			synctest.Test(t, func(t *testing.T) {
				var logs strings.Builder
				h := &Hub{deployCtx: t.Context(), logger: log.New(&logs, "", 0)}
				lookup := h.changelogDeps().Summary
				calls := 0
				completed := make(chan struct{})
				summarize := func(ctx context.Context) (assistantwire.ChangelogSummaryDraft, error) {
					calls++
					if calls > 1 {
						return changelogDraft(5), nil
					}
					defer close(completed)
					switch tc.name {
					case "canceled":
						return assistantwire.ChangelogSummaryDraft{}, context.Canceled
					case "timeout":
						<-ctx.Done()
						if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
							t.Errorf("worker context = %v", ctx.Err())
						}
						return changelogDraft(5), nil // even a late successful answer is discarded
					case "invalid structure":
						draft := changelogDraft(5)
						draft.Highlights[2].Description = ""
						return draft, nil
					case "incomplete list":
						return changelogDraft(3), nil
					case "save failure":
						return changelogDraft(5), nil
					default:
						return assistantwire.ChangelogSummaryDraft{}, errors.New("model unavailable\nuntrusted error details")
					}
				}
				if draft, pending := lookup(path, 8, true, summarize); len(draft.Highlights) != 0 || !pending {
					t.Fatalf("cold result = %+v pending=%t", draft, pending)
				}
				<-completed
				synctest.Wait()
				wantLog := "changelog summary failed reason=" + tc.reason + "\n"
				if got := logs.String(); got != wantLog {
					t.Fatalf("log = %q, want %q", got, wantLog)
				}
				<-time.After(2*time.Minute - time.Nanosecond)
				if draft, pending := lookup(path, 8, true, summarize); len(draft.Highlights) != 0 || pending {
					t.Fatalf("fallback result = %+v pending=%t", draft, pending)
				}
				info, err := os.Stat(path)
				if tc.name == "save failure" {
					requireThat(t, err == nil && info.IsDir(), "cache directory was replaced: %v, %v", info, err)
					requireNoError(t, os.Remove(path))
				} else if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failure was cached: %v", err)
				}
				<-time.After(time.Nanosecond)
				if _, pending := lookup(path, 8, true, summarize); !pending {
					t.Fatal("generation did not retry when the cooldown ended")
				}
				synctest.Wait()
				if draft, pending := lookup(path, 8, true, summarize); len(draft.Highlights) != 5 || pending || calls != 2 {
					t.Fatalf("recovered result = %+v pending=%t calls=%d", draft, pending, calls)
				}
				if got := logs.String(); got != wantLog {
					t.Fatalf("log after recovery = %q, want %q", got, wantLog)
				}
			})
		})
	}
}

func changelogDraft(count int) assistantwire.ChangelogSummaryDraft {
	var draft assistantwire.ChangelogSummaryDraft
	for i := range count {
		draft.Highlights = append(draft.Highlights, assistantwire.ChangelogHighlightDraft{
			Title: fmt.Sprintf("Highlight %d", i), Description: "A simpler way to see what changed.",
		})
	}
	return draft
}

func changelogRequest(api http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:1234"
	if token != "" {
		r.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	}
	w := httptest.NewRecorder()
	api.ServeHTTP(w, r)
	return w
}

func readChangelogResponse(t *testing.T, w *httptest.ResponseRecorder) changelogwire.Response {
	t.Helper()
	var out changelogwire.Response
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}
