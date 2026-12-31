package invokehttp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/invokehttp"
)

type memStore struct {
	rows map[string]extension.Record
}

func (s *memStore) Extensions(context.Context) ([]extension.Record, error) {
	out := make([]extension.Record, 0, len(s.rows))
	for _, r := range s.rows {
		out = append(out, r)
	}
	return out, nil
}
func (s *memStore) PutExtension(_ context.Context, r extension.Record) error {
	s.rows[r.ID] = r
	return nil
}
func (s *memStore) DeleteExtension(_ context.Context, id string) error {
	delete(s.rows, id)
	return nil
}
func (s *memStore) ExtensionSecrets(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (s *memStore) PutExtensionSecret(context.Context, string, string, string) error { return nil }
func (s *memStore) DeleteExtensionSecret(context.Context, string, string) error      { return nil }
func (s *memStore) AddExtensionAudit(context.Context, string, string, string, json.RawMessage) error {
	return nil
}

func testRegistry(t *testing.T, ownerManifest string, senderManifests ...string) *extension.Registry {
	t.Helper()
	reg := extension.NewRegistry(t.TempDir(), &memStore{rows: map[string]extension.Record{}}, nil, 202612310000)
	raws := append([]string{ownerManifest}, senderManifests...)
	for _, raw := range raws {
		var m extension.Manifest
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		if err := reg.AddStandardBuiltin(&m, true, nil); err != nil {
			t.Fatalf("add %s: %v", m.ID, err)
		}
	}
	return reg
}

func registryFrom(t *testing.T, manifests ...string) *extension.Registry {
	t.Helper()
	reg := extension.NewRegistry(t.TempDir(), &memStore{rows: map[string]extension.Record{}}, nil, 202612310000)
	for _, raw := range manifests {
		var m extension.Manifest
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		if err := reg.AddStandardBuiltin(&m, true, nil); err != nil {
			t.Fatalf("add %s: %v", m.ID, err)
		}
	}
	return reg
}

func classify(ctx context.Context, reg *extension.Registry, role, ext, method, path string, query bool) (string, string) {
	t, ok := invokehttp.ParseTarget(path)
	if !ok {
		return invokehttp.None, ""
	}
	return string(invokehttp.Classify(ctx, reg, role, ext, method, path, t, query)), invokehttp.TargetID(t)
}

func guard(w http.ResponseWriter, r *http.Request, reg *extension.Registry, role, ext string, current bool) int {
	t, ok := invokehttp.ParseTarget(r.URL.EscapedPath())
	if !ok {
		t = invokehttp.Target{}
	}
	return invokehttp.Guard(w, r, reg, role, ext, t, false, current)
}

const ownerManifest = `{
  "manifest_version": 1, "id": "point-owner", "name": "Owner", "version": "1.0.0",
  "engines": {"extension_protocol": 1},
  "exports": {"extension_points": [{"id": "sender", "version": 2, "invoke_http": true}]}
}`

const senderManifest = `{
  "manifest_version": 1, "id": "sender", "name": "Sender", "version": "1.0.0",
  "engines": {"extension_protocol": 1},
  "contributes": {"point-owner.sender": [{"id": "default", "invoke_path": "/outbound/send"}]}
}`

func TestClassifyRegisteredEndpoint(t *testing.T) {
	reg := testRegistry(t, ownerManifest, senderManifest)
	ctx := context.Background()
	const base = "/api/v1/extensions/sender"

	cases := []struct {
		name       string
		role       string
		ext        string
		method     string
		path       string
		query      bool
		wantKind   string
		wantTarget string
	}{
		{"owner POST exact", "extension", "point-owner", "POST", base + "/outbound/send", false, invokehttp.Allow, "sender"},
		{"other extension with call scope is closed", "extension", "other", "POST", base + "/outbound/send", false, invokehttp.Closed, "sender"},
		{"full device closed", "full", "", "POST", base + "/outbound/send", false, invokehttp.Closed, "sender"},
		{"owner GET refused", "extension", "point-owner", "GET", base + "/outbound/send", false, invokehttp.Attempt, "sender"},
		{"owner query refused", "extension", "point-owner", "POST", base + "/outbound/send", true, invokehttp.Attempt, "sender"},
		{"owner escaped spelling not verbatim", "extension", "point-owner", "POST", base + "/%6futbound/send", false, invokehttp.Attempt, "sender"},
		{"owner dot segment spelling", "extension", "point-owner", "POST", base + "/outbound/../outbound/send", false, invokehttp.Attempt, "sender"},
		{"other spelling still closed", "extension", "other", "POST", base + "/OUTBOUND/send", false, invokehttp.Closed, "sender"},
		{"adjacent path is an endpoint subpath", "extension", "point-owner", "POST", base + "/outbound/send/extra", false, invokehttp.Attempt, "sender"},
		{"other caller adjacent path closed", "extension", "other", "POST", base + "/outbound/send/extra", false, invokehttp.Closed, "sender"},
		{"segment prefix is not a registered path (attempt)", "extension", "point-owner", "POST", base + "/outbound/send-backup", false, invokehttp.Attempt, "sender"},
		{"owner ordinary path without call scope is attempt", "extension", "point-owner", "GET", base + "/echo", false, invokehttp.Attempt, "sender"},
		{"health path without call scope is attempt", "extension", "point-owner", "POST", base + "/health", false, invokehttp.Attempt, "sender"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, target := classify(ctx, reg, tc.role, tc.ext, tc.method, tc.path, tc.query)
			if kind != tc.wantKind || target != tc.wantTarget {
				t.Fatalf("Classify = (%q,%q), want (%q,%q)", kind, target, tc.wantKind, tc.wantTarget)
			}
		})
	}
}

