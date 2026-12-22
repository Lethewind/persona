package aws

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/core"
	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/coretest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	arArn1 = "arn:aws:apprunner:us-east-1:123456789012:service/web-api/8fe1e10304f84fd2b0df550fe98a71fa"
	arArn2 = "arn:aws:apprunner:us-east-1:123456789012:service/worker/1ab2c3d4e5f678901ab2c3d4e5f67890"
)

var arRef = wire.CloudInstanceRef{Account: "default/us-east-1", ID: arArn1}
var arCustom = map[wire.CloudCustomActionID]wire.CloudSafety{"redeploy": wire.CloudSafetyConfirm}

func arSummaryJSON(arn, name, status, rawURL string) map[string]any {
	return map[string]any{
		"ServiceArn":  arn,
		"ServiceName": name,
		"ServiceId":   arn[strings.LastIndexByte(arn, '/')+1:],
		"ServiceUrl":  rawURL,
		"Status":      status,
	}
}

func arServiceJSON(arn, name, status, rawURL string) map[string]any {
	m := arSummaryJSON(arn, name, status, rawURL)
	m["InstanceConfiguration"] = map[string]any{"Cpu": "1024", "Memory": "2048"}
	m["SourceConfiguration"] = map[string]any{
		"ImageRepository": map[string]any{"ImageIdentifier": "public.ecr.aws/aws-containers/hello-app-runner:latest"},
	}
	return m
}

