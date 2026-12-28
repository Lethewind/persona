package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/rpc"
)

type draftProvenanceHub struct {
	draftServiceHub
	mu      sync.Mutex
	sends   []map[string]any
	nextErr error
	hold    chan struct{}
	entered chan struct{}
}

func (h *draftProvenanceHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method == w.InboxConfigMethod {
		h.mu.Lock()
		cfg := h.cfg
		h.mu.Unlock()
		raw, _ := json.Marshal(cfg)
		return raw, nil
	}
	if call.Method == w.InboxReply {
		var params map[string]any
		raw, _ := json.Marshal(call.Params)
		_ = json.Unmarshal(raw, &params)
		h.mu.Lock()
		hold := h.hold
		entered := h.entered
		err := h.nextErr
		h.hold = nil
		h.entered = nil
		h.nextErr = nil
		h.sends = append(h.sends, params)
		h.mu.Unlock()
		if hold != nil {
			if entered != nil {
				close(entered)
			}
			<-hold
		}
		if err != nil {
			return nil, err
		}
		return json.Marshal(w.InboxSent{MessageRef: "msg-sent"})
	}
	return h.draftServiceHub.AppCall(ctx, call)
}

func (h *draftProvenanceHub) sendCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sends)
}

func (h *draftProvenanceHub) lastSendParams() map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.sends) == 0 {
		return nil
	}
	return h.sends[len(h.sends)-1]
}

func draftProvenanceReplyPolicy() *w.InboxReplyPolicyConfig {
	return &w.InboxReplyPolicyConfig{
		Enabled:  true,
		Revision: "test-v1",
		Sources:  []string{"example"},
		Categories: map[string]string{
			"ordinary_coordination": "owner_draft",
			"unknown":               "owner_only",
		},
	}
}

