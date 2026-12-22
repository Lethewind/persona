package gcp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/core"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Cloud Run Admin API v2 defaults.
const (
	DefaultRunBase     = "https://run.googleapis.com/v2"
	cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"
	runVendor          = "Google Cloud Run"
)

// CloudRunConfig sets the Cloud Run adapter up.
type CloudRunConfig struct {
	// ServiceAccounts is the secret: one service-account JSON key, a JSON array of keys, or keys one after another.
	ServiceAccounts string
	// Projects are more projects to read with the first key.
	Projects []string
	// Regions are the Cloud Run locations to list (e.g. "us-central1" or "-" for all regions). When empty, Cloud Run
	// is not configured.
	Regions []string
	// HTTP is the client (core.NewHTTPClient when nil).
	HTTP *http.Client
	// Now is the clock (time.Now when nil).
	Now func() time.Time
	// RunBase is the Cloud Run v2 API root (DefaultRunBase when empty). Tests and overrides only.
	RunBase string
	// TokenURL is the OAuth2 token endpoint (DefaultTokenURL when empty). Tests and overrides only.
	TokenURL string
}

type runAdapter struct {
	*oauthClient
	regions []string
}

var (
	runRegionRe    = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	runServiceRe   = regexp.MustCompile(`^projects/([^/]+)/locations/([a-z]+-[a-z]+[0-9]+)/services/([a-z]([-a-z0-9]{0,61}[a-z0-9])?)$`)
	runJobRe       = regexp.MustCompile(`^projects/([^/]+)/locations/([a-z]+-[a-z]+[0-9]+)/jobs/([a-z]([-a-z0-9]{0,61}[a-z0-9])?)$`)
	runExecutionRe = regexp.MustCompile(`^projects/([^/]+)/locations/([a-z]+-[a-z]+[0-9]+)/jobs/([a-z]([-a-z0-9]{0,61}[a-z0-9])?)/executions/([a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)$`)
)

// NewCloudRun is the Cloud Run (Services + Jobs) adapter for cfg.
func NewCloudRun(cfg CloudRunConfig) (core.Adapter, error) {
	regions := core.CleanList(cfg.Regions)
	if len(regions) == 0 {
		return nil, core.NotSignedIn("Cloud Run is not configured: no Cloud Run regions are set.")
	}
	wildcard := false
	for _, r := range regions {
		if r == "-" {
			wildcard = true
			continue
		}
		if !runRegionRe.MatchString(r) {
			return nil, core.Failed("%q is not a valid Google Cloud Run region", core.OneLine(r, 0))
		}
	}
	if wildcard {
		regions = []string{"-"}
	}
	c, err := newOAuthClient(cfg.ServiceAccounts, cfg.Projects, cfg.HTTP, cfg.Now,
		cfg.RunBase, DefaultRunBase, cfg.TokenURL, cloudPlatformScope, runVendor)
	if err != nil {
		return nil, err
	}
	return &runAdapter{oauthClient: c, regions: regions}, nil
}

// Cloud Run Admin API v2 JSON types.

type runCondition struct {
	Type    string `json:"type"`
	State   string `json:"state"`
	Message string `json:"message"`
	Reason  string `json:"reason"`
}

type runContainer struct {
	Image     string `json:"image"`
	Resources *struct {
		Limits map[string]string `json:"limits"`
	} `json:"resources"`
}

type runService struct {
	Name                  string         `json:"name"`
	URI                   string         `json:"uri"`
	URLs                  []string       `json:"urls"`
	Ingress               string         `json:"ingress"`
	LatestReadyRevision   string         `json:"latestReadyRevision"`
	LatestCreatedRevision string         `json:"latestCreatedRevision"`
	Reconciling           bool           `json:"reconciling"`
	DeleteTime            string         `json:"deleteTime"`
	TerminalCondition     *runCondition  `json:"terminalCondition"`
	Conditions            []runCondition `json:"conditions"`
	Scaling               *struct {
		MinInstanceCount    int    `json:"minInstanceCount"`
		ScalingMode         string `json:"scalingMode"`
		ManualInstanceCount int    `json:"manualInstanceCount"`
	} `json:"scaling"`
	Template *struct {
		Revision    string            `json:"revision"`
		Annotations map[string]string `json:"annotations"`
		Scaling     *struct {
			MinInstanceCount int `json:"minInstanceCount"`
			MaxInstanceCount int `json:"maxInstanceCount"`
		} `json:"scaling"`
		Containers []runContainer `json:"containers"`
	} `json:"template"`
}