func TestClassifyClosedWhileInactive(t *testing.T) {
	reg := testRegistry(t, ownerManifest, senderManifest)
	// Switch the contribution off: the live snapshot drops it, but the installed manifest keeps the path closed.
	if err := reg.SetEnabled(context.Background(), "sender", false, "test"); err != nil {
		t.Fatal(err)
	}
	kind, _ := classify(context.Background(), reg, "extension", "point-owner", "POST",
		"/api/v1/extensions/sender/outbound/send", false)
	if kind != invokehttp.Attempt {
		t.Fatalf("owner while sender disabled = %q, want Attempt", kind)
	}
	kind, _ = classify(context.Background(), reg, "extension", "other", "POST",
		"/api/v1/extensions/sender/outbound/send", false)
	if kind != invokehttp.Closed {
		t.Fatalf("other caller while inactive = %q, want Closed", kind)
	}
}

// TestClassifyAuthorizationInvariants generates arbitrary requests and proves Allow is reachable only by the live
// owner with POST to the exact path; every other shape is Closed/Attempt/None, never Allow.
func TestClassifyAuthorizationInvariants(t *testing.T) {
	reg := testRegistry(t, ownerManifest, senderManifest)
	ctx := context.Background()
	rapid.Check(t, func(rt *rapid.T) {
		role := rapid.SampledFrom([]string{"extension", "full", "answer"}).Draw(rt, "role")
		caller := rapid.SampledFrom([]string{"point-owner", "sender", "other", ""}).Draw(rt, "caller")
		method := rapid.SampledFrom([]string{"GET", "POST", "PUT", "DELETE"}).Draw(rt, "method")
		segment := rapid.SampledFrom([]string{
			"/outbound/send", "/outbound/send/", "//outbound/send", "/OUTBOUND/send",
			"/%6futbound/send", "/outbound/../outbound/send", "/outbound/send/extra", "/echo",
		}).Draw(rt, "path")
		query := rapid.Bool().Draw(rt, "query")
		path := "/api/v1/extensions/sender" + segment
		kind, _ := classify(ctx, reg, role, caller, method, path, query)
		if kind == invokehttp.Allow {
			if role != "extension" || caller != "point-owner" || method != "POST" || query {
				t.Fatalf("Allow for %s/%s %s query=%v %s", role, caller, method, query, path)
			}
			if segment != "/outbound/send" {
				t.Fatalf("Allow on non-verbatim path %q", segment)
			}
		}
	})

	// Multiple matches (prefix + subpath, or the same path on two points) must resolve to the live exact
	// registration regardless of map iteration order.
	ownerTwoPoints := `{
      "manifest_version": 1, "id": "point-owner", "name": "Owner", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "exports": {"extension_points": [
        {"id": "sender", "version": 2, "invoke_http": true},
        {"id": "sender2", "version": 2, "invoke_http": true}
      ]}
    }`
	prefixSender := `{
      "manifest_version": 1, "id": "sender", "name": "Sender", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "contributes": {"point-owner.sender": [
        {"id": "root", "invoke_path": "/send"},
        {"id": "leaf", "invoke_path": "/send/x"}
      ]}
    }`
	multi := testRegistry(t, ownerTwoPoints, prefixSender)
	rapid.Check(t, func(rt *rapid.T) {
		p := rapid.SampledFrom([]string{"/send", "/send/x"}).Draw(rt, "path")
		kind, _ := classify(ctx, multi, "extension", "point-owner", "POST",
			"/api/v1/extensions/sender"+p, false)
		if kind != invokehttp.Allow {
			rt.Fatalf("path %s classified %q; exact live match must allow", p, kind)
		}
	})
}

