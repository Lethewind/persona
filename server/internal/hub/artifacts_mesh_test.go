//go:build !hub_shard || hub_artifacts

package hub

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/filetransfer"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt/integration"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func startArtifactMeshPair(t *testing.T, centerStore *db.DB, centerArtifacts *ArtifactsConfig) (center, member *artifactMeshNode, memberStore *meshStore) {
	t.Helper()
	memberStore = newMeshStore()

	startOne := func(id, name, publicURL, masterToken string, st Store, artCfg *ArtifactsConfig) *artifactMeshNode {
		t.Helper()
		dir := t.TempDir()
		cfg := defaultConfig()
		cfg.dir = dir
		cfg.Name = name
		cfg.PublicURL = publicURL
		cfg.Token = masterToken
		cfg.Artifacts = artCfg
		off := false
		cfg.Mesh.Discovery = &off
		cfg.Mesh.PathSwitchSeconds = 1

		h := &Hub{
			cfg:     cfg,
			version: "test",
			logger:  log.New(io.Discard, "", 0),
			byID:    map[string]*Machine{},
			clients: map[*client]struct{}{},
			calls:   map[string]chan proto.ToolResult{},
			push:    newPusher(dir, nil, func(string, ...any) {}),
			store:   st,
		}
		h.live = newLiveActivities(h)
		h.push.hubID = h.hubID
		h.public.id = id
		setAdmin(h, AdminConfig{Access: accessAny})

		srv := httptest.NewTLSServer(h.routes())
		port := srv.Listener.Addr().(*net.TCPAddr).Port
		h.public.mu.Lock()
		h.public.port, h.public.fp = port, link.Pin(srv.Certificate())
		h.public.endpoints = []Endpoint{{URL: srv.URL, Kind: "lan", Port: port, Scheme: "https"}}
		h.public.mu.Unlock()

		ctx, cancel := context.WithCancel(context.Background())
		h.linkPing = [2]time.Duration{300 * time.Millisecond, 2 * time.Second}
		h.initMesh(ctx)
		h.mesh.mu.Lock()
		h.mesh.ping = [2]time.Duration{300 * time.Millisecond, 2 * time.Second}
		h.mesh.mu.Unlock()
		h.startMesh(ctx)

		node := &artifactMeshNode{h: h, srv: srv, cancel: cancel}
		t.Cleanup(node.stop)
		return node
	}

	centerID := "center-" + randomHex(6)
	memberID := "member-" + randomHex(6)
	center = startOne(centerID, "SyntheticPrimary", "https://center.example.com", "center-master-"+randomHex(4), centerStore, centerArtifacts)
	member = startOne(memberID, "SyntheticEntry", "https://entry.example.com", "member-master-"+randomHex(4), memberStore, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	code, err := center.h.newPeerCode(ctx)
	meshNoError(t, err)
	if _, err := member.h.joinPeer(ctx, code.Code); err != nil {
		t.Fatalf("joinPeer: %v", err)
	}
	eventually(t, 15*time.Second, "two-hub mesh link and records", func() bool {
		if member.h.centerID() != centerID || !member.h.isMember() || !center.h.isCenter() {
			return false
		}
		if member.h.peerLinkTo(centerID) == nil || center.h.peerLinkTo(memberID) == nil {
			return false
		}
		cRec := member.h.recordOf(centerID)
		mRec := center.h.recordOf(memberID)
		if cRec == nil || mRec == nil || mRec.Center != centerID {
			return false
		}
		if centerArtifacts != nil && cRec.ArtifactsOrigin == "" {
			return false
		}
		return len(mRec.AppOrigins) > 0
	})
	return center, member, memberStore
}

func assertNoHubTopologyLeak(t *testing.T, label, text string) {
	t.Helper()
	low := strings.ToLower(text)
	for _, forbidden := range []string{"primary hub", "center hub", "member hub", "entry hub", "member_hub", "center_unreachable", "hub_unreachable", "syntheticprimary", "syntheticentry", "other hub"} {
		if strings.Contains(low, forbidden) {
			t.Fatalf("%s leaked hub topology %q in %q", label, forbidden, text)
		}
	}
}

func TestArtifactsTwoHubUnifiedWebPublishingAndIdentity(t *testing.T) {
	store := setupTestDB(t)
	center, member, memberStore := startArtifactMeshPair(t, store, &ArtifactsConfig{
		PublicOrigin: "https://pages.example.com",
	})
	ctx := t.Context()
	issuer := center.h.hubID()

	// Set up two registered owners on the center hub.
	subA, err := store.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject A: %v", err)
	}
	subB, err := store.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject B: %v", err)
	}
	makeEnrolled := func(subject string) string {
		t.Helper()
		id := "dev_" + randomHex(6)
		raw := "jd_" + randomToken()
		if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: id, Name: "web", Kind: "web", Role: roleFull}, hashToken(raw)); err != nil {
			t.Fatalf("CreateDeviceToken: %v", err)
		}
		if _, err := store.EnrollOwner(ctx, issuer, id, subject, "admin-1", "enroll", 0); err != nil {
			t.Fatalf("EnrollOwner: %v", err)
		}
		t.Cleanup(func() { _, _ = store.RevokeDeviceToken(context.Background(), id) })
		return raw
	}
	tokA := makeEnrolled(subA.Subject)
	tokB := makeEnrolled(subB.Subject)
	watchTok := artifactTestDevice(t, store, db.DeviceToken{Name: "watch", Kind: "watch", Role: roleAnswer})

	// Local token present ONLY in member's store (not handed over / unknown to center).
	memberOnlyTok := "jd_" + randomToken()
	if err := memberStore.CreateDeviceToken(ctx, db.DeviceToken{ID: "dev_local_" + randomHex(4), Name: "local-only", Kind: "web", Role: roleFull}, hashToken(memberOnlyTok)); err != nil {
		t.Fatalf("member CreateDeviceToken: %v", err)
	}

	// 1. Member hub (with NO local artifacts.public_origin) reports enabled: true with center's public_origin.
	resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts/config", tokA, "", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member GET /api/v1/artifacts/config = %d %s", resp.StatusCode, raw)
	}
	var cfgOut artifactConfigResponse
	_ = json.Unmarshal(raw, &cfgOut)
	if !cfgOut.Enabled || cfgOut.PublicOrigin != "https://pages.example.com" {
		t.Fatalf("member config = %+v, want enabled=true origin=https://pages.example.com", cfgOut)
	}

	// 2. Identity & security boundaries through member forwarding.
	// 2a. Member's local master token on loopback (hdrPeerLocal -> forwardedLocal) MUST be rejected with 403 human_owner_required.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts/config", member.h.cfg.Token, "", nil, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), `"human_owner_required"`) {
		t.Fatalf("member local master token on loopback = %d %s, want 403 human_owner_required", resp.StatusCode, raw)
	}
	// 2b. Member's local master token from a non-loopback client or unrecognized member-only device token -> 401.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts/config", memberOnlyTok, "", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("member-only unknown token = %d %s, want 401", resp.StatusCode, raw)
	}
	// 2c. Forged peer forwarding headers sent to member -> stripped and rejected.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts", "", "", nil, map[string]string{
		hdrPeerLocal:  member.h.hubID(),
		hdrPeerSource: "lan 127.0.0.1 tls",
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged peer headers = %d %s, want 401", resp.StatusCode, raw)
	}
	// 2d. Watch / answer-only credential -> 403.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts/config", watchTok, "", nil, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("watch token via member = %d %s, want 403", resp.StatusCode, raw)
	}

	// 3. Upload v1, inspect preview CSP (must allow BOTH center and entry origins in frame-ancestors!), and publish through member hub.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts?title=Unified+Page", tokA, "text/html",
		[]byte("<!doctype html><html><body>Hello Unified v1</body></html>"), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("member create draft v1 = %d %s", resp.StatusCode, raw)
	}
	var d1Out artifactDraftDetailResponse
	_ = json.Unmarshal(raw, &d1Out)
	if !strings.HasPrefix(d1Out.PreviewURL, "https://pages.example.com/p/") {
		t.Fatalf("preview URL = %q, want https://pages.example.com/p/...", d1Out.PreviewURL)
	}
	previewPath := strings.TrimPrefix(d1Out.PreviewURL, "https://pages.example.com")
	pResp, pRaw := doArtifactNodeReq(t, center, "pages.example.com", http.MethodGet, previewPath, "", "", nil, nil)
	if pResp.StatusCode != http.StatusOK || !strings.Contains(string(pRaw), "Hello Unified v1") {
		t.Fatalf("center preview GET = %d %s", pResp.StatusCode, pRaw)
	}
	csp := pResp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "https://center.example.com") || !strings.Contains(csp, "https://entry.example.com") {
		t.Fatalf("preview CSP missing member origin: %s", csp)
	}

	// Member hub (without local artifacts.public_origin!) also routes publishing-origin preview requests to center via mesh record.
	mpResp, mpRaw := doArtifactNodeReq(t, member, "pages.example.com", http.MethodGet, previewPath, "", "", nil, nil)
	if mpResp.StatusCode != http.StatusOK || !strings.Contains(string(mpRaw), "Hello Unified v1") {
		t.Fatalf("member preview GET = %d %s", mpResp.StatusCode, mpRaw)
	}

	pub1Body, _ := json.Marshal(map[string]any{
		"expected_revision": d1Out.Draft.Revision,
		"content_sha256":    d1Out.Draft.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   7,
	})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+d1Out.Draft.DraftID+"/publish", tokA, "application/json", pub1Body, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member publish v1 = %d %s", resp.StatusCode, raw)
	}
	var art1 artifactSingleResponse
	_ = json.Unmarshal(raw, &art1)
	if !strings.HasPrefix(art1.Artifact.URL, "https://pages.example.com/s/") {
		t.Fatalf("published URL = %q, want center publishing origin", art1.Artifact.URL)
	}
	sitePath := strings.TrimPrefix(art1.Artifact.URL, "https://pages.example.com")

	// List on member hub matches center hub identically, and Owner B cannot see Owner A's page.
	_, mListRaw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts", tokA, "", nil, nil)
	_, cListRaw := doArtifactNodeReq(t, center, "center.example.com", http.MethodGet, "/api/v1/artifacts", tokA, "", nil, nil)
	var mList, cList artifactListResponse
	_ = json.Unmarshal(mListRaw, &mList)
	_ = json.Unmarshal(cListRaw, &cList)
	if len(mList.Artifacts) != 1 || len(cList.Artifacts) != 1 || mList.Artifacts[0].ArtifactID != cList.Artifacts[0].ArtifactID {
		t.Fatalf("member/center lists diverged: member=%+v center=%+v", mList, cList)
	}
	_, bListRaw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts", tokB, "", nil, nil)
	var bList artifactListResponse
	_ = json.Unmarshal(bListRaw, &bList)
	if len(bList.Artifacts) != 0 {
		t.Fatalf("owner B saw owner A's pages through member: %+v", bList)
	}

	// 4. Upload new version (ZIP) through member hub -> same public URL, new owner version, rollback works!
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	fw, _ := zw.Create("index.html")
	_, _ = fw.Write([]byte("<!doctype html><html><body>Hello Unified v2 ZIP</body></html>"))
	_ = zw.Close()

	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts?target_artifact_id="+art1.Artifact.ArtifactID, tokA, "application/zip", zipBuf.Bytes(), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("member upload new version ZIP = %d %s", resp.StatusCode, raw)
	}
	var d2Out artifactDraftDetailResponse
	_ = json.Unmarshal(raw, &d2Out)
	pub2Body, _ := json.Marshal(map[string]any{
		"expected_revision": d2Out.Draft.Revision,
		"content_sha256":    d2Out.Draft.ContentSHA256,
		"confirmed":         true,
	})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+d2Out.Draft.DraftID+"/publish", tokA, "application/json", pub2Body, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member publish v2 = %d %s", resp.StatusCode, raw)
	}
	var art2 artifactSingleResponse
	_ = json.Unmarshal(raw, &art2)
	if art2.Artifact.URL != art1.Artifact.URL || art2.Artifact.CurrentVersion != 2 {
		t.Fatalf("v2 url=%q ver=%d, want same %q v2", art2.Artifact.URL, art2.Artifact.CurrentVersion, art1.Artifact.URL)
	}
	sResp, sRaw := doArtifactNodeReq(t, member, "pages.example.com", http.MethodGet, sitePath, "", "", nil, nil)
	if sResp.StatusCode != http.StatusOK || !strings.Contains(string(sRaw), "Hello Unified v2 ZIP") {
		t.Fatalf("public site via member after v2 = %d %s", sResp.StatusCode, sRaw)
	}

	// Owner B cannot target Owner A's page through member hub.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts?target_artifact_id="+art1.Artifact.ArtifactID, tokB, "text/html",
		[]byte("<!doctype html><html><body>Bad</body></html>"), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-owner target via member = %d %s, want 404", resp.StatusCode, raw)
	}

	// Version history + rollback to v1 through member hub.
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts/"+art1.Artifact.ArtifactID+"/versions", tokA, "", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member versions = %d %s", resp.StatusCode, raw)
	}
	var vers artifactVersionsResponse
	_ = json.Unmarshal(raw, &vers)
	if len(vers.Versions) != 2 || vers.Versions[0].ByKind != "owner" {
		t.Fatalf("member versions = %+v, want 2 owner versions", vers.Versions)
	}
	rbBody, _ := json.Marshal(map[string]any{"version": 1, "expected_revision": art2.Artifact.Revision})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifacts/"+art1.Artifact.ArtifactID+"/restore", tokA, "application/json", rbBody, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member restore v1 = %d %s", resp.StatusCode, raw)
	}
	var art3 artifactSingleResponse
	_ = json.Unmarshal(raw, &art3)
	if art3.Artifact.CurrentVersion != 3 {
		t.Fatalf("restored version = %d, want 3", art3.Artifact.CurrentVersion)
	}
	sResp, sRaw = doArtifactNodeReq(t, center, "pages.example.com", http.MethodGet, sitePath, "", "", nil, nil)
	if sResp.StatusCode != http.StatusOK || !strings.Contains(string(sRaw), "Hello Unified v1") {
		t.Fatalf("public site after member rollback = %d %s", sResp.StatusCode, sRaw)
	}

	// Revoke through member hub -> immediately 404 on both hubs.
	revBody, _ := json.Marshal(map[string]any{"expected_revision": art3.Artifact.Revision})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodDelete, "/api/v1/artifacts/"+art1.Artifact.ArtifactID, tokA, "application/json", revBody, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member revoke = %d %s", resp.StatusCode, raw)
	}
	sResp, _ = doArtifactNodeReq(t, member, "pages.example.com", http.MethodGet, sitePath, "", "", nil, nil)
	if sResp.StatusCode != http.StatusNotFound {
		t.Fatalf("member site after revoke = %d, want 404", sResp.StatusCode)
	}

	// 5. When center is unreachable, member's /api/v1/artifacts* errors NEVER name a hub or leak topology.
	center.stop()
	eventually(t, 10*time.Second, "member sees center offline", func() bool {
		return !member.h.meshView().reachable(center.h.hubID())
	})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts/config", tokA, "", nil, nil)
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(raw), `"unavailable"`) {
		t.Fatalf("unreachable member /artifacts/config = %d %s, want 503 unavailable", resp.StatusCode, raw)
	}
	assertNoHubTopologyLeak(t, "unreachable HTTP /artifacts/config", string(raw))

	// 6. When neither hub configures artifacts.public_origin, keep today's disabled behavior without hub distinction.
	storeOff := setupTestDB(t)
	centerOff, memberOff, _ := startArtifactMeshPair(t, storeOff, nil)
	tokOff := artifactTestDevice(t, storeOff, db.DeviceToken{Name: "web-off", Kind: "web", Role: roleFull})
	_ = centerOff
	resp, raw = doArtifactNodeReq(t, memberOff, "entry.example.com", http.MethodGet, "/api/v1/artifacts/config", tokOff, "", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unconfigured member /artifacts/config = %d %s", resp.StatusCode, raw)
	}
	var cfgOff artifactConfigResponse
	_ = json.Unmarshal(raw, &cfgOff)
	if cfgOff.Enabled {
		t.Fatalf("unconfigured member config enabled=true, want false")
	}
	resp, raw = doArtifactNodeReq(t, memberOff, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts?title=Off", tokOff, "text/html",
		[]byte("<!doctype html><html><body>Off</body></html>"), nil)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(raw), `"disabled"`) {
		t.Fatalf("unconfigured member create draft = %d %s, want 409 disabled", resp.StatusCode, raw)
	}
	assertNoHubTopologyLeak(t, "unconfigured HTTP draft", string(raw))
}

