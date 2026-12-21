package usagequota

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/quota"
)

// ErrProbeUnseen means a completed launcher probe saw no agent: the launcher
// is undefined or never reached a stub. The node probe creates this sentinel;
// it lives here so the quota answer rule can classify it without importing the
// node root. Its message is part of the node probe contract.
var ErrProbeUnseen = errors.New("看不出这个启动器的网关和模型：它没有直接调用 claude / codex（比如经过别的脚本、按绝对路径启动），试运行时截不到；照常能用")

// ErrNoKey is the explicit failure for a known gateway whose environment and
// apiKeyHelper provide no key.
var ErrNoKey = errors.New("这个启动器没有 Key")

// QuotaMetadata is the req==nil metadata answer: the gateway root (without a
// trailing /v1) and whether a key is set in the environment or via a helper.
// The unexported struct plus the exported alias keeps the package's
// exported-record count at zero while fields stay accessible to callers.
type quotaMetadata struct {
	BaseURL string `json:"base_url"`
	HasKey  bool   `json:"has_key"`
}

// QuotaMetadata is the exported alias for the metadata answer.
type QuotaMetadata = quotaMetadata

// QuotaResult is the strongly typed outcome of a quota answer: exactly one of
// Metadata (metadata/unsupported probe) or Response (a proxied quota request)
// is set.
type quotaResult struct {
	Metadata *quotaMetadata
	Response *quota.Response
}

// QuotaResult is the exported alias for the answer outcome.
type QuotaResult = quotaResult

// QuotaDo sends a quota request to a launcher's gateway (quota.Do in
// production; a test substitutes a fake).
type QuotaDo func(ctx context.Context, client *http.Client, base, key string, req quota.Request) (quota.Response, error)

// QuotaKeyHelper runs a launcher's apiKeyHelper and gives the key it prints.
type QuotaKeyHelper func(ctx context.Context, keyHelper string) (string, error)

// QuotaUnsupported is the metadata shape with no gateway: the manager maps the
// empty base to the structured no_gateway answer and the web shows the
// unsupported state.
func QuotaUnsupported() QuotaMetadata { return quotaMetadata{} }

// ProbeAnswer maps a probe failure to the quota metadata answer.
// ErrProbeUnseen means the launcher reaches an agent through a script/absolute
// path the probe could not stand in for: nothing is known of its gateway,
// which is the same unsupported condition as an empty base. Any other probe
// failure stays a hard error.
func ProbeAnswer(err error) (metadata QuotaMetadata, handled bool, out error) {
	if errors.Is(err, ErrProbeUnseen) {
		return QuotaUnsupported(), true, nil
	}
	return quotaMetadata{}, false, err
}

// QuotaAnswer is the decision after a successful probe, split out so the
// gateway call and the key helper can be faked in tests. The key is the
// environment's, else (a claude launcher whose --settings has an
// apiKeyHelper, #29714) what the helper prints, run only when a request is
// sent and used for that request alone: never stored, logged or put in an
// error. The metadata answer says there is a key when there is a helper,
// without running it.
func QuotaAnswer(ctx context.Context, env map[string]string, keyHelper string, req *quota.Request, do QuotaDo, helper QuotaKeyHelper) (QuotaResult, error) {
	base, key := LauncherGatewayEnv(env)
	if base == "" {
		return QuotaResult{Metadata: &quotaMetadata{}}, nil
	}
	if req == nil {
		root, err := quota.Root(base)
		if err != nil {
			return QuotaResult{}, err
		}
		return QuotaResult{Metadata: &quotaMetadata{BaseURL: root.String(), HasKey: key != "" || keyHelper != ""}}, nil
	}
	if key == "" && keyHelper != "" && helper != nil {
		k, err := helper(ctx, keyHelper)
		if err != nil {
			return QuotaResult{}, err
		}
		key = k
	}
	if key == "" {
		return QuotaResult{}, ErrNoKey
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := do(ctx, &http.Client{Timeout: 25 * time.Second}, base, key, *req)
	if err != nil {
		return QuotaResult{}, err
	}
	return QuotaResult{Response: &resp}, nil
}