func newDraftProvenanceHarness(t *testing.T, st *draftServiceMemStore, draftText string) (*assistant.Service, *draftServiceMemStore, *draftProvenanceHub, func(string)) {
	t.Helper()
	var textMu sync.Mutex
	currentText := draftText
	setText := func(next string) {
		textMu.Lock()
		currentText = next
		textMu.Unlock()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		system, _ := req["system"].(string)
		textMu.Lock()
		reply := currentText
		textMu.Unlock()
		if strings.Contains(system, "category") {
			reply = `{"category":"ordinary_coordination"}`
		}
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(map[string]any{
			"content": []map[string]any{{"type": "text", "text": reply}},
		})
	}))
	t.Cleanup(srv.Close)

	keyFile := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(keyFile, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	kbDir := t.TempDir()
	if _, err := kb.NewStore(kbDir); err != nil {
		t.Fatal(err)
	}
	if st == nil {
		st = newDraftServiceMemStore()
	}
	hub := &draftProvenanceHub{
		draftServiceHub: draftServiceHub{
			hello: assistant.Hello{
				Owner:  "Owner",
				Locale: "en",
				KB:     &w.KBSettings{},
				Models: w.HubModels{
					AI: aiwire.Config{BaseURL: srv.URL, APIKeyFile: keyFile, Model: "synthetic-model"},
				},
			},
			cfg: w.InboxConfig{ReplyPolicy: draftProvenanceReplyPolicy()},
		},
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	svc.SetExtensions(fakeNamedExtTools{names: map[string]string{
		"ext-alpha": "Extension Alpha",
		"ext-beta":  "Extension Beta",
	}})
	stopAssistant(t, svc)
	return svc, st, hub, setText
}

func seedDraftProvenanceItem(t *testing.T, st *draftServiceMemStore, id string, edit func(*assistant.InboxItem)) *assistant.InboxItem {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	it := &assistant.InboxItem{
		ID:        id,
		Source:    "example",
		Kind:      assistant.KindDM,
		Account:   "example",
		Title:     "Coordination thread",
		Sender:    "Alex Example",
		Preview:   "Can you share the update?",
		Context:   "Alex Example: Can you share the update?",
		Last:      "m1",
		Tier:      assistant.TierAction,
		StartedAt: now,
		UpdatedAt: now,
		Connector: &assistant.InboxConnector{Thread: "thread-" + id, CanReply: true},
	}
	if edit != nil {
		edit(it)
	}
	seedInboxItem(t, st, it)
	return it
}

func loadStoredInboxItem(t *testing.T, st *draftServiceMemStore, id string) *assistant.InboxItem {
	t.Helper()
	raw, ok, err := st.InboxItem(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("load stored item %s: ok=%v err=%v", id, ok, err)
	}
	var it assistant.InboxItem
	if err := json.Unmarshal(raw, &it); err != nil {
		t.Fatalf("decode stored item %s: %v", id, err)
	}
	return &it
}

type expectedHandlingChainEvent struct {
	text   string
	detail string
}

// verifyDraftHandlingChain parses the serialized chain array directly (never inspecting suggestion
// fields or raw JSON substrings) and verifies each ChainHandling entry's exact localized text and detail.
func verifyDraftHandlingChain(rawPayload string, want []expectedHandlingChainEvent) error {
	var parsed assistant.InboxItem
	if err := json.Unmarshal([]byte(rawPayload), &parsed); err != nil {
		return fmt.Errorf("decode chain payload: %w", err)
	}
	var handling []expectedHandlingChainEvent
	for _, entry := range parsed.Chain {
		if entry.Kind == assistant.ChainHandling {
			handling = append(handling, expectedHandlingChainEvent{text: entry.Text, detail: entry.Detail})
		}
	}
	if len(handling) != len(want) {
		return fmt.Errorf("handling chain entries = %+v (len %d), want %+v (len %d)", handling, len(handling), want, len(want))
	}
	for i := range want {
		if handling[i].text != want[i].text {
			return fmt.Errorf("handling chain[%d].text = %q, want %q", i, handling[i].text, want[i].text)
		}
		if handling[i].detail != want[i].detail {
			return fmt.Errorf("handling chain[%d].detail = %q, want %q", i, handling[i].detail, want[i].detail)
		}
	}
	return nil
}

// preChangeSameReplySuggestion models the upstream comparison, including both publisher fields.
func preChangeSameReplySuggestion(a, b *record.InboxSuggestion, ignoreDraftingProvenance bool) bool {
	if a == nil || b == nil || a.Kind != assistant.SuggestReply || b.Kind != assistant.SuggestReply || a.Handback || b.Handback {
		return false
	}
	x, y := *a, *b
	x.Note, y.Note, x.Due, y.Due, x.Cwd, y.Cwd, x.MachineID, y.MachineID = "", "", "", "", "", "", "", ""
	if ignoreDraftingProvenance {
		x.Conversation, y.Conversation, x.Owner, y.Owner = nil, nil, nil, nil
	}
	x.ReplyCategory, y.ReplyCategory, x.ReplyMode, y.ReplyMode = "", "", "", ""
	x.ReplyClassifiedOf, y.ReplyClassifiedOf, x.ReplyPolicyRev, y.ReplyPolicyRev = "", "", "", ""
	x.ReplyReviewed, y.ReplyReviewed = false, false
	x.ReplyInstruction, y.ReplyInstruction = "", ""
	x.ReplyPublicationFailed, y.ReplyPublicationFailed = false, false
	x.OnDemand, y.OnDemand = false, false
	x.ReplyPublicationPending, y.ReplyPublicationPending = false, false
	if !slices.Equal(x.Changes, y.Changes) || !slices.Equal(x.Mentions, y.Mentions) {
		return false
	}
	x.Changes, y.Changes = nil, nil
	x.Mentions, y.Mentions = nil, nil
	x.Links, y.Links = nil, nil
	x.ReplyPolicy, y.ReplyPolicy = nil, nil
	x.LintReport, y.LintReport, x.TelemetryLintReport, y.TelemetryLintReport, x.ComposeAnnotated, y.ComposeAnnotated = nil, nil, nil, nil, false, false
	x.Version, y.Version, x.At, y.At, x.ToneCard, x.DraftSeq, y.DraftSeq, x.DraftSeqKnown, y.DraftSeqKnown = 0, 0, time.Time{}, time.Time{}, y.ToneCard, 0, 0, false, false
	return reflect.DeepEqual(x, y)
}

// simulatePreChangeStorageDecode removes the two fields unknown to the
// previous reader before loading the remaining row into the current service.
func simulatePreChangeStorageDecode(t *testing.T, raw []byte) *assistant.InboxItem {
	t.Helper()
	var row map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&row); err != nil {
		t.Fatal(err)
	}
	strip := func(card any) {
		fields, _ := card.(map[string]any)
		delete(fields, "on_demand_extension")
		delete(fields, "on_demand_extension_name")
	}
	strip(row["suggestion"])
	attempts, _ := row["suggestion_attempts"].([]any)
	for _, value := range attempts {
		attempt, _ := value.(map[string]any)
		strip(attempt["proposal"])
	}
	legacy, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var it assistant.InboxItem
	if err := json.Unmarshal(legacy, &it); err != nil {
		t.Fatal(err)
	}
	return &it
}

// preChangeUncertainReplyOperation checks the match used by inheritReplyUncertainty
// for these fixtures, which have no mentions and keep a frozen proposal.
func preChangeUncertainReplyOperation(it *assistant.InboxItem, g *assistant.InboxSuggestion, text string) *assistant.InboxSuggestionAttempt {
	if g == nil {
		return nil
	}
	actual := *g
	actual.Text = text
	target := record.SuggestionReplyTarget(it)
	for _, a := range it.SuggestionAttempts {
		if a == nil || (a.Status != record.SuggestionUnknown && a.Status != record.SuggestionSending) || a.Target != target || a.Proposal == nil {
			continue
		}
		attemptActual := *a.Proposal
		attemptActual.Text = a.Text
		if preChangeSameReplySuggestion(&attemptActual, &actual, false) {
			return a
		}
	}
	return nil
}

func checkStoredDraftCaller(t *testing.T, g *record.InboxSuggestion, id, name string) {
	t.Helper()
	raw, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	var card map[string]any
	if err := json.Unmarshal(raw, &card); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"on_demand_extension": id, "on_demand_extension_name": name} {
		got, present := card[key]
		if (want == "" && present) || (want != "" && got != want) {
			t.Fatalf("stored %s = %v, want %q (omit when empty)", key, got, want)
		}
	}
}