// memberBusWebPublishHost wires a real webpublishadapt.Port to a member hub's bus.Client
// and a local mock computer (for source_path reads) that the center hub has NO connection to.
type memberBusWebPublishHost struct {
	busClient *bus.Client
	hubClient webpublishadapt.HubClient
	machineID string
	packZip   []byte
	packSHA   string
	sessions  map[string]proto.Session

	mu      sync.Mutex
	waiters map[string]chan proto.Resolution
}

func (h *memberBusWebPublishHost) AssistantID() string              { return assistantwire.AssistantID }
func (h *memberBusWebPublishHost) CanonicalMachine(m string) string { return m }
func (h *memberBusWebPublishHost) ExecutionMachine(_ context.Context, m, _ string, _ bool) string {
	return m
}
func (h *memberBusWebPublishHost) Session(_ context.Context, _, id string) (proto.Session, bool) {
	s, ok := h.sessions[id]
	return s, ok
}
func (h *memberBusWebPublishHost) GuestOf(context.Context, string, string) ([]string, bool, error) {
	return nil, false, nil
}
func (h *memberBusWebPublishHost) OutwardReader(context.Context, string, string) bool { return false }
func (h *memberBusWebPublishHost) ConversationOrigin(context.Context, string, string) (string, string, string, string, bool, error) {
	return "", "", "", "", false, nil
}
func (h *memberBusWebPublishHost) IsReporter(context.Context, string) (bool, error) {
	return false, nil
}
func (h *memberBusWebPublishHost) ExternalAgentOrigin(context.Context, string, string) (string, string, bool, error) {
	return "", "", false, nil
}
func (h *memberBusWebPublishHost) InboxSessionLinked(context.Context, string, string, bool) (bool, error) {
	return false, nil
}
func (h *memberBusWebPublishHost) AgentTodoLinks(_ context.Context, _, session, _ string) ([]webpublishadapt.TodoOriginInfo, error) {
	if session == "ag-entry-1" {
		return []webpublishadapt.TodoOriginInfo{
			webpublishadapt.NewTodoOriginInfo("todo-entry-9", "Ship Landing Page", false, false, time.Time{}, "", "", "", "", ""),
		}, nil
	}
	return nil, nil
}
func (h *memberBusWebPublishHost) AgentParentSession(context.Context, string, string) (string, string, string, bool, error) {
	return "", "", "", false, nil
}
func (h *memberBusWebPublishHost) PageRoutineOf(context.Context, string, string) (string, string, bool, error) {
	return "", "", false, nil
}
func (h *memberBusWebPublishHost) RoutineConversation(context.Context, string, string) (bool, error) {
	return false, nil
}
func (h *memberBusWebPublishHost) IsBackground(context.Context, string) bool         { return false }
func (h *memberBusWebPublishHost) SupervisionHoldKey(context.Context, string) string { return "" }
func (h *memberBusWebPublishHost) ConfirmOutboundOrErr(context.Context, string, string, string, string, string, string, string, json.RawMessage, string) error {
	return nil
}
func (h *memberBusWebPublishHost) ReadViewHTML(context.Context, string, string, string, int64) (string, string, error) {
	return "", "", errors.New("unused")
}
func (h *memberBusWebPublishHost) DeviceList(context.Context) []assistantwire.Device {
	return []assistantwire.Device{{ID: h.machineID, Name: "Entry Workstation", Online: true}}
}
func (h *memberBusWebPublishHost) PhysicalDevices() filetransfer.Physical     { return nil }
func (h *memberBusWebPublishHost) MachineTrust(context.Context, string) error { return nil }
func (h *memberBusWebPublishHost) Call(_ context.Context, device, method string, params, out any) error {
	if device != h.machineID {
		return errors.New("unknown device " + device)
	}
	switch method {
	case proto.MethodFilePack:
		raw, _ := json.Marshal(proto.FilePack{
			Kind:     proto.FilePackDir,
			Name:     "site-dist",
			Path:     "/tmp/site-dist.zip",
			Size:     int64(len(h.packZip)),
			SHA256:   h.packSHA,
			Revision: "r1",
			Temp:     true,
		})
		return json.Unmarshal(raw, out)
	case "file.chunk":
		reqRaw, _ := json.Marshal(params)
		var req proto.FileChunkRequest
		_ = json.Unmarshal(reqRaw, &req)
		end := min(req.Offset+int64(req.Length), int64(len(h.packZip)))
		raw, _ := json.Marshal(proto.FileChunk{Data: h.packZip[req.Offset:end]})
		return json.Unmarshal(raw, out)
	case proto.MethodFilePackDone:
		return nil
	default:
		return errors.New("unexpected node method " + method)
	}
}
func (h *memberBusWebPublishHost) HubClient() webpublishadapt.HubClient { return h.hubClient }
func (h *memberBusWebPublishHost) AskQuestion(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	ch := make(chan proto.Resolution, 1)
	h.mu.Lock()
	if h.waiters == nil {
		h.waiters = map[string]chan proto.Resolution{}
	}
	h.waiters[ix.ID] = ch
	h.mu.Unlock()
	if err := h.busClient.Notify(assistantwire.EventFleetInteraction, assistantwire.FleetInteraction{Interaction: ix}); err != nil {
		return proto.Resolution{}, err
	}
	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return proto.Resolution{}, ctx.Err()
	}
}
func (h *memberBusWebPublishHost) DismissQuestion(_ context.Context, id string) {
	h.mu.Lock()
	ch := h.waiters[id]
	delete(h.waiters, id)
	h.mu.Unlock()
	if ch != nil {
		select {
		case ch <- proto.Resolution{Dismiss: true}:
		default:
		}
	}
	_ = h.busClient.Notify(assistantwire.EventFleetResolved, assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(id)})
}
func (h *memberBusWebPublishHost) Lang(context.Context) i18n.Lang { return i18n.En }
func (h *memberBusWebPublishHost) Now() time.Time                 { return time.Now().UTC() }

