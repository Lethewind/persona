package gcp

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/coretest"
	"github.com/nwverse/persona/sdk/go/wire"
)

type fakeRun struct {
	mu          sync.Mutex
	pubs        map[string]*rsa.PublicKey
	tokens      map[string]string
	tokenCalls  int
	services    map[string]map[string]any // key: projects/<p>/locations/<r>/services/<n>
	jobs        map[string]map[string]any // key: projects/<p>/locations/<r>/jobs/<n>
	calls       []string
	lastBody    map[string]any
	lastQuery   string
	pageSize    int
	override    func(w http.ResponseWriter, r *http.Request) bool
	runCounts   map[string]int
	patchCounts map[string]int
}

func newFakeRun(t *testing.T) (*fakeRun, *httptest.Server, []string, string) {
	t.Helper()
	keys := rsaKeys(t)
	aPEM := pemPKCS8(t, keys[0])
	bPEM := pemPKCS1(keys[1])
	saJSON := keyJSON(t, "proj-alpha", emailAlpha, kidAlpha, aPEM) + "\n" + keyJSON(t, "proj-beta", emailBeta, kidBeta, bPEM)
	f := &fakeRun{
		pubs:        map[string]*rsa.PublicKey{emailAlpha: &keys[0].PublicKey, emailBeta: &keys[1].PublicKey},
		tokens:      map[string]string{emailAlpha: tokAlpha, emailBeta: tokBeta},
		services:    map[string]map[string]any{},
		jobs:        map[string]map[string]any{},
		runCounts:   map[string]int{},
		patchCounts: map[string]int{},
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			f.handleToken(w, r, srv.URL+"/token")
			return
		}
		f.handleAPI(w, r)
	}))
	t.Cleanup(srv.Close)
	secrets := []string{tokAlpha, tokBeta, kidAlpha, kidBeta, aPEM, bPEM, strings.Split(aPEM, "\n")[1], strings.Split(bPEM, "\n")[1]}
	return f, srv, secrets, saJSON
}

func (f *fakeRun) handleToken(w http.ResponseWriter, r *http.Request, aud string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokenCalls++
	_ = r.ParseForm()
	asr := r.FormValue("assertion")
	parts := strings.Split(asr, ".")
	if len(parts) != 3 {
		http.Error(w, `{"error":"invalid_grant","error_description":"bad jwt"}`, http.StatusBadRequest)
		return
	}
	rawClaims, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	var claims struct {
		Iss   string `json:"iss"`
		Scope string `json:"scope"`
		Aud   string `json:"aud"`
	}
	if err := json.Unmarshal(rawClaims, &claims); err != nil || claims.Aud != aud || claims.Scope != cloudPlatformScope {
		http.Error(w, `{"error":"invalid_scope","error_description":"unexpected scope or aud"}`, http.StatusBadRequest)
		return
	}
	pub := f.pubs[claims.Iss]
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if pub == nil || err != nil || rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) != nil {
		http.Error(w, `{"error":"invalid_grant","error_description":"bad signature"}`, http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"access_token": f.tokens[claims.Iss], "expires_in": 3600, "token_type": "Bearer"})
}