func TestExtensionOnDemandDraftProvenanceCrossExtAndExplicitComparison(t *testing.T) {
	const itemID = "example:prov-1"
	const itemOnDemand = "example:compare-ondemand"
	const itemPublish = "example:compare-publish"
	const draftText = "I will share the update this afternoon."

	svc, st, hub, _ := newDraftProvenanceHarness(t, nil, draftText)
	seedDraftProvenanceItem(t, st, itemID, nil)
	seedDraftProvenanceItem(t, st, itemOnDemand, nil)
	seedDraftProvenanceItem(t, st, itemPublish, nil)

	extAlpha := map[string]string{assistant.RoleHeader: "extension", assistant.ExtensionHeader: "ext-alpha"}
	extBeta := map[string]string{assistant.RoleHeader: "extension", assistant.ExtensionHeader: "ext-beta"}
	ownerHeaders := map[string]string{assistant.RoleHeader: "full"}

	wantAlphaChain := inboxcontext.SuggestedReplyChainText("en", "ext-alpha", "Extension Alpha")
	wantBetaChain := inboxcontext.SuggestedReplyChainText("en", "ext-beta", "Extension Beta")
	wantAssistantChain := inboxcontext.SuggestedReplyChainText("en", "", "")

	// 1. Extension A requests an on-demand draft WITHOUT publish_suggestion.
	code, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
		`{"instruction":"say this afternoon","text":"Fallback text must be ignored"}`, extAlpha)
	ver1, _ := out["suggestion_version"].(float64)
	if code != http.StatusOK || out["text"] != draftText || ver1 != 1 {
		t.Fatalf("ext-alpha on-demand draft = %d %s, want 200 text=%q version=1", code, raw, draftText)
	}
	stored1 := loadStoredInboxItem(t, st, itemID)
	checkStoredDraftCaller(t, stored1.Suggestion, "ext-alpha", "Extension Alpha")
	if stored1.Suggestion == nil || !stored1.Suggestion.OnDemand ||
		stored1.Suggestion.PublishedByExtension != "" ||
		stored1.Suggestion.PublishedByExtensionName != "" {
		t.Fatalf("stored on-demand suggestion = %+v, want OnDemand=true, stored PublishedByExtension empty, OnDemandExtension=ext-alpha", stored1.Suggestion)
	}

	// Owner view exposes projected extension attribution AND handling chain entry explicitly names Extension Alpha.
	gCode, gOut, gRaw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+itemID, "", ownerHeaders)
	if gCode != http.StatusOK {
		t.Fatalf("owner GET item = %d %s", gCode, gRaw)
	}
	sug, _ := gOut["suggestion"].(map[string]any)
	if sug["published_by_extension"] != "ext-alpha" || sug["published_by_extension_name"] != "Extension Alpha" {
		t.Fatalf("listed suggestion attribution = %+v", sug)
	}
	if _, leaked := sug["on_demand_extension"]; leaked {
		t.Fatalf("listed suggestion leaked internal on_demand_extension: %+v", sug)
	}
	if err := verifyDraftHandlingChain(gRaw, []expectedHandlingChainEvent{
		{text: wantAlphaChain, detail: draftText},
	}); err != nil {
		t.Fatalf("ext-alpha handling chain verification failed: %v (payload=%s)", err, gRaw)
	}

	// Self-check that verifyDraftHandlingChain rejects missing or misattributed chain entries even when
	// suggestion.published_by_extension_name is "Extension Alpha" (closes false-positive substring checks).
	if err := verifyDraftHandlingChain(`{"suggestion":{"published_by_extension":"ext-alpha","published_by_extension_name":"Extension Alpha"},"chain":[]}`,
		[]expectedHandlingChainEvent{{text: wantAlphaChain, detail: draftText}}); err == nil {
		t.Fatal("verifyDraftHandlingChain unexpectedly passed with missing handling chain entry")
	}
	if err := verifyDraftHandlingChain(fmt.Sprintf(`{"suggestion":{"published_by_extension":"ext-alpha","published_by_extension_name":"Extension Alpha"},"chain":[{"kind":"handling","text":%q,"detail":%q}]}`,
		wantAssistantChain, draftText),
		[]expectedHandlingChainEvent{{text: wantAlphaChain, detail: draftText}}); err == nil {
		t.Fatal("verifyDraftHandlingChain unexpectedly passed with assistant-misattributed chain entry")
	}
	if err := verifyDraftHandlingChain(fmt.Sprintf(`{"suggestion":{"published_by_extension":"ext-beta","published_by_extension_name":"Extension Beta"},"chain":[{"kind":"handling","text":%q,"detail":%q},{"kind":"handling","text":%q,"detail":%q}]}`,
		wantAlphaChain, draftText, wantAlphaChain, draftText),
		[]expectedHandlingChainEvent{{text: wantAlphaChain, detail: draftText}, {text: wantBetaChain, detail: draftText}}); err == nil {
		t.Fatal("verifyDraftHandlingChain unexpectedly passed when second takeover event was misattributed to Extension Alpha")
	}

	// Extension confirm remains forbidden (403 extension_confirm_forbidden).
	cCode, cOut, cRaw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/suggestion",
		`{"version":1,"action":"confirm"}`, extAlpha)
	if cCode != http.StatusForbidden || cOut["code"] != inboxcontext.CodeExtensionConfirmForbidden || hub.sendCount() != 0 {
		t.Fatalf("extension confirm = %d %s sends=%d, want 403 %s", cCode, cRaw, hub.sendCount(), inboxcontext.CodeExtensionConfirmForbidden)
	}

	// 2. Different extension (Extension B) takes over the on-demand draft when no send is uncertain:
	// attribution transitions cleanly to ext-beta while staying OnDemand=true, and the parsed chain
	// records Extension Alpha first and Extension Beta second.
	code2, out2, raw2 := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
		`{"instruction":"say this afternoon"}`, extBeta)
	ver2, _ := out2["suggestion_version"].(float64)
	if code2 != http.StatusOK || out2["text"] != draftText || ver2 != 2 {
		t.Fatalf("ext-beta on-demand draft = %d %s, want 200 version=2", code2, raw2)
	}
	stored2 := loadStoredInboxItem(t, st, itemID)
	checkStoredDraftCaller(t, stored2.Suggestion, "ext-beta", "Extension Beta")
	if stored2.Suggestion == nil || !stored2.Suggestion.OnDemand ||
		stored2.Suggestion.PublishedByExtension != "" {
		t.Fatalf("cross-extension on-demand suggestion = %+v, want OnDemand=true and OnDemandExtension=ext-beta", stored2.Suggestion)
	}
	gCode2, gOut2, gRaw2 := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+itemID, "", ownerHeaders)
	if gCode2 != http.StatusOK {
		t.Fatalf("owner GET after ext-beta takeover = %d %s", gCode2, gRaw2)
	}
	sug2, _ := gOut2["suggestion"].(map[string]any)
	if sug2["published_by_extension"] != "ext-beta" || sug2["published_by_extension_name"] != "Extension Beta" {
		t.Fatalf("listed suggestion after ext-beta takeover = %+v", sug2)
	}
	if err := verifyDraftHandlingChain(gRaw2, []expectedHandlingChainEvent{
		{text: wantAlphaChain, detail: draftText},
		{text: wantBetaChain, detail: draftText},
	}); err != nil {
		t.Fatalf("cross-extension handling chain verification failed: %v (payload=%s)", err, gRaw2)
	}

	// 3. Rejecting the extension on-demand draft STILL records RejectedReplyDrafts (OnDemand semantics preserved).
	rCode, _, rRaw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/suggestion",
		`{"version":2,"action":"reject"}`, ownerHeaders)
	if rCode != http.StatusOK {
		t.Fatalf("owner reject on-demand draft = %d %s", rCode, rRaw)
	}
	afterReject := loadStoredInboxItem(t, st, itemID)
	if !slices.Contains(afterReject.RejectedReplyDrafts, draftText) {
		t.Fatalf("RejectedReplyDrafts = %v, want %q recorded for rejected on-demand extension draft", afterReject.RejectedReplyDrafts, draftText)
	}

	// 4. Side-by-side comparison: on-demand extension draft vs explicit publish_suggestion=true extension card
	// for OnDemand flag, rejection accounting, and model-draft send accounting (params["draft"]).
	if c, _, r := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemOnDemand+"/draft",
		`{"instruction":"confirm timing"}`, extAlpha); c != http.StatusOK {
		t.Fatalf("on-demand draft = %d %s", c, r)
	}
	onDemand := loadStoredInboxItem(t, st, itemOnDemand).Suggestion
	checkStoredDraftCaller(t, onDemand, "ext-alpha", "Extension Alpha")
	if s := onDemand; s == nil || !s.OnDemand || s.PublishedByExtension != "" {
		t.Fatalf("on-demand card = %+v, want OnDemand=true OnDemandExtension=ext-alpha", s)
	}
	if c, _, r := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemOnDemand+"/suggestion",
		`{"version":1,"action":"confirm","client_id":"00000000-0000-4000-8000-000000000011"}`, ownerHeaders); c != http.StatusOK {
		t.Fatalf("confirm on-demand extension draft = %d %s", c, r)
	}
	if got := hub.lastSendParams()["draft"]; got == nil {
		t.Fatalf("on-demand extension draft confirm omitted model-draft accounting (params=%+v)", hub.lastSendParams())
	}

	if c, _, r := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemPublish+"/draft",
		`{"text":"Extension authored reply.","publish_suggestion":true}`, extAlpha); c != http.StatusOK {
		t.Fatalf("explicit publish draft = %d %s", c, r)
	}
	published := loadStoredInboxItem(t, st, itemPublish).Suggestion
	checkStoredDraftCaller(t, published, "", "")
	if s := published; s == nil || s.OnDemand || s.PublishedByExtension != "ext-alpha" {
		t.Fatalf("explicit publish card = %+v, want OnDemand=false PublishedByExtension=ext-alpha", s)
	}
	if c, _, r := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemPublish+"/suggestion",
		`{"version":1,"action":"reject"}`, ownerHeaders); c != http.StatusOK {
		t.Fatalf("reject explicit publish = %d %s", c, r)
	}
	if rej := loadStoredInboxItem(t, st, itemPublish).RejectedReplyDrafts; len(rej) != 0 {
		t.Fatalf("explicit publish rejection recorded RejectedReplyDrafts = %v, want empty", rej)
	}
	if c, _, r := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemPublish+"/draft",
		`{"text":"Extension authored reply.","publish_suggestion":true}`, extAlpha); c != http.StatusOK {
		t.Fatalf("explicit publish draft v2 = %d %s", c, r)
	}
	if c, _, r := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemPublish+"/suggestion",
		`{"version":2,"action":"confirm","client_id":"00000000-0000-4000-8000-000000000012"}`, ownerHeaders); c != http.StatusOK {
		t.Fatalf("confirm explicit publish = %d %s", c, r)
	}
	if got := hub.lastSendParams()["draft"]; got != nil {
		t.Fatalf("explicit publish confirm sent model-draft accounting = %+v, want nil", got)
	}
}

