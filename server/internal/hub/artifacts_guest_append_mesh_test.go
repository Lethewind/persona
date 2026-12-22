//go:build !hub_shard || hub_artifacts

package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// artifactStateMeshFixture is a center hub with page storage and an entry hub whose assistant drives web_publish
// over the manager bus: the single owner, an owner device token on the entry hub, and a publish helper.
type artifactStateMeshFixture struct {
	store          *db.DB
	center, member *artifactMeshNode
	issuer         string
	sub            db.OwnerSubject
	ownerTok       string
	host           *memberBusWebPublishHost
	port           *webpublishadapt.Port
	publishPage    func(kind assistantwire.ArtifactSourceKind, session, title string) assistantwire.ArtifactID
}

func newArtifactStateMeshFixture(t *testing.T) *artifactStateMeshFixture {
	t.Helper()
	store := setupTestDB(t)
	center, member, _ := startArtifactMeshPair(t, store, &ArtifactsConfig{
		PublicOrigin: "https://pages.example.com",
	})
	ctx := t.Context()
	issuer := center.h.hubID()

	// Single-owner registered center hub with automatic built-in assistant owner binding.
	sub, err := store.CreateOwnerSubject(ctx, issuer, "Sole Owner", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject: %v", err)
	}
	devID := "dev_" + randomHex(6)
	ownerTok := "jd_" + randomToken()
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: devID, Name: "web", Kind: "web", Role: roleFull}, hashToken(ownerTok)); err != nil {
		t.Fatalf("CreateDeviceToken: %v", err)
	}
	if _, err := store.EnrollOwner(ctx, issuer, devID, sub.Subject, "admin-1", "enroll", 0); err != nil {
		t.Fatalf("EnrollOwner: %v", err)
	}
	t.Cleanup(func() { _, _ = store.RevokeDeviceToken(context.Background(), devID) })
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: "Assistant"}, hashToken("center-asst-"+randomHex(4))); err != nil {
		t.Fatalf("center SaveBusIdentity: %v", err)
	}
	t.Cleanup(func() { _, _ = store.DeleteBusIdentity(context.Background(), assistantwire.AssistantID) })

	member.h.bus.idents = newMemManagerStore()
	memberAsstTok := busToken(t, member.h, assistantwire.AssistantID, "Entry Assistant")

	var port *webpublishadapt.Port
	var portMu sync.RWMutex
	asstBus := &bus.Client{
		Hub:         member.srv.URL,
		Token:       memberAsstTok,
		HTTPClient:  member.srv.Client(),
		HelloMethod: assistantwire.MethodHello,
		HelloParams: func() any { return map[string]any{"id": assistantwire.AssistantID} },
		OnEvent: func(event string, params json.RawMessage) {
			portMu.RLock()
			p := port
			portMu.RUnlock()
			if p == nil {
				return
			}
			switch event {
			case assistantwire.EventArtifactDraftSettled:
				var ev assistantwire.ArtifactDraftSettledEvent
				if json.Unmarshal(params, &ev) == nil {
					p.OnDraftSettled(ev)
				}
			case assistantwire.EventArtifactStateSettled:
				var ev assistantwire.ArtifactStateSettledEvent
				if json.Unmarshal(params, &ev) == nil {
					p.OnStateSettled(ev)
				}
			}
		},
	}
	busCtx, busCancel := context.WithCancel(ctx)
	t.Cleanup(busCancel)
	go func() { _ = asstBus.Run(busCtx) }()
	eventually(t, 10*time.Second, "member assistant connected on bus", func() bool {
		return member.h.busConnOf(assistantwire.AssistantID) != nil && asstBus.Peer() != nil
	})

	host := &memberBusWebPublishHost{
		busClient: asstBus,
		hubClient: webpublishadapt.BusHubClientFrom(busClientProvider{c: asstBus}),
		machineID: "machine-entry",
		sessions: map[string]proto.Session{
			"ag-entry-1":   {MachineID: "machine-entry", SessionID: "ag-entry-1", Title: "Tracker Agent", Assistant: false},
			"asst-entry-1": {MachineID: "machine-entry", SessionID: "asst-entry-1", Title: "Main Chat", Assistant: true},
		},
	}
	p := webpublishadapt.NewPort(host)
	portMu.Lock()
	port = p
	portMu.Unlock()

	// Publish one page via member's Agent session and one page via member's Assistant conversation.
	publishPage := func(kind assistantwire.ArtifactSourceKind, session, title string) assistantwire.ArtifactID {
		t.Helper()
		htmlBytes := []byte("<!doctype html><html><body>" + title + "</body></html>")
		sum := sha256.Sum256(htmlBytes)
		sha := hex.EncodeToString(sum[:])
		if _, err := host.hubClient.ArtifactsBlobPut(ctx, assistantwire.ArtifactBlobPutParams{
			SHA256: sha, TotalBytes: int64(len(htmlBytes)), Offset: 0, Data: htmlBytes, Done: true,
		}); err != nil {
			t.Fatalf("member blob put: %v", err)
		}
		subRes, err := host.hubClient.ArtifactsDraftSubmit(ctx, assistantwire.ArtifactDraftSubmitParams{
			SourceKind:     kind,
			MachineID:      "machine-entry",
			ConversationID: wireids.ConversationID(session),
			Interactive:    true,
			Title:          title,
			Files: []assistantwire.ArtifactFileEntry{{
				Path: "index.html", SHA256: sha, SizeBytes: int64(len(htmlBytes)), ContentType: "text/html; charset=utf-8",
			}},
		})
		if err != nil {
			t.Fatalf("member draft submit %s: %v", title, err)
		}
		pubBody, _ := json.Marshal(map[string]any{
			"expected_revision": subRes.Revision,
			"content_sha256":    subRes.ContentSHA256,
			"confirmed":         true,
			"expires_in_days":   7,
		})
		resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+string(subRes.DraftID)+"/publish", ownerTok, "application/json", pubBody, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("member publish %s = %d %s", title, resp.StatusCode, raw)
		}
		var out artifactSingleResponse
		_ = json.Unmarshal(raw, &out)
		return assistantwire.ArtifactID(out.Artifact.ArtifactID)
	}
	return &artifactStateMeshFixture{store: store, center: center, member: member, issuer: issuer, sub: sub, ownerTok: ownerTok,
		host: host, port: p, publishPage: publishPage}
}

