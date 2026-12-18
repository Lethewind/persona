package secondopinionadapt_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/secondopinionadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A reviewer that answered with a cut-off or unparseable reply is reported as such through the review route, not as
// an unavailable reviewer, and a model whose output limit is unknown gets the extension's full budget (#34734).
func TestSecondOpinionReviewRouteReplies(test *testing.T) {
	if _, compiled := builtinext.LookupProgram(reviewID); !compiled {
		test.Skip("second-opinion is not built in")
	}
	if os.Getenv(dbtest.Env) == "" {
		test.Skip(dbtest.Env + " not set")
	}
	ctx := test.Context()
	store, err := db.Open(ctx, os.Getenv(dbtest.Env), db.ManagerSet)
	checkReview(test, err)
	test.Cleanup(store.Close)
	checkReview(test, store.TruncateForTest(ctx))
	lease, err := store.AcquireManagerWriterLease(ctx, "review-test", 5*time.Minute)
	checkReview(test, err)
	store.SetWriterLease(lease)
	checkReview(test, store.PutSetting(ctx, "extension_sandbox", json.RawMessage(`{"seeded":true,"on":{"second-opinion":false}}`)))
	checkReview(test, store.PutSetting(ctx, secondopinionadapt.PolicySettingKey, json.RawMessage(`{"daily_limit":20}`)))
	var mode atomic.Value
	var maxTokens atomic.Int64
	fake, _ := reviewFixture(test, func(out http.ResponseWriter, req *http.Request) {
		var body struct {
			MaxTokens int64 `json:"max_tokens"`
		}
		raw, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(raw, &body)
		maxTokens.Store(body.MaxTokens)
		const review = `{"outcome":"no_blocking_found","summary":"Review complete","findings":[],"uncovered_scope":[]}`
		switch mode.Load() {
		case "truncated":
			fmt.Fprintf(out, `{"model":"review-model","stop_reason":"max_tokens","content":[{"type":"text","text":%q}]}`, review[:40])
		case "thinking only":
			// The whole output budget went on thinking: no text, stopped at max_tokens.
			fmt.Fprint(out, `{"model":"review-model","stop_reason":"max_tokens","content":[{"type":"thinking","thinking":"Weighing the plan"}]}`)
		case "empty":
			fmt.Fprint(out, `{"model":"review-model","stop_reason":"end_turn","content":[{"type":"text","text":" "}]}`)
		case "invalid":
			fmt.Fprint(out, `{"model":"review-model","stop_reason":"end_turn","content":[{"type":"text","text":"The plan looks fine."}]}`)
		case "upstream":
			http.Error(out, "upstream refused", http.StatusBadRequest)
		default:
			fmt.Fprintf(out, `{"model":"review-model","stop_reason":"end_turn","content":[{"type":"text","text":%q}]}`, review)
		}
	})
	// A relay's model list often omits max_output_tokens.
	fake.cfg.ModelMaxOutputTokens = 0
	// A short directory: the extension's socket lives under it.
	dir, err := os.MkdirTemp("", "so-")
	checkReview(test, err)
	test.Cleanup(func() { os.RemoveAll(dir) })
	var manager *extmgr.Manager
	mux := http.NewServeMux()
	client := secondopinionadapt.Bind(storedHost{fake, store}, func() any { return manager }, func(context.Context) i18n.Lang { return i18n.En }, func(pattern string, handler http.HandlerFunc) { mux.HandleFunc(pattern, handler) })
	manager = extmgr.New(extmgr.Options{
		Dir: dir, Config: &extmgr.Config{Listen: ":18661", Token: rand.Text(), PublicURL: "http://hub.example:18661"}, Store: store, ScopedReview: client,
		Lang: func() i18n.Lang { return i18n.En }, BuiltinBootstraps: map[string]extension.BuiltinBootstrap{reviewID: db.BootstrapDefaultOnBuiltin}, BuiltinModuleAliases: []string{reviewID},
	})
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- manager.Run(run) }()
	test.Cleanup(func() {
		cancel()
		checkReview(test, <-done)
	})
	wait, stopWaiting := context.WithTimeout(ctx, 15*time.Second)
	defer stopWaiting()
	for !client.Available(wait) {
		select {
		case <-wait.Done():
			test.Fatalf("review extension unavailable: %v", wait.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	for _, tc := range []struct {
		mode   string
		status int
		code   assistantwire.SecondOpinionErrorCode
	}{
		{"truncated", http.StatusBadGateway, assistantwire.SecondOpinionErrReviewTruncated},
		{"thinking only", http.StatusBadGateway, assistantwire.SecondOpinionErrReviewTruncated},
		{"empty", http.StatusBadGateway, assistantwire.SecondOpinionErrReviewerUnavailable},
		{"invalid", http.StatusBadGateway, assistantwire.SecondOpinionErrReviewIncomplete},
		{"upstream", http.StatusBadGateway, assistantwire.SecondOpinionErrReviewerUnavailable},
		{"complete", http.StatusOK, ""},
	} {
		test.Run(tc.mode, func(t *testing.T) {
			mode.Store(tc.mode)
			maxTokens.Store(0)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, assistantwire.SecondOpinionPath+"/review", strings.NewReader(`{"kind":"plan","plan_id":"plan","force_refresh":true}`))
			req.Header.Set(assistantwire.RoleHeader, "full")
			out := httptest.NewRecorder()
			mux.ServeHTTP(out, req)
			var failure assistantwire.SecondOpinionError
			_ = json.Unmarshal(out.Body.Bytes(), &failure)
			if out.Code != tc.status || failure.Code != tc.code {
				t.Fatalf("got %d %s, want %d %q", out.Code, out.Body, tc.status, tc.code)
			}
			if got := maxTokens.Load(); got != 16384 {
				t.Fatalf("max_tokens = %d, want the extension's 16384 for an unknown model limit", got)
			}
		})
	}
}
