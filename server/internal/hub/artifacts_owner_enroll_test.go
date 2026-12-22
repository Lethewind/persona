//go:build !hub_shard || hub_artifacts

package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
)

// A browser signed in with a pairing code opens Published pages on a single-owner hub and is enrolled as the owner's
// device on that first request, with the first share's checks and audit (#27892). Hubs with no owner or two or more
// owners, and credentials that are not an interactive owner device, keep their behaviour.
func TestArtifactsOwnerEndpointsEnrollTheOwnersBrowserOnASingleOwnerHub(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.Token = "fixture-master-token"
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()
	issuer := h.hubID()

	device := func(tok db.DeviceToken) (raw, id string) {
		t.Helper()
		raw = "jd_" + randomToken()
		tok.ID = "dev_" + randomHex(6)
		if tok.Name == "" {
			tok.Name = "test-" + tok.Kind
		}
		if err := store.CreateDeviceToken(ctx, tok, hashToken(raw)); err != nil {
			t.Fatalf("CreateDeviceToken: %v", err)
		}
		return raw, tok.ID
	}
	get := func(path, tok, lang string) (int, string, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "https://app.example.com"+path, nil)
		req.Host = "app.example.com"
		req.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		if lang != "" {
			req.Header.Set("Accept-Language", lang)
		}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		var body struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body.Code, body.Error
	}
	subjectOf := func(id string) string {
		t.Helper()
		b, err := store.OwnerBinding(ctx, issuer, id)
		if err != nil {
			t.Fatalf("OwnerBinding(%s): %v", id, err)
		}
		if b.Subject == nil {
			return ""
		}
		return *b.Subject
	}

	// No owner yet: the browser is the hub's single user, and opening Published pages creates no owner.
	firstTok, firstID := device(db.DeviceToken{Kind: "web", Role: roleFull})
	if code, errCode, _ := get("/api/v1/artifacts/config", firstTok, ""); code != http.StatusOK {
		t.Fatalf("zero-owner config = %d %s, want 200", code, errCode)
	}
	if subjects, err := store.OwnerSubjects(ctx, issuer); err != nil || len(subjects) != 0 || subjectOf(firstID) != "" {
		t.Fatalf("zero-owner hub after Published pages: subjects %+v (%v), binding %q; want none", subjects, err, subjectOf(firstID))
	}

	// One owner with an enrolled phone; a browser paired later opens Published pages and becomes the owner's device.
	owner, err := store.CreateOwnerSubject(ctx, issuer, "Owner", "admin-1", "seed")
	if err != nil {
		t.Fatal(err)
	}
	_, phoneID := device(db.DeviceToken{Kind: "phone", Role: roleFull})
	if _, err := store.EnrollOwner(ctx, issuer, phoneID, owner.Subject, "admin-1", "enroll", 0); err != nil {
		t.Fatal(err)
	}
	browserTok, browserID := device(db.DeviceToken{Name: "Pair-code browser", Kind: "web", Role: roleFull})
	if code, errCode, msg := get("/api/v1/artifacts/config", browserTok, ""); code != http.StatusOK {
		t.Fatalf("single-owner config from a new browser = %d %s %q, want 200", code, errCode, msg)
	}
	if got := subjectOf(browserID); got != owner.Subject {
		t.Fatalf("browser binding = %q, want the sole owner %q", got, owner.Subject)
	}
	for _, path := range []string{"/api/v1/artifacts", "/api/v1/artifact-drafts"} {
		if code, errCode, _ := get(path, browserTok, ""); code != http.StatusOK {
			t.Fatalf("GET %s after enrollment = %d %s, want 200", path, code, errCode)
		}
	}
	audits, err := store.OwnerEnrollmentAudits(ctx, issuer)
	if err != nil {
		t.Fatal(err)
	}
	var enrolled int
	for _, a := range audits {
		if a.Action == db.OwnerEnrollmentActionAutoEnrolled && a.CredentialID == browserID {
			enrolled++
			if a.Administrator != db.OwnerEnrollmentActorAuto || !strings.Contains(a.Reason, "Pair-code browser") {
				t.Fatalf("auto_enrolled audit = %+v", a)
			}
		}
	}
	if enrolled != 1 {
		t.Fatalf("auto_enrolled audits for the browser = %d, want 1", enrolled)
	}

	// Credentials that are not an interactive owner device are refused as before (each with the answer it had before
	// this change: the artifact check's own, or an earlier route or token check's), and none is bound or audited.
	expired := time.Now().UTC().Add(-time.Minute)
	readOnlyUntil := time.Now().UTC().Add(time.Hour)
	refused := map[string]struct {
		tok    db.DeviceToken
		status int
		code   string
	}{
		"full watch":          {db.DeviceToken{Kind: "watch", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full assistant":      {db.DeviceToken{Kind: "assistant", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full manager":        {db.DeviceToken{Kind: "manager", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full node":           {db.DeviceToken{Kind: "node", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full extension":      {db.DeviceToken{Kind: "extension", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full view link":      {db.DeviceToken{Kind: "view_link", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full Link, any case": {db.DeviceToken{Kind: "LINK", Role: roleFull}, http.StatusForbidden, "human_owner_required"},
		"full Link machine":   {db.DeviceToken{Kind: "link", Role: roleFull, MachineID: "box-1"}, http.StatusForbidden, "human_owner_required"},
		"machine-bound web":   {db.DeviceToken{Kind: "web", Role: roleFull, MachineID: "box-1"}, http.StatusForbidden, "human_owner_required"},
		"Link":                {db.DeviceToken{Kind: "link", Role: roleLink, MachineID: "box-1"}, http.StatusForbidden, "forbidden"},
		"peer hub":            {db.DeviceToken{Kind: rolePeer, Role: rolePeer, MachineID: "hub-x"}, http.StatusForbidden, "forbidden"},
		"answer-only":         {db.DeviceToken{Kind: "web", Role: roleAnswer}, http.StatusForbidden, "forbidden"},
		"scoped":              {db.DeviceToken{Kind: "web", Role: roleScoped}, http.StatusForbidden, "permission_denied"},
		"read-only":           {db.DeviceToken{Kind: "readonly", Role: roleReadOnly, ExpiresAt: &readOnlyUntil}, http.StatusForbidden, "readonly_sessions_disabled"},
		"expired":             {db.DeviceToken{Kind: "web", Role: roleFull, ExpiresAt: &expired}, http.StatusUnauthorized, "invalid_token"},
	}
	var refusedIDs []string
	for name, c := range refused {
		raw, id := device(c.tok)
		refusedIDs = append(refusedIDs, id)
		if code, errCode, _ := get("/api/v1/artifacts/config", raw, ""); code != c.status || errCode != c.code {
			t.Errorf("%s: config = %d %s, want %d %s", name, code, errCode, c.status, c.code)
		}
		if got := subjectOf(id); got != "" {
			t.Errorf("%s: bound to %q, want unbound", name, got)
		}
	}
	pairCode := "jp_" + randomToken()
	if err := store.CreatePairToken(ctx, hashToken(pairCode), time.Now().Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	if code, errCode, _ := get("/api/v1/artifacts/config", pairCode, ""); code != http.StatusForbidden || errCode != "human_owner_required" {
		t.Errorf("unredeemed pairing code config = %d %s, want 403 human_owner_required", code, errCode)
	}
	if code, errCode, _ := get("/api/v1/artifacts/config", h.cfg.Token, ""); code != http.StatusForbidden || errCode != "master_token_local_only" {
		t.Errorf("master token config = %d %s, want 403 master_token_local_only", code, errCode)
	}
	audits, err = store.OwnerEnrollmentAudits(ctx, issuer)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range audits {
		if slices.Contains(refusedIDs, a.CredentialID) {
			t.Errorf("refused credential %s has an enrollment audit: %+v", a.CredentialID, a)
		}
	}

	// Two owners: a new browser is not enrolled and is told, in plain words and its language, who can allow it.
	if _, err := store.CreateOwnerSubject(ctx, issuer, "Second person", "admin-1", "a second member"); err != nil {
		t.Fatal(err)
	}
	memberTok, memberID := device(db.DeviceToken{Kind: "web", Role: roleFull})
	code, errCode, msg := get("/api/v1/artifacts/config", memberTok, "en")
	if code != http.StatusForbidden || errCode != "owner_enrollment_required" || !strings.Contains(msg, "Server admin › Devices") || strings.Contains(msg, "interactive") {
		t.Fatalf("multi-owner config from a new browser = %d %s %q, want 403 owner_enrollment_required naming Server admin › Devices", code, errCode, msg)
	}
	if _, errCode, msg := get("/api/v1/artifacts", memberTok, "zh-Hans"); errCode != "owner_enrollment_required" || !strings.Contains(msg, "服务器管理 › 设备") { // i18n-ignore
		t.Fatalf("multi-owner list in zh-Hans = %s %q", errCode, msg)
	}
	if got := subjectOf(memberID); got != "" {
		t.Fatalf("multi-owner browser bound to %q, want unbound", got)
	}
	if code, errCode, _ := get("/api/v1/artifacts/config", browserTok, ""); code != http.StatusOK {
		t.Fatalf("enrolled browser on the now multi-owner hub = %d %s, want 200", code, errCode)
	}
}

// Several first requests from one new device at once (the web app's availability check next to Published pages, two
// tabs) all succeed on a single-owner hub: the requests that lose the enrollment race are admitted with the binding
// the winner made, and the device is bound and audited once (#27892).
func TestArtifactsConcurrentFirstRequestsFromOneDeviceAllSucceed(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.Token = "fixture-master-token"
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()
	issuer := h.hubID()
	owner, err := store.CreateOwnerSubject(ctx, issuer, "Owner", "admin-1", "seed")
	if err != nil {
		t.Fatal(err)
	}
	raw := "jd_" + randomToken()
	id := "dev_" + randomHex(6)
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: id, Name: "Pair-code browser", Kind: "web", Role: roleFull}, hashToken(raw)); err != nil {
		t.Fatal(err)
	}

	const n = 10
	results := make([]string, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	waiting := 0
	// Hold the device's row while the requests start, so that their enrollments queue behind it and then run one after
	// another, as on a busy hub, instead of the first finishing before the others have been refused once.
	err = store.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM device_tokens WHERE id=$1 FOR UPDATE`, id); err != nil {
			return err
		}
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				req := httptest.NewRequest(http.MethodGet, "https://app.example.com/api/v1/artifacts/config", nil)
				req.Host = "app.example.com"
				req.Header = http.Header{"Authorization": {"Bearer " + raw}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
				w := httptest.NewRecorder()
				srv.Config.Handler.ServeHTTP(w, req)
				var body struct {
					Code string `json:"code"`
				}
				_ = json.Unmarshal(w.Body.Bytes(), &body)
				results[i] = fmt.Sprintf("%d %s", w.Code, body.Code)
			}()
		}
		close(start)
		// Release once at least two requests wait for the row (in the token lookup, admission or enrollment; the hub's
		// last_seen writer may wait too and does not count): released together, they race to enroll the device. The
		// wait stays well inside enrollment's 5 s lock timeout.
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		deadline := time.Now().Add(3 * time.Second)
		for waiting < 2 && time.Now().Before(deadline) {
			<-tick.C
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'
				AND query NOT LIKE 'UPDATE device_tokens SET last_seen%'`).Scan(&waiting); err != nil {
				return err
			}
		}
		return nil
	})
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range results {
		if r != "200 " {
			t.Errorf("request %d = %q, want 200", i, r)
		}
	}
	if waiting < 2 {
		t.Fatalf("%d requests waited for the device's row; the race needs at least 2", waiting)
	}
	b, err := store.OwnerBinding(ctx, issuer, id)
	if err != nil || b.Subject == nil || *b.Subject != owner.Subject {
		t.Fatalf("binding = (%+v, %v), want the sole owner %q", b, err, owner.Subject)
	}
	audits, err := store.OwnerEnrollmentAudits(ctx, issuer)
	if err != nil {
		t.Fatal(err)
	}
	enrolled := 0
	for _, a := range audits {
		if a.Action == db.OwnerEnrollmentActionAutoEnrolled && a.CredentialID == id {
			enrolled++
		}
	}
	if enrolled != 1 {
		t.Fatalf("auto_enrolled audits = %d, want 1", enrolled)
	}
}