type busClientProvider struct{ c *bus.Client }

func (p busClientProvider) Client() *bus.Client { return p.c }

func TestArtifactsTwoHubManagerBusAndWebPublishing(t *testing.T) {
	store := setupTestDB(t)
	center, member, _ := startArtifactMeshPair(t, store, &ArtifactsConfig{
		PublicOrigin: "https://pages.example.com",
	})
	ctx := t.Context()
	issuer := center.h.hubID()

	// Single-owner registered center hub with built-in assistant registered in bus_identities,
	// and NO manual BindManagerOwner call (verifies single-owner auto-bind via ResolveArtifactManagerOwner).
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
		t.Fatalf("center SaveBusIdentity assistant: %v", err)
	}
	t.Cleanup(func() {
		_, _ = store.DeleteBusIdentity(context.Background(), assistantwire.AssistantID)
	})

	// Register built-in assistant and a second non-builtin manager on the MEMBER hub's bus.
	member.h.bus.idents = newMemManagerStore()
	memberAsstTok := busToken(t, member.h, assistantwire.AssistantID, "Entry Assistant")
	memberOtherTok := busToken(t, member.h, "entry-other-mgr", "Other")

	// Build a real multi-file static site ZIP served ONLY by the member's local node connection (center has no connection to it).
	var siteZip bytes.Buffer
	zw := zip.NewWriter(&siteZip)
	for name, content := range map[string]string{
		"index.html":    `<!doctype html><html><body><h1>From Member Node</h1><script src="./assets/app.js"></script></body></html>`,
		"assets/app.js": `console.log("member-node-bundle-v1");`,
	} {
		fw, _ := zw.Create(name)
		_, _ = fw.Write([]byte(content))
	}
	_ = zw.Close()
	zipSum := sha256.Sum256(siteZip.Bytes())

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
		packZip:   siteZip.Bytes(),
		packSHA:   hex.EncodeToString(zipSum[:]),
		sessions: map[string]proto.Session{
			"ag-entry-1": {
				MachineID: "machine-entry",
				SessionID: "ag-entry-1",
				Title:     "Build Launch Page",
				Cwd:       "/workspace/launch",
				Assistant: false,
			},
			"asst-entry-1": {
				MachineID: "machine-entry",
				SessionID: "asst-entry-1",
				Title:     "Main Chat",
				Assistant: true,
			},
		},
	}
	p := webpublishadapt.NewPort(host)
	portMu.Lock()
	port = p
	portMu.Unlock()

	// 1. Port.Available calls artifacts.config on member hub -> forwarded to center -> true!
	if !p.Available(ctx) {
		t.Fatal("webpublishadapt.Port.Available on member hub = false, want true")
	}

	// 2. Agent session on member hub publishes via source_path (read locally on member, blobs uploaded to center, single-owner auto-bind on center).
	agentCaller := assistantwire.WebPublishCaller{
		MachineID: "machine-entry",
		SessionID: "ag-entry-1",
	}
	execDone := make(chan struct {
		res assistantwire.WebPublishResult
		err error
	}, 1)
	go func() {
		res, err := p.Execute(ctx, agentCaller, assistantwire.WebPublishRequest{
			Action:     assistantwire.WebPublishActionPublish,
			Title:      "Entry Launch Site",
			Summary:    "Drafted via member hub",
			SourcePath: "dist",
		})
		execDone <- struct {
			res assistantwire.WebPublishResult
			err error
		}{res, err}
	}()

	// Confirmation card must arrive on center / GET /api/v1/interactions through member hub with full provenance!
	var confirmCard proto.Interaction
	eventually(t, 15*time.Second, "relayed web_publish confirmation card visible via member hub", func() bool {
		select {
		case out := <-execDone:
			t.Fatalf("webpublishadapt.Port.Execute returned before confirmation card arrived: res=%+v err=%v", out.res, out.err)
		default:
		}
		resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/interactions", ownerTok, "", nil, nil)
		if resp.StatusCode != http.StatusOK {
			return false
		}
		var body struct {
			Interactions []proto.Interaction `json:"interactions"`
		}
		if json.Unmarshal(raw, &body) != nil {
			return false
		}
		for _, ix := range body.Interactions {
			if ix.ToolName == assistantwire.ArtifactToolName && ix.Kind == proto.IxQuestion {
				confirmCard = ix
				return true
			}
		}
		return false
	})
	var cardPayload assistantwire.ArtifactConfirmCardPayload
	if err := json.Unmarshal(confirmCard.ToolInput, &cardPayload); err != nil {
		t.Fatalf("unmarshal card payload: %v", err)
	}
	if cardPayload.SourceKind != assistantwire.ArtifactSourceAgentSession ||
		cardPayload.SourceMachineID != "machine-entry" ||
		cardPayload.SourceMachineName != "Entry Workstation" ||
		cardPayload.SourceSessionID != "ag-entry-1" ||
		cardPayload.SourceSessionTitle != "Build Launch Page" ||
		cardPayload.SourceTodoID != "todo-entry-9" ||
		cardPayload.SourceTodoTitle != "Ship Landing Page" ||
		!strings.HasPrefix(cardPayload.PreviewURL, "https://pages.example.com/p/") {
		t.Fatalf("confirmation card lost provenance or publishing origin: %+v", cardPayload)
	}

	// Verify single-owner auto-bind actually wrote the automatic binding on center!
	binding, err := store.ManagerOwnerBindingByID(ctx, issuer, assistantwire.AssistantID)
	if err != nil || binding == nil || binding.Subject != sub.Subject || binding.BoundBy != db.ManagerBindingActorAuto {
		t.Fatalf("expected automatic single-owner binding on center, got (%+v, %v)", binding, err)
	}

	// Owner resolves the confirmation card through member hub choosing "Publish & auto-update in this Agent session".
	if len(confirmCard.Questions) != 1 || len(confirmCard.Questions[0].Options) < 2 {
		t.Fatalf("unexpected confirmation card questions: %+v", confirmCard.Questions)
	}
	q := confirmCard.Questions[0]
	autoLabel := q.Options[1].Label
	resolveBody, _ := json.Marshal(proto.Resolution{Answers: map[string]string{q.Question: autoLabel}})
	resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/interactions/"+confirmCard.ID+"/resolve", ownerTok, "application/json", resolveBody, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resolve confirmation card via member = %d %s", resp.StatusCode, raw)
	}

	// Wait for EventArtifactDraftSettled to travel back over mesh to member's webpublishadapt.Port!
	select {
	case out := <-execDone:
		if out.err != nil {
			t.Fatalf("webpublishadapt.Port.Execute error: %v", out.err)
		}
		if out.res.Status != assistantwire.WebPublishOutcomePublished || !out.res.AutoUpdate || !strings.HasPrefix(out.res.URL, "https://pages.example.com/s/") {
			t.Fatalf("unexpected publish outcome: %+v", out.res)
		}
		publishedID := out.res.ArtifactID
		publishedURL := out.res.URL

		// Serve published bundle assets from center (proves blobs arrived via artifacts.blob.put).
		sitePath := strings.TrimPrefix(publishedURL, "https://pages.example.com")
		sResp, sRaw := doArtifactNodeReq(t, center, "pages.example.com", http.MethodGet, sitePath+"assets/app.js", "", "", nil, nil)
		if sResp.StatusCode != http.StatusOK || !strings.Contains(string(sRaw), "member-node-bundle-v1") {
			t.Fatalf("served asset = %d %q", sResp.StatusCode, sRaw)
		}

		// 3. Published pages list via member hub preserves all provenance fields.
		_, listRaw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/artifacts", ownerTok, "", nil, nil)
		var listResp artifactListResponse
		_ = json.Unmarshal(listRaw, &listResp)
		if len(listResp.Artifacts) != 1 {
			t.Fatalf("expected 1 artifact, got %+v", listResp.Artifacts)
		}
		a := listResp.Artifacts[0]
		if a.SourceKind != assistantwire.ArtifactSourceAgentSession ||
			a.SourceMachineID != "machine-entry" ||
			a.SourceMachineName != "Entry Workstation" ||
			a.SourceSessionID != "ag-entry-1" ||
			a.SourceSessionTitle != "Build Launch Page" ||
			a.SourceTodoID != "todo-entry-9" ||
			a.SourceTodoTitle != "Ship Landing Page" {
			t.Fatalf("published artifact list provenance mismatch: %+v", a)
		}

		// 4. action=list via member hub matches same session and preserves provenance.
		listRes, err := p.Execute(ctx, agentCaller, assistantwire.WebPublishRequest{Action: assistantwire.WebPublishActionList})
		if err != nil || len(listRes.Artifacts) != 1 || !listRes.Artifacts[0].SameConversation || listRes.Artifacts[0].SourceMachineName != "Entry Workstation" {
			t.Fatalf("agent action=list via member = %+v err=%v", listRes, err)
		}

		// 5. Same-session auto-update through member hub updates v2 in place with same URL!
		autoRes, err := p.Execute(ctx, agentCaller, assistantwire.WebPublishRequest{
			Action:           assistantwire.WebPublishActionPublish,
			TargetArtifactID: publishedID,
			Title:            "Entry Launch Site v2",
			HTML:             "<!doctype html><html><body>Auto Updated From Member Agent</body></html>",
		})
		if err != nil || autoRes.Status != assistantwire.WebPublishOutcomeAutoUpdated || autoRes.Version != 2 || autoRes.URL != publishedURL {
			t.Fatalf("same-session auto-update via member = %+v err=%v", autoRes, err)
		}
		sResp, sRaw = doArtifactNodeReq(t, center, "pages.example.com", http.MethodGet, sitePath, "", "", nil, nil)
		if sResp.StatusCode != http.StatusOK || !strings.Contains(string(sRaw), "Auto Updated From Member Agent") {
			t.Fatalf("served HTML after auto-update = %d %q", sResp.StatusCode, sRaw)
		}

		// 6. Cross-hub manager identity isolation:
		// 6a. Center's OWN local "assistant" MUST NOT auto-update member's agent_session page!
		localCenterMgr := &busConn{ident: db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager}}
		v3Bytes := []byte("<!doctype html><html><body>Center Local Hijack</body></html>")
		v3Sum := sha256.Sum256(v3Bytes)
		v3SHA := hex.EncodeToString(v3Sum[:])
		if _, err := center.h.busArtifactsBlobPut(ctx, localCenterMgr, assistantwire.ArtifactBlobPutParams{
			SHA256: v3SHA, TotalBytes: int64(len(v3Bytes)), Offset: 0, Data: v3Bytes, Done: true,
		}); err != nil {
			t.Fatalf("center local blob put: %v", err)
		}
		hijackRes, err := center.h.busArtifactsDraftSubmit(ctx, localCenterMgr, assistantwire.ArtifactDraftSubmitParams{
			SourceKind:       assistantwire.ArtifactSourceAgentSession,
			MachineID:        "machine-entry",
			ConversationID:   "ag-entry-1",
			Interactive:      true,
			TargetArtifactID: publishedID,
			Title:            "Hijack Attempt",
			Files: []assistantwire.ArtifactFileEntry{{
				Path: "index.html", SHA256: v3SHA, SizeBytes: int64(len(v3Bytes)), ContentType: "text/html; charset=utf-8",
			}},
		})
		if err != nil {
			t.Fatalf("center local draft submit: %v", err)
		}
		if hijackRes.Status != assistantwire.ArtifactSubmitPendingConfirmation || hijackRes.FallbackReason != "conversation_changed" {
			t.Fatalf("center local assistant must not auto-update member's page: got %+v", hijackRes)
		}

		// 6b. Non-builtin manager on member hub MUST fail closed on a registered center (never mistaken for a local manager).
		otherBus := &bus.Client{
			Hub:         member.srv.URL,
			Token:       memberOtherTok,
			HTTPClient:  member.srv.Client(),
			HelloMethod: assistantwire.MethodHello,
			HelloParams: func() any { return map[string]any{"id": "entry-other-mgr"} },
		}
		otherCtx, otherCancel := context.WithCancel(ctx)
		t.Cleanup(otherCancel)
		go func() { _ = otherBus.Run(otherCtx) }()
		eventually(t, 10*time.Second, "member other manager connected", func() bool {
			return member.h.busConnOf("entry-other-mgr") != nil && otherBus.Peer() != nil
		})
		otherClient := webpublishadapt.BusHubClientFrom(busClientProvider{c: otherBus})
		_, otherErr := otherClient.ArtifactsConversationList(ctx, assistantwire.ArtifactConversationListParams{
			SourceKind: assistantwire.ArtifactSourceAssistantTool,
		})
		var re *rpc.Error
		if !errors.As(otherErr, &re) || re.Code != "manager_owner_unbound" {
			t.Fatalf("member non-builtin manager on registered center = %v, want manager_owner_unbound", otherErr)
		}
		assertNoHubTopologyLeak(t, "manager_owner_unbound RPC", re.Message)
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for webpublishadapt.Port.Execute settlement across mesh")
	}

	// 7. Draft withdraw via member hub (artifacts.draft.withdraw) works cleanly.
	hc := host.hubClient
	wdBytes := []byte("<!doctype html><html><body>Draft To Withdraw</body></html>")
	wdSum := sha256.Sum256(wdBytes)
	wdSHA := hex.EncodeToString(wdSum[:])
	if _, err := hc.ArtifactsBlobPut(ctx, assistantwire.ArtifactBlobPutParams{
		SHA256: wdSHA, TotalBytes: int64(len(wdBytes)), Offset: 0, Data: wdBytes, Done: true,
	}); err != nil {
		t.Fatalf("member blob put for withdraw: %v", err)
	}
	wdSub, err := hc.ArtifactsDraftSubmit(ctx, assistantwire.ArtifactDraftSubmitParams{
		SourceKind:     assistantwire.ArtifactSourceAgentSession,
		MachineID:      "machine-entry",
		ConversationID: "ag-entry-1",
		Interactive:    true,
		Title:          "Withdraw Me",
		Files: []assistantwire.ArtifactFileEntry{{
			Path: "index.html", SHA256: wdSHA, SizeBytes: int64(len(wdBytes)), ContentType: "text/html; charset=utf-8",
		}},
	})
	if err != nil || wdSub.DraftID == "" {
		t.Fatalf("submit draft to withdraw = %+v err=%v", wdSub, err)
	}
	wdOut, err := p.Execute(ctx, agentCaller, assistantwire.WebPublishRequest{
		Action:  assistantwire.WebPublishActionWithdraw,
		DraftID: wdSub.DraftID,
	})
	if err != nil || wdOut.Status != assistantwire.WebPublishOutcomeWithdrawn {
		t.Fatalf("withdraw via member = %+v err=%v", wdOut, err)
	}

	// 8. Assistant conversation publish + unpublish through member hub!
	asstCaller := assistantwire.WebPublishCaller{
		MachineID: "machine-entry",
		SessionID: "asst-entry-1",
	}
	asstSub, err := hc.ArtifactsDraftSubmit(ctx, assistantwire.ArtifactDraftSubmitParams{
		SourceKind:     assistantwire.ArtifactSourceAssistantTool,
		MachineID:      "machine-entry",
		ConversationID: "asst-entry-1",
		Interactive:    true,
		Title:          "Assistant Unpublish Test",
		Files: []assistantwire.ArtifactFileEntry{{
			Path: "index.html", SHA256: wdSHA, SizeBytes: int64(len(wdBytes)), ContentType: "text/html; charset=utf-8",
		}},
	})
	if err != nil || asstSub.DraftID == "" {
		t.Fatalf("assistant submit via member = %+v err=%v", asstSub, err)
	}
	pubAsstBody, _ := json.Marshal(map[string]any{
		"expected_revision": asstSub.Revision,
		"content_sha256":    asstSub.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   7,
	})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+string(asstSub.DraftID)+"/publish", ownerTok, "application/json", pubAsstBody, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("publish assistant draft via member = %d %s", resp.StatusCode, raw)
	}
	var asstArt artifactSingleResponse
	_ = json.Unmarshal(raw, &asstArt)
	unpubRes, err := p.Execute(ctx, asstCaller, assistantwire.WebPublishRequest{
		Action:           assistantwire.WebPublishActionUnpublish,
		TargetArtifactID: assistantwire.ArtifactID(asstArt.Artifact.ArtifactID),
		Note:             "No longer needed",
	})
	if err != nil || unpubRes.Status != assistantwire.WebPublishOutcomeUnpublished {
		t.Fatalf("unpublish via member = %+v err=%v", unpubRes, err)
	}

	// 9. When center becomes unreachable, bus RPCs on member return topology-free "unavailable" error.
	center.stop()
	eventually(t, 10*time.Second, "member sees center offline for bus RPC", func() bool {
		return !member.h.meshView().reachable(center.h.hubID())
	})
	_, unavailErr := hc.ArtifactsConfig(ctx)
	var re *rpc.Error
	if !errors.As(unavailErr, &re) || re.Code != "unavailable" {
		t.Fatalf("bus artifacts.config while center offline = %v, want unavailable", unavailErr)
	}
	assertNoHubTopologyLeak(t, "unreachable bus artifacts.config", re.Message)
}