type runExecutionRef struct {
	Name             string `json:"name"`
	CreateTime       string `json:"createTime"`
	CompletionTime   string `json:"completionTime"`
	CompletionStatus string `json:"completionStatus"`
}

type runJob struct {
	Name                   string           `json:"name"`
	Reconciling            bool             `json:"reconciling"`
	DeleteTime             string           `json:"deleteTime"`
	TerminalCondition      *runCondition    `json:"terminalCondition"`
	ExecutionCount         int64            `json:"executionCount"`
	LatestCreatedExecution *runExecutionRef `json:"latestCreatedExecution"`
	Template               *struct {
		TaskCount int `json:"taskCount"`
		Template  *struct {
			Containers []runContainer `json:"containers"`
		} `json:"template"`
	} `json:"template"`
}

type runOpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
}

type runOperation struct {
	Name  string      `json:"name"`
	Done  bool        `json:"done"`
	Error *runOpError `json:"error"`
}

func (a *runAdapter) opError(loc string, op *runOperation) error {
	if op == nil || op.Error == nil {
		return nil
	}
	status := http.StatusBadRequest
	switch op.Error.Code {
	case 3: // INVALID_ARGUMENT
		status = http.StatusBadRequest
	case 5: // NOT_FOUND
		status = http.StatusNotFound
	case 6: // ALREADY_EXISTS
		status = http.StatusConflict
	case 7: // PERMISSION_DENIED
		status = http.StatusForbidden
	case 8: // RESOURCE_EXHAUSTED
		status = http.StatusTooManyRequests
	case 9: // FAILED_PRECONDITION
		status = http.StatusPreconditionFailed
	case 10: // ABORTED
		status = http.StatusConflict
	case 16: // UNAUTHENTICATED
		status = http.StatusUnauthorized
	}
	reasons := []string{op.Error.Status}
	e := classifyFor(a.vendor, loc, status, reasons, a.scrub(core.OneLine(op.Error.Message, 0)))
	e.Transient = false
	return e
}

func runServicePath(project, region, name string) string {
	return "projects/" + seg(project) + "/locations/" + seg(region) + "/services/" + seg(name)
}

func runJobPath(project, region, name string) string {
	return "projects/" + seg(project) + "/locations/" + seg(region) + "/jobs/" + seg(name)
}

func (a *runAdapter) resolve(loc string, ref wire.CloudInstanceRef) (acc *account, kind, region, name string, err error) {
	acc = a.byID[string(ref.Account)]
	if acc == nil {
		return nil, "", "", "", core.NotFound("%s", core.T(loc, "Google Cloud Run: this project is not set up.", "Google Cloud Run：没有设置这个项目。"))
	}
	parts := strings.Split(string(ref.ID), "/")
	if len(parts) != 3 || (parts[0] != "service" && parts[0] != "job") ||
		!runRegionRe.MatchString(parts[1]) || !nameRe.MatchString(parts[2]) {
		return nil, "", "", "", core.NotFound("%s", core.T(loc, "Google Cloud Run: no such service or job.", "Google Cloud Run：没有这个服务或任务。"))
	}
	return acc, parts[0], parts[1], parts[2], nil
}

