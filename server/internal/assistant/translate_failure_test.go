package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/inboxtranslate"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// agyQuotaLine is what agy answers with when its account has no quota left: the run ends normally, and this line is
// the whole answer.
const agyQuotaLine = "⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 118h."

const translateReplyRequest = `{"text":"Hello there, this reply needs a translation.","target":"zh-Hans"}`

// translateOnAPI is a service whose Translation use calls a Messages API connection answering with answer.
func translateOnAPI(t *testing.T, answer http.HandlerFunc) (*Service, *usageStore, *logBuffer) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true
	st := &usageStore{downStore: &downStore{memStore: &memStore{}}}
	s := newServiceOn(t, f, st)
	relay := httptest.NewServer(answer)
	t.Cleanup(relay.Close)
	f.hello.Models.AI = ai.Config{BaseURL: relay.URL, APIKey: "test-key", Model: "relay-model"}
	setModel(t, s, models.PurposeTranslate, ModelBinding{Provider: "legacy.kb"})
	logs := &logBuffer{}
	s.logf = logs.logf
	return s, st, logs
}

// The model declined the text (the Messages API's stop_reason "refusal", #18444). The reader used to get 502
// internal, worded by the apps as "the service couldn't complete this request, try again later", and neither log
// said why: the hub relays the manager's answer as bytes, and the model_usage line only said result=error. Now the
// answer has its own code and a sentence in the reader's language, and the model_usage line names the reason.
func TestTranslateSaysTheModelDeclined(t *testing.T) {
	s, st, logs := translateOnAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "relay-model", "content": []any{}, "stop_reason": "refusal",
			"usage": map[string]int{"input_tokens": 477, "output_tokens": 0}})
	})
	for _, lang := range []i18n.Lang{i18n.En, "zh-Hans", i18n.Ja} {
		status, body := serveJSON(t, s, "POST", "/api/v1/translate/message", string(lang), translateReplyRequest)
		if status != http.StatusUnprocessableEntity || body["code"] != assistantwire.CodeModelRefused ||
			body["error"] != i18n.T(lang, "inbox-errors.translation_refused") {
			t.Fatalf("%s: %d %v; want 422 model_refused in the reader's language", lang, status, body)
		}
	}
	s.waitWorkEvents()
	got := logs.String()
	if !strings.Contains(got, `result=error usage_reported=true input_tokens=477 output_tokens=0`) ||
		!strings.Contains(got, `error="ai: the model declined to answer"`) {
		t.Errorf("the model_usage line does not say why the call failed:\n%s", got)
	}
	if strings.Contains(got, "Hello there") {
		t.Errorf("the log holds the text to translate:\n%s", got)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.calls) == 0 || !st.calls[0].Failed || st.calls[0].Purpose != models.PurposeTranslate {
		t.Fatalf("the declined call was not counted as a failure: %+v", st.calls)
	}
}

// Any other failure stays 502 internal with its words as the detail, and the log holds neither the answer nor the text
// to translate.
func TestTranslateUnexpectedFailureIsInternal(t *testing.T) {
	s, _, logs := translateOnAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "relay-model", "stop_reason": "end_turn",
			"content": []any{map[string]any{"type": "text", "text": "I can't produce that."}}})
	})
	status, body := serveJSON(t, s, "POST", "/api/v1/translate/message", "en", translateReplyRequest)
	if status != http.StatusBadGateway || body["code"] != "internal" || body["detail"] != ai.ErrNoObject.Error() {
		t.Fatalf("%d %v; want 502 internal with the reason as its detail", status, body)
	}
	s.waitWorkEvents()
	got := logs.String()
	if strings.Contains(got, "I can't produce that") || strings.Contains(got, "Hello there") {
		t.Errorf("the log holds the answer or the text to translate:\n%s", got)
	}
}