func TestClassifyMultipleRegistrationsOrderIndependent(t *testing.T) {
	ctx := context.Background()
	ownerTwoPoints := `{
      "manifest_version": 1, "id": "point-owner", "name": "Owner", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "exports": {"extension_points": [
        {"id": "sender", "version": 2, "invoke_http": true},
        {"id": "sender2", "version": 2, "invoke_http": true}
      ]}
    }`
	// One contributor registers a prefix and its subpath on the same point.
	prefixSender := `{
      "manifest_version": 1, "id": "sender", "name": "Sender", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "contributes": {"point-owner.sender": [
        {"id": "root", "invoke_path": "/send"},
        {"id": "leaf", "invoke_path": "/send/x"}
      ]}
    }`
	reg := testRegistry(t, ownerTwoPoints, prefixSender)
	for _, p := range []string{"/send", "/send/x"} {
		kind, _ := classify(ctx, reg, "extension", "point-owner", "POST",
			"/api/v1/extensions/sender"+p, false)
		if kind != invokehttp.Allow {
			t.Fatalf("%s = %q, want Allow regardless of match order", p, kind)
		}
	}

	// Same path registered on two points; one item is switched off. The live exact registration still allows.
	twoPointSender := `{
      "manifest_version": 1, "id": "sender", "name": "Sender", "version": "1.0.0",
      "engines": {"extension_protocol": 1},
      "contributes": {
        "point-owner.sender": [{"id": "a", "invoke_path": "/send"}],
        "point-owner.sender2": [{"id": "b", "invoke_path": "/send"}]
      }
    }`
	reg2 := testRegistry(t, ownerTwoPoints, twoPointSender)
	if err := reg2.SetContribution(ctx, "sender", "point-owner.sender2", "b", false, "test"); err != nil {
		t.Fatal(err)
	}
	kind, _ := classify(ctx, reg2, "extension", "point-owner", "POST",
		"/api/v1/extensions/sender/send", false)
	if kind != invokehttp.Allow {
		t.Fatalf("one live registration among two points = %q, want Allow", kind)
	}
	if err := reg2.SetContribution(ctx, "sender", "point-owner.sender", "a", false, "test"); err != nil {
		t.Fatal(err)
	}
	kind, _ = classify(ctx, reg2, "extension", "point-owner", "POST",
		"/api/v1/extensions/sender/send", false)
	if kind != invokehttp.Attempt {
		t.Fatalf("all registrations off = %q, want Attempt", kind)
	}
}