func TestExtensionOnDemandDraftDedupSendingUnknownAndReload(t *testing.T) {
	const replyText = "Same physical reply protected from duplicate sends."
	extAlpha := map[string]string{assistant.RoleHeader: "extension", assistant.ExtensionHeader: "ext-alpha"}
	extBeta := map[string]string{assistant.RoleHeader: "extension", assistant.ExtensionHeader: "ext-beta"}
	ownerHeaders := map[string]string{assistant.RoleHeader: "full"}

	t.Run("sending-in-flight blocks same-text extension on-demand draft", func(t *testing.T) {
		const itemID = "example:dedup-sending"
		svc, st, hub, _ := newDraftProvenanceHarness(t, nil, replyText)
		seedDraftProvenanceItem(t, st, itemID, nil)

		if c, _, r := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
			`{"instruction":"draft"}`, extAlpha); c != http.StatusOK {
			t.Fatalf("ext-alpha draft = %d %s", c, r)
		}

		hold := make(chan struct{})
		entered := make(chan struct{})
		hub.mu.Lock()
		hub.hold = hold
		hub.entered = entered
		hub.mu.Unlock()

		confirmDone := make(chan int, 1)
		go func() {
			c, _, _ := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/suggestion",
				`{"version":1,"action":"confirm","client_id":"00000000-0000-4000-8000-000000000021"}`, ownerHeaders)
			confirmDone <- c
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("confirm did not reach InboxReply")
		}

		for name, hdr := range map[string]map[string]string{"ext-beta": extBeta, "ext-alpha": extAlpha} {
			c, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
				`{"instruction":"draft"}`, hdr)
			if c != http.StatusConflict || out["code"] != "conflict" {
				close(hold)
				t.Fatalf("%s on-demand draft while sending = %d %s, want 409 conflict", name, c, raw)
			}
		}

		close(hold)
		select {
		case c := <-confirmDone:
			if c != http.StatusOK {
				t.Fatalf("held confirm finished with %d, want 200", c)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("held confirm did not return")
		}
		if got := hub.sendCount(); got != 1 {
			t.Fatalf("physical sends = %d, want 1", got)
		}
	})

	t.Run("unknown-outcome and reload preserve dedup across extensions and twin drafts", func(t *testing.T) {
		const itemID = "example:dedup-unknown-reload"
		st := newDraftServiceMemStore()
		svc, _, hub, _ := newDraftProvenanceHarness(t, st, replyText)
		seedDraftProvenanceItem(t, st, itemID, nil)

		if c, _, r := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
			`{"instruction":"draft"}`, extAlpha); c != http.StatusOK {
			t.Fatalf("ext-alpha draft = %d %s", c, r)
		}
		hub.mu.Lock()
		hub.nextErr = rpc.ErrDropped
		hub.mu.Unlock()
		if c, _, r := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/suggestion",
			`{"version":1,"action":"confirm","client_id":"00000000-0000-4000-8000-000000000022"}`, ownerHeaders); c != http.StatusBadGateway {
			t.Fatalf("uncertain confirm = %d %s, want 502", c, r)
		}
		if got := hub.sendCount(); got != 1 {
			t.Fatalf("initial uncertain send count = %d, want 1", got)
		}

		if c, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
			`{"instruction":"draft"}`, extBeta); c != http.StatusConflict || out["code"] != "conflict" {
			t.Fatalf("ext-beta draft after unknown = %d %s, want 409 conflict", c, raw)
		}

		svc2, _, hub2, _ := newDraftProvenanceHarness(t, st, replyText)
		if c, out, raw := callWorkContext(t, svc2, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
			`{"instruction":"draft"}`, extBeta); c != http.StatusConflict || out["code"] != "conflict" {
			t.Fatalf("ext-beta draft after reload = %d %s, want 409 conflict", c, raw)
		}
		if c, out, raw := callWorkContext(t, svc2, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
			`{"instruction":"draft"}`, ownerHeaders); c != http.StatusConflict || out["code"] != "conflict" {
			t.Fatalf("owner draft after reload = %d %s, want 409 conflict", c, raw)
		}
		if got := hub2.sendCount(); got != 0 {
			t.Fatalf("reloaded service physical sends = %d, want 0", got)
		}
	})

	t.Run("twin-or-handoff-unknown-blocks-extension-on-demand-draft-before-and-after-reload", func(t *testing.T) {
		const itemID = "example:dedup-handoff-unknown"
		st := newDraftServiceMemStore()
		seedDraftProvenanceItem(t, st, itemID, nil)
		setupSvc, _, _, _ := newDraftProvenanceHarness(t, st, replyText)
		if c, _, r := callWorkContext(t, setupSvc, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
			`{"instruction":"draft"}`, ownerHeaders); c != http.StatusOK {
			t.Fatalf("seed policy draft = %d %s", c, r)
		}
		stored := loadStoredInboxItem(t, st, itemID)
		ref := &w.SessionRef{MachineID: "m1", SessionID: "s1"}
		stored.Suggestion.OnDemand = false
		stored.Suggestion.Conversation = ref
		stored.Suggestion.Owner = ref
		seedInboxItem(t, st, stored)

		svc, _, hub, _ := newDraftProvenanceHarness(t, st, replyText)
		hub.mu.Lock()
		hub.nextErr = rpc.ErrDropped
		hub.mu.Unlock()
		if c, _, r := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/suggestion",
			`{"version":1,"action":"confirm","client_id":"00000000-0000-4000-8000-000000000025"}`, ownerHeaders); c != http.StatusBadGateway {
			t.Fatalf("handoff confirm drop = %d %s, want 502", c, r)
		}
		if c, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
			`{"instruction":"draft"}`, extAlpha); c != http.StatusConflict || out["code"] != "conflict" {
			t.Fatalf("ext-alpha draft after handoff unknown = %d %s, want 409 conflict", c, raw)
		}
		svc2, _, hub2, _ := newDraftProvenanceHarness(t, st, replyText)
		if c, out, raw := callWorkContext(t, svc2, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
			`{"instruction":"draft"}`, extAlpha); c != http.StatusConflict || out["code"] != "conflict" {
			t.Fatalf("ext-alpha draft after handoff reload = %d %s, want 409 conflict", c, raw)
		}
		if got := hub2.sendCount(); got != 0 {
			t.Fatalf("reloaded handoff service physical sends = %d, want 0", got)
		}
	})

	t.Run("reloaded persisted sending attempt inherits uncertainty onto cross-extension on-demand card", func(t *testing.T) {
		const itemID = "example:dedup-reload-sending-inherit"
		st := newDraftServiceMemStore()
		now := time.Now().UTC().Truncate(time.Second)
		seedDraftProvenanceItem(t, st, itemID, func(it *assistant.InboxItem) {
			target := record.SuggestionReplyTarget(it)
			policySnap := &assistant.InboxReplyPolicySnapshot{
				Category:       "ordinary_coordination",
				Route:          "owner_draft",
				ContentVersion: record.ReplyPolicyContentVersion(it),
				PolicyRevision: "test-v1",
			}
			v1 := &assistant.InboxSuggestion{
				Version:     1,
				Kind:        assistant.SuggestReply,
				Text:        replyText,
				At:          now.Add(-time.Minute),
				SourceOf:    target,
				ReplyPolicy: policySnap,
			}
			v1.SetDraftAttribution(false, "ext-alpha", "Extension Alpha")
			v2 := &assistant.InboxSuggestion{
				Version:     2,
				Kind:        assistant.SuggestReply,
				Text:        replyText,
				At:          now,
				SourceOf:    target,
				ReplyPolicy: policySnap,
			}
			v2.SetDraftAttribution(false, "ext-beta", "Extension Beta")
			it.SuggestSeq = 2
			it.Suggestion = v2
			it.ReplyPolicy = policySnap
			it.SuggestionAttempts = []*assistant.InboxSuggestionAttempt{{
				Version:  1,
				Status:   record.SuggestionSending,
				Text:     replyText,
				At:       now.Add(-time.Minute),
				ClientID: "00000000-0000-4000-8000-000000000023",
				Proposal: v1,
				Target:   target,
			}}
		})

		svc, _, hub, _ := newDraftProvenanceHarness(t, st, replyText)
		c, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/suggestion",
			`{"version":2,"action":"confirm","client_id":"00000000-0000-4000-8000-000000000024"}`, ownerHeaders)
		if c != http.StatusBadGateway || out["code"] != w.CodeAssistantInDoubt || hub.sendCount() != 0 {
			t.Fatalf("confirming cross-extension card over reloaded sending attempt = %d %s sends=%d, want 502 %s sends=0",
				c, raw, hub.sendCount(), w.CodeAssistantInDoubt)
		}
	})
}