// A connection held for a used-up quota (the relay's 429 account_quota_exhausted) answers 429 model_quota in the
// reader's language, the first call and the ones put off after it. A quota is never waited for (only a short busy
// pause is, #20110): one request reaches the relay.
func TestTranslateSaysAHeldConnectionIsOutOfQuota(t *testing.T) {
	var sent atomic.Int32
	s, _, _ := translateOnAPI(t, func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"type":"rate_limit_error","code":"account_quota_exhausted","message":"Account usage limit reached"}}`))
	})
	for range 2 {
		status, body := serveJSON(t, s, "POST", "/api/v1/translate/message", "ja", translateReplyRequest)
		if status != http.StatusTooManyRequests || body["code"] != inboxtranslate.CodeModelQuota || body["error"] != i18n.T(i18n.Ja, "inbox-errors.translation_quota") {
			t.Fatalf("%d %v; want 429 model_quota in Japanese", status, body)
		}
	}
	if sent.Load() != 1 {
		t.Errorf("%d requests reached the relay, want 1", sent.Load())
	}
}

// translateOnAgy is a service whose Translation use runs an Antigravity launcher on the main chat's computer.
func translateOnAgy(t *testing.T) (*Service, *viaDevs, *usageStore, *logBuffer) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true
	f.devices = []Device{{ID: "server", Name: "Build machine"}}
	st := &usageStore{downStore: &downStore{memStore: &memStore{}}}
	s := newServiceOn(t, f, st)
	devs := &viaDevs{run: true}
	s.devs = devs
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "anti", Agent: "agy", API: "responses"}})
	if r := modelRequest(s, "PATCH", models.PurposeTranslate, `{"revision":0,"provider":"launcher.anti","model":"gemini-4-hydrogen-high"}`); r.Code != 200 {
		t.Fatalf("pick the launcher: %d %s", r.Code, r.Body.String())
	}
	logs := &logBuffer{}
	s.logf = logs.logf
	return s, devs, st, logs
}

// A launcher's CLI whose account has no quota left ends its run normally with its error line as the answer (#18444).
// model.run returned the line, so the call counted as answered (model_usage result=ok), the JSON reader then failed
// with "no JSON object in reply", and the reader got the same generic 502. The line is now the run's failure: counted
// as one, and said in the reader's words with the launcher, its computer and when the quota resets.
func TestTranslateSaysTheLauncherIsOutOfQuota(t *testing.T) {
	s, devs, st, logs := translateOnAgy(t)
	devs.text = agyQuotaLine

	_, err := s.models().PurposeModel(models.PurposeTranslate).Complete(context.Background(), "", "x", 16)
	var quota *models.ModelQuotaError
	if !errors.As(err, &quota) {
		t.Fatalf("a quota line was taken as an answer: %v", err)
	}
	want := i18n.T(s.lang(context.Background()), "assistant-models.err_run_quota_reason",
		i18n.Args{"name": "Build machine", "launcher": "anti", "reason": "Individual quota reached. Resets in 118h."})
	if err.Error() != want {
		t.Fatalf("the failure reads %q, want %q", err, want)
	}

	status, body := serveJSON(t, s, "POST", "/api/v1/translate/message", "zh-Hans", translateReplyRequest)
	if status != http.StatusTooManyRequests || body["code"] != inboxtranslate.CodeModelQuota || body["error"] != want {
		t.Fatalf("%d %v; want 429 model_quota naming the launcher", status, body)
	}
	s.waitWorkEvents()
	got := logs.String()
	if strings.Contains(got, "result=ok") || !strings.Contains(got, `ERROR model_usage purpose=translate operation= route=cli provider=launcher.anti model=m-run result=error`) ||
		!strings.Contains(got, "Individual quota reached") {
		t.Errorf("the model_usage line counts a quota line as an answer:\n%s", got)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.calls) != 2 || !st.calls[0].Failed || !st.calls[1].Failed {
		t.Fatalf("the runs answered with a quota line were not counted as failures: %+v", st.calls)
	}
}

// The other error lines a CLI can answer with: a signed-out account reads as the node's coded logged-out failure, any
// other status goes as the CLI wrote it, and an answer that only quotes such a line is an answer. Claude Code and
// Codex fail the run itself on a usage limit, with their line as the node's error: the same quota failure.
func TestModelRunAnswerThatIsAnErrorLineFails(t *testing.T) {
	s, devs, _, _ := translateOnAgy(t)
	ctx := context.Background()
	lang := s.lang(ctx)
	args := i18n.Args{"name": "Build machine", "launcher": "anti"}
	ask := func() (string, error) {
		return s.models().PurposeModel(models.PurposeTranslate).Complete(ctx, "", "x", 16)
	}

	devs.text = "⚠ UNAUTHENTICATED (code 401): Please sign in."
	if _, err := ask(); err == nil || err.Error() != i18n.T(lang, "assistant-models.err_run_logged_out", args) {
		t.Fatalf("signed out: %v", err)
	}
	devs.text = "⚠ INTERNAL (code 500): Something went wrong."
	if _, err := ask(); err == nil || err.Error() != "model.run: "+devs.text {
		t.Fatalf("another error line: %v", err)
	}
	devs.text = fmt.Sprintf(`{"texts":[%q]}`, agyQuotaLine)
	if text, err := ask(); err != nil || text != devs.text {
		t.Fatalf("an answer quoting the line failed: %q %v", text, err)
	}

	devs.text = ""
	devs.err = errors.New("model.run: You've hit your session limit · resets 4:20pm (UTC)")
	var quota *models.ModelQuotaError
	if _, err := ask(); !errors.As(err, &quota) || !strings.Contains(err.Error(), "resets 4:20pm (UTC)") {
		t.Fatalf("a run failed by a usage limit: %v", err)
	}
	devs.err = errors.New("model.run: connect ECONNREFUSED")
	if _, err := ask(); err == nil || errors.As(err, &quota) || err.Error() != "model.run: connect ECONNREFUSED" {
		t.Fatalf("another failure of the run: %v", err)
	}
}

// The connection test (Settings › Models' Test, the settings tool's test action) on a node from before #18444, which
// passes a check answered with the CLI's quota line: it fails with that line, records no pass, and the launcher's
// health classes the line as its account's limit rather than something to repair.
func TestConnectionTestFailsOnACLIQuotaLine(t *testing.T) {
	s, f, _ := modelService(t)
	f.mu.Lock()
	f.checks = map[string]proto.LauncherCheck{"server/claude": {OK: true, Agent: "agy", Model: "gemini-4-hydrogen-high", Answer: agyQuotaLine}}
	f.mu.Unlock()
	result := s.Tool(context.Background(), ToolCall{Name: "persona_settings", MachineID: "server", Arguments: modelGroupArgs(t, "test", "model_config.translate", "launcher.claude")})
	text := modelGroupResultText(result)
	var out struct {
		Check proto.LauncherCheck `json:"check"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	if out.Check.OK || out.Check.Error != agyQuotaLine || out.Check.Answer != "" {
		t.Fatalf("a quota line passed the connection test: %+v", out.Check)
	}
	if rec, ok := s.models().LauncherHealth(context.Background(), "server", "claude"); ok && rec.State == models.HealthOK {
		t.Fatalf("the failed test was recorded as a pass: %+v", rec)
	}
	if kind := models.ClassifyLauncherError(agyQuotaLine); kind != models.ErrKindUsageLimit {
		t.Fatalf("the quota line is classed %q, want a usage limit", kind)
	}
}