// TestArtifactsTwoHubGuestAppend covers the guest-append scope through an entry hub (#27556): visitors reach a page
// through the entry hub, which forwards __state to the center with the client's address; the assistant on the entry
// hub turns the scope on (the owner confirms the relayed card there), reads and deletes entries, and turns it off.
func TestArtifactsTwoHubGuestAppend(t *testing.T) {
	fx := newArtifactStateMeshFixture(t)
	ctx := t.Context()
	member, center := fx.member, fx.center
	artID := fx.publishPage(assistantwire.ArtifactSourceAssistantTool, "asst-entry-1", "Guestbook")
	caller := assistantwire.WebPublishCaller{MachineID: "machine-entry", SessionID: "asst-entry-1"}
	art, err := fx.store.GetArtifactForOwner(ctx, fx.issuer, fx.sub.Subject, string(artID))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := center.h.openArtifactLinkToken(art.TokenSealed)
	if err != nil {
		t.Fatal(err)
	}
	sitePath := "/s/" + raw + "/"
	stateHdr := map[string]string{"X-Persona-State": "1", "Origin": "https://pages.example.com"}
	// visit is a page request to the entry hub from client address addr (on the hub's handler, so the address is ours).
	visit := func(addr, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://pages.example.com"+sitePath+path, strings.NewReader(body))
		req.Host = "pages.example.com"
		req.RemoteAddr = addr
		for k, v := range stateHdr {
			req.Header.Set(k, v)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		member.srv.Config.Handler.ServeHTTP(w, req)
		return w
	}
	codeOf := func(w *httptest.ResponseRecorder) string {
		var out struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out.Code
	}

	// Off by default, through the entry hub too.
	if w := visit("203.0.113.40:1000", http.MethodPost, "__state/guest-append/append", `{"value":"hi"}`); w.Code != http.StatusForbidden || codeOf(w) != "GUEST_APPEND_DISABLED" {
		t.Fatalf("append via entry while off = %d %s", w.Code, w.Body.String())
	}

	// The assistant asks; the owner confirms the relayed card on the entry hub; the center turns it on.
	done := make(chan struct {
		res assistantwire.WebPublishResult
		err error
	}, 1)
	go func() {
		res, err := fx.port.Execute(ctx, caller, assistantwire.WebPublishRequest{Action: assistantwire.WebPublishActionGuestAppend, TargetArtifactID: artID, GuestAppend: assistantwire.WebPublishSwitchOn})
		done <- struct {
			res assistantwire.WebPublishResult
			err error
		}{res, err}
	}()
	var card proto.Interaction
	eventually(t, 15*time.Second, "guest-append card relayed to the entry hub", func() bool {
		resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/interactions", fx.ownerTok, "", nil, nil)
		var body struct {
			Interactions []proto.Interaction `json:"interactions"`
		}
		if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &body) != nil {
			return false
		}
		for _, ix := range body.Interactions {
			if strings.HasPrefix(ix.ID, "artstate_") && strings.Contains(string(ix.ToolInput), `"enable_guest_append"`) {
				card = ix
				return true
			}
		}
		return false
	})
	if !card.OutwardWrite || !cardpolicy.DelegateBlockedInteraction(card) {
		t.Fatalf("guest-append card must be OutwardWrite and delegate-blocked: %+v", card)
	}
	if got, _ := fx.store.GetArtifactForOwner(ctx, fx.issuer, fx.sub.Subject, string(artID)); got.GuestAppendEnabled {
		t.Fatal("turned on before the owner confirmed")
	}
	q := card.Questions[0]
	resolve, _ := json.Marshal(proto.Resolution{Answers: map[string]string{q.Question: q.Options[0].Label}})
	if resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/interactions/"+card.ID+"/resolve", fx.ownerTok, "application/json", resolve, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("resolve via entry = %d %s", resp.StatusCode, raw)
	}
	select {
	case out := <-done:
		if out.err != nil || out.res.Status != assistantwire.WebPublishOutcomeGuestAppendOn {
			t.Fatalf("guest_append on = %+v %v", out.res, out.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for the guest-append switch to settle")
	}
	if got, _ := fx.store.GetArtifactForOwner(ctx, fx.issuer, fx.sub.Subject, string(artID)); !got.GuestAppendEnabled {
		t.Fatal("not on after the owner confirmed")
	}

	// Visitors append through the entry hub; the center charges the client's address, not the entry hub's.
	const addrA, addrB = "203.0.113.41:1000", "198.51.100.42:1000"
	var first map[string]any
	for i := range int(artifactrules.RateGuestAppend.Burst()) {
		w := visit(addrA, http.MethodPost, "__state/guest-append/append", `{"value":{"text":"entry"},"prefix":"t1/"}`)
		if w.Code != http.StatusCreated {
			t.Fatalf("append %d via entry = %d %s", i, w.Code, w.Body.String())
		}
		if i == 0 {
			_ = json.Unmarshal(w.Body.Bytes(), &first)
		}
	}
	if first["by"] != "guest" || !strings.HasPrefix(first["key"].(string), "t1/") {
		t.Fatalf("first entry = %v", first)
	}
	if w := visit(addrA, http.MethodPost, "__state/guest-append/append", `{"value":"one too many"}`); w.Code != http.StatusTooManyRequests || codeOf(w) != "RATE_LIMITED" || w.Header().Get("Retry-After") == "" {
		t.Fatalf("append past the rate limit via entry = %d %s", w.Code, w.Body.String())
	}
	if w := visit(addrB, http.MethodPost, "__state/guest-append/append", `{"value":"another visitor"}`); w.Code != http.StatusCreated {
		t.Fatalf("another address via entry = %d %s", w.Code, w.Body.String())
	}
	big := `{"value":"` + strings.Repeat("x", artifactGuestAppendMaxValue) + `"}`
	if w := visit("192.0.2.43:1000", http.MethodPost, "__state/guest-append/append", big); w.Code != http.StatusRequestEntityTooLarge || codeOf(w) != "VALUE_TOO_LARGE" {
		t.Fatalf("oversized entry via entry = %d %s", w.Code, w.Body.String())
	}

	// Everyone reads through either hub; nobody edits; visitors delete nothing.
	w := visit("192.0.2.44:1000", http.MethodGet, "__state/guest-append/list?include_values=1", "")
	var listed struct {
		Items []map[string]any `json:"items"`
	}
	if _ = json.Unmarshal(w.Body.Bytes(), &listed); w.Code != http.StatusOK || len(listed.Items) != int(artifactrules.RateGuestAppend.Burst())+1 {
		t.Fatalf("visitor list via entry = %d %s", w.Code, w.Body.String())
	}
	if resp, raw := doArtifactNodeReq(t, center, "pages.example.com", http.MethodGet, sitePath+"__state/guest-append/list?prefix=t1/", "", "", nil, stateHdr); resp.StatusCode != http.StatusOK || strings.Count(string(raw), `"by":"guest"`) != int(artifactrules.RateGuestAppend.Burst()) {
		t.Fatalf("visitor list on the center = %d %s", resp.StatusCode, raw)
	}
	key := first["key"].(string)
	if w := visit("192.0.2.45:1000", http.MethodPut, "__state/guest-append/item?key="+key, `{"value":"edited"}`); w.Code != http.StatusForbidden || codeOf(w) != "APPEND_ONLY" {
		t.Fatalf("edit via entry = %d %s", w.Code, w.Body.String())
	}
	if w := visit("192.0.2.46:1000", http.MethodDelete, "__state/guest-append/item?key="+key, ""); w.Code != http.StatusUnauthorized || codeOf(w) != "OWNER_REQUIRED" {
		t.Fatalf("visitor delete via entry = %d %s", w.Code, w.Body.String())
	}

	// The assistant on the entry hub reads and deletes entries directly, and never writes one.
	listRes, err := fx.port.Execute(ctx, caller, assistantwire.WebPublishRequest{Action: assistantwire.WebPublishActionStateList, TargetArtifactID: artID, Scope: assistantwire.ArtifactStateScopeGuestAppend, IncludeValues: true})
	if err != nil || listRes.DataTrust != assistantwire.ArtifactStateDataTrust || len(listRes.StateItems) != int(artifactrules.RateGuestAppend.Burst())+1 || listRes.StateItems[0].UpdatedBy != db.ArtifactStateByGuest {
		t.Fatalf("state_list guest-append via entry = %+v %v", listRes, err)
	}
	if getRes, err := fx.port.Execute(ctx, caller, assistantwire.WebPublishRequest{Action: assistantwire.WebPublishActionStateGet, TargetArtifactID: artID, Scope: assistantwire.ArtifactStateScopeGuestAppend, Key: key}); err != nil || getRes.Status != assistantwire.WebPublishOutcomeStateRead || getRes.StateItem == nil || !strings.Contains(string(getRes.StateItem.Value), "entry") {
		t.Fatalf("state_get guest-append via entry = %+v %v", getRes, err)
	}
	if delRes, err := fx.port.Execute(ctx, caller, assistantwire.WebPublishRequest{Action: assistantwire.WebPublishActionStateDelete, TargetArtifactID: artID, Scope: assistantwire.ArtifactStateScopeGuestAppend, Key: key}); err != nil || delRes.Status != assistantwire.WebPublishOutcomeStateDeleted {
		t.Fatalf("state_delete guest-append via entry = %+v %v", delRes, err)
	}
	if _, found, _ := fx.store.GetArtifactState(ctx, fx.issuer, fx.sub.Subject, string(artID), db.ArtifactStateGuestAppend, key); found {
		t.Fatal("deleted entry still on the center")
	}
	if _, err := fx.host.hubClient.ArtifactsStateSet(ctx, assistantwire.ArtifactStateSetParams{
		ArtifactStateCaller: assistantwire.ArtifactStateCaller{SourceKind: assistantwire.ArtifactSourceAssistantTool, MachineID: "machine-entry", ConversationID: "asst-entry-1", Interactive: true},
		ArtifactID:          artID, Scope: assistantwire.ArtifactStateScopeGuestAppend, Key: "k", Value: assistantwire.ArtifactStateValue(`1`),
	}); err == nil || !strings.Contains(err.Error(), "append_only") && !strings.Contains(err.Error(), "added by the page") {
		t.Fatalf("bus state_set on guest-append via entry = %v", err)
	}

	// Turning it off applies at once; entries stay readable.
	offRes, err := fx.port.Execute(ctx, caller, assistantwire.WebPublishRequest{Action: assistantwire.WebPublishActionGuestAppend, TargetArtifactID: artID, GuestAppend: assistantwire.WebPublishSwitchOff})
	if err != nil || offRes.Status != assistantwire.WebPublishOutcomeGuestAppendOff {
		t.Fatalf("guest_append off via entry = %+v %v", offRes, err)
	}
	if w := visit("192.0.2.47:1000", http.MethodPost, "__state/guest-append/append", `{"value":"late"}`); w.Code != http.StatusForbidden || codeOf(w) != "GUEST_APPEND_DISABLED" {
		t.Fatalf("append via entry after off = %d %s", w.Code, w.Body.String())
	}
	if w := visit("192.0.2.48:1000", http.MethodGet, "__state/guest-append/list", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"by":"guest"`) {
		t.Fatalf("list via entry after off = %d %s", w.Code, w.Body.String())
	}
}