// Instances lists Cloud Run Services and Jobs across all configured projects and regions.
func (a *runAdapter) Instances(ctx context.Context) ([]wire.CloudInstance, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, listBudget)
	defer cancel()

	type task struct {
		acc    *account
		region string
	}
	var tasks []task
	for _, acc := range a.accounts {
		for _, r := range a.regions {
			tasks = append(tasks, task{acc: acc, region: r})
		}
	}
	type result struct {
		instances []wire.CloudInstance
		partial   bool
		err       error
	}
	results := make([]result, len(tasks))
	var (
		mu    sync.Mutex
		total int
		wg    sync.WaitGroup
	)
	sem := make(chan struct{}, parallel)
	loc := core.Locale(ctx)
	full := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return total >= listCap
	}

	for i, tk := range tasks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results[i].err = core.AsError(ctx.Err())
				return
			}
			defer func() { <-sem }()

			svcs, svcPartial, svcErr := a.listServices(ctx, tk.acc, tk.region, full)
			if svcErr == nil {
				for idx := range svcs {
					if in, ok := a.serviceToInstance(loc, tk.acc.project, &svcs[idx]); ok {
						results[i].instances = append(results[i].instances, in)
					}
				}
				mu.Lock()
				total += len(svcs)
				mu.Unlock()
			}
			jobs, jobPartial, jobErr := a.listJobs(ctx, tk.acc, tk.region, full)
			if jobErr == nil {
				for idx := range jobs {
					if in, ok := a.jobToInstance(loc, tk.acc.project, &jobs[idx]); ok {
						results[i].instances = append(results[i].instances, in)
					}
				}
				mu.Lock()
				total += len(jobs)
				mu.Unlock()
			}
			if svcErr != nil && jobErr != nil {
				results[i].err = svcErr
				return
			}
			if svcErr != nil || jobErr != nil || svcPartial || jobPartial {
				results[i].partial = true
			}
		}()
	}
	wg.Wait()

	var out []wire.CloudInstance
	var problems []string
	var firstErr error
	failed := 0
	for i, r := range results {
		label := tasks[i].acc.project
		if tasks[i].region != "-" {
			label += "/" + tasks[i].region
		}
		if r.err != nil {
			failed++
			if firstErr == nil {
				firstErr = r.err
			}
			problems = append(problems, label)
			continue
		}
		if r.partial {
			problems = append(problems, label)
		}
		out = append(out, r.instances...)
	}
	if failed == len(tasks) && firstErr != nil {
		return nil, nil, firstErr
	}
	if len(out) > listCap {
		out = out[:listCap]
	}
	return out, problems, nil
}

func (a *runAdapter) listServices(ctx context.Context, acc *account, region string, full func() bool) ([]runService, bool, error) {
	var out []runService
	partial := false
	q := url.Values{"pageSize": {"100"}}
	for page := 0; page < maxPages && !full(); page++ {
		var ans struct {
			Services      []runService `json:"services"`
			NextPageToken string       `json:"nextPageToken"`
			Unreachable   []string     `json:"unreachable"`
		}
		if err := a.call(ctx, acc, http.MethodGet, "projects/"+seg(acc.project)+"/locations/"+seg(region)+"/services", q, nil, &ans); err != nil {
			return nil, false, err
		}
		out = append(out, ans.Services...)
		if len(ans.Unreachable) > 0 {
			partial = true
		}
		if ans.NextPageToken == "" {
			break
		}
		q.Set("pageToken", ans.NextPageToken)
	}
	return out, partial, nil
}

func (a *runAdapter) listJobs(ctx context.Context, acc *account, region string, full func() bool) ([]runJob, bool, error) {
	var out []runJob
	partial := false
	q := url.Values{"pageSize": {"100"}}
	for page := 0; page < maxPages && !full(); page++ {
		var ans struct {
			Jobs          []runJob `json:"jobs"`
			NextPageToken string   `json:"nextPageToken"`
			Unreachable   []string `json:"unreachable"`
		}
		if err := a.call(ctx, acc, http.MethodGet, "projects/"+seg(acc.project)+"/locations/"+seg(region)+"/jobs", q, nil, &ans); err != nil {
			return nil, false, err
		}
		out = append(out, ans.Jobs...)
		if len(ans.Unreachable) > 0 {
			partial = true
		}
		if ans.NextPageToken == "" {
			break
		}
		q.Set("pageToken", ans.NextPageToken)
	}
	return out, partial, nil
}

// Instance reads one Cloud Run Service or Job now.
func (a *runAdapter) Instance(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, instanceBudget)
	defer cancel()
	loc := core.Locale(ctx)
	acc, kind, region, name, err := a.resolve(loc, ref)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	switch kind {
	case "service":
		svc, err := a.getService(ctx, acc, region, name)
		if err != nil {
			return wire.CloudInstance{}, err
		}
		in, ok := a.serviceToInstance(loc, acc.project, &svc)
		if !ok {
			return wire.CloudInstance{}, core.Failed("%s", core.T(loc, "Google Cloud Run answered without the service.", "Google Cloud Run 的回答里没有这个服务。"))
		}
		return in, nil
	case "job":
		job, err := a.getJob(ctx, acc, region, name)
		if err != nil {
			return wire.CloudInstance{}, err
		}
		in, ok := a.jobToInstance(loc, acc.project, &job)
		if !ok {
			return wire.CloudInstance{}, core.Failed("%s", core.T(loc, "Google Cloud Run answered without the job.", "Google Cloud Run 的回答里没有这个任务。"))
		}
		return in, nil
	}
	return wire.CloudInstance{}, core.NotFound("%s", core.T(loc, "Google Cloud Run: no such service or job.", "Google Cloud Run：没有这个服务或任务。"))
}