func TestArtifactsTwoHubAgyDesktopHelper(t *testing.T) {
	role := os.Getenv("PERSONA_AGY_MESH_ROLE")
	if role == "" {
		return
	}
	nodeSock := os.Getenv("PERSONA_AGY_MESH_NODE_SOCK")
	cmdSock := os.Getenv("PERSONA_AGY_MESH_CMD_SOCK")
	switch role {
	case "host":
		conn, err := net.Dial("unix", cmdSock)
		if err != nil {
			t.Fatalf("host dial cmdSock: %v", err)
		}
		defer conn.Close()
		if err := json.NewEncoder(conn).Encode(map[string]any{"pid": os.Getpid()}); err != nil {
			t.Fatalf("host send pid: %v", err)
		}
		sc := bufio.NewScanner(conn)
		if !sc.Scan() {
			return
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatalf("os.Executable: %v", err)
		}
		child := exec.Command(exe, "-test.run=^TestArtifactsTwoHubAgyDesktopHelper$")
		child.Env = append(os.Environ(),
			"PERSONA_AGY_MESH_ROLE=mcp",
			"PERSONA_AGY_MESH_NODE_SOCK="+nodeSock,
			"PERSONA_AGY_MESH_CMD_SOCK="+cmdSock,
		)
		if err := child.Start(); err != nil {
			t.Fatalf("start mcp child: %v", err)
		}
		_ = child.Wait()
	case "mcp":
		conn, err := net.Dial("unix", cmdSock)
		if err != nil {
			t.Fatalf("mcp dial cmdSock: %v", err)
		}
		defer conn.Close()
		enc := json.NewEncoder(conn)
		sc := bufio.NewScanner(conn)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var req nodeclient.Request
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				_ = enc.Encode(map[string]any{"err": err.Error()})
				continue
			}
			callCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			raw, callErr := nodeclient.DialAt(callCtx, nodeSock, req)
			cancel()
			out := map[string]any{"raw": string(raw)}
			if callErr != nil {
				out["err"] = callErr.Error()
			}
			if err := enc.Encode(out); err != nil {
				return
			}
		}
	}
}