func TestGuard(t *testing.T) {
	reg := testRegistry(t, ownerManifest, senderManifest)
	newReq := func() *http.Request {
		req := httptest.NewRequest("POST", "/api/v1/extensions/sender/outbound/send", nil)
		return req
	}
	// Live owner call: allowed; after a startup wait the run instance must still be current.
	w := httptest.NewRecorder()
	if got := guard(w, newReq(), reg, "extension", "point-owner", true); got != invokehttp.PassAllow {
		t.Fatalf("Guard = %d, want PassAllow", got)
	}
	w = httptest.NewRecorder()
	if got := guard(w, newReq(), reg, "extension", "point-owner", false); got != invokehttp.Refused {
		t.Fatalf("stale instance Guard = %d, want Refused", got)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["code"] != "extension_not_called" {
		t.Fatalf("stale instance body = %s", w.Body.String())
	}
	// Other callers are closed.
	w = httptest.NewRecorder()
	if got := guard(w, newReq(), reg, "full", "", true); got != invokehttp.Refused {
		t.Fatalf("full device Guard = %d, want Refused", got)
	}
	// Ordinary paths pass through unchanged.
	req := httptest.NewRequest("GET", "/api/v1/extensions/sender/echo", nil)
	w = httptest.NewRecorder()
	if got := guard(w, req, reg, "extension", "other", true); got != invokehttp.PassNone {
		t.Fatalf("ordinary path Guard = %d, want PassNone", got)
	}
}

func TestParseTarget(t *testing.T) {
	tg, ok := invokehttp.ParseTarget("/api/v1/extensions/sender/outbound/send")
	if !ok || invokehttp.TargetID(tg) != "sender" || invokehttp.TargetDecodedRest(tg) != "/outbound/send" || invokehttp.TargetRawRest(tg) != "/outbound/send" {
		t.Fatalf("got %+v ok=%v", tg, ok)
	}
	if _, ok := invokehttp.ParseTarget("/api/v1/extensions/-/install"); ok {
		t.Fatal("reserved id accepted")
	}
	// A percent-encoded route prefix is decoded like the mux does, so it cannot bypass the decision.
	tg, ok = invokehttp.ParseTarget("/api/v1/%65xtensions/sender/outbound/send")
	if !ok || invokehttp.TargetID(tg) != "sender" {
		t.Fatalf("encoded prefix not recognized: %+v ok=%v", tg, ok)
	}
}

func TestClosureDependsOnlyOnContributorManifest(t *testing.T) {
	ctx := context.Background()
	// Owner uninstalled: the contributor's own manifest still closes the path.
	senderOnly := registryFrom(t, `{"manifest_version":1,"id":"sender","name":"Sender","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "contributes":{"point-owner.sender":[{"id":"d","invoke_path":"/outbound/send"}]}}`)
	for _, role := range []string{"extension", "full"} {
		kind, _ := classify(ctx, senderOnly, role, "other", "POST",
			"/api/v1/extensions/sender/outbound/send", false)
		if kind != invokehttp.Closed {
			t.Fatalf("owner absent, %s caller = %q, want Closed", role, kind)
		}
	}

	// Owner present but no longer declares invoke_http: the path stays closed to others.
	ownerNoFlag := `{"manifest_version":1,"id":"point-owner","name":"Owner","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "exports":{"extension_points":[{"id":"sender","version":2}]}}`
	reg := testRegistry(t, ownerNoFlag, senderManifest)
	kind, _ := classify(ctx, reg, "extension", "other", "POST",
		"/api/v1/extensions/sender/outbound/send", false)
	if kind != invokehttp.Closed {
		t.Fatalf("invoke_http removed, other caller = %q, want Closed", kind)
	}
}

func TestEncodedRoutePrefixStillClosed(t *testing.T) {
	reg := testRegistry(t, ownerManifest, senderManifest)
	kind, _ := classify(context.Background(), reg, "extension", "other", "POST",
		"/api/v1/%65xtensions/sender/outbound/send", false)
	if kind != invokehttp.Closed {
		t.Fatalf("encoded prefix classified %q, want Closed", kind)
	}
}

func TestOwnerUnregisteredPathAndUninstalledTargetAreAttempt(t *testing.T) {
	ctx := context.Background()
	reg := testRegistry(t, ownerManifest, senderManifest)
	for _, path := range []string{
		"/api/v1/extensions/sender/other",
		"/api/v1/extensions/gone/anything",
	} {
		kind, _ := classify(ctx, reg, "extension", "point-owner", "POST", path, false)
		if kind != invokehttp.Attempt {
			t.Fatalf("%s = %q, want Attempt (not-called)", path, kind)
		}
	}
	// With the recorded call grant the same unregistered path falls back to ordinary authorization (None).
	scopedOwner := `{"manifest_version":1,"id":"point-owner","name":"Owner","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "permissions":{"hub":["extensions.call:sender"]},
      "exports":{"extension_points":[{"id":"sender","version":2,"invoke_http":true}]}}`
	scopedReg := testRegistry(t, scopedOwner, senderManifest)
	tg, _ := invokehttp.ParseTarget("/api/v1/extensions/sender/other")
	kind := invokehttp.Classify(ctx, scopedReg, "extension", "point-owner", "POST",
		"/api/v1/extensions/sender/other", tg, false)
	if kind != invokehttp.None {
		t.Fatalf("scoped ordinary path = %q, want None", kind)
	}
}

func TestRegisteredPathClosedToNonOwnerProperty(t *testing.T) {
	reg := testRegistry(t, ownerManifest, senderManifest)
	rapid.Check(t, func(rt *rapid.T) {
		role := rapid.SampledFrom([]string{"extension", "full"}).Draw(rt, "role")
		caller := rapid.SampledFrom([]string{"other", "other-two", ""}).Draw(rt, "caller")
		kind, _ := classify(context.Background(), reg, role, caller, "POST",
			"/api/v1/extensions/sender/outbound/send", false)
		if kind != invokehttp.Closed {
			rt.Fatalf("non-owner %s/%s got %q, want Closed (never None)", role, caller, kind)
		}
	})
}

func TestCallerEndpointsAreIsolatedFromOtherOwners(t *testing.T) {
	ctx := context.Background()
	ownerA := `{"manifest_version":1,"id":"owner-a","name":"A","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "exports":{"extension_points":[{"id":"sender","version":2,"invoke_http":true}]}}`
	ownerB := `{"manifest_version":1,"id":"owner-b","name":"B","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "exports":{"extension_points":[{"id":"sender","version":2,"invoke_http":true}]}}`
	sharedSender := `{"manifest_version":1,"id":"sender","name":"Sender","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "contributes":{
        "owner-a.sender":[{"id":"a","invoke_path":"/shared"}],
        "owner-b.sender":[{"id":"b","invoke_path":"/shared"}]}}`
	reg := registryFrom(t, ownerA, ownerB, sharedSender)
	if err := reg.SetContribution(ctx, "sender", "owner-a.sender", "a", false, "test"); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/extensions/sender/shared"
	if kind, _ := classify(ctx, reg, "extension", "owner-a", "POST", path, false); kind != invokehttp.Attempt {
		t.Fatalf("inactive owner A = %q, want Attempt", kind)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", path, nil)
	if gate := guard(w, req, reg, "extension", "owner-a", true); gate != invokehttp.Refused || w.Code != http.StatusConflict {
		t.Fatalf("A guard = %d code %d, want Refused/409", gate, w.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["code"] != "extension_not_called" {
		t.Fatalf("A body = %s", w.Body.String())
	}
	if kind, _ := classify(ctx, reg, "extension", "owner-b", "POST", path, false); kind != invokehttp.Allow {
		t.Fatalf("live owner B = %q, want Allow", kind)
	}
}

func TestOwnerPointWithoutInvokeHTTPDoesNotAllow(t *testing.T) {
	reg := testRegistry(t, `{"manifest_version":1,"id":"point-owner","name":"Owner","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "exports":{"extension_points":[{"id":"sender","version":2}]}}`, senderManifest)
	kind, _ := classify(context.Background(), reg, "extension", "point-owner", "POST",
		"/api/v1/extensions/sender/outbound/send", false)
	if kind != invokehttp.Attempt {
		t.Fatalf("disabled invoke_http point = %q, want Attempt", kind)
	}
}

func TestDisabledPointDoesNotAffectOtherOpenPoint(t *testing.T) {
	ctx := context.Background()
	owner := `{"manifest_version":1,"id":"point-owner","name":"Owner","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "exports":{"extension_points":[
        {"id":"sender","version":2,"invoke_http":true},
        {"id":"sender2","version":2}]}}`
	sender := `{"manifest_version":1,"id":"sender","name":"Sender","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "contributes":{
        "point-owner.sender":[{"id":"one","invoke_path":"/one"}],
        "point-owner.sender2":[{"id":"two","invoke_path":"/two"}]}}`
	reg := testRegistry(t, owner, sender)
	if kind, _ := classify(ctx, reg, "extension", "point-owner", "POST",
		"/api/v1/extensions/sender/one", false); kind != invokehttp.Allow {
		t.Fatalf("open point = %q, want Allow", kind)
	}
	if kind, _ := classify(ctx, reg, "extension", "point-owner", "POST",
		"/api/v1/extensions/sender/two", false); kind != invokehttp.Attempt {
		t.Fatalf("closed point = %q, want Attempt", kind)
	}
}

func allowEvidence(ctx context.Context, reg *extension.Registry, caller, path string) bool {
	tg, ok := invokehttp.ParseTarget(path)
	if !ok {
		return false
	}
	target := reg.Snapshot(invokehttp.TargetID(tg))
	owner := reg.Snapshot(caller)
	if target == nil || target.Full == nil || owner == nil || owner.Full == nil {
		return false
	}
	for _, key := range extension.InvokeEndpointKeys(target.Full) {
		pointKey, rawPath, ok := strings.Cut(key, "\x00")
		if !ok || rawPath != invokehttp.TargetRawRest(tg) {
			continue
		}
		ownerID, point, ok := extension.SplitExported(pointKey)
		if !ok || ownerID != caller {
			continue
		}
		pointDecl := owner.Full.Exported(point)
		if pointDecl == nil || !pointDecl.InvokeHTTP {
			continue
		}
		for _, c := range reg.ContributionsToContext(ctx, caller)[point] {
			if c.Extension != invokehttp.TargetID(tg) {
				continue
			}
			var item struct {
				InvokePath string `json:"invoke_path"`
			}
			if json.Unmarshal(c.Item, &item) == nil && item.InvokePath == rawPath {
				return true
			}
		}
	}
	return false
}

func TestAllowOnlyCallerOwnedEnabledLiveRegistration(t *testing.T) {
	ctx := context.Background()
	sharedOwnerA := `{"manifest_version":1,"id":"owner-a","name":"A","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "exports":{"extension_points":[{"id":"sender","version":2,"invoke_http":true}]}}`
	sharedOwnerB := `{"manifest_version":1,"id":"owner-b","name":"B","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "exports":{"extension_points":[{"id":"sender","version":2,"invoke_http":true}]}}`
	sharedSender := `{"manifest_version":1,"id":"sender","name":"Sender","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "contributes":{
        "owner-a.sender":[{"id":"a","invoke_path":"/shared"}],
        "owner-b.sender":[{"id":"b","invoke_path":"/shared"}]}}`
	mixedOwner := `{"manifest_version":1,"id":"point-owner","name":"Owner","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "exports":{"extension_points":[
        {"id":"sender","version":2,"invoke_http":true},
        {"id":"sender2","version":2}]}}`
	mixedSender := `{"manifest_version":1,"id":"sender","name":"Sender","version":"1.0.0",
      "engines":{"extension_protocol":1},
      "contributes":{
        "point-owner.sender":[{"id":"one","invoke_path":"/one"}],
        "point-owner.sender2":[{"id":"two","invoke_path":"/two"}]}}`
	sharedReg := registryFrom(t, sharedOwnerA, sharedOwnerB, sharedSender)
	if err := sharedReg.SetContribution(ctx, "sender", "owner-a.sender", "a", false, "test"); err != nil {
		t.Fatal(err)
	}
	scenarios := []struct {
		name    string
		reg     *extension.Registry
		callers []string
		paths   []string
	}{
		{"single", testRegistry(t, ownerManifest, senderManifest), []string{"point-owner", "other"}, []string{"/outbound/send", "/echo"}},
		{"two owners same path", sharedReg, []string{"owner-a", "owner-b", "other"}, []string{"/shared", "/other"}},
		{"one disabled point", testRegistry(t, mixedOwner, mixedSender), []string{"point-owner", "other"}, []string{"/one", "/two"}},
	}
	for _, sc := range scenarios {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			rapid.Check(t, func(rt *rapid.T) {
				caller := rapid.SampledFrom(sc.callers).Draw(rt, "caller")
				segment := rapid.SampledFrom(sc.paths).Draw(rt, "path")
				path := "/api/v1/extensions/sender" + segment
				kind, _ := classify(ctx, sc.reg, "extension", caller, "POST", path, false)
				if kind == invokehttp.Allow && !allowEvidence(ctx, sc.reg, caller, path) {
					rt.Fatalf("Allow without caller-owned enabled live registration: %s %s", caller, path)
				}
			})
		})
	}
}

func recheck(w http.ResponseWriter, r *http.Request, reg *extension.Registry, role, ext string, current bool) bool {
	t, _ := invokehttp.ParseTarget(r.URL.EscapedPath())
	gate := invokehttp.Guard(w, r, reg, role, ext, t, true, current)
	return gate == invokehttp.PassAllow
}

func TestRecheckRequiresLiveAllow(t *testing.T) {
	ctx := context.Background()
	reg := testRegistry(t, ownerManifest, senderManifest)
	req := httptest.NewRequest("POST", "/api/v1/extensions/sender/outbound/send", nil)
	w := httptest.NewRecorder()
	if guard(w, req, reg, "extension", "point-owner", true) != invokehttp.PassAllow {
		t.Fatal("pre-start guard should allow a live registration")
	}
	if err := reg.SetContribution(ctx, "sender", "point-owner.sender", "default", false, "test"); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	if recheck(w, req, reg, "extension", "point-owner", true) {
		t.Fatal("recheck allowed after the registration disappeared")
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["code"] != "extension_not_called" {
		t.Fatalf("recheck body = %s", w.Body.String())
	}
}