func (a *runAdapter) getService(ctx context.Context, acc *account, region, name string) (runService, error) {
	var svc runService
	if err := a.call(ctx, acc, http.MethodGet, runServicePath(acc.project, region, name), nil, nil, &svc); err != nil {
		return runService{}, err
	}
	if svc.Name == "" {
		return runService{}, core.Failed("%s", core.T(core.Locale(ctx), "Google Cloud Run answered without the service.", "Google Cloud Run 的回答里没有这个服务。"))
	}
	return svc, nil
}

func (a *runAdapter) getJob(ctx context.Context, acc *account, region, name string) (runJob, error) {
	var job runJob
	if err := a.call(ctx, acc, http.MethodGet, runJobPath(acc.project, region, name), nil, nil, &job); err != nil {
		return runJob{}, err
	}
	if job.Name == "" {
		return runJob{}, core.Failed("%s", core.T(core.Locale(ctx), "Google Cloud Run answered without the job.", "Google Cloud Run 的回答里没有这个任务。"))
	}
	return job, nil
}

// Action runs a standard or custom Cloud Run operation on a Service or Job.
func (a *runAdapter) Action(ctx context.Context, act core.Action) (wire.CloudActionResult, error) {
	ctx, cancel := context.WithTimeout(ctx, actionBudget)
	defer cancel()
	acc, kind, region, name, err := a.resolve(act.Locale, act.Ref)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	switch kind {
	case "service":
		return a.serviceAction(ctx, acc, region, name, act)
	case "job":
		return a.jobAction(ctx, acc, region, name, act)
	}
	return wire.CloudActionResult{}, core.NotFound("%s", core.T(act.Locale, "Google Cloud Run: no such service or job.", "Google Cloud Run：没有这个服务或任务。"))
}

func (a *runAdapter) serviceAction(ctx context.Context, acc *account, region, name string, act core.Action) (wire.CloudActionResult, error) {
	switch {
	case act.Kind == wire.CloudActionKindReboot:
		return a.restartService(ctx, acc, region, name, act)
	case act.Kind == wire.CloudActionKindStop || (act.Kind == wire.CloudActionKindCustom && act.Custom == "scale_zero"):
		return a.scaleService(ctx, acc, region, name, 0, act)
	case act.Kind == wire.CloudActionKindStart || (act.Kind == wire.CloudActionKindCustom && act.Custom == "scale_warm"):
		return a.scaleService(ctx, acc, region, name, 1, act)
	default:
		return wire.CloudActionResult{}, core.Unsupported("%s", core.T(act.Locale,
			"Google Cloud Run services do not offer this action.", "Google Cloud Run 服务不支持这个操作。"))
	}
}

func (a *runAdapter) restartService(ctx context.Context, acc *account, region, name string, act core.Action) (wire.CloudActionResult, error) {
	svc, err := a.getService(ctx, acc, region, name)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	if svc.DeleteTime != "" {
		return wire.CloudActionResult{}, core.InvalidState("%s", core.T(act.Locale,
			"Google Cloud Run: this service is being deleted.", "Google Cloud Run：这个服务正在删除。"))
	}
	annotations := map[string]string{}
	if svc.Template != nil {
		for k, v := range svc.Template.Annotations {
			annotations[k] = v
		}
	}
	annotations["persona.nwverse.dev/restart-request"] = requestUUID(act)
	tpl := map[string]any{"annotations": annotations}
	mask := []string{"template.annotations"}
	if svc.Template != nil && svc.Template.Revision != "" {
		tpl["revision"] = ""
		mask = append(mask, "template.revision")
	}
	q := url.Values{"updateMask": {strings.Join(mask, ",")}}
	var op runOperation
	if err := a.call(ctx, acc, http.MethodPatch, runServicePath(acc.project, region, name), q, map[string]any{"template": tpl}, &op); err != nil {
		return wire.CloudActionResult{}, err
	}
	if err := a.opError(act.Locale, &op); err != nil {
		return wire.CloudActionResult{}, err
	}
	status := wire.CloudActionStatusAccepted
	if op.Done {
		status = wire.CloudActionStatusDone
	}
	return wire.CloudActionResult{
		Status:  status,
		Message: core.T(act.Locale, "Triggered a new Cloud Run revision.", "已触发新的 Cloud Run 修订版本。"),
	}, nil
}