func TestArtifactsTwoHubAgyDesktopWebPublish(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix peercred lineage test")
	}
	store := setupTestDB(t)
	center, member, _ := startArtifactMeshPair(t, store, &ArtifactsConfig{
		PublicOrigin: "https://pages.example.com",
	})
	ctx := t.Context()
	issuer := center.h.hubID()

	// Single-owner registered center hub with NO manual BindManagerOwner call.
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
		t.Fatalf("center SaveBusIdentity assistant: %v", err)
	}
	t.Cleanup(func() {
		_, _ = store.DeleteBusIdentity(context.Background(), assistantwire.AssistantID)
	})

	member.h.bus.idents = newMemManagerStore()
	memberAsstTok := busToken(t, member.h, assistantwire.AssistantID, "Entry Assistant")

	const desktopRawID = "11111111-2222-4333-8444-555555555555"
	const desktopSID = "desktop-agy-" + desktopRawID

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
			desktopSID: {
				MachineID: "machine-entry",
				SessionID: desktopSID,
				Title:     "Desktop Landing Page",
				Cwd:       "/workspace/desktop-site",
				Assistant: false,
			},
		},
	}
	manager := integration.Manager(t)
	p := webpublishadapt.Bind(host, func() any { return manager }, nil)
	portMu.Lock()
	port = p
	portMu.Unlock()

	// Start a real persona-node in a short isolated temp HOME (never touching the real user HOME),
	// bridged to the member hub's assistant webpublishadapt Port.
	shortHome, err := os.MkdirTemp("/tmp", "agym-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortHome) })
	t.Setenv("HOME", shortHome)

	n, err := node.New("test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	hubIn, nodeOut := io.Pipe()
	nodeIn, hubOut := io.Pipe()
	hubPeer := rpc.New("member-hub-bridge", hubOut)
	hubPeer.OnRequest = func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "state.load":
			return map[string]any{}, nil
		case assistantwire.NodeMCPTools:
			var q assistantwire.MCPToolsQuery
			if err := json.Unmarshal(params, &q); err != nil {
				return nil, err
			}
			if q.ToolSet != assistantwire.ToolSetDesktop {
				return nil, &rpc.Error{Code: "invalid_request", Message: "expected desktop tool_set"}
			}
			return assistantwire.MCPToolsReply{
				Tools: p.AgentDiscoveryTools(reqCtx, assistantwire.AssistantID, "machine-entry", nil, string(q.SessionID)),
			}, nil
		case "mcp.call":
			var req struct {
				SessionID string          `json:"session_id"`
				Name      string          `json:"name"`
				Args      json.RawMessage `json:"args"`
			}
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
			if req.Name != assistantwire.ArtifactToolName {
				return proto.ToolResult{IsError: true, Content: []proto.Content{{Type: "text", Text: "unexpected tool: " + req.Name}}}, nil
			}
			text, err := p.Call(reqCtx, "machine-entry", req.SessionID, req.Name, req.Args)
			if err != nil {
				return proto.TextResult(err.Error(), true), nil
			}
			return proto.TextResult(text, false), nil
		}
		return map[string]any{}, nil
	}

	nodeCtx, nodeCancel := context.WithCancel(ctx)
	nodeDone := make(chan struct{})
	go func() {
		defer close(nodeDone)
		_ = node.ServeStandalone(nodeCtx, n, node.DefaultLocalConfig(), nodeIn, nodeOut)
	}()
	hubPeerDone := make(chan struct{})
	go func() {
		defer close(hubPeerDone)
		_ = hubPeer.Serve(nodeCtx, hubIn)
	}()
	t.Cleanup(func() {
		nodeCancel()
		_ = hubOut.Close()
		_ = nodeOut.Close()
		<-nodeDone
		<-hubPeerDone
	})

	nodeSock := filepath.Join(shortHome, ".persona", "node.sock")
	rtSock := filepath.Join(shortHome, ".persona", "runtime.sock")
	eventually(t, 10*time.Second, "node and runtime sockets ready", func() bool {
		_, err1 := os.Stat(nodeSock)
		_, err2 := os.Stat(rtSock)
		return err1 == nil && err2 == nil
	})

	// Launch fake Antigravity Desktop host process (separate OS PID != node PID).
	cmdSock := filepath.Join(shortHome, "cmd.sock")
	cmdLn, err := net.Listen("unix", cmdSock)
	if err != nil {
		t.Fatalf("listen cmdSock: %v", err)
	}
	t.Cleanup(func() { _ = cmdLn.Close() })

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	hostCmd := exec.Command(exe, "-test.run=^TestArtifactsTwoHubAgyDesktopHelper$")
	hostCmd.Env = append(os.Environ(),
		"PERSONA_AGY_MESH_ROLE=host",
		"PERSONA_AGY_MESH_NODE_SOCK="+nodeSock,
		"PERSONA_AGY_MESH_CMD_SOCK="+cmdSock,
	)
	if err := hostCmd.Start(); err != nil {
		t.Fatalf("start desktop host helper: %v", err)
	}
	t.Cleanup(func() {
		if hostCmd.Process != nil {
			_ = hostCmd.Process.Kill()
		}
		_ = hostCmd.Wait()
	})

	hostConn, err := cmdLn.Accept()
	if err != nil {
		t.Fatalf("accept host helper: %v", err)
	}
	t.Cleanup(func() { _ = hostConn.Close() })
	var hostHello struct {
		PID int `json:"pid"`
	}
	if err := json.NewDecoder(hostConn).Decode(&hostHello); err != nil || hostHello.PID <= 1 {
		t.Fatalf("decode host pid = %+v err=%v", hostHello, err)
	}

	// Connect fake local antigravity-desktop companion to runtime.sock vouching for hostHello.PID and desktopSID.
	rtConn, err := net.Dial("unix", rtSock)
	if err != nil {
		t.Fatalf("dial runtime.sock: %v", err)
	}
	t.Cleanup(func() { _ = rtConn.Close() })
	rtPeer := rpc.New("fake-agy-desktop", rtConn)
	rtPeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "session.resolve_call":
			return map[string]any{"session_id": desktopSID, "matches": 1}, nil
		case "session.verify":
			return map[string]any{"active": true, "session_id": desktopSID}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	rtCtx, rtCancel := context.WithCancel(ctx)
	t.Cleanup(rtCancel)
	go func() { _ = rtPeer.Serve(rtCtx, rtConn) }()

	var helloAck map[string]any
	if err := rtPeer.Call(ctx, "runtime.hello", map[string]any{
		"runtime":   "antigravity-desktop",
		"name":      "Antigravity Desktop",
		"instance":  "desktop-mesh-test",
		"host_pids": []int{hostHello.PID},
		"caps": map[string]bool{
			"verify_session": true,
			"resolve_call":   true,
		},
	}, &helloAck); err != nil {
		t.Fatalf("runtime.hello: %v", err)
	}
	if err := rtPeer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{
			"session_id": desktopSID,
			"title":      "Desktop Landing Page",
			"cwd":        "/workspace/desktop-site",
			"status":     "working",
		}},
	}); err != nil {
		t.Fatalf("runtime.sessions: %v", err)
	}

	// Have the fake Desktop host spawn its direct MCP child (runtimeIdx == 1).
	if _, err := hostConn.Write([]byte("{\"go\":true}\n")); err != nil {
		t.Fatalf("signal host to start mcp child: %v", err)
	}
	mcpConn, err := cmdLn.Accept()
	if err != nil {
		t.Fatalf("accept mcp child: %v", err)
	}
	t.Cleanup(func() { _ = mcpConn.Close() })
	mcpEnc := json.NewEncoder(mcpConn)
	mcpSc := bufio.NewScanner(mcpConn)
	mcpSc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	callFromDesktop := func(req nodeclient.Request) (string, string) {
		t.Helper()
		if err := mcpEnc.Encode(req); err != nil {
			t.Fatalf("send req to mcp child: %v", err)
		}
		if !mcpSc.Scan() {
			t.Fatalf("mcp child closed unexpectedly: %v", mcpSc.Err())
		}
		var out struct {
			Raw string `json:"raw"`
			Err string `json:"err"`
		}
		if err := json.Unmarshal(mcpSc.Bytes(), &out); err != nil {
			t.Fatalf("decode mcp child reply: %v", err)
		}
		return out.Raw, out.Err
	}

	// 1. Scoped Desktop discovery via member hub (without local artifacts.public_origin) returns [web_publish].
	var toolsResp struct {
		Tools   []proto.Tool `json:"tools"`
		Folding bool         `json:"folding"`
	}
	eventually(t, 10*time.Second, "desktop mcp.tools discovers web_publish through member hub", func() bool {
		raw, errStr := callFromDesktop(nodeclient.Request{
			Kind:     "mcp.tools",
			MCPScope: nodeclient.MCPScopeDesktop,
		})
		if errStr != "" {
			return false
		}
		if json.Unmarshal([]byte(raw), &toolsResp) != nil {
			return false
		}
		return len(toolsResp.Tools) == 1 && toolsResp.Tools[0].Name == assistantwire.ArtifactToolName && !toolsResp.Folding
	})

	toolText := func(res proto.ToolResult) string {
		var sb strings.Builder
		for _, c := range res.Content {
			sb.WriteString(c.Text)
		}
		return sb.String()
	}

	// 2. Disallowed tools remain refused at the node boundary.
	disallowedRaw, disallowedErr := callFromDesktop(nodeclient.Request{
		Kind:     "mcp.call",
		MCPScope: nodeclient.MCPScopeDesktop,
		Name:     "persona_settings",
		Args:     json.RawMessage(`{}`),
	})
	if disallowedErr != "" {
		t.Fatalf("disallowed mcp.call transport error: %s", disallowedErr)
	}
	var disallowedRes proto.ToolResult
	if err := json.Unmarshal([]byte(disallowedRaw), &disallowedRes); err != nil || !disallowedRes.IsError || !strings.Contains(toolText(disallowedRes), "web_publish") {
		t.Fatalf("disallowed tool reply = %s, want error mentioning web_publish", disallowedRaw)
	}

	// 3. Desktop conversation publishes via member hub -> center hub with zero manual binding.
	publishDone := make(chan struct {
		raw string
		err string
	}, 1)
	go func() {
		raw, errStr := callFromDesktop(nodeclient.Request{
			Kind:     "mcp.call",
			MCPScope: nodeclient.MCPScopeDesktop,
			Name:     assistantwire.ArtifactToolName,
			Args:     json.RawMessage(`{"action":"publish","title":"Desktop Mesh Page","html":"<!doctype html><html><body>Published From Member Desktop</body></html>"}`),
		})
		publishDone <- struct {
			raw string
			err string
		}{raw, errStr}
	}()

	var confirmCard proto.Interaction
	eventually(t, 15*time.Second, "desktop web_publish confirmation card visible via member hub", func() bool {
		select {
		case out := <-publishDone:
			t.Fatalf("desktop web_publish returned before confirmation card arrived: raw=%s err=%s", out.raw, out.err)
		default:
		}
		resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/interactions", ownerTok, "", nil, nil)
		if resp.StatusCode != http.StatusOK {
			return false
		}
		var body struct {
			Interactions []proto.Interaction `json:"interactions"`
		}
		if json.Unmarshal(raw, &body) != nil {
			return false
		}
		for _, ix := range body.Interactions {
			if ix.ToolName == assistantwire.ArtifactToolName && ix.Kind == proto.IxQuestion {
				confirmCard = ix
				return true
			}
		}
		return false
	})

	var cardPayload assistantwire.ArtifactConfirmCardPayload
	if err := json.Unmarshal(confirmCard.ToolInput, &cardPayload); err != nil {
		t.Fatalf("unmarshal card payload: %v", err)
	}
	if cardPayload.SourceKind != assistantwire.ArtifactSourceAgentSession ||
		cardPayload.SourceMachineID != "machine-entry" ||
		cardPayload.SourceMachineName != "Entry Workstation" ||
		cardPayload.SourceSessionID != desktopSID ||
		cardPayload.SourceSessionTitle != "Desktop Landing Page" ||
		!strings.HasPrefix(cardPayload.PreviewURL, "https://pages.example.com/p/") {
		t.Fatalf("desktop confirmation card lost provenance or publishing origin: %+v", cardPayload)
	}

	// Single-owner auto-bind happened automatically on center.
	binding, err := store.ManagerOwnerBindingByID(ctx, issuer, assistantwire.AssistantID)
	if err != nil || binding == nil || binding.Subject != sub.Subject || binding.BoundBy != db.ManagerBindingActorAuto {
		t.Fatalf("expected automatic single-owner binding on center, got (%+v, %v)", binding, err)
	}

	// Owner approves the confirmation card through the member hub.
	q := confirmCard.Questions[0]
	resolveBody, _ := json.Marshal(proto.Resolution{Answers: map[string]string{q.Question: q.Options[0].Label}})
	resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/interactions/"+confirmCard.ID+"/resolve", ownerTok, "application/json", resolveBody, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resolve desktop confirmation card via member = %d %s", resp.StatusCode, raw)
	}

	select {
	case out := <-publishDone:
		if out.err != "" {
			t.Fatalf("desktop web_publish transport error: %s", out.err)
		}
		var toolRes proto.ToolResult
		if err := json.Unmarshal([]byte(out.raw), &toolRes); err != nil || toolRes.IsError {
			t.Fatalf("desktop web_publish tool result = %s", out.raw)
		}
		var pubOut assistantwire.WebPublishResult
		if err := json.Unmarshal([]byte(toolText(toolRes)), &pubOut); err != nil {
			t.Fatalf("unmarshal publish outcome %q: %v", toolText(toolRes), err)
		}
		if pubOut.Status != assistantwire.WebPublishOutcomePublished || !strings.HasPrefix(pubOut.URL, "https://pages.example.com/s/") {
			t.Fatalf("unexpected desktop publish outcome: %+v", pubOut)
		}
		sitePath := strings.TrimPrefix(pubOut.URL, "https://pages.example.com")
		sResp, sRaw := doArtifactNodeReq(t, center, "pages.example.com", http.MethodGet, sitePath, "", "", nil, nil)
		if sResp.StatusCode != http.StatusOK || !strings.Contains(string(sRaw), "Published From Member Desktop") {
			t.Fatalf("center served desktop page = %d %q", sResp.StatusCode, sRaw)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for desktop web_publish settlement across mesh")
	}

	// 4. Once the Desktop companion disconnects, calls fail again immediately.
	_ = rtConn.Close()
	eventually(t, 10*time.Second, "desktop web_publish refused after companion disconnect", func() bool {
		raw, errStr := callFromDesktop(nodeclient.Request{
			Kind:     "mcp.call",
			MCPScope: nodeclient.MCPScopeDesktop,
			Name:     assistantwire.ArtifactToolName,
			Args:     json.RawMessage(`{"action":"list"}`),
		})
		if errStr != "" {
			return false
		}
		var res proto.ToolResult
		if json.Unmarshal([]byte(raw), &res) != nil || !res.IsError {
			return false
		}
		txt := toolText(res)
		return strings.Contains(txt, "not connected") || strings.Contains(txt, "requires a verified local Persona session")
	})
}