func (f *fakeRun) handleAPI(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
	f.lastQuery = r.URL.RawQuery
	auth := r.Header.Get("Authorization")
	if auth != "Bearer "+tokAlpha && auth != "Bearer "+tokBeta {
		w.WriteHeader(http.StatusUnauthorized)
		writeJSON(w, map[string]any{"error": map[string]any{"code": 401, "status": "UNAUTHENTICATED", "message": "Invalid credentials: " + auth}})
		return
	}
	if f.override != nil && f.override(w, r) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/v2/")
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(rest, "/services"):
		prefix := strings.TrimSuffix(rest, "/services")
		var items []map[string]any
		for k, v := range f.services {
			if matchRunPrefix(prefix, k) {
				items = append(items, v)
			}
		}
		writeJSON(w, map[string]any{"services": items})
	case r.Method == http.MethodGet && strings.HasSuffix(rest, "/jobs"):
		prefix := strings.TrimSuffix(rest, "/jobs")
		var items []map[string]any
		for k, v := range f.jobs {
			if matchRunPrefix(prefix, k) {
				items = append(items, v)
			}
		}
		writeJSON(w, map[string]any{"jobs": items})
	case r.Method == http.MethodGet && strings.Contains(rest, "/services/"):
		svc, ok := f.services[rest]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"error": map[string]any{"code": 404, "status": "NOT_FOUND", "message": "Service not found"}})
			return
		}
		writeJSON(w, svc)
	case r.Method == http.MethodGet && strings.Contains(rest, "/jobs/"):
		job, ok := f.jobs[rest]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"error": map[string]any{"code": 404, "status": "NOT_FOUND", "message": "Job not found"}})
			return
		}
		writeJSON(w, job)
	case r.Method == http.MethodPatch && strings.Contains(rest, "/services/"):
		if _, ok := f.services[rest]; !ok {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"error": map[string]any{"code": 404, "status": "NOT_FOUND", "message": "Service not found"}})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.lastBody = body
		f.patchCounts[rest]++
		writeJSON(w, map[string]any{"name": rest + "/operations/op-1", "done": false})
	case r.Method == http.MethodPost && strings.HasSuffix(rest, ":run"):
		jobKey := strings.TrimSuffix(rest, ":run")
		if _, ok := f.jobs[jobKey]; !ok {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"error": map[string]any{"code": 404, "status": "NOT_FOUND", "message": "Job not found"}})
			return
		}
		f.runCounts[jobKey]++
		writeJSON(w, map[string]any{"name": jobKey + "/operations/run-1", "done": false})
	case r.Method == http.MethodPost && strings.HasSuffix(rest, ":cancel"):
		f.runCounts[rest]++
		writeJSON(w, map[string]any{"name": rest + "/operations/cancel-1", "done": true})
	default:
		w.WriteHeader(http.StatusNotFound)
		writeJSON(w, map[string]any{"error": map[string]any{"code": 404, "status": "NOT_FOUND", "message": "unknown path"}})
	}
}

func matchRunPrefix(prefix, resourceName string) bool {
	// prefix: projects/<p>/locations/<loc>
	if strings.HasSuffix(prefix, "/locations/-") {
		projPrefix := strings.TrimSuffix(prefix, "/locations/-") + "/locations/"
		return strings.HasPrefix(resourceName, projPrefix)
	}
	return strings.HasPrefix(resourceName, prefix+"/")
}

func runSvcFixture(project, region, name string, minInst, maxInst int, condState string) map[string]any {
	full := "projects/" + project + "/locations/" + region + "/services/" + name
	return map[string]any{
		"name":                  full,
		"uri":                   "https://" + name + "-abc123.a.run.app",
		"ingress":               "INGRESS_TRAFFIC_ALL",
		"latestReadyRevision":   full + "/revisions/" + name + "-00004-xyz",
		"latestCreatedRevision": full + "/revisions/" + name + "-00004-xyz",
		"terminalCondition": map[string]any{
			"type":  "Ready",
			"state": condState,
		},
		"template": map[string]any{
			"annotations": map[string]any{"existing": "yes"},
			"scaling": map[string]any{
				"minInstanceCount": minInst,
				"maxInstanceCount": maxInst,
			},
			"containers": []any{
				map[string]any{
					"image": "gcr.io/demo/web:v2",
					"resources": map[string]any{
						"limits": map[string]any{"cpu": "1000m", "memory": "512Mi"},
					},
				},
			},
		},
	}
}

func runJobFixture(project, region, name, execName, execStatus string) map[string]any {
	full := "projects/" + project + "/locations/" + region + "/jobs/" + name
	j := map[string]any{
		"name": full,
		"terminalCondition": map[string]any{
			"type":  "Ready",
			"state": "CONDITION_SUCCEEDED",
		},
		"template": map[string]any{
			"taskCount": 3,
			"template": map[string]any{
				"containers": []any{
					map[string]any{
						"image": "gcr.io/demo/worker:v1",
						"resources": map[string]any{
							"limits": map[string]any{"cpu": "2", "memory": "2Gi"},
						},
					},
				},
			},
		},
	}
	if execName != "" {
		ex := map[string]any{
			"name":             full + "/executions/" + execName,
			"completionStatus": execStatus,
		}
		if execStatus != "EXECUTION_RUNNING" && execStatus != "EXECUTION_PENDING" {
			ex["completionTime"] = "2026-11-26T10:00:00Z"
		}
		j["latestCreatedExecution"] = ex
	}
	return j
}