func (a *runAdapter) scaleService(ctx context.Context, acc *account, region, name string, minCount int, act core.Action) (wire.CloudActionResult, error) {
	svc, err := a.getService(ctx, acc, region, name)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	if svc.DeleteTime != "" {
		return wire.CloudActionResult{}, core.InvalidState("%s", core.T(act.Locale,
			"Google Cloud Run: this service is being deleted.", "Google Cloud Run：这个服务正在删除。"))
	}
	body := map[string]any{}
	var masks []string
	if svc.Scaling != nil && strings.EqualFold(svc.Scaling.ScalingMode, "MANUAL") {
		body["scaling"] = map[string]any{"manualInstanceCount": minCount}
		masks = append(masks, "scaling.manual_instance_count")
	} else {
		tplScaling := map[string]any{"minInstanceCount": minCount}
		masks = append(masks, "template.scaling.min_instance_count")
		if minCount > 0 && svc.Template != nil && svc.Template.Scaling != nil &&
			svc.Template.Scaling.MaxInstanceCount > 0 && svc.Template.Scaling.MaxInstanceCount < minCount {
			tplScaling["maxInstanceCount"] = minCount
			masks = append(masks, "template.scaling.max_instance_count")
		}
		body["template"] = map[string]any{"scaling": tplScaling}
		if svc.Scaling != nil && svc.Scaling.MinInstanceCount != 0 && minCount == 0 {
			body["scaling"] = map[string]any{"minInstanceCount": 0}
			masks = append(masks, "scaling.min_instance_count")
		}
	}
	q := url.Values{"updateMask": {strings.Join(masks, ",")}}
	var op runOperation
	if err := a.call(ctx, acc, http.MethodPatch, runServicePath(acc.project, region, name), q, body, &op); err != nil {
		return wire.CloudActionResult{}, err
	}
	if err := a.opError(act.Locale, &op); err != nil {
		return wire.CloudActionResult{}, err
	}
	status := wire.CloudActionStatusAccepted
	if op.Done {
		status = wire.CloudActionStatusDone
	}
	msg := core.T(act.Locale, "Scaled Cloud Run service minimum instances to 0.", "已将 Cloud Run 服务最小实例数缩容至 0。")
	if minCount > 0 {
		msg = core.T(act.Locale, fmt.Sprintf("Set Cloud Run service minimum instances to %d.", minCount),
			fmt.Sprintf("已将 Cloud Run 服务最小实例数设置为 %d。", minCount))
	}
	return wire.CloudActionResult{Status: status, Message: msg}, nil
}

func (a *runAdapter) jobAction(ctx context.Context, acc *account, region, name string, act core.Action) (wire.CloudActionResult, error) {
	switch {
	case act.Kind == wire.CloudActionKindStart || (act.Kind == wire.CloudActionKindCustom && act.Custom == "run_job"):
		var op runOperation
		if err := a.call(ctx, acc, http.MethodPost, runJobPath(acc.project, region, name)+":run", nil, map[string]any{}, &op); err != nil {
			return wire.CloudActionResult{}, err
		}
		if err := a.opError(act.Locale, &op); err != nil {
			return wire.CloudActionResult{}, err
		}
		status := wire.CloudActionStatusAccepted
		if op.Done {
			status = wire.CloudActionStatusDone
		}
		return wire.CloudActionResult{
			Status:  status,
			Message: core.T(act.Locale, "Started a new Cloud Run job execution.", "已触发新的 Cloud Run 任务执行。"),
		}, nil
	case act.Kind == wire.CloudActionKindStop:
		job, err := a.getJob(ctx, acc, region, name)
		if err != nil {
			return wire.CloudActionResult{}, err
		}
		if job.LatestCreatedExecution == nil || !isExecutionActive(job.LatestCreatedExecution) {
			return wire.CloudActionResult{}, core.InvalidState("%s", core.T(act.Locale,
				"Google Cloud Run: no job execution is currently running.", "Google Cloud Run：当前没有正在运行的任务执行。"))
		}
		m := runExecutionRe.FindStringSubmatch(job.LatestCreatedExecution.Name)
		if m == nil || m[1] != acc.project || m[2] != region || m[3] != name {
			return wire.CloudActionResult{}, core.Failed("%s", core.T(act.Locale,
				"Google Cloud Run: could not identify the running execution.", "Google Cloud Run：无法识别正在运行的任务执行。"))
		}
		execPath := runJobPath(acc.project, region, name) + "/executions/" + seg(m[5]) + ":cancel"
		var op runOperation
		if err := a.call(ctx, acc, http.MethodPost, execPath, nil, map[string]any{}, &op); err != nil {
			return wire.CloudActionResult{}, err
		}
		if err := a.opError(act.Locale, &op); err != nil {
			return wire.CloudActionResult{}, err
		}
		status := wire.CloudActionStatusAccepted
		if op.Done {
			status = wire.CloudActionStatusDone
		}
		return wire.CloudActionResult{
			Status:  status,
			Message: core.T(act.Locale, "Cancelled the running Cloud Run job execution.", "已取消正在运行的 Cloud Run 任务执行。"),
		}, nil
	default:
		return wire.CloudActionResult{}, core.Unsupported("%s", core.T(act.Locale,
			"Google Cloud Run jobs do not offer this action.", "Google Cloud Run 任务不支持这个操作。"))
	}
}