// TestArtifactsTwoHubPageStorage is page storage and owner sign-in through an entry hub (#26565): the entry hub
// passes the publishing origin's platform routes and the owner API to the center, the owner's web app on the entry
// hub is where sign-in goes, a visitor's 401 is no device-token guess, and an unreachable center reads as "try again"
// (503) for storage, never as a missing page, in words that name no hub.
func TestArtifactsTwoHubPageStorage(t *testing.T) {
	store := setupTestDB(t)
	center, member, _ := startArtifactMeshPair(t, store, &ArtifactsConfig{PublicOrigin: "https://pages.example.com"})
	tok := artifactTestDevice(t, store, db.DeviceToken{Name: "web", Kind: "web", Role: roleFull})

	// Publish through the entry hub.
	draftBody, _ := json.Marshal(map[string]any{"title": "Tracker", "files": []map[string]string{{"path": "index.html", "content_text": "<html><head></head><body>t</body></html>"}}})
	resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts", tok, "application/json", draftBody, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("draft = %d %s", resp.StatusCode, raw)
	}
	var draft artifactDraftDetailResponse
	_ = json.Unmarshal(raw, &draft)
	pubBody, _ := json.Marshal(map[string]any{"expected_revision": draft.Draft.Revision, "content_sha256": draft.Draft.ContentSHA256, "confirmed": true, "expires_in_days": 7})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+draft.Draft.DraftID+"/publish", tok, "application/json", pubBody, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("publish = %d %s", resp.StatusCode, raw)
	}
	var art artifactSingleResponse
	_ = json.Unmarshal(raw, &art)
	sitePath := strings.TrimPrefix(art.Artifact.URL, "https://pages.example.com")

	// Sign in through the entry hub: the owner API mints, the publishing origin claims.
	mintBody, _ := json.Marshal(map[string]any{"artifact_id": art.Artifact.ArtifactID})
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifacts/owner-session", tok, "application/json", mintBody, nil)
	var minted artifactOwnerSessionResponse
	if err := json.Unmarshal(raw, &minted); err != nil || resp.StatusCode != http.StatusOK || !strings.HasPrefix(minted.ClaimURL, "https://pages.example.com"+sitePath+"__persona/claim?c=") {
		t.Fatalf("owner-session via entry = %d %s", resp.StatusCode, raw)
	}
	resp, _ = doArtifactNodeReq(t, member, "pages.example.com", http.MethodGet, strings.TrimPrefix(minted.ClaimURL, "https://pages.example.com"), "", "", nil, map[string]string{"Sec-Fetch-Dest": "document"})
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == artifactrules.OwnerCookie {
			cookie = &http.Cookie{Name: c.Name, Value: c.Value}
		}
	}
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != sitePath || cookie == nil {
		t.Fatalf("claim via entry = %d %q cookie=%v", resp.StatusCode, resp.Header.Get("Location"), cookie)
	}
	stateHdr := map[string]string{"X-Persona-State": "1", "Origin": "https://pages.example.com", "Cookie": cookie.Name + "=" + cookie.Value}
	resp, raw = doArtifactNodeReq(t, member, "pages.example.com", http.MethodGet, sitePath+"__state/_session", "", "", nil, stateHdr)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"mode":"owner"`) {
		t.Fatalf("_session via entry = %d %s", resp.StatusCode, raw)
	}

	// Write through the entry hub, read it back from the center and from the owner API on either hub.
	resp, raw = doArtifactNodeReq(t, member, "pages.example.com", http.MethodPut, sitePath+"__state/mine/item?key=todos", "", "application/json", []byte(`{"value":["milk"]}`), stateHdr)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("ETag") != `"1"` {
		t.Fatalf("write via entry = %d %s", resp.StatusCode, raw)
	}
	resp, raw = doArtifactNodeReq(t, center, "pages.example.com", http.MethodGet, sitePath+"__state/mine/item?key=todos", "", "", nil, stateHdr)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"value":["milk"]`) {
		t.Fatalf("read on the center = %d %s", resp.StatusCode, raw)
	}
	for _, n := range []*artifactMeshNode{member, center} {
		resp, raw = doArtifactNodeReq(t, n, "app.example.com", http.MethodGet, "/api/v1/artifacts/"+art.Artifact.ArtifactID+"/state", tok, "", nil, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"updated_by":"owner_page"`) {
			t.Fatalf("panel = %d %s", resp.StatusCode, raw)
		}
	}
	// A cross-site write through the entry hub is refused on the center by its Origin, though the entry hub rewrote Host.
	resp, raw = doArtifactNodeReq(t, member, "pages.example.com", http.MethodPut, sitePath+"__state/mine/item?key=todos", "", "application/json", []byte(`{"value":[]}`),
		map[string]string{"X-Persona-State": "1", "Origin": "https://evil.example.com", "Cookie": cookie.Name + "=" + cookie.Value})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site write via entry = %d %s", resp.StatusCode, raw)
	}

	// Sign-in from a page goes to the web app of the hub the browser came through.
	resp, _ = doArtifactNodeReq(t, member, "pages.example.com", http.MethodGet, sitePath+"__persona/login", "", "", nil, nil)
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "https://entry.example.com/artifacts/sign-in?return_to=") {
		t.Fatalf("login via entry = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, _ = doArtifactNodeReq(t, center, "pages.example.com", http.MethodGet, sitePath+"__persona/login", "", "", nil, map[string]string{hdrArtifactAppOrigin: "https://entry.example.com"})
	if !strings.HasPrefix(resp.Header.Get("Location"), "https://center.example.com/artifacts/sign-in?return_to=") {
		t.Fatalf("login on the center with a client-sent app origin = %q", resp.Header.Get("Location"))
	}

	// A visitor's 401 on a page route from the internet does not count toward the entry hub's token-guess limit.
	publicReq := func(target string, hdr map[string]string) int {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Host = req.URL.Host
		req.RemoteAddr = "203.0.113.9:4444"
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		member.srv.Config.Handler.ServeHTTP(w, req)
		return w.Code
	}
	probe := httptest.NewRequest(http.MethodGet, "https://pages.example.com/", nil)
	probe.RemoteAddr = "203.0.113.9:4444"
	key := authSourceKey(probe)
	for range 25 {
		if code := publicReq("https://pages.example.com"+sitePath+"__state/mine/item?key=todos", map[string]string{"X-Persona-State": "1"}); code != http.StatusUnauthorized && code != http.StatusTooManyRequests {
			t.Fatalf("visitor mine read via entry = %d", code)
		}
	}
	failures := func() int {
		member.h.devtok.failures.mu.Lock()
		defer member.h.devtok.failures.mu.Unlock()
		return member.h.devtok.failures.buckets[key].failures
	}
	if n := failures(); n != 0 {
		t.Fatalf("visitor 401s counted as %d token guesses", n)
	}
	if code := publicReq("https://entry.example.com/api/v1/artifacts", map[string]string{"Authorization": "Bearer jd_" + randomToken()}); code != http.StatusUnauthorized || failures() != 1 {
		t.Fatalf("a wrong token = %d, counted %d", code, failures())
	}

	// The center is unreachable: storage says "try again" (503), the page itself is missing (404), and no word names a hub.
	center.stop()
	eventually(t, 10*time.Second, "entry sees the center offline", func() bool {
		return !member.h.meshView().reachable(center.h.hubID())
	})
	resp, raw = doArtifactNodeReq(t, member, "pages.example.com", http.MethodGet, sitePath+"__state/_session", "", "", nil, stateHdr)
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(raw), `"code":"UNAVAILABLE"`) || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("storage with the center unreachable = %d %s", resp.StatusCode, raw)
	}
	assertNoHubTopologyLeak(t, "unreachable __state", string(raw))
	resp, raw = doArtifactNodeReq(t, member, "pages.example.com", http.MethodGet, sitePath, "", "", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("page with the center unreachable = %d", resp.StatusCode)
	}
	assertNoHubTopologyLeak(t, "unreachable page", string(raw))
	resp, raw = doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/artifacts/owner-session", tok, "application/json", mintBody, nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("owner-session with the center unreachable = %d %s", resp.StatusCode, raw)
	}
	assertNoHubTopologyLeak(t, "unreachable owner-session", string(raw))
}

func TestArtifactsTwoHubPageStateActionsAndPublicReadConfirmation(t *testing.T) {
	fx := newArtifactStateMeshFixture(t)
	store, center, member, issuer, sub, ownerTok, host, p := fx.store, fx.center, fx.member, fx.issuer, fx.sub, fx.ownerTok, fx.host, fx.port
	ctx := t.Context()
	publishPage := fx.publishPage

	agentArtID := publishPage(assistantwire.ArtifactSourceAgentSession, "ag-entry-1", "Habit Tracker")
	asstArtID := publishPage(assistantwire.ArtifactSourceAssistantTool, "asst-entry-1", "Owner Notes")

	agentCaller := assistantwire.WebPublishCaller{MachineID: "machine-entry", SessionID: "ag-entry-1"}
	asstCaller := assistantwire.WebPublishCaller{MachineID: "machine-entry", SessionID: "asst-entry-1"}

	// 1. Direct "mine" write/get/list/delete forwarded through member hub to center DB (updated_by='assistant', data_trust='untrusted_page_state').
	setMine, err := p.Execute(ctx, agentCaller, assistantwire.WebPublishRequest{
		Action:           assistantwire.WebPublishActionStateSet,
		TargetArtifactID: agentArtID,
		Scope:            assistantwire.ArtifactStateScopeMine,
		Key:              "streak",
		Value:            assistantwire.ArtifactStateValue(`{"days":7}`),
	})
	if err != nil || setMine.Status != assistantwire.WebPublishOutcomeStateWritten ||
		setMine.DataTrust != assistantwire.ArtifactStateDataTrust ||
		setMine.StateItem == nil || setMine.StateItem.UpdatedBy != db.ArtifactStateByAssistant {
		t.Fatalf("member agent mine state_set = (%+v, %v)", setMine, err)
	}
	dbItem, ok, err := store.GetArtifactState(ctx, issuer, sub.Subject, string(agentArtID), db.ArtifactStateMine, "streak")
	if err != nil || !ok || dbItem.UpdatedBy != db.ArtifactStateByAssistant || string(dbItem.Value) != `{"days":7}` {
		t.Fatalf("center DB item = (%+v, %v, %v)", dbItem, ok, err)
	}

	// Interactive assistant on member hub can read and write the Agent's page too.
	listMine, err := p.Execute(ctx, asstCaller, assistantwire.WebPublishRequest{
		Action:           assistantwire.WebPublishActionStateList,
		TargetArtifactID: agentArtID,
		Scope:            assistantwire.ArtifactStateScopeMine,
		IncludeValues:    true,
	})
	if err != nil || listMine.Status != assistantwire.WebPublishOutcomeStateListed ||
		listMine.DataTrust != assistantwire.ArtifactStateDataTrust || len(listMine.StateItems) != 1 {
		t.Fatalf("member assistant state_list = (%+v, %v)", listMine, err)
	}
	getMine, err := p.Execute(ctx, asstCaller, assistantwire.WebPublishRequest{
		Action:           assistantwire.WebPublishActionStateGet,
		TargetArtifactID: agentArtID,
		Scope:            assistantwire.ArtifactStateScopeMine,
		Key:              "streak",
	})
	if err != nil || getMine.Status != assistantwire.WebPublishOutcomeStateRead ||
		getMine.DataTrust != assistantwire.ArtifactStateDataTrust || getMine.StateItem == nil {
		t.Fatalf("member assistant state_get = (%+v, %v)", getMine, err)
	}

	// 2. Agent session scoping & cross-hub manager isolation:
	// 2a. Member Agent CANNOT access the assistant's page.
	if _, err := p.Execute(ctx, agentCaller, assistantwire.WebPublishRequest{
		Action:           assistantwire.WebPublishActionStateGet,
		TargetArtifactID: asstArtID,
		Scope:            assistantwire.ArtifactStateScopeMine,
		Key:              "any",
	}); err == nil {
		t.Fatal("member agent must not access assistant's page state")
	} else {
		assertNoHubTopologyLeak(t, "member agent origin_mismatch", err.Error())
	}
	// 2b. Center's local manager claiming ("machine-entry", "ag-entry-1") CANNOT access member Agent's page!
	localCenterMgr := &busConn{ident: db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager}}
	_, hijackErr := center.h.busArtifactsStateGet(ctx, localCenterMgr, assistantwire.ArtifactStateGetParams{
		ArtifactStateCaller: assistantwire.ArtifactStateCaller{
			SourceKind:     assistantwire.ArtifactSourceAgentSession,
			MachineID:      "machine-entry",
			ConversationID: "ag-entry-1",
			Interactive:    true,
		},
		ArtifactID: agentArtID,
		Scope:      assistantwire.ArtifactStateScopeMine,
		Key:        "streak",
	})
	var re *rpc.Error
	if !errors.As(hijackErr, &re) || re.Code != "origin_mismatch" {
		t.Fatalf("center local hijack of member agent page = %v, want origin_mismatch", hijackErr)
	}
	assertNoHubTopologyLeak(t, "center local hijack", re.Message)

	// 3. public-read state_set across two hubs: relays OutwardWrite card to center, applies only after owner confirms via member hub!
	waitCardAndResolve := func(execDone <-chan struct {
		res assistantwire.WebPublishResult
		err error
	}, optionIdx int) proto.Interaction {
		t.Helper()
		var card proto.Interaction
		eventually(t, 15*time.Second, "relayed public-read state confirmation card visible via member hub", func() bool {
			select {
			case out := <-execDone:
				t.Fatalf("Execute returned before confirmation card arrived: res=%+v err=%v", out.res, out.err)
			default:
			}
			resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/interactions", ownerTok, "", nil, nil)
			if resp.StatusCode != http.StatusOK {
				return false
			}
			var body struct {
				Interactions []proto.Interaction `json:"interactions"`
			}
			if json.Unmarshal(raw, &body) != nil {
				return false
			}
			for _, ix := range body.Interactions {
				if ix.ToolName == assistantwire.ArtifactToolName && ix.Kind == proto.IxQuestion && strings.HasPrefix(ix.ID, "artstate_") {
					card = ix
					return true
				}
			}
			return false
		})
		if !card.OutwardWrite || !cardpolicy.DelegateBlockedInteraction(card) {
			t.Fatalf("relayed state confirmation card must be OutwardWrite and delegate-blocked: %+v", card)
		}
		q := card.Questions[0]
		resolveBody, _ := json.Marshal(proto.Resolution{Answers: map[string]string{q.Question: q.Options[optionIdx].Label}})
		resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodPost, "/api/v1/interactions/"+card.ID+"/resolve", ownerTok, "application/json", resolveBody, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("resolve relayed state card via member = %d %s", resp.StatusCode, raw)
		}
		return card
	}

	pubSetDone := make(chan struct {
		res assistantwire.WebPublishResult
		err error
	}, 1)
	go func() {
		res, err := p.Execute(ctx, asstCaller, assistantwire.WebPublishRequest{
			Action:           assistantwire.WebPublishActionStateSet,
			TargetArtifactID: asstArtID,
			Scope:            assistantwire.ArtifactStateScopePublicRead,
			Key:              "schedule",
			Value:            assistantwire.ArtifactStateValue(`{"day":"Friday"}`),
		})
		pubSetDone <- struct {
			res assistantwire.WebPublishResult
			err error
		}{res, err}
	}()

	// Before owner resolves, center DB must NOT have the public-read key!
	eventually(t, 15*time.Second, "relayed state card present while DB untouched", func() bool {
		resp, raw := doArtifactNodeReq(t, member, "entry.example.com", http.MethodGet, "/api/v1/interactions", ownerTok, "", nil, nil)
		return resp.StatusCode == http.StatusOK && strings.Contains(string(raw), "artstate_")
	})
	if _, exists, _ := store.GetArtifactState(ctx, issuer, sub.Subject, string(asstArtID), db.ArtifactStatePublicRead, "schedule"); exists {
		t.Fatal("public-read key must not exist in center DB before owner confirms")
	}

	waitCardAndResolve(pubSetDone, 0) // Confirm
	select {
	case out := <-pubSetDone:
		if out.err != nil || out.res.Status != assistantwire.WebPublishOutcomeStateWritten ||
			out.res.DataTrust != assistantwire.ArtifactStateDataTrust ||
			out.res.StateItem == nil || out.res.StateItem.UpdatedBy != db.ArtifactStateByAssistant {
			t.Fatalf("member public-read state_set outcome = (%+v, %v)", out.res, out.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for public-read state_set settlement across mesh")
	}
	pubItem, ok, err := store.GetArtifactState(ctx, issuer, sub.Subject, string(asstArtID), db.ArtifactStatePublicRead, "schedule")
	if err != nil || !ok || pubItem.UpdatedBy != db.ArtifactStateByAssistant || string(pubItem.Value) != `{"day":"Friday"}` {
		t.Fatalf("center DB public-read item after confirm = (%+v, %v, %v)", pubItem, ok, err)
	}

	// 4. public-read state_delete across two hubs: decline keeps data, confirm removes data.
	pubDelDeclineDone := make(chan struct {
		res assistantwire.WebPublishResult
		err error
	}, 1)
	go func() {
		res, err := p.Execute(ctx, asstCaller, assistantwire.WebPublishRequest{
			Action:           assistantwire.WebPublishActionStateDelete,
			TargetArtifactID: asstArtID,
			Scope:            assistantwire.ArtifactStateScopePublicRead,
			Key:              "schedule",
		})
		pubDelDeclineDone <- struct {
			res assistantwire.WebPublishResult
			err error
		}{res, err}
	}()
	waitCardAndResolve(pubDelDeclineDone, 1) // Decline
	select {
	case out := <-pubDelDeclineDone:
		if out.err != nil || out.res.Status != assistantwire.WebPublishOutcomeDeclined {
			t.Fatalf("member public-read state_delete decline = (%+v, %v)", out.res, out.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for public-read state_delete decline across mesh")
	}
	if _, ok, _ := store.GetArtifactState(ctx, issuer, sub.Subject, string(asstArtID), db.ArtifactStatePublicRead, "schedule"); !ok {
		t.Fatal("declined public-read delete must keep key in center DB")
	}

	pubDelConfirmDone := make(chan struct {
		res assistantwire.WebPublishResult
		err error
	}, 1)
	go func() {
		res, err := p.Execute(ctx, asstCaller, assistantwire.WebPublishRequest{
			Action:           assistantwire.WebPublishActionStateDelete,
			TargetArtifactID: asstArtID,
			Scope:            assistantwire.ArtifactStateScopePublicRead,
			Key:              "schedule",
		})
		pubDelConfirmDone <- struct {
			res assistantwire.WebPublishResult
			err error
		}{res, err}
	}()
	waitCardAndResolve(pubDelConfirmDone, 0) // Confirm
	select {
	case out := <-pubDelConfirmDone:
		if out.err != nil || out.res.Status != assistantwire.WebPublishOutcomeStateDeleted {
			t.Fatalf("member public-read state_delete confirm = (%+v, %v)", out.res, out.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for public-read state_delete confirm across mesh")
	}
	if _, ok, _ := store.GetArtifactState(ctx, issuer, sub.Subject, string(asstArtID), db.ArtifactStatePublicRead, "schedule"); ok {
		t.Fatal("confirmed public-read delete must remove key from center DB")
	}

	// 5. Direct mine delete through member hub.
	delMine, err := p.Execute(ctx, agentCaller, assistantwire.WebPublishRequest{
		Action:           assistantwire.WebPublishActionStateDelete,
		TargetArtifactID: agentArtID,
		Scope:            assistantwire.ArtifactStateScopeMine,
		Key:              "streak",
	})
	if err != nil || delMine.Status != assistantwire.WebPublishOutcomeStateDeleted {
		t.Fatalf("member agent mine delete = (%+v, %v)", delMine, err)
	}

	// 6. When center goes offline, state RPCs via member hub return topology-free "unavailable".
	center.stop()
	eventually(t, 10*time.Second, "member sees center offline for state bus RPC", func() bool {
		return !member.h.meshView().reachable(center.h.hubID())
	})
	_, offlineErr := host.hubClient.ArtifactsStateList(ctx, assistantwire.ArtifactStateListParams{
		ArtifactStateCaller: assistantwire.ArtifactStateCaller{
			SourceKind:  assistantwire.ArtifactSourceAssistantTool,
			Interactive: true,
		},
		ArtifactID: asstArtID,
		Scope:      assistantwire.ArtifactStateScopeMine,
	})
	if !errors.As(offlineErr, &re) || re.Code != "unavailable" {
		t.Fatalf("bus artifacts.state.list while center offline = %v, want unavailable", offlineErr)
	}
	assertNoHubTopologyLeak(t, "unreachable bus artifacts.state.list", re.Message)
}