func newAppRunner(t *testing.T, f *fakeAWS, regions ...string) core.Adapter {
	t.Helper()
	if len(regions) == 0 {
		regions = []string{"us-east-1"}
	}
	cfg := f.config(nil, nil)
	cfg.AppRunnerRegions = regions
	a, err := NewAppRunner(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAppRunnerNewValidation(t *testing.T) {
	f := newFake(t, func(call) (int, string) { return 200, "{}" })
	if _, err := NewAppRunner(f.config(nil, nil)); coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Fatalf("empty regions: %v", err)
	}
}

func TestAppRunnerInstancesPaginationAndPartial(t *testing.T) {
	f := newFake(t, func(c call) (int, string) {
		if c.Service != "apprunner" || c.Op != "ListServices" {
			t.Errorf("unexpected %s %s", c.Service, c.Op)
		}
		switch c.Key {
		case keyDefault:
			if c.JSON["NextToken"] == nil {
				return 200, mustJSON(map[string]any{
					"ServiceSummaryList": []any{arSummaryJSON(arArn1, "web-api", "RUNNING", "web-api.us-east-1.awsapprunner.com")},
					"NextToken":          "page-2",
				})
			}
			return 200, mustJSON(map[string]any{
				"ServiceSummaryList": []any{arSummaryJSON(arArn2, "worker", "PAUSED", "worker.us-east-1.awsapprunner.com")},
			})
		case keyOps:
			return 400, mustJSON(map[string]string{"__type": "AccessDeniedException", "message": "denied " + tokenOps})
		}
		return 500, ""
	})
	a := newAppRunner(t, f)
	p := coretest.Provider(a, arCustom, allSecrets...)
	res, err := p.Instances(ctx, wire.CloudInstancesParams{Contribution: "aws-app-runner", Locale: "en", Refresh: true})
	if err != nil {
		t.Fatal(err)
	}
	raw := coretest.Valid(t, "cloud.instances", res)
	coretest.NoLeak(t, string(raw), allSecrets...)
	if !res.Partial || !strings.Contains(res.Detail, "ops/us-east-1") || len(res.Instances) != 2 {
		t.Fatalf("res = %+v", res)
	}
	if res.Instances[0].State != wire.CloudInstanceStateRunning || !strings.Contains(res.Instances[0].StateDetail, "https://web-api.us-east-1.awsapprunner.com") {
		t.Fatalf("inst 0 = %+v", res.Instances[0])
	}
	if res.Instances[1].State != wire.CloudInstanceStateStopped || !reflect.DeepEqual(res.Instances[1].Actions, []wire.CloudActionKind{"start", "sync_ip", "console"}) {
		t.Fatalf("inst 1 = %+v", res.Instances[1])
	}
}

func TestAppRunnerDescribeAndStateMapping(t *testing.T) {
	cases := []struct {
		status string
		state  wire.CloudInstanceState
		acts   []wire.CloudActionKind
		custom []wire.CloudCustomActionID
	}{
		{"RUNNING", wire.CloudInstanceStateRunning, []wire.CloudActionKind{"stop", "reboot", "sync_ip", "console"}, []wire.CloudCustomActionID{"redeploy"}},
		{"PAUSED", wire.CloudInstanceStateStopped, []wire.CloudActionKind{"start", "sync_ip", "console"}, nil},
		{"OPERATION_IN_PROGRESS", wire.CloudInstanceStateStarting, []wire.CloudActionKind{"sync_ip", "console"}, nil},
		{"CREATE_FAILED", wire.CloudInstanceStateUnknown, []wire.CloudActionKind{"sync_ip", "console"}, nil},
		{"DELETED", wire.CloudInstanceStateTerminated, []wire.CloudActionKind{"sync_ip"}, nil},
	}
	for _, c := range cases {
		t.Run(c.status, func(t *testing.T) {
			f := newFake(t, func(call) (int, string) {
				return 200, mustJSON(map[string]any{"Service": arServiceJSON(arArn1, "web-api", c.status, "web-api.us-east-1.awsapprunner.com")})
			})
			p := coretest.Provider(newAppRunner(t, f), arCustom, allSecrets...)
			in, err := p.Instance(ctx, wire.CloudInstanceParams{Instance: arRef, Locale: "en"})
			if err != nil {
				t.Fatal(err)
			}
			raw := coretest.Valid(t, "cloud.instance", in)
			coretest.NoLeak(t, string(raw), allSecrets...)
			if in.State != c.state || !reflect.DeepEqual(in.Actions, c.acts) || !reflect.DeepEqual(in.CustomActions, c.custom) {
				t.Fatalf("state=%s acts=%v custom=%v", in.State, in.Actions, in.CustomActions)
			}
			if in.Spec == nil || in.Spec.Cpu != 1 || in.Spec.MemoryMb != 2048 || in.Spec.OS == "" {
				t.Fatalf("spec = %+v", in.Spec)
			}
		})
	}
}

func TestAppRunnerActionsIdempotencyAndErrors(t *testing.T) {
	f := newFake(t, func(c call) (int, string) {
		if c.JSON["ServiceArn"] != arArn1 {
			t.Errorf("arn = %v", c.JSON["ServiceArn"])
		}
		return 200, `{"OperationId":"op-123"}`
	})
	p := coretest.Provider(newAppRunner(t, f), arCustom, allSecrets...)

	for _, tc := range []struct {
		kind   wire.CloudActionKind
		custom wire.CloudCustomActionID
		op     string
	}{
		{wire.CloudActionKindStop, "", "PauseService"},
		{wire.CloudActionKindStart, "", "ResumeService"},
		{wire.CloudActionKindReboot, "", "StartDeployment"},
		{wire.CloudActionKindCustom, "redeploy", "StartDeployment"},
	} {
		params := wire.CloudActionParams{Instance: arRef, Action: tc.kind, Custom: tc.custom, RequestID: "req-" + wire.CloudRequestID(tc.op+"-"+string(tc.kind)), Locale: "en"}
		for i := 0; i < 2; i++ {
			res, err := p.Action(ctx, params)
			if err != nil || res.Status != wire.CloudActionStatusAccepted {
				t.Fatalf("%s: %+v %v", tc.op, res, err)
			}
			coretest.Valid(t, "cloud.action", res)
		}
	}
	if f.count("PauseService") != 1 || f.count("ResumeService") != 1 || f.count("StartDeployment") != 2 {
		t.Fatalf("counts: pause=%d resume=%d deploy=%d", f.count("PauseService"), f.count("ResumeService"), f.count("StartDeployment"))
	}

	// Unsupported actions and snapshots.
	if _, err := p.Action(ctx, wire.CloudActionParams{Instance: arRef, Action: wire.CloudActionKindForceStop, RequestID: "req-fs"}); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Fatalf("force_stop: %v", err)
	}
	if _, err := p.Snapshots(ctx, wire.CloudSnapshotsParams{Instance: arRef}); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Fatalf("snapshots: %v", err)
	}

	// Error mapping & zero secret leak.
	for _, tc := range []struct {
		typ  string
		want wire.CloudErrorCode
	}{
		{"ResourceNotFoundException", wire.CloudErrorCodeNotFound},
		{"InvalidStateException", wire.CloudErrorCodeInvalidState},
		{"AccessDeniedException", wire.CloudErrorCodeNotSignedIn},
		{"ThrottlingException", wire.CloudErrorCodeRateLimited},
		{"ServiceQuotaExceededException", wire.CloudErrorCodeCapacity},
	} {
		ef := newFake(t, func(call) (int, string) {
			return 400, mustJSON(map[string]string{"__type": tc.typ, "message": "failed " + keyDefault + " " + secretDefault})
		})
		ep := coretest.Provider(newAppRunner(t, ef), arCustom, allSecrets...)
		_, err := ep.Instance(ctx, wire.CloudInstanceParams{Instance: arRef})
		if coretest.Code(err) != tc.want {
			t.Fatalf("%s -> %v", tc.typ, err)
		}
		coretest.NoLeak(t, err.Error(), allSecrets...)
	}

	// Bad ARN rejected before calling AWS.
	if _, err := p.Instance(ctx, wire.CloudInstanceParams{Instance: wire.CloudInstanceRef{Account: "default/us-east-1", ID: "not-an-arn"}}); coretest.Code(err) != wire.CloudErrorCodeNotFound {
		t.Fatalf("bad arn: %v", err)
	}
}