// Snapshots is unsupported on Cloud Run.
func (a *runAdapter) Snapshots(ctx context.Context, _ wire.CloudInstanceRef) ([]wire.CloudSnapshot, error) {
	return nil, core.Unsupported("%s", core.T(core.Locale(ctx),
		"Google Cloud Run does not have instance snapshots.", "Google Cloud Run 不支持实例快照。"))
}

// Mapping helpers.

func (a *runAdapter) serviceToInstance(loc, project string, svc *runService) (wire.CloudInstance, bool) {
	m := runServiceRe.FindStringSubmatch(svc.Name)
	if m == nil {
		return wire.CloudInstance{}, false
	}
	region, name := m[2], m[3]
	in := wire.CloudInstance{
		Account:     wire.CloudAccountID(project),
		ID:          wire.CloudInstanceID("service/" + region + "/" + name),
		DisplayName: name,
		Region:      region,
		ObservedAt:  a.now(),
	}

	minInst, maxInst, manualMode := serviceScaling(svc)
	var statusLabel string
	switch {
	case svc.DeleteTime != "":
		in.State = wire.CloudInstanceStateTerminated
		statusLabel = core.T(loc, "Service · Deleting", "服务 · 删除中")
	case svc.Reconciling || (svc.TerminalCondition != nil && (svc.TerminalCondition.State == "CONDITION_RECONCILING" || svc.TerminalCondition.State == "CONDITION_PENDING")):
		in.State = wire.CloudInstanceStateStarting
		statusLabel = core.T(loc, "Service · Reconciling", "服务 · 部署中")
	case svc.TerminalCondition != nil && svc.TerminalCondition.State == "CONDITION_FAILED":
		in.State = wire.CloudInstanceStateStopped
		statusLabel = core.T(loc, "Service · Failed", "服务 · 失败")
		if msg := a.scrub(core.OneLine(svc.TerminalCondition.Message, 120)); msg != "" {
			statusLabel += ": " + msg
		}
	case manualMode && minInst == 0:
		in.State = wire.CloudInstanceStateStopped
		statusLabel = core.T(loc, "Service · Stopped", "服务 · 已停止")
	case svc.TerminalCondition == nil || svc.TerminalCondition.State == "CONDITION_SUCCEEDED":
		in.State = wire.CloudInstanceStateRunning
		statusLabel = core.T(loc, "Service · Ready", "服务 · 就绪")
	default:
		in.State = wire.CloudInstanceStateUnknown
		statusLabel = core.T(loc, "Service · "+svc.TerminalCondition.State, "服务 · "+svc.TerminalCondition.State)
	}

	var details []string
	details = append(details, statusLabel)
	if rev := lastSegment(svc.LatestReadyRevision); rev != "" {
		details = append(details, "rev="+rev)
	} else if rev := lastSegment(svc.LatestCreatedRevision); rev != "" {
		details = append(details, "rev="+rev)
	}
	serviceURL := core.HTTPSURL(svc.URI, 512)
	if serviceURL == "" {
		for _, u := range svc.URLs {
			if serviceURL = core.HTTPSURL(u, 512); serviceURL != "" {
				break
			}
		}
	}
	if serviceURL != "" {
		details = append(details, serviceURL)
	}
	if ing := shortIngress(svc.Ingress); ing != "" {
		details = append(details, "ingress="+ing)
	}
	if manualMode {
		details = append(details, fmt.Sprintf("manual=%d", minInst))
	} else if maxInst > 0 {
		details = append(details, fmt.Sprintf("min=%d max=%d", minInst, maxInst))
	} else {
		details = append(details, fmt.Sprintf("min=%d", minInst))
	}
	in.StateDetail = strings.Join(details, " · ")

	var containers []runContainer
	if svc.Template != nil {
		containers = svc.Template.Containers
	}
	if spec := runContainerSpec("Cloud Run Service", containers); spec != nil {
		in.Spec = spec
	}
	if projectRe.MatchString(project) {
		in.ConsoleURL = "https://console.cloud.google.com/run/detail/" + seg(region) + "/" + seg(name) + "/metrics?" +
			url.Values{"project": {project}}.Encode()
	}

	switch in.State {
	case wire.CloudInstanceStateRunning:
		if minInst > 0 {
			in.Actions = []wire.CloudActionKind{wire.CloudActionKindStop, wire.CloudActionKindReboot, wire.CloudActionKindSyncIp}
			in.CustomActions = []wire.CloudCustomActionID{"scale_zero"}
		} else {
			in.Actions = []wire.CloudActionKind{wire.CloudActionKindReboot, wire.CloudActionKindSyncIp}
			in.CustomActions = []wire.CloudCustomActionID{"scale_warm"}
		}
	case wire.CloudInstanceStateStopped:
		in.Actions = []wire.CloudActionKind{wire.CloudActionKindStart, wire.CloudActionKindReboot, wire.CloudActionKindSyncIp}
		in.CustomActions = []wire.CloudCustomActionID{"scale_warm"}
	case wire.CloudInstanceStateTerminated:
		in.Actions = []wire.CloudActionKind{wire.CloudActionKindSyncIp}
	default:
		in.Actions = []wire.CloudActionKind{wire.CloudActionKindSyncIp}
	}
	if in.ConsoleURL != "" && in.State != wire.CloudInstanceStateTerminated {
		in.Actions = append(in.Actions, wire.CloudActionKindConsole)
	}
	return in, true
}