var runCustomActions = map[wire.CloudCustomActionID]wire.CloudSafety{
	"scale_zero": wire.CloudSafetyConfirm,
	"scale_warm": wire.CloudSafetyConfirm,
	"run_job":    wire.CloudSafetyConfirm,
}

func TestCloudRunNewValidation(t *testing.T) {
	_, srv, _, saJSON := newFakeRun(t)
	if _, err := NewCloudRun(CloudRunConfig{ServiceAccounts: saJSON}); coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Fatalf("empty regions: %v", err)
	}
	if _, err := NewCloudRun(CloudRunConfig{ServiceAccounts: saJSON, Regions: []string{"bad region!"}}); coretest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("bad region: %v", err)
	}
	ad, err := NewCloudRun(CloudRunConfig{ServiceAccounts: saJSON, Regions: []string{"us-central1", "-"}, RunBase: srv.URL + "/v2", TokenURL: srv.URL + "/token"})
	if err != nil {
		t.Fatal(err)
	}
	ra := ad.(*runAdapter)
	if !slices.Equal(ra.regions, []string{"-"}) {
		t.Fatalf("wildcard collapse: %v", ra.regions)
	}
}

func TestCloudRunServicesAndJobsListAndFields(t *testing.T) {
	f, srv, secrets, saJSON := newFakeRun(t)
	f.services["projects/proj-alpha/locations/us-central1/services/api"] = runSvcFixture("proj-alpha", "us-central1", "api", 1, 10, "CONDITION_SUCCEEDED")
	f.services["projects/proj-alpha/locations/us-central1/services/scale0"] = runSvcFixture("proj-alpha", "us-central1", "scale0", 0, 5, "CONDITION_SUCCEEDED")
	f.jobs["projects/proj-alpha/locations/us-central1/jobs/nightly"] = runJobFixture("proj-alpha", "us-central1", "nightly", "nightly-001", "EXECUTION_SUCCEEDED")
	f.jobs["projects/proj-beta/locations/europe-west1/jobs/active"] = runJobFixture("proj-beta", "europe-west1", "active", "active-002", "EXECUTION_RUNNING")

	ad, err := NewCloudRun(CloudRunConfig{
		ServiceAccounts: saJSON,
		Regions:         []string{"-"},
		RunBase:         srv.URL + "/v2",
		TokenURL:        srv.URL + "/token",
		Now:             func() time.Time { return testNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	p := coretest.Provider(ad, runCustomActions, secrets...)
	list, err := p.Instances(ctx, wire.CloudInstancesParams{Contribution: "gcp-cloud-run", Locale: "en", Refresh: true})
	if err != nil {
		t.Fatal(err)
	}
	raw := coretest.Valid(t, "cloud.instances", list)
	coretest.NoLeak(t, string(raw), secrets...)
	if len(list.Instances) != 4 || list.Partial {
		t.Fatalf("list: %+v", list)
	}

	byID := map[string]wire.CloudInstance{}
	for _, in := range list.Instances {
		byID[string(in.Account)+":"+string(in.ID)] = in
	}

	api := byID["proj-alpha:service/us-central1/api"]
	if api.State != wire.CloudInstanceStateRunning ||
		!strings.Contains(api.StateDetail, "https://api-abc123.a.run.app") ||
		!strings.Contains(api.StateDetail, "rev=api-00004-xyz") ||
		!strings.Contains(api.StateDetail, "ingress=all") ||
		!strings.Contains(api.StateDetail, "min=1 max=10") ||
		api.Spec == nil || api.Spec.Cpu != 1 || api.Spec.MemoryMb != 512 || api.Spec.OS != "gcr.io/demo/web:v2" ||
		!slices.Equal(api.Actions, []wire.CloudActionKind{"stop", "reboot", "sync_ip", "console"}) ||
		!slices.Equal(api.CustomActions, []wire.CloudCustomActionID{"scale_zero"}) ||
		api.ConsoleURL != "https://console.cloud.google.com/run/detail/us-central1/api/metrics?project=proj-alpha" {
		t.Fatalf("api service: %+v spec=%+v", api, api.Spec)
	}

	scale0 := byID["proj-alpha:service/us-central1/scale0"]
	if scale0.State != wire.CloudInstanceStateRunning ||
		!slices.Equal(scale0.Actions, []wire.CloudActionKind{"reboot", "sync_ip", "console"}) ||
		!slices.Equal(scale0.CustomActions, []wire.CloudCustomActionID{"scale_warm"}) {
		t.Fatalf("scale0 service: %+v", scale0)
	}

	nightly := byID["proj-alpha:job/us-central1/nightly"]
	if nightly.State != wire.CloudInstanceStateStopped ||
		!strings.Contains(nightly.StateDetail, "last=nightly-001 (succeeded)") ||
		!strings.Contains(nightly.StateDetail, "tasks=3") ||
		nightly.Spec == nil || nightly.Spec.Cpu != 2 || nightly.Spec.MemoryMb != 2048 ||
		!slices.Equal(nightly.Actions, []wire.CloudActionKind{"start", "sync_ip", "console"}) ||
		!slices.Equal(nightly.CustomActions, []wire.CloudCustomActionID{"run_job"}) ||
		nightly.ConsoleURL != "https://console.cloud.google.com/run/jobs/details/us-central1/nightly/executions?project=proj-alpha" {
		t.Fatalf("nightly job: %+v spec=%+v", nightly, nightly.Spec)
	}

	active := byID["proj-beta:job/europe-west1/active"]
	if active.State != wire.CloudInstanceStateRunning ||
		!slices.Equal(active.Actions, []wire.CloudActionKind{"stop", "sync_ip", "console"}) ||
		!slices.Equal(active.CustomActions, []wire.CloudCustomActionID{"run_job"}) {
		t.Fatalf("active job: %+v", active)
	}
}

func TestCloudRunServiceAndJobActionsAndIdempotency(t *testing.T) {
	f, srv, secrets, saJSON := newFakeRun(t)
	svcKey := "projects/proj-alpha/locations/us-central1/services/api"
	svc := runSvcFixture("proj-alpha", "us-central1", "api", 2, 10, "CONDITION_SUCCEEDED")
	svc["template"].(map[string]any)["revision"] = "api-pinned-001"
	f.services[svcKey] = svc
	jobKey := "projects/proj-alpha/locations/us-central1/jobs/nightly"
	f.jobs[jobKey] = runJobFixture("proj-alpha", "us-central1", "nightly", "nightly-009", "EXECUTION_RUNNING")

	ad, err := NewCloudRun(CloudRunConfig{
		ServiceAccounts: saJSON,
		Regions:         []string{"us-central1"},
		RunBase:         srv.URL + "/v2",
		TokenURL:        srv.URL + "/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	p := coretest.Provider(ad, runCustomActions, secrets...)
	svcRef := ref("proj-alpha", "service/us-central1/api")
	jobRef := ref("proj-alpha", "job/us-central1/nightly")

	// Reboot triggers new revision (with restart-request annotation and revision cleared) and is idempotent per request_id.
	rebootParams := wire.CloudActionParams{Instance: svcRef, Action: wire.CloudActionKindReboot, RequestID: "req-reboot-1", Locale: "en"}
	for i := 0; i < 2; i++ {
		res, err := p.Action(ctx, rebootParams)
		if err != nil || res.Status != wire.CloudActionStatusAccepted {
			t.Fatalf("reboot %d: %+v %v", i, res, err)
		}
		coretest.Valid(t, "cloud.action", res)
	}
	if f.patchCounts[svcKey] != 1 {
		t.Fatalf("reboot patched %d times", f.patchCounts[svcKey])
	}
	if !strings.Contains(f.lastQuery, "template.annotations") || !strings.Contains(f.lastQuery, "template.revision") {
		t.Fatalf("updateMask = %s", f.lastQuery)
	}

	// scale_zero / stop sets minInstanceCount=0.
	res, err := p.Action(ctx, wire.CloudActionParams{Instance: svcRef, Action: wire.CloudActionKindCustom, Custom: "scale_zero", RequestID: "req-s0", Locale: "en"})
	if err != nil || res.Status != wire.CloudActionStatusAccepted {
		t.Fatalf("scale_zero: %+v %v", res, err)
	}
	coretest.Valid(t, "cloud.action", res)
	tpl := f.lastBody["template"].(map[string]any)
	sc := tpl["scaling"].(map[string]any)
	if sc["minInstanceCount"].(float64) != 0 {
		t.Fatalf("scale_zero body: %+v", f.lastBody)
	}

	// start / scale_warm sets minInstanceCount=1.
	res, err = p.Action(ctx, wire.CloudActionParams{Instance: svcRef, Action: wire.CloudActionKindStart, RequestID: "req-s1", Locale: "en"})
	if err != nil || res.Status != wire.CloudActionStatusAccepted {
		t.Fatalf("start: %+v %v", res, err)
	}
	sc = f.lastBody["template"].(map[string]any)["scaling"].(map[string]any)
	if sc["minInstanceCount"].(float64) != 1 {
		t.Fatalf("start body: %+v", f.lastBody)
	}

	// Job run_job + idempotency.
	runParams := wire.CloudActionParams{Instance: jobRef, Action: wire.CloudActionKindCustom, Custom: "run_job", RequestID: "req-run-1", Locale: "en"}
	for i := 0; i < 2; i++ {
		res, err = p.Action(ctx, runParams)
		if err != nil || res.Status != wire.CloudActionStatusAccepted {
			t.Fatalf("run_job: %+v %v", res, err)
		}
		coretest.Valid(t, "cloud.action", res)
	}
	if f.runCounts[jobKey] != 1 {
		t.Fatalf("run_job called %d times", f.runCounts[jobKey])
	}

	// Job stop cancels active execution.
	res, err = p.Action(ctx, wire.CloudActionParams{Instance: jobRef, Action: wire.CloudActionKindStop, RequestID: "req-cancel-1", Locale: "en"})
	if err != nil || res.Status != wire.CloudActionStatusDone {
		t.Fatalf("stop job: %+v %v", res, err)
	}
	coretest.Valid(t, "cloud.action", res)
	if f.runCounts[jobKey+"/executions/nightly-009:cancel"] != 1 {
		t.Fatalf("cancel not called: %v", f.runCounts)
	}

	// Job stop when idle returns invalid_state.
	f.mu.Lock()
	f.jobs[jobKey] = runJobFixture("proj-alpha", "us-central1", "nightly", "nightly-009", "EXECUTION_SUCCEEDED")
	f.mu.Unlock()
	if _, err := p.Action(ctx, wire.CloudActionParams{Instance: jobRef, Action: wire.CloudActionKindStop, RequestID: "req-cancel-2", Locale: "en"}); coretest.Code(err) != wire.CloudErrorCodeInvalidState {
		t.Fatalf("stop idle job: %v", err)
	}

	// Unsupported actions on service vs job.
	if _, err := p.Action(ctx, wire.CloudActionParams{Instance: svcRef, Action: wire.CloudActionKindCustom, Custom: "run_job", RequestID: "req-u1"}); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Fatalf("run_job on service: %v", err)
	}
	if _, err := p.Action(ctx, wire.CloudActionParams{Instance: jobRef, Action: wire.CloudActionKindReboot, RequestID: "req-u2"}); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Fatalf("reboot on job: %v", err)
	}
	if _, err := p.Snapshots(ctx, wire.CloudSnapshotsParams{Instance: svcRef}); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Fatalf("snapshots: %v", err)
	}
}

func TestCloudRunErrorsAndNoLeak(t *testing.T) {
	f, srv, secrets, saJSON := newFakeRun(t)
	f.services["projects/proj-alpha/locations/us-central1/services/api"] = runSvcFixture("proj-alpha", "us-central1", "api", 1, 5, "CONDITION_FAILED")
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPatch {
			w.WriteHeader(http.StatusForbidden)
			writeJSON(w, map[string]any{"error": map[string]any{
				"code":    403,
				"status":  "PERMISSION_DENIED",
				"message": "Denied for Bearer " + tokAlpha + " key " + kidAlpha,
			}})
			return true
		}
		return false
	}
	ad, err := NewCloudRun(CloudRunConfig{
		ServiceAccounts: saJSON,
		Regions:         []string{"us-central1"},
		RunBase:         srv.URL + "/v2",
		TokenURL:        srv.URL + "/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	p := coretest.Provider(ad, runCustomActions, secrets...)

	// Failed service maps to stopped with Failed detail.
	in, err := p.Instance(ctx, wire.CloudInstanceParams{Instance: ref("proj-alpha", "service/us-central1/api"), Locale: "en"})
	if err != nil || in.State != wire.CloudInstanceStateStopped || !strings.Contains(in.StateDetail, "Failed") {
		t.Fatalf("failed service: %+v %v", in, err)
	}
	coretest.Valid(t, "cloud.instance", in)

	// 403 echoing token + key ID never leaks credentials.
	_, err = p.Action(ctx, wire.CloudActionParams{Instance: ref("proj-alpha", "service/us-central1/api"), Action: wire.CloudActionKindReboot, RequestID: "req-err-1", Locale: "en"})
	if coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Fatalf("expected not_signed_in, got %v", err)
	}
	coretest.NoLeak(t, err.Error(), secrets...)

	// Invalid IDs return not_found without hitting API.
	for _, bad := range []wire.CloudInstanceRef{
		ref("proj-alpha", "bad/us-central1/api"),
		ref("proj-alpha", "service/us-central1/Bad_Name"),
		ref("proj-unknown", "service/us-central1/api"),
	} {
		if _, err := p.Instance(ctx, wire.CloudInstanceParams{Instance: bad}); coretest.Code(err) != wire.CloudErrorCodeNotFound {
			t.Fatalf("bad ref %v: %v", bad, err)
		}
	}
}

func TestCloudRunLROErrorAndPartialUnreachable(t *testing.T) {
	f, srv, secrets, saJSON := newFakeRun(t)
	svcKey := "projects/proj-alpha/locations/us-central1/services/manual-svc"
	svc := runSvcFixture("proj-alpha", "us-central1", "manual-svc", 0, 0, "CONDITION_SUCCEEDED")
	svc["scaling"] = map[string]any{"scalingMode": "MANUAL", "manualInstanceCount": 0}
	f.services[svcKey] = svc
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/services") && strings.Contains(r.URL.Path, "/proj-alpha/") {
			writeJSON(w, map[string]any{
				"services":    []any{svc},
				"unreachable": []string{"locations/asia-south2"},
			})
			return true
		}
		if r.Method == http.MethodPatch {
			writeJSON(w, map[string]any{
				"name": "op-err",
				"done": true,
				"error": map[string]any{
					"code":    8,
					"status":  "RESOURCE_EXHAUSTED",
					"message": "Quota exceeded for token " + tokAlpha,
				},
			})
			return true
		}
		return false
	}

	ad, err := NewCloudRun(CloudRunConfig{
		ServiceAccounts: saJSON,
		Regions:         []string{"-"},
		RunBase:         srv.URL + "/v2",
		TokenURL:        srv.URL + "/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	p := coretest.Provider(ad, runCustomActions, secrets...)

	list, err := p.Instances(ctx, wire.CloudInstancesParams{Contribution: "gcp-cloud-run", Locale: "zh-CN", Refresh: true})
	if err != nil {
		t.Fatal(err)
	}
	coretest.Valid(t, "cloud.instances", list)
	if !list.Partial || !strings.Contains(list.Detail, "proj-alpha") || len(list.Instances) != 1 || list.Instances[0].State != wire.CloudInstanceStateStopped {
		t.Fatalf("partial/manual list: %+v", list)
	}

	// LRO error with RESOURCE_EXHAUSTED + quota maps to capacity and leaks no secret.
	_, err = p.Action(ctx, wire.CloudActionParams{Instance: ref("proj-alpha", "service/us-central1/manual-svc"), Action: wire.CloudActionKindStart, RequestID: "req-lro-err", Locale: "zh-CN"})
	if coretest.Code(err) != wire.CloudErrorCodeCapacity {
		t.Fatalf("expected capacity, got %v", err)
	}
	coretest.NoLeak(t, err.Error(), secrets...)
}
