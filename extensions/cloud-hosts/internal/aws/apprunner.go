package aws

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/core"
	"github.com/nwverse/persona/sdk/go/wire"
)

// appRunnerTarget prefixes the X-Amz-Target of every App Runner operation.
const appRunnerTarget = "AppRunner."

type appRunnerAdapter struct{ *client }

// NewAppRunner is the AWS App Runner adapter for the profiles of cfg.Credentials in cfg.AppRunnerRegions.
func NewAppRunner(cfg Config) (core.Adapter, error) {
	regions := core.CleanList(cfg.AppRunnerRegions)
	if len(regions) == 0 {
		return nil, core.NotSignedIn("AWS App Runner is not configured: no App Runner regions are set.")
	}
	c, err := newClient(cfg, "apprunner", "AWS App Runner", regions)
	if err != nil {
		return nil, err
	}
	return &appRunnerAdapter{c}, nil
}

type arServiceSummary struct {
	ServiceName string `json:"ServiceName"`
	ServiceID   string `json:"ServiceId"`
	ServiceArn  string `json:"ServiceArn"`
	ServiceURL  string `json:"ServiceUrl"`
	Status      string `json:"Status"`
}

type arService struct {
	ServiceName           string `json:"ServiceName"`
	ServiceID             string `json:"ServiceId"`
	ServiceArn            string `json:"ServiceArn"`
	ServiceURL            string `json:"ServiceUrl"`
	Status                string `json:"Status"`
	InstanceConfiguration *struct {
		Cpu    string `json:"Cpu"`
		Memory string `json:"Memory"`
	} `json:"InstanceConfiguration"`
	AutoScalingConfigurationSummary *struct {
		AutoScalingConfigurationName string `json:"AutoScalingConfigurationName"`
		Status                       string `json:"Status"`
	} `json:"AutoScalingConfigurationSummary"`
	SourceConfiguration *struct {
		ImageRepository *struct {
			ImageIdentifier string `json:"ImageIdentifier"`
		} `json:"ImageRepository"`
	} `json:"SourceConfiguration"`
}

var appRunnerArnPattern = regexp.MustCompile(`^arn:aws(?:-us-gov)?:apprunner:([a-z]{2}(?:-[a-z]+)+-[0-9]{1,2}):[0-9]{12}:service/[A-Za-z0-9_-]{1,64}/[0-9a-fA-F]{16,64}$`)

func validAppRunnerArn(id wire.CloudInstanceID, region string) bool {
	m := appRunnerArnPattern.FindStringSubmatch(string(id))
	return m != nil && m[1] == region
}

func (r *appRunnerAdapter) call(ctx context.Context, a account, op string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return core.Failed("the request to %s could not be made", r.vendor)
	}
	resp, err := r.post(ctx, a, "application/x-amz-json-1.0", http.Header{"X-Amz-Target": {appRunnerTarget + op}}, body)
	if err != nil {
		return err
	}
	if !resp.OK() {
		return r.vendorError(resp)
	}
	if out != nil {
		return resp.JSON(out)
	}
	return nil
}

func (r *appRunnerAdapter) vendorError(resp *core.Response) error {
	var e struct {
		Type     string `json:"__type"`
		Code     string `json:"code"`
		Message  string `json:"message"`
		Message2 string `json:"Message"`
	}
	_ = json.Unmarshal(resp.Body, &e)
	typ := e.Type
	if typ == "" {
		typ = resp.Header.Get("X-Amzn-Errortype")
	}
	if i := strings.LastIndexByte(typ, '#'); i >= 0 {
		typ = typ[i+1:]
	}
	if i := strings.IndexByte(typ, ':'); i >= 0 {
		typ = typ[:i]
	}
	text := e.Message
	if text == "" {
		text = e.Message2
	}
	text = r.clean(text)
	if typ == "" {
		return core.StatusError(r.vendor, resp.Status, text)
	}
	msg := r.vendor + " " + typ
	if text != "" {
		msg += ": " + text
	}
	lower := strings.ToLower(text)
	switch {
	case typ == "ResourceNotFoundException":
		return core.NotFound("%s", msg)
	case typ == "AccessDeniedException", typ == "UnauthenticatedException", typ == "UnrecognizedClientException",
		typ == "InvalidSignatureException", typ == "ExpiredTokenException", typ == "IncompleteSignature",
		typ == "MissingAuthenticationToken":
		return core.NotSignedIn("%s", msg)
	case typ == "InvalidStateException":
		return core.InvalidState("%s", msg)
	case typ == "InvalidRequestException" && aboutAppRunnerState(lower):
		return core.InvalidState("%s", msg)
	case typ == "ThrottlingException", typ == "TooManyRequestsException":
		return core.RateLimited("%s", msg)
	case typ == "ServiceQuotaExceededException":
		return core.Capacity("%s", msg)
	}
	if resp.Status == http.StatusBadRequest {
		return core.Failed("%s", msg)
	}
	return core.StatusError(r.vendor, resp.Status, typ+": "+text)
}