func (a *runAdapter) jobToInstance(loc, project string, job *runJob) (wire.CloudInstance, bool) {
	m := runJobRe.FindStringSubmatch(job.Name)
	if m == nil {
		return wire.CloudInstance{}, false
	}
	region, name := m[2], m[3]
	in := wire.CloudInstance{
		Account:     wire.CloudAccountID(project),
		ID:          wire.CloudInstanceID("job/" + region + "/" + name),
		DisplayName: name,
		Region:      region,
		ObservedAt:  a.now(),
	}

	var statusLabel string
	switch {
	case job.DeleteTime != "":
		in.State = wire.CloudInstanceStateTerminated
		statusLabel = core.T(loc, "Job · Deleting", "任务 · 删除中")
	case job.Reconciling:
		in.State = wire.CloudInstanceStateStarting
		statusLabel = core.T(loc, "Job · Reconciling", "任务 · 更新中")
	case job.LatestCreatedExecution != nil && isExecutionActive(job.LatestCreatedExecution):
		if job.LatestCreatedExecution.CompletionStatus == "EXECUTION_PENDING" {
			in.State = wire.CloudInstanceStateStarting
			statusLabel = core.T(loc, "Job · Pending", "任务 · 等待执行")
		} else {
			in.State = wire.CloudInstanceStateRunning
			statusLabel = core.T(loc, "Job · Running", "任务 · 运行中")
		}
	case job.TerminalCondition != nil && job.TerminalCondition.State == "CONDITION_FAILED":
		in.State = wire.CloudInstanceStateStopped
		statusLabel = core.T(loc, "Job · Failed", "任务 · 失败")
		if msg := a.scrub(core.OneLine(job.TerminalCondition.Message, 120)); msg != "" {
			statusLabel += ": " + msg
		}
	default:
		in.State = wire.CloudInstanceStateStopped
		statusLabel = core.T(loc, "Job · Ready", "任务 · 就绪")
	}

	var details []string
	details = append(details, statusLabel)
	if ex := job.LatestCreatedExecution; ex != nil && ex.Name != "" {
		execSummary := "last=" + lastSegment(ex.Name)
		if st := shortExecStatus(ex.CompletionStatus); st != "" {
			execSummary += " (" + st + ")"
		}
		details = append(details, execSummary)
	}
	if job.Template != nil && job.Template.TaskCount > 0 {
		details = append(details, fmt.Sprintf("tasks=%d", job.Template.TaskCount))
	}
	in.StateDetail = strings.Join(details, " · ")

	var containers []runContainer
	if job.Template != nil && job.Template.Template != nil {
		containers = job.Template.Template.Containers
	}
	if spec := runContainerSpec("Cloud Run Job", containers); spec != nil {
		in.Spec = spec
	}
	if projectRe.MatchString(project) {
		in.ConsoleURL = "https://console.cloud.google.com/run/jobs/details/" + seg(region) + "/" + seg(name) + "/executions?" +
			url.Values{"project": {project}}.Encode()
	}

	switch in.State {
	case wire.CloudInstanceStateRunning, wire.CloudInstanceStateStarting:
		in.Actions = []wire.CloudActionKind{wire.CloudActionKindStop, wire.CloudActionKindSyncIp}
		in.CustomActions = []wire.CloudCustomActionID{"run_job"}
	case wire.CloudInstanceStateStopped:
		in.Actions = []wire.CloudActionKind{wire.CloudActionKindStart, wire.CloudActionKindSyncIp}
		in.CustomActions = []wire.CloudCustomActionID{"run_job"}
	case wire.CloudInstanceStateTerminated:
		in.Actions = []wire.CloudActionKind{wire.CloudActionKindSyncIp}
	default:
		in.Actions = []wire.CloudActionKind{wire.CloudActionKindSyncIp}
	}
	if in.ConsoleURL != "" && in.State != wire.CloudInstanceStateTerminated {
		in.Actions = append(in.Actions, wire.CloudActionKindConsole)
	}
	return in, true
}

