//go:build !hub_shard || hub_artifacts

package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt/integration"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mcptoolgolden"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/toolschema"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestArtifactsStateBusScopeLimitsTruncationAndPublicConfirmGate(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.Token = "fixture-master-token"
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{
		PublicOrigin: "https://pages.example.com",
	}
	h.public.mu.Lock()
	h.public.id = "hub-" + randomHex(6)
	h.public.mu.Unlock()
	setAdmin(h, AdminConfig{Access: accessAny})
	issuer := h.hubID()

	// Set up two registered owners (ownerA bound to built-in assistant; ownerB separate).
	subA, err := store.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject A: %v", err)
	}
	subB, err := store.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject B: %v", err)
	}
	makeEnrolled := func(subject, role, kind string) (string, string) {
		t.Helper()
		id := "dev_" + randomHex(6)
		raw := "jd_" + randomToken()
		if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: id, Name: kind, Kind: kind, Role: role}, hashToken(raw)); err != nil {
			t.Fatalf("CreateDeviceToken: %v", err)
		}
		if subject != "" {
			if _, err := store.EnrollOwner(ctx, issuer, id, subject, "admin-1", "enroll", 0); err != nil {
				t.Fatalf("EnrollOwner: %v", err)
			}
		}
		t.Cleanup(func() { _, _ = store.RevokeDeviceToken(context.Background(), id) })
		return raw, id
	}
	tokA, _ := makeEnrolled(subA.Subject, roleFull, "web")
	tokB, _ := makeEnrolled(subB.Subject, roleFull, "web")
	watchTok, _ := makeEnrolled("", roleAnswer, "watch")

	if err := store.SaveBusIdentity(ctx, db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: "Assistant"}, hashToken("asst-"+randomHex(4))); err != nil {
		t.Fatalf("SaveBusIdentity: %v", err)
	}
	if _, err := store.BindManagerOwner(ctx, issuer, assistantwire.AssistantID, subA.Subject, "admin-1", "bind", 0); err != nil {
		t.Fatalf("BindManagerOwner: %v", err)
	}

	doAPI := func(method, path, tok, contentType string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://app.example.com"+path, bytes.NewReader(body))
		req.Host = "app.example.com"
		if tok != "" {
			req.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		rec := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(rec, req)
		return rec
	}

	mgrConn := &busConn{ident: db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager}}

	// Helper to publish a page from a given bus source (assistant or agent) or owner upload.
	publishViaBus := func(kind assistantwire.ArtifactSourceKind, machine, conv, title string, autoUpdate bool) assistantwire.ArtifactID {
		t.Helper()
		htmlBytes := []byte("<!doctype html><html><body><h1>" + title + "</h1></body></html>")
		sum := sha256.Sum256(htmlBytes)
		sha := hex.EncodeToString(sum[:])
		if _, err := h.busArtifactsBlobPut(ctx, mgrConn, assistantwire.ArtifactBlobPutParams{
			SHA256: sha, TotalBytes: int64(len(htmlBytes)), Offset: 0, Data: htmlBytes, Done: true,
		}); err != nil {
			t.Fatalf("blob put: %v", err)
		}
		sub, err := h.busArtifactsDraftSubmit(ctx, mgrConn, assistantwire.ArtifactDraftSubmitParams{
			SourceKind:           kind,
			MachineID:            wireids.MachineID(machine),
			ConversationID:       wireids.ConversationID(conv),
			Interactive:          true,
			AllowAutoUpdateOptIn: autoUpdate,
			Title:                title,
			Files: []assistantwire.ArtifactFileEntry{{
				Path: "index.html", SHA256: sha, SizeBytes: int64(len(htmlBytes)), ContentType: "text/html; charset=utf-8",
			}},
		})
		if err != nil {
			t.Fatalf("draft submit: %v", err)
		}
		body, _ := json.Marshal(map[string]any{
			"expected_revision": sub.Revision,
			"content_sha256":    sub.ContentSHA256,
			"confirmed":         true,
			"expires_in_days":   7,
			"auto_update":       autoUpdate,
		})
		rec := doAPI(http.MethodPost, "/api/v1/artifact-drafts/"+string(sub.DraftID)+"/publish", tokA, "application/json", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("publish draft %s = %d %s", title, rec.Code, rec.Body.String())
		}
		var out artifactSingleResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return assistantwire.ArtifactID(out.Artifact.ArtifactID)
	}
	publishOwnerUpload := func(tok, title string) assistantwire.ArtifactID {
		t.Helper()
		rec := doAPI(http.MethodPost, "/api/v1/artifact-drafts?title="+title, tok, "text/html", []byte("<!doctype html><html><body>"+title+"</body></html>"))
		if rec.Code != http.StatusCreated {
			t.Fatalf("owner draft %s = %d %s", title, rec.Code, rec.Body.String())
		}
		var d artifactDraftDetailResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &d)
		body, _ := json.Marshal(map[string]any{
			"expected_revision": d.Draft.Revision,
			"content_sha256":    d.Draft.ContentSHA256,
			"confirmed":         true,
			"expires_in_days":   7,
		})
		pub := doAPI(http.MethodPost, "/api/v1/artifact-drafts/"+d.Draft.DraftID+"/publish", tok, "application/json", body)
		if pub.Code != http.StatusOK {
			t.Fatalf("owner publish %s = %d %s", title, pub.Code, pub.Body.String())
		}
		var out artifactSingleResponse
		_ = json.Unmarshal(pub.Body.Bytes(), &out)
		return assistantwire.ArtifactID(out.Artifact.ArtifactID)
	}

	artAgentAuto := publishViaBus(assistantwire.ArtifactSourceAgentSession, "m1", "ag-1", "AgentAutoPage", true)
	artAgentNoAuto := publishViaBus(assistantwire.ArtifactSourceAgentSession, "m1", "ag-1", "AgentNoAutoPage", false)
	artAssistant := publishViaBus(assistantwire.ArtifactSourceAssistantTool, "m1", "chat-1", "AssistantPage", false)
	artOwnerA := publishOwnerUpload(tokA, "OwnerAPage")
	artOwnerB := publishOwnerUpload(tokB, "OwnerBPage")

	asstInteractive := assistantwire.ArtifactStateCaller{
		SourceKind:     assistantwire.ArtifactSourceAssistantTool,
		MachineID:      "m1",
		ConversationID: "chat-other",
		Interactive:    true,
	}
	asstRoutine := assistantwire.ArtifactStateCaller{
		SourceKind:     assistantwire.ArtifactSourceAssistantTool,
		MachineID:      "m1",
		ConversationID: "chat-routine",
		Interactive:    false,
	}
	agent1 := assistantwire.ArtifactStateCaller{
		SourceKind:     assistantwire.ArtifactSourceAgentSession,
		MachineID:      "m1",
		ConversationID: "ag-1",
		Interactive:    true,
	}
	agent2 := assistantwire.ArtifactStateCaller{
		SourceKind:     assistantwire.ArtifactSourceAgentSession,
		MachineID:      "m1",
		ConversationID: "ag-2",
		Interactive:    true,
	}
	agent1OtherMachine := assistantwire.ArtifactStateCaller{
		SourceKind:     assistantwire.ArtifactSourceAgentSession,
		MachineID:      "m2",
		ConversationID: "ag-1",
		Interactive:    true,
	}

	// 1. Interactive assistant can read and write "mine" on ALL of Owner A's pages (own, agent, owner-uploaded),
	// recording updated_by = "assistant".
	for _, aid := range []assistantwire.ArtifactID{artAgentAuto, artAgentNoAuto, artAssistant, artOwnerA} {
		setRes, err := h.busArtifactsStateSet(ctx, mgrConn, assistantwire.ArtifactStateSetParams{
			ArtifactStateCaller: asstInteractive,
			ArtifactID:          aid,
			Scope:               assistantwire.ArtifactStateScopeMine,
			Key:                 "seeded",
			Value:               assistantwire.ArtifactStateValue(`{"by":"assistant"}`),
		})
		if err != nil {
			t.Fatalf("interactive assistant mine set on %s: %v", aid, err)
		}
		if setRes.Status != assistantwire.ArtifactStateStatusApplied || setRes.Item == nil ||
			setRes.Item.UpdatedBy != db.ArtifactStateByAssistant || setRes.Item.Rev != 1 {
			t.Fatalf("unexpected set result on %s: %+v", aid, setRes)
		}
		// Verify directly in Postgres.
		dbItem, ok, err := store.GetArtifactState(ctx, issuer, subA.Subject, string(aid), db.ArtifactStateMine, "seeded")
		if err != nil || !ok || dbItem.UpdatedBy != db.ArtifactStateByAssistant {
			t.Fatalf("db item on %s = (%+v, %v, %v), want updated_by=assistant", aid, dbItem, ok, err)
		}
	}

	// Cross-owner isolation: Owner A's assistant gets not_found on Owner B's page.
	_, crossErr := h.busArtifactsStateGet(ctx, mgrConn, assistantwire.ArtifactStateGetParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artOwnerB,
		Scope:               assistantwire.ArtifactStateScopeMine,
		Key:                 "seeded",
	})
	var rpcErr *rpc.Error
	if !errors.As(crossErr, &rpcErr) || rpcErr.Code != "not_found" {
		t.Fatalf("cross-owner state_get = %v, want not_found", crossErr)
	}
	assertNoHubTopologyLeak(t, "cross-owner not_found", rpcErr.Message)

	// 2. Agent session scoping (sameConv): ag-1 on m1 can touch BOTH pages it published (with and without auto-update),
	// and is REFUSED (origin_mismatch) on assistant's page, owner's page, and by ag-2 or m2/ag-1.
	for _, aid := range []assistantwire.ArtifactID{artAgentAuto, artAgentNoAuto} {
		if _, err := h.busArtifactsStateSet(ctx, mgrConn, assistantwire.ArtifactStateSetParams{
			ArtifactStateCaller: agent1,
			ArtifactID:          aid,
			Scope:               assistantwire.ArtifactStateScopeMine,
			Key:                 "agent-note",
			Value:               assistantwire.ArtifactStateValue(`"ok"`),
		}); err != nil {
			t.Fatalf("agent1 mine set on own page %s: %v", aid, err)
		}
		if getRes, err := h.busArtifactsStateGet(ctx, mgrConn, assistantwire.ArtifactStateGetParams{
			ArtifactStateCaller: agent1,
			ArtifactID:          aid,
			Scope:               assistantwire.ArtifactStateScopeMine,
			Key:                 "agent-note",
		}); err != nil || !getRes.Found || getRes.Item.UpdatedBy != db.ArtifactStateByAssistant {
			t.Fatalf("agent1 state_get own page %s = (%+v, %v)", aid, getRes, err)
		}
	}
	for _, denied := range []struct {
		name   string
		caller assistantwire.ArtifactStateCaller
		aid    assistantwire.ArtifactID
	}{
		{"agent1 on assistant page", agent1, artAssistant},
		{"agent1 on owner-uploaded page", agent1, artOwnerA},
		{"agent2 on agent1 auto page", agent2, artAgentAuto},
		{"agent2 on agent1 non-auto page", agent2, artAgentNoAuto},
		{"different machine same session", agent1OtherMachine, artAgentAuto},
	} {
		_, err := h.busArtifactsStateGet(ctx, mgrConn, assistantwire.ArtifactStateGetParams{
			ArtifactStateCaller: denied.caller,
			ArtifactID:          denied.aid,
			Scope:               assistantwire.ArtifactStateScopeMine,
			Key:                 "seeded",
		})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "origin_mismatch" {
			t.Fatalf("%s state_get = %v, want origin_mismatch", denied.name, err)
		}
		assertNoHubTopologyLeak(t, denied.name, re.Message)
		_, wErr := h.busArtifactsStateSet(ctx, mgrConn, assistantwire.ArtifactStateSetParams{
			ArtifactStateCaller: denied.caller,
			ArtifactID:          denied.aid,
			Scope:               assistantwire.ArtifactStateScopeMine,
			Key:                 "blocked",
			Value:               assistantwire.ArtifactStateValue(`1`),
		})
		if !errors.As(wErr, &re) || re.Code != "origin_mismatch" {
			t.Fatalf("%s state_set = %v, want origin_mismatch", denied.name, wErr)
		}
	}

	// 3. Routine / background supervision (Interactive: false) is read-only on Hub too.
	if listRes, err := h.busArtifactsStateList(ctx, mgrConn, assistantwire.ArtifactStateListParams{
		ArtifactStateCaller: asstRoutine,
		ArtifactID:          artOwnerA,
		Scope:               assistantwire.ArtifactStateScopeMine,
	}); err != nil || len(listRes.Items) == 0 {
		t.Fatalf("routine state_list = (%+v, %v)", listRes, err)
	}
	for _, scope := range []assistantwire.ArtifactStateScope{assistantwire.ArtifactStateScopeMine, assistantwire.ArtifactStateScopePublicRead} {
		_, setErr := h.busArtifactsStateSet(ctx, mgrConn, assistantwire.ArtifactStateSetParams{
			ArtifactStateCaller: asstRoutine,
			ArtifactID:          artOwnerA,
			Scope:               scope,
			Key:                 "nope",
			Value:               assistantwire.ArtifactStateValue(`1`),
		})
		var re *rpc.Error
		if !errors.As(setErr, &re) || re.Code != "forbidden" {
			t.Fatalf("routine state_set(%s) = %v, want forbidden", scope, setErr)
		}
		assertNoHubTopologyLeak(t, "routine forbidden", re.Message)
		_, delErr := h.busArtifactsStateDelete(ctx, mgrConn, assistantwire.ArtifactStateDeleteParams{
			ArtifactStateCaller: asstRoutine,
			ArtifactID:          artOwnerA,
			Scope:               scope,
			Key:                 "seeded",
		})
		if !errors.As(delErr, &re) || re.Code != "forbidden" {
			t.Fatalf("routine state_delete(%s) = %v, want forbidden", scope, delErr)
		}
	}

	// 4. If-Match conflict & mine delete.
	zero := int64(0)
	if _, err := h.busArtifactsStateSet(ctx, mgrConn, assistantwire.ArtifactStateSetParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artOwnerA,
		Scope:               assistantwire.ArtifactStateScopeMine,
		Key:                 "seeded",
		Value:               assistantwire.ArtifactStateValue(`2`),
		IfMatch:             &zero,
	}); !errors.As(err, &rpcErr) || rpcErr.Code != "conflict" {
		t.Fatalf("IfMatch=0 on existing key = %v, want conflict", err)
	}
	assertNoHubTopologyLeak(t, "conflict", rpcErr.Message)
	rev1 := int64(1)
	if delRes, err := h.busArtifactsStateDelete(ctx, mgrConn, assistantwire.ArtifactStateDeleteParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artOwnerA,
		Scope:               assistantwire.ArtifactStateScopeMine,
		Key:                 "seeded",
		IfMatch:             &rev1,
	}); err != nil || delRes.Status != assistantwire.ArtifactStateStatusApplied || !delRes.Deleted {
		t.Fatalf("mine delete with matching IfMatch = (%+v, %v)", delRes, err)
	}

	// 5. 64 KiB truncation on state_get (UTF-8 safe with multi-byte runes) + 64 KiB budget & 50/100 limits on state_list + >256 KiB rejection.
	// Store a 90 KiB JSON string filled with 3-byte UTF-8 characters so the 64 KiB cut lands mid-rune unless walked back.
	utf8Payload, _ := json.Marshal(strings.Repeat("汉", 30000)) // 90,002 bytes (< 256 KiB)
	if _, err := h.busArtifactsStateSet(ctx, mgrConn, assistantwire.ArtifactStateSetParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artAssistant,
		Scope:               assistantwire.ArtifactStateScopeMine,
		Key:                 "big-utf8",
		Value:               assistantwire.ArtifactStateValue(utf8Payload),
	}); err != nil {
		t.Fatalf("set 90KiB utf8 value: %v", err)
	}
	bigGet, err := h.busArtifactsStateGet(ctx, mgrConn, assistantwire.ArtifactStateGetParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artAssistant,
		Scope:               assistantwire.ArtifactStateScopeMine,
		Key:                 "big-utf8",
	})
	if err != nil || !bigGet.Found || bigGet.Item == nil {
		t.Fatalf("state_get big-utf8 = (%+v, %v)", bigGet, err)
	}
	if !bigGet.Item.Truncated || bigGet.Item.OriginalBytes != len(utf8Payload) || bigGet.Item.Bytes != len(utf8Payload) ||
		len(bigGet.Item.Value) != 0 || len(bigGet.Item.ValuePreview) == 0 ||
		len(bigGet.Item.ValuePreview) > artifactStateAgentMaxReadBytes || !utf8.ValidString(bigGet.Item.ValuePreview) {
		t.Fatalf("unexpected truncated item: truncated=%v orig=%d bytes=%d valLen=%d previewLen=%d validUTF8=%v",
			bigGet.Item.Truncated, bigGet.Item.OriginalBytes, bigGet.Item.Bytes, len(bigGet.Item.Value), len(bigGet.Item.ValuePreview), utf8.ValidString(bigGet.Item.ValuePreview))
	}

	// Over 256 KiB value refused with value_too_large.
	tooBig, _ := json.Marshal(strings.Repeat("x", (256<<10)+16))
	if _, err := h.busArtifactsStateSet(ctx, mgrConn, assistantwire.ArtifactStateSetParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artAssistant,
		Scope:               assistantwire.ArtifactStateScopeMine,
		Key:                 "too-big",
		Value:               assistantwire.ArtifactStateValue(tooBig),
	}); !errors.As(err, &rpcErr) || rpcErr.Code != "value_too_large" {
		t.Fatalf("set >256KiB = %v, want value_too_large", err)
	}
	assertNoHubTopologyLeak(t, "value_too_large", rpcErr.Message)

	// state_list default limit=50, max limit=100, and include_values 64 KiB budget.
	for i := 0; i < 105; i++ {
		if _, err := store.SetArtifactState(ctx, issuer, subA.Subject, string(artOwnerA), db.ArtifactStateWrite{
			Scope: db.ArtifactStateMine, Key: fmt.Sprintf("page/%03d", i), Value: json.RawMessage(`"v"`), By: db.ArtifactStateByOwnerPage, Limits: h.artifactStateLimits(),
		}); err != nil {
			t.Fatalf("seed page/%03d: %v", i, err)
		}
	}
	defaultPage, err := h.busArtifactsStateList(ctx, mgrConn, assistantwire.ArtifactStateListParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artOwnerA,
		Scope:               assistantwire.ArtifactStateScopeMine,
		Prefix:              "page/",
	})
	if err != nil || len(defaultPage.Items) != 50 || defaultPage.NextCursor == "" {
		t.Fatalf("default state_list = (len=%d cursor=%q err=%v), want 50 with cursor", len(defaultPage.Items), defaultPage.NextCursor, err)
	}
	cappedPage, err := h.busArtifactsStateList(ctx, mgrConn, assistantwire.ArtifactStateListParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artOwnerA,
		Scope:               assistantwire.ArtifactStateScopeMine,
		Prefix:              "page/",
		Limit:               250,
	})
	if err != nil || len(cappedPage.Items) != 100 || cappedPage.NextCursor == "" {
		t.Fatalf("max-capped state_list = (len=%d cursor=%q err=%v), want 100 with cursor", len(cappedPage.Items), cappedPage.NextCursor, err)
	}
	// Three 25 KiB items under "chunk/": include_values=true caps total values at 64 KiB (2 items + NextCursor).
	chunkVal, _ := json.Marshal(strings.Repeat("a", 25<<10))
	for i := 0; i < 3; i++ {
		if _, err := store.SetArtifactState(ctx, issuer, subA.Subject, string(artOwnerA), db.ArtifactStateWrite{
			Scope: db.ArtifactStateMine, Key: fmt.Sprintf("chunk/%d", i), Value: chunkVal, By: db.ArtifactStateByOwnerPage, Limits: h.artifactStateLimits(),
		}); err != nil {
			t.Fatalf("seed chunk/%d: %v", i, err)
		}
	}
	chunkList, err := h.busArtifactsStateList(ctx, mgrConn, assistantwire.ArtifactStateListParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artOwnerA,
		Scope:               assistantwire.ArtifactStateScopeMine,
		Prefix:              "chunk/",
		IncludeValues:       true,
	})
	if err != nil || len(chunkList.Items) != 2 || chunkList.NextCursor != "chunk/1" {
		t.Fatalf("chunk include_values list = (len=%d cursor=%q err=%v), want 2 with cursor chunk/1", len(chunkList.Items), chunkList.NextCursor, err)
	}
	// Single >64 KiB item in state_list with include_values=true is also truncated cleanly.
	bigList, err := h.busArtifactsStateList(ctx, mgrConn, assistantwire.ArtifactStateListParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artAssistant,
		Scope:               assistantwire.ArtifactStateScopeMine,
		Prefix:              "big-",
		IncludeValues:       true,
	})
	if err != nil || len(bigList.Items) != 1 || !bigList.Items[0].Truncated || len(bigList.Items[0].ValuePreview) > artifactStateAgentMaxReadBytes {
		t.Fatalf("state_list single >64KiB item = (%+v, %v), want truncated <= 64KiB", bigList, err)
	}

	// 6. public-read write and delete MUST stage confirmation card and NEVER apply before interactive owner confirmation.
	pubSetRes, err := h.busArtifactsStateSet(ctx, mgrConn, assistantwire.ArtifactStateSetParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artAssistant,
		Scope:               assistantwire.ArtifactStateScopePublicRead,
		Key:                 "announcement",
		Value:               assistantwire.ArtifactStateValue(`{"text":"Open now"}`),
	})
	if err != nil || pubSetRes.Status != assistantwire.ArtifactStateStatusPendingConfirmation || pubSetRes.PendingID == "" {
		t.Fatalf("public-read state_set = (%+v, %v), want pending_confirmation", pubSetRes, err)
	}
	// Verify DB has NOT been modified yet!
	if _, exists, err := store.GetArtifactState(ctx, issuer, subA.Subject, string(artAssistant), db.ArtifactStatePublicRead, "announcement"); err != nil || exists {
		t.Fatalf("public-read key must NOT exist before owner confirmation (exists=%v err=%v)", exists, err)
	}

	ixID := wireids.InteractionID("artstate_" + randomHex(6))
	qText := "Confirm updating public announcement?"
	confirmLabel := i18n.T(i18n.En, "artifacts.state_card_opt_confirm_set")
	declineLabel := i18n.T(i18n.En, "artifacts.state_card_opt_decline")
	if _, err := h.busArtifactsStateBindCard(ctx, mgrConn, assistantwire.ArtifactStateBindCardParams{
		PendingID:     pubSetRes.PendingID,
		InteractionID: ixID,
		QuestionText:  qText,
		ConfirmLabel:  confirmLabel,
		DeclineLabel:  declineLabel,
	}); err != nil {
		t.Fatalf("bind state confirm card: %v", err)
	}
	// Card shape check against delegate_guard.
	confirmIx := proto.Interaction{
		ID: string(ixID), Kind: proto.IxQuestion, ToolName: assistantwire.ArtifactToolName, OutwardWrite: true,
		Questions: []proto.Question{{Question: qText, Options: []proto.QuestionOption{{Label: confirmLabel}, {Label: declineLabel}}}},
	}
	if !cardpolicy.DelegateBlockedInteraction(confirmIx) {
		t.Fatal("public-read state confirmation card must be hard-blocked from agent.delegate")
	}

	confirmBody, _ := json.Marshal(proto.Resolution{Answers: map[string]string{qText: confirmLabel}})
	// Watch token, Owner B, master token, and wrong option text are all refused WITHOUT consuming the pending confirmation.
	for _, bad := range []struct {
		name     string
		tok      string
		body     []byte
		wantCode int
	}{
		{"watch token", watchTok, confirmBody, http.StatusForbidden},
		{"other owner", tokB, confirmBody, http.StatusForbidden},
		{"master token", h.cfg.Token, confirmBody, http.StatusForbidden},
		{"unrecognized answer", tokA, []byte(`{"answers":{"` + qText + `":"Arbitrary"}}`), http.StatusBadRequest},
	} {
		rec := doAPI(http.MethodPost, "/api/v1/interactions/"+string(ixID)+"/resolve", bad.tok, "application/json", bad.body)
		if rec.Code != bad.wantCode {
			t.Fatalf("resolve %s = %d %s, want %d", bad.name, rec.Code, rec.Body.String(), bad.wantCode)
		}
		assertNoHubTopologyLeak(t, "resolve "+bad.name, rec.Body.String())
		if _, exists, _ := store.GetArtifactState(ctx, issuer, subA.Subject, string(artAssistant), db.ArtifactStatePublicRead, "announcement"); exists {
			t.Fatalf("%s must not have written public-read state", bad.name)
		}
	}

	// Owner A confirms -> applies write with updated_by = "assistant"!
	rec := doAPI(http.MethodPost, "/api/v1/interactions/"+string(ixID)+"/resolve", tokA, "application/json", confirmBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner confirm public-read set = %d %s", rec.Code, rec.Body.String())
	}
	item, exists, err := store.GetArtifactState(ctx, issuer, subA.Subject, string(artAssistant), db.ArtifactStatePublicRead, "announcement")
	if err != nil || !exists || item.UpdatedBy != db.ArtifactStateByAssistant || string(item.Value) != `{"text":"Open now"}` {
		t.Fatalf("after owner confirm, db item = (%+v, %v, %v)", item, exists, err)
	}

	// 7. public-read delete: decline leaves data intact; cancel prevents later confirm; confirm deletes it.
	delStage1, err := h.busArtifactsStateDelete(ctx, mgrConn, assistantwire.ArtifactStateDeleteParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artAssistant,
		Scope:               assistantwire.ArtifactStateScopePublicRead,
		Key:                 "announcement",
	})
	if err != nil || delStage1.Status != assistantwire.ArtifactStateStatusPendingConfirmation {
		t.Fatalf("public-read state_delete stage 1 = (%+v, %v)", delStage1, err)
	}
	delIx1 := wireids.InteractionID("artstate_" + randomHex(6))
	delConfirm := i18n.T(i18n.En, "artifacts.state_card_opt_confirm_delete")
	if _, err := h.busArtifactsStateBindCard(ctx, mgrConn, assistantwire.ArtifactStateBindCardParams{
		PendingID: delStage1.PendingID, InteractionID: delIx1, QuestionText: "Delete?", ConfirmLabel: delConfirm, DeclineLabel: declineLabel,
	}); err != nil {
		t.Fatalf("bind delete card 1: %v", err)
	}
	declineBody, _ := json.Marshal(proto.Resolution{Answers: map[string]string{"Delete?": declineLabel}})
	if rec := doAPI(http.MethodPost, "/api/v1/interactions/"+string(delIx1)+"/resolve", tokA, "application/json", declineBody); rec.Code != http.StatusOK {
		t.Fatalf("decline public-read delete = %d %s", rec.Code, rec.Body.String())
	}
	if _, exists, _ := store.GetArtifactState(ctx, issuer, subA.Subject, string(artAssistant), db.ArtifactStatePublicRead, "announcement"); !exists {
		t.Fatal("declined public-read delete must leave key intact")
	}

	// Stage + cancel: confirm attempt afterwards must NOT delete!
	delStageCancel, err := h.busArtifactsStateDelete(ctx, mgrConn, assistantwire.ArtifactStateDeleteParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artAssistant,
		Scope:               assistantwire.ArtifactStateScopePublicRead,
		Key:                 "announcement",
	})
	if err != nil {
		t.Fatalf("public-read state_delete stage cancel: %v", err)
	}
	delIxCancel := wireids.InteractionID("artstate_" + randomHex(6))
	if _, err := h.busArtifactsStateBindCard(ctx, mgrConn, assistantwire.ArtifactStateBindCardParams{
		PendingID: delStageCancel.PendingID, InteractionID: delIxCancel, QuestionText: "Delete?", ConfirmLabel: delConfirm, DeclineLabel: declineLabel,
	}); err != nil {
		t.Fatalf("bind delete card cancel: %v", err)
	}
	if _, err := h.busArtifactsStateCancel(ctx, mgrConn, assistantwire.ArtifactStateCancelParams{PendingID: delStageCancel.PendingID}); err != nil {
		t.Fatalf("cancel pending op: %v", err)
	}
	confirmDelBody, _ := json.Marshal(proto.Resolution{Answers: map[string]string{"Delete?": delConfirm}})
	_ = doAPI(http.MethodPost, "/api/v1/interactions/"+string(delIxCancel)+"/resolve", tokA, "application/json", confirmDelBody)
	if _, exists, _ := store.GetArtifactState(ctx, issuer, subA.Subject, string(artAssistant), db.ArtifactStatePublicRead, "announcement"); !exists {
		t.Fatal("cancelled public-read delete must never apply on later resolve")
	}

	// Stage + lock page before confirm -> confirm fails with 403 state_locked and leaves key intact!
	delStageLock, err := h.busArtifactsStateDelete(ctx, mgrConn, assistantwire.ArtifactStateDeleteParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artAssistant,
		Scope:               assistantwire.ArtifactStateScopePublicRead,
		Key:                 "announcement",
	})
	if err != nil {
		t.Fatalf("stage delete before lock: %v", err)
	}
	delIxLock := wireids.InteractionID("artstate_" + randomHex(6))
	if _, err := h.busArtifactsStateBindCard(ctx, mgrConn, assistantwire.ArtifactStateBindCardParams{
		PendingID: delStageLock.PendingID, InteractionID: delIxLock, QuestionText: "Delete?", ConfirmLabel: delConfirm, DeclineLabel: declineLabel,
	}); err != nil {
		t.Fatalf("bind delete card lock: %v", err)
	}
	curArt, err := store.GetArtifactForOwner(ctx, issuer, subA.Subject, string(artAssistant))
	if err != nil {
		t.Fatalf("get artAssistant before lock: %v", err)
	}
	lockedTrue := true
	lockedArt, err := store.UpdateArtifactForOwner(ctx, issuer, subA.Subject, string(artAssistant), db.ArtifactUpdatePatch{ExpectedRevision: curArt.Revision, OwnerStateLocked: &lockedTrue, Now: time.Now().UTC()})
	if err != nil {
		t.Fatalf("lock page: %v", err)
	}
	if rec := doAPI(http.MethodPost, "/api/v1/interactions/"+string(delIxLock)+"/resolve", tokA, "application/json", confirmDelBody); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"state_locked"`) {
		t.Fatalf("confirm on locked page = %d %s, want 403 state_locked", rec.Code, rec.Body.String())
	}
	assertNoHubTopologyLeak(t, "state_locked HTTP", rec.Body.String())
	if _, err := h.busArtifactsStateSet(ctx, mgrConn, assistantwire.ArtifactStateSetParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artAssistant,
		Scope:               assistantwire.ArtifactStateScopePublicRead,
		Key:                 "blocked-by-lock",
		Value:               assistantwire.ArtifactStateValue(`1`),
	}); !errors.As(err, &rpcErr) || rpcErr.Code != "state_locked" {
		t.Fatalf("staging public-read on locked page = %v, want state_locked", err)
	}
	assertNoHubTopologyLeak(t, "state_locked RPC", rpcErr.Message)

	// Unlock page, stage & confirm delete -> removes key!
	lockedFalse := false
	if _, err := store.UpdateArtifactForOwner(ctx, issuer, subA.Subject, string(artAssistant), db.ArtifactUpdatePatch{ExpectedRevision: lockedArt.Revision, OwnerStateLocked: &lockedFalse, Now: time.Now().UTC()}); err != nil {
		t.Fatalf("unlock page: %v", err)
	}
	delStage2, err := h.busArtifactsStateDelete(ctx, mgrConn, assistantwire.ArtifactStateDeleteParams{
		ArtifactStateCaller: asstInteractive,
		ArtifactID:          artAssistant,
		Scope:               assistantwire.ArtifactStateScopePublicRead,
		Key:                 "announcement",
	})
	if err != nil {
		t.Fatalf("public-read state_delete stage 2: %v", err)
	}
	delIx2 := wireids.InteractionID("artstate_" + randomHex(6))
	if _, err := h.busArtifactsStateBindCard(ctx, mgrConn, assistantwire.ArtifactStateBindCardParams{
		PendingID: delStage2.PendingID, InteractionID: delIx2, QuestionText: "Delete?", ConfirmLabel: delConfirm, DeclineLabel: declineLabel,
	}); err != nil {
		t.Fatalf("bind delete card 2: %v", err)
	}
	if rec := doAPI(http.MethodPost, "/api/v1/interactions/"+string(delIx2)+"/resolve", tokA, "application/json", confirmDelBody); rec.Code != http.StatusOK {
		t.Fatalf("confirm public-read delete = %d %s", rec.Code, rec.Body.String())
	}
	if _, exists, err := store.GetArtifactState(ctx, issuer, subA.Subject, string(artAssistant), db.ArtifactStatePublicRead, "announcement"); err != nil || exists {
		t.Fatalf("after confirmed delete, key still exists=%v err=%v", exists, err)
	}

	// Verify all new localized strings pass assertNoHubTopologyLeak across en, zh-Hans, ja.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, key := range []string{
			"artifacts.state_locked", "artifacts.state_conflict", "artifacts.state_value_too_large",
			"artifacts.state_card_header_set", "artifacts.state_card_header_delete",
			"artifacts.state_card_prompt_set", "artifacts.state_card_prompt_delete",
		} {
			assertNoHubTopologyLeak(t, fmt.Sprintf("%s/%s", lang, key), i18n.T(lang, key))
		}
	}
}

func TestWebPublishToolSchemaPortableForGemini(t *testing.T) {
	h := newTestHub(t)
	fakeExtOf(h).installations = integration.Manager(t)
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	connectAssistantWithModulesOff(t, h, assistant.ReadModuleSwitch(t.Context(), nil, t.Logf))
	var found *proto.Tool
	var reviews []proto.Tool
	for _, tl := range h.mcpTools(true) {
		if tl.Name == "review_shares_list" || tl.Name == "review_comments_get" {
			reviews = append(reviews, tl)
		}
		if tl.Name == assistantwire.ArtifactToolName {
			cp := tl
			found = &cp
		}
	}
	mcptoolgolden.CheckList(t, mcptoolgolden.Dir, "publishing-reviews", reviews)
	if found == nil {
		t.Fatal("web_publish tool not offered when artifacts.public_origin is configured")
	}
	if problems := toolschema.Problems(found.InputSchema); len(problems) > 0 {
		t.Fatalf("web_publish schema has Gemini problems: %v", problems)
	}
	assertNoEmptyToolEnums(t, []proto.Tool{*found})
	assertToolSchemaTypes(t, []proto.Tool{*found})
}