func aboutAppRunnerState(lower string) bool {
	for _, w := range []string{"paused", "running", "operation in progress", "invalid state", "already", "cannot be"} {
		if strings.Contains(lower, w) {
			return true
		}
	}
	return false
}

// Instances lists App Runner services across all configured profiles and regions.
func (r *appRunnerAdapter) Instances(ctx context.Context) ([]wire.CloudInstance, []string, error) {
	loc := core.Locale(ctx)
	return r.eachAccount(ctx, func(ctx context.Context, a account) ([]wire.CloudInstance, error) {
		var out []wire.CloudInstance
		token := ""
		for {
			in := map[string]any{"MaxResults": 20}
			if token != "" {
				in["NextToken"] = token
			}
			var res struct {
				ServiceSummaryList []arServiceSummary `json:"ServiceSummaryList"`
				NextToken          string             `json:"NextToken"`
			}
			if err := r.call(ctx, a, "ListServices", in, &res); err != nil {
				return nil, err
			}
			for _, s := range res.ServiceSummaryList {
				if s.ServiceArn == "" {
					continue
				}
				out = append(out, r.toInstance(loc, a, arService{
					ServiceName: s.ServiceName,
					ServiceID:   s.ServiceID,
					ServiceArn:  s.ServiceArn,
					ServiceURL:  s.ServiceURL,
					Status:      s.Status,
				}))
			}
			if res.NextToken == "" || res.NextToken == token || len(out) >= listCap {
				return out, nil
			}
			token = res.NextToken
		}
	})
}

// Instance describes one App Runner service now.
func (r *appRunnerAdapter) Instance(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, instanceBudget)
	defer cancel()
	loc := core.Locale(ctx)
	a, err := r.account(loc, ref.Account)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	if !validAppRunnerArn(ref.ID, a.region) {
		return wire.CloudInstance{}, noInstance(loc, r.vendor, ref.ID)
	}
	var res struct {
		Service *arService `json:"Service"`
	}
	if err := r.call(ctx, a, "DescribeService", map[string]string{"ServiceArn": string(ref.ID)}, &res); err != nil {
		return wire.CloudInstance{}, err
	}
	if res.Service == nil || res.Service.ServiceArn != string(ref.ID) {
		return wire.CloudInstance{}, noInstance(loc, r.vendor, ref.ID)
	}
	return r.toInstance(loc, a, *res.Service), nil
}

func appRunnerConsoleURL(region, arn string) string {
	if govCloud(region) || !regionPattern.MatchString(region) {
		return ""
	}
	return "https://" + region + ".console.aws.amazon.com/apprunner/home?region=" + region +
		"#/services/dashboard?service_arn=" + url.QueryEscape(arn)
}

func normalizeAppRunnerURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	return core.HTTPSURL(raw, 512)
}