func isExecutionActive(ex *runExecutionRef) bool {
	if ex == nil || ex.Name == "" {
		return false
	}
	switch ex.CompletionStatus {
	case "EXECUTION_RUNNING", "EXECUTION_PENDING":
		return true
	case "EXECUTION_SUCCEEDED", "EXECUTION_FAILED", "EXECUTION_CANCELLED":
		return false
	}
	return ex.CompletionTime == ""
}

func shortExecStatus(s string) string {
	switch s {
	case "EXECUTION_SUCCEEDED":
		return "succeeded"
	case "EXECUTION_FAILED":
		return "failed"
	case "EXECUTION_RUNNING":
		return "running"
	case "EXECUTION_PENDING":
		return "pending"
	case "EXECUTION_CANCELLED":
		return "cancelled"
	}
	return ""
}

func serviceScaling(svc *runService) (minInst, maxInst int, manualMode bool) {
	if svc.Scaling != nil && strings.EqualFold(svc.Scaling.ScalingMode, "MANUAL") {
		return svc.Scaling.ManualInstanceCount, 0, true
	}
	if svc.Scaling != nil && svc.Scaling.MinInstanceCount > minInst {
		minInst = svc.Scaling.MinInstanceCount
	}
	if svc.Template != nil && svc.Template.Scaling != nil {
		if svc.Template.Scaling.MinInstanceCount > minInst {
			minInst = svc.Template.Scaling.MinInstanceCount
		}
		maxInst = svc.Template.Scaling.MaxInstanceCount
	}
	return minInst, maxInst, false
}

func shortIngress(s string) string {
	switch s {
	case "INGRESS_TRAFFIC_ALL":
		return "all"
	case "INGRESS_TRAFFIC_INTERNAL_ONLY":
		return "internal"
	case "INGRESS_TRAFFIC_INTERNAL_LOAD_BALANCER":
		return "internal-lb"
	case "INGRESS_TRAFFIC_NONE":
		return "none"
	}
	return ""
}

func runContainerSpec(size string, containers []runContainer) *wire.CloudSpec {
	spec := wire.CloudSpec{Size: size}
	if len(containers) > 0 {
		c := containers[0]
		spec.OS = c.Image
		if c.Resources != nil {
			spec.Cpu = parseK8sCPU(c.Resources.Limits["cpu"])
			spec.MemoryMb = parseK8sMemoryMB(c.Resources.Limits["memory"])
		}
	}
	if spec == (wire.CloudSpec{}) {
		return nil
	}
	return &spec
}

func parseK8sCPU(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if strings.HasSuffix(s, "m") {
		v, err := strconv.ParseFloat(strings.TrimSuffix(s, "m"), 64)
		if err != nil || v < 0 {
			return 0
		}
		return v / 1000
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func parseK8sMemoryMB(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	units := []struct {
		suffix string
		mult   float64
	}{
		{"Gi", 1024},
		{"Mi", 1},
		{"Ki", 1.0 / 1024},
		{"G", 1000},
		{"M", 1},
		{"K", 1.0 / 1000},
	}
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			v, err := strconv.ParseFloat(strings.TrimSuffix(s, u.suffix), 64)
			if err != nil || v < 0 {
				return 0
			}
			return int64(v*u.mult + 0.5)
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 {
		return 0
	}
	return int64(v/(1024*1024) + 0.5)
}