func TestExtensionOnDemandDraftLegacyAndRollbackCompatibility(t *testing.T) {
	const originalText = "Original reply protected across rollback."
	const replacementText = "Revised replacement reply text."
	extAlpha := map[string]string{assistant.RoleHeader: "extension", assistant.ExtensionHeader: "ext-alpha"}
	extBeta := map[string]string{assistant.RoleHeader: "extension", assistant.ExtensionHeader: "ext-beta"}
	ownerHeaders := map[string]string{assistant.RoleHeader: "full"}

	t.Run("legacy unattributed on-demand record and unknown attempt remain protected on upgrade", func(t *testing.T) {
		const itemID = "example:legacy-unattributed"
		st := newDraftServiceMemStore()
		now := time.Now().UTC().Truncate(time.Second)
		seedDraftProvenanceItem(t, st, itemID, func(it *assistant.InboxItem) {
			target := record.SuggestionReplyTarget(it)
			policySnap := &assistant.InboxReplyPolicySnapshot{
				Category:       "ordinary_coordination",
				Route:          "owner_draft",
				ContentVersion: record.ReplyPolicyContentVersion(it),
				PolicyRevision: "test-v1",
			}
			legacySug := &assistant.InboxSuggestion{
				Version:     1,
				Kind:        assistant.SuggestReply,
				Text:        originalText,
				At:          now,
				SourceOf:    target,
				OnDemand:    true,
				ReplyPolicy: policySnap,
			}
			it.SuggestSeq = 1
			it.Suggestion = legacySug
			it.ReplyPolicy = policySnap
			it.SuggestionAttempts = []*assistant.InboxSuggestionAttempt{{
				Version:  1,
				Status:   record.SuggestionUnknown,
				Text:     originalText,
				At:       now,
				ClientID: "00000000-0000-4000-8000-000000000031",
				Proposal: legacySug,
				Target:   target,
			}}
		})

		svc, _, hub, _ := newDraftProvenanceHarness(t, st, originalText)
		gCode, gOut, gRaw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+itemID, "", ownerHeaders)
		if gCode != http.StatusOK {
			t.Fatalf("owner GET legacy item = %d %s", gCode, gRaw)
		}
		sug, _ := gOut["suggestion"].(map[string]any)
		if _, hasExt := sug["published_by_extension"]; hasExt {
			t.Fatalf("legacy unattributed card unexpectedly exposed published_by_extension: %+v", sug)
		}

		dCode, dOut, dRaw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
			`{"instruction":"draft"}`, extAlpha)
		if dCode != http.StatusConflict || dOut["code"] != "conflict" || hub.sendCount() != 0 {
			t.Fatalf("ext draft against legacy unknown attempt = %d %s sends=%d, want 409 conflict", dCode, dRaw, hub.sendCount())
		}
	})

	t.Run("rollback blocks duplicate physical send when replacement card is edited back to original text with new client_id", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			attemptStatus   string
			preRollbackBeta bool
		}{
			{name: "unknown-attempt-then-owner-replacement-after-rollback", attemptStatus: record.SuggestionUnknown, preRollbackBeta: false},
			{name: "unknown-attempt-and-ext-beta-replacement-before-rollback", attemptStatus: record.SuggestionUnknown, preRollbackBeta: true},
			{name: "sending-attempt-and-ext-beta-replacement-before-rollback", attemptStatus: record.SuggestionSending, preRollbackBeta: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				itemID := "example:rollback-" + tc.name
				st := newDraftServiceMemStore()
				svcNew, _, hubNew, setDraftText := newDraftProvenanceHarness(t, st, originalText)
				seedDraftProvenanceItem(t, st, itemID, nil)

				// Step 1 (new binary): Extension Alpha creates an on-demand draft (v1) and owner confirms it;
				// mid-send failure leaves an uncertain ("unknown") attempt persisted in storage.
				if c, _, r := callWorkContext(t, svcNew, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
					`{"instruction":"draft original"}`, extAlpha); c != http.StatusOK {
					t.Fatalf("new binary ext-alpha draft = %d %s", c, r)
				}
				hubNew.mu.Lock()
				hubNew.nextErr = rpc.ErrDropped
				hubNew.mu.Unlock()
				if c, _, r := callWorkContext(t, svcNew, http.MethodPost, "/api/v1/inbox/"+itemID+"/suggestion",
					`{"version":1,"action":"confirm","client_id":"00000000-0000-4000-8000-000000000041"}`, ownerHeaders); c != http.StatusBadGateway {
					t.Fatalf("new binary uncertain confirm = %d %s, want 502", c, r)
				}
				if got := hubNew.sendCount(); got != 1 {
					t.Fatalf("new binary initial send count = %d, want 1", got)
				}

				if tc.preRollbackBeta {
					// Extension Beta drafts a DIFFERENT replacement text (v2) before rollback.
					setDraftText(replacementText)
					if c, _, r := callWorkContext(t, svcNew, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
						`{"instruction":"draft replacement"}`, extBeta); c != http.StatusOK {
						t.Fatalf("new binary ext-beta replacement draft = %d %s", c, r)
					}
				}
				if tc.attemptStatus == record.SuggestionSending {
					itMut := loadStoredInboxItem(t, st, itemID)
					itMut.SuggestionAttempts[0].Status = record.SuggestionSending
					seedInboxItem(t, st, itMut)
				}

				// Inspect raw storage bytes written by new binary.
				raw, ok, err := st.InboxItem(t.Context(), itemID)
				if err != nil || !ok {
					t.Fatalf("read persisted row: ok=%v err=%v", ok, err)
				}

				// Simulate the old reader and run confirmation on the current service.
				oldDecoded := simulatePreChangeStorageDecode(t, raw)
				if len(oldDecoded.SuggestionAttempts) == 0 || oldDecoded.SuggestionAttempts[0].Proposal == nil {
					t.Fatalf("rollback-decoded item missing attempt proposal: %+v", oldDecoded.SuggestionAttempts)
				}
				if oldDecoded.SuggestionAttempts[0].Proposal.PublishedByExtension != "" {
					t.Fatalf("persisted attempt proposal polluted PublishedByExtension=%q; old binary SameReplySuggestion would miss dedup",
						oldDecoded.SuggestionAttempts[0].Proposal.PublishedByExtension)
				}

				// Seed an isolated rollback store containing the old-binary-decoded item (unknown fields stripped).
				rollbackStore := newDraftServiceMemStore()
				seedInboxItem(t, rollbackStore, oldDecoded)
				reloaded, _, reloadedHub, setReloadedText := newDraftProvenanceHarness(t, rollbackStore, replacementText)

				if !tc.preRollbackBeta {
					// After rollback, owner/twin creates a replacement card v2 with different text.
					setReloadedText(replacementText)
					if c, _, r := callWorkContext(t, reloaded, http.MethodPost, "/api/v1/inbox/"+itemID+"/draft",
						`{"instruction":"replacement after rollback"}`, ownerHeaders); c != http.StatusOK {
						t.Fatalf("replacement draft on stripped storage = %d %s", c, r)
					}
				}

				// Verify modeled pre-change uncertainReplyOperation matches when editing replacement v2 back to originalText.
				beforeConfirm := loadStoredInboxItem(t, rollbackStore, itemID)
				if beforeConfirm.Suggestion == nil || beforeConfirm.Suggestion.Version != 2 || beforeConfirm.Suggestion.Text != replacementText {
					t.Fatalf("replacement suggestion = %+v, want v2 with %q", beforeConfirm.Suggestion, replacementText)
				}
				if matched := preChangeUncertainReplyOperation(beforeConfirm, beforeConfirm.Suggestion, originalText); matched == nil {
					t.Fatalf("modeled pre-change uncertainReplyOperation returned nil for edited-back text (attempts=%+v, v2=%+v)",
						beforeConfirm.SuggestionAttempts, beforeConfirm.Suggestion)
				}

				// Negative proof: if v1's attempt proposal had persisted PublishedByExtension="ext-alpha" (v2 bug),
				// unmodified pre-change SameReplySuggestion would return false and allow a duplicate send.
				polluted := record.CopySuggestion(beforeConfirm.SuggestionAttempts[0].Proposal)
				polluted.PublishedByExtension = "ext-alpha"
				polluted.PublishedByExtensionName = "Extension Alpha"
				polluted.Text = originalText
				editedV2 := record.CopySuggestion(beforeConfirm.Suggestion)
				editedV2.Text = originalText
				if preChangeSameReplySuggestion(polluted, editedV2, false) {
					t.Fatal("negative proof failed: preChangeSameReplySuggestion unexpectedly matched polluted PublishedByExtension")
				}

				// Step 3: owner edits replacement card v2 back to originalText and confirms with a brand-new client_id.
				confirmBody, err := json.Marshal(map[string]any{
					"version":   2,
					"action":    "confirm",
					"text":      originalText,
					"client_id": "00000000-0000-4000-8000-000000000099",
				})
				if err != nil {
					t.Fatal(err)
				}
				c, out, respRaw := callWorkContext(t, reloaded, http.MethodPost, "/api/v1/inbox/"+itemID+"/suggestion",
					string(confirmBody), ownerHeaders)
				if c != http.StatusBadGateway || out["code"] != w.CodeAssistantInDoubt {
					t.Fatalf("rollback confirm of edited-back replacement = %d %s, want 502 %s", c, respRaw, w.CodeAssistantInDoubt)
				}
				if got := reloadedHub.sendCount(); got != 0 {
					t.Fatalf("additional physical sends after rollback = %d, want strictly 0", got)
				}
			})
		}
	})
}