func (r *appRunnerAdapter) toInstance(loc string, a account, s arService) wire.CloudInstance {
	out := wire.CloudInstance{
		Account:     wire.CloudAccountID(a.name()),
		ID:          wire.CloudInstanceID(s.ServiceArn),
		DisplayName: s.ServiceName,
		Region:      a.region,
		ObservedAt:  r.now(),
	}
	var power []wire.CloudActionKind
	var custom []wire.CloudCustomActionID
	var details []string
	switch s.Status {
	case "RUNNING":
		out.State = wire.CloudInstanceStateRunning
		power = []wire.CloudActionKind{wire.CloudActionKindStop, wire.CloudActionKindReboot}
		custom = []wire.CloudCustomActionID{"redeploy"}
		details = append(details, core.T(loc, "Running", "运行中"))
	case "PAUSED":
		out.State = wire.CloudInstanceStateStopped
		power = []wire.CloudActionKind{wire.CloudActionKindStart}
		details = append(details, core.T(loc, "Paused", "已暂停"))
	case "OPERATION_IN_PROGRESS":
		out.State = wire.CloudInstanceStateStarting
		details = append(details, core.T(loc, "Operation in progress", "操作进行中"))
	case "DELETED":
		out.State = wire.CloudInstanceStateTerminated
		details = append(details, core.T(loc, "Deleted", "已删除"))
	case "CREATE_FAILED", "DELETE_FAILED":
		out.State = wire.CloudInstanceStateUnknown
		details = append(details, core.T(loc, "AWS App Runner reports "+s.Status, "AWS App Runner 报告状态："+s.Status))
	default:
		out.State = wire.CloudInstanceStateUnknown
		if s.Status != "" {
			details = append(details, core.T(loc, "AWS App Runner reports "+s.Status, "AWS App Runner 报告状态："+s.Status))
		}
	}
	if u := normalizeAppRunnerURL(s.ServiceURL); u != "" {
		details = append(details, u)
	}
	out.StateDetail = strings.Join(details, " · ")

	spec := wire.CloudSpec{}
	if ic := s.InstanceConfiguration; ic != nil {
		spec.Cpu = parseAppRunnerCPU(ic.Cpu)
		spec.MemoryMb = parseAppRunnerMemoryMB(ic.Memory)
		if ic.Cpu != "" || ic.Memory != "" {
			spec.Size = strings.TrimSpace(ic.Cpu + " / " + ic.Memory)
		}
	}
	if s.SourceConfiguration != nil && s.SourceConfiguration.ImageRepository != nil {
		spec.OS = s.SourceConfiguration.ImageRepository.ImageIdentifier
	}
	if spec != (wire.CloudSpec{}) {
		out.Spec = &spec
	}
	out.ConsoleURL = appRunnerConsoleURL(a.region, s.ServiceArn)
	out.Actions = actionsFor(power, false, false, out.ConsoleURL != "" && out.State != wire.CloudInstanceStateTerminated)
	out.CustomActions = custom
	return out
}

// Action pauses, resumes or triggers a deployment for an App Runner service.
func (r *appRunnerAdapter) Action(ctx context.Context, act core.Action) (wire.CloudActionResult, error) {
	ctx, cancel := context.WithTimeout(ctx, actionBudget)
	defer cancel()
	var op, msg string
	switch {
	case act.Kind == wire.CloudActionKindStart:
		op = "ResumeService"
		msg = core.T(act.Locale, "Resumed the AWS App Runner service.", "已恢复 AWS App Runner 服务。")
	case act.Kind == wire.CloudActionKindStop:
		op = "PauseService"
		msg = core.T(act.Locale, "Paused the AWS App Runner service.", "已暂停 AWS App Runner 服务。")
	case act.Kind == wire.CloudActionKindReboot || (act.Kind == wire.CloudActionKindCustom && act.Custom == "redeploy"):
		op = "StartDeployment"
		msg = core.T(act.Locale, "Started a new AWS App Runner deployment.", "已触发新的 AWS App Runner 部署。")
	default:
		return wire.CloudActionResult{}, core.Unsupported("%s", core.T(act.Locale,
			"AWS App Runner does not offer this action.", "AWS App Runner 不支持这个操作。"))
	}
	a, err := r.account(act.Locale, act.Ref.Account)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	if !validAppRunnerArn(act.Ref.ID, a.region) {
		return wire.CloudActionResult{}, noInstance(act.Locale, r.vendor, act.Ref.ID)
	}
	var res struct {
		OperationID string `json:"OperationId"`
	}
	if err := r.call(ctx, a, op, map[string]string{"ServiceArn": string(act.Ref.ID)}, &res); err != nil {
		return wire.CloudActionResult{}, err
	}
	return wire.CloudActionResult{Status: wire.CloudActionStatusAccepted, Message: msg}, nil
}

// Snapshots is unsupported on AWS App Runner.
func (r *appRunnerAdapter) Snapshots(ctx context.Context, _ wire.CloudInstanceRef) ([]wire.CloudSnapshot, error) {
	return nil, core.Unsupported("%s", core.T(core.Locale(ctx),
		"AWS App Runner does not have instance snapshots.", "AWS App Runner 不支持实例快照。"))
}

func parseAppRunnerCPU(s string) float64 {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0
	}
	if strings.HasSuffix(s, "vcpu") {
		v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, "vcpu")), 64)
		if err != nil || v < 0 {
			return 0
		}
		return v
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 {
		return 0
	}
	if v >= 128 {
		return v / 1024
	}
	return v
}

func parseAppRunnerMemoryMB(s string) int64 {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0
	}
	if strings.HasSuffix(s, "gb") {
		v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, "gb")), 64)
		if err != nil || v < 0 {
			return 0
		}
		return int64(v*1024 + 0.5)
	}
	if strings.HasSuffix(s, "mb") {
		v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, "mb")), 64)
		if err != nil || v < 0 {
			return 0
		}
		return int64(v + 0.5)
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 {
		return 0
	}
	return int64(v + 0.5)
}