func TestInboxItemJSONKeepsDraftAttributionInStorageOnly(t *testing.T) {
	const id = "example:draft-provenance"
	svc, st, _, _ := newDraftProvenanceHarness(t, nil, "")
	card := func(version int, caller string) *record.InboxSuggestion {
		g := &record.InboxSuggestion{Version: version, Kind: record.SuggestReply, Text: caller}
		g.SetDraftAttribution(false, "ext-"+caller, "Extension "+caller)
		return g
	}
	seedDraftProvenanceItem(t, st, id, func(it *assistant.InboxItem) {
		it.DoneAt, it.DoneBy = &it.UpdatedAt, "user"
		it.Suggestion = card(3, "current")
		it.SuggestionAttempts = []*record.InboxSuggestionAttempt{
			{Version: 1, Proposal: card(1, "first")},
			{Version: 2, Proposal: card(2, "second")},
		}
	})

	raw, ok := svc.InboxItemJSON(t.Context(), id)
	if !ok {
		t.Fatal("inbox.item did not return the seeded item")
	}
	check := func(raw []byte, stored bool) {
		t.Helper()
		var item map[string]any
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatal(err)
		}
		if stored && item["done_at"] != nil {
			t.Fatal("the service did not persist the reopened item")
		}
		checkCard := func(path string, value any, caller string) {
			t.Helper()
			g, _ := value.(map[string]any)
			if g["text"] != caller {
				t.Fatalf("%s missing or changed: %v", path, g)
			}
			for key, want := range map[string]string{
				"on_demand_extension":      "ext-" + caller,
				"on_demand_extension_name": "Extension " + caller,
			} {
				got, present := g[key]
				if stored && got != want {
					t.Errorf("re-saved %s.%s = %v, want %q", path, key, got, want)
				}
				if !stored && present {
					t.Errorf("inbox.item exposed %s.%s", path, key)
				}
			}
		}
		checkCard("suggestion", item["suggestion"], "current")
		attempts, _ := item["suggestion_attempts"].([]any)
		if len(attempts) != 2 {
			t.Fatalf("got %d attempts, want 2", len(attempts))
		}
		for i, caller := range []string{"first", "second"} {
			attempt, _ := attempts[i].(map[string]any)
			checkCard(fmt.Sprintf("suggestion_attempts[%d].proposal", i), attempt["proposal"], caller)
		}
	}
	check(raw, false)

	// Reopening writes the live item back. Reading the initial row alone would miss pointer aliasing.
	code, _, response := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+id+"/done",
		`{"done":false}`, map[string]string{assistant.RoleHeader: "full"})
	if code != http.StatusOK {
		t.Fatalf("reopen = %d %s", code, response)
	}
	saved, found, err := st.InboxItem(t.Context(), id)
	if err != nil || !found {
		t.Fatalf("read reopened item: found=%v err=%v", found, err)
	}
	check(saved, true)
}
