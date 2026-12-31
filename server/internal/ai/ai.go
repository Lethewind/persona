// Package ai calls Messages, Responses or Chat Completions APIs for small structured
// tasks in the app (e.g. turning a pasted blob into a mail account). The key is read from its key file at call time
// and never stored by Persona.
package ai

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/spendcap"
)

// Defined in the contract package aiwire (docs/server/architecture.md "Contract packages"); the old names stay.
type Config = aiwire.Config

// errNotConfigured is the aiwire sentinel under the client's old name: the same object.
var errNotConfigured = aiwire.ErrNotConfigured

// IsNotConfigured tells a request that had no model to go to (nothing set up for it) from one that failed.
func IsNotConfigured(err error) bool { return aiwire.IsNotConfigured(err) }

type Client struct {
	cfg          Config
	http         *http.Client
	resolve      func(context.Context) (*Client, error)
	delegate     func(context.Context, Request) (Reply, error)
	run          func(context.Context, Request) (Reply, error)
	onResult     func(Reply, error)
	onCallResult func(Reply, error, bool)
	onPanic      func()
	spendSource  string
}

// NewResolved resolves the execution configuration at the start of every request.
func NewResolved(resolve func(context.Context) (*Client, error)) *Client {
	return &Client{resolve: resolve}
}

// NewDelegate returns a client that delegates each request to a custom executor
// (for example, a sequential fallback chain of concrete clients). Because the
// delegated concrete clients perform their own spending-cap admission and
// accounting, NewDelegate propagates spendSource into ctx without double-counting.
func NewDelegate(cfg Config, delegate func(context.Context, Request) (Reply, error)) *Client {
	return &Client{cfg: cfg, delegate: delegate}
}

// Config returns the immutable connection configuration, never an API response.
func (c *Client) Config() Config { return c.cfg }

// WithResult returns a client that reports each completed Chat call.
func (c *Client) WithResult(report func(Reply, error)) *Client {
	copied := *c
	copied.onResult = report
	return &copied
}

// WithCallResult returns a client that reports each completed Chat call along with
// whether ctx entered Chat with a short timeout budget (ShortTimeoutBudget).
func (c *Client) WithCallResult(report func(reply Reply, err error, shortBudget bool)) *Client {
	copied := *c
	copied.onCallResult = report
	return &copied
}

// WithPanicCleanup returns a client that runs cleanup if Chat unwinds via panic before onResult can run.
func (c *Client) WithPanicCleanup(cleanup func()) *Client {
	copied := *c
	copied.onPanic = cleanup
	return &copied
}

// WithSpendSource returns a client that attributes its calls to source in the
// global spending cap when ctx does not already carry an explicit caller source.
func (c *Client) WithSpendSource(source string) *Client {
	copied := *c
	copied.spendSource = source
	return &copied
}

func New(cfg Config) *Client {
	return NewWith(cfg, nil)
}

// NewWith is New sending its requests through transport (nil: this machine's network).
func NewWith(cfg Config, transport http.RoundTripper) *Client {
	c := &Client{cfg: cfg}
	c.http = &http.Client{Timeout: 60 * time.Second, Transport: transport, CheckRedirect: c.checkRedirect}
	return c
}

// net/http copies headers from the first request on every redirect, so check the entire chain before retaining
// provider-specific values. Once a chain leaves its original origin, all later hops use Persona's identity and omit
// API credentials, custom provider headers and gateway-scoped session headers.
func checkRedirect(req *http.Request, via []*http.Request) error {
	return checkRedirectHeaders(req, via, nil)
}

func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if strings.TrimSpace(c.cfg.APIKey) == "" && c.cfg.APIKeyFile == "" && !aiwire.KeylessLoopback(req.URL.String()) {
		return http.ErrUseLastResponse
	}
	return checkRedirectHeaders(req, via, c.cfg.Headers)
}

func checkRedirectHeaders(req *http.Request, via []*http.Request, headers map[string]string) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if len(via) == 0 || via[0] == nil || req == nil {
		return nil
	}
	origin := via[0].URL
	clearPrivate := func() {
		for name := range headers {
			req.Header.Del(name)
		}
		req.Header.Del("Authorization")
		req.Header.Del("Proxy-Authorization")
		req.Header.Del("X-Api-Key")
		req.Header.Del("X-Goog-Api-Key")
		req.Header.Del("Cookie")
		req.Header.Del("Cookie2")
		req.Header.Set("User-Agent", modelhttp.UserAgent())
		modelhttp.ClearOpenCodeSession(req.Header)
		modelhttp.ClearSource(req.Header)
	}
	if !sameOrigin(origin, req.URL) {
		clearPrivate()
		return nil
	}
	for _, previous := range via[1:] {
		if previous == nil || !sameOrigin(origin, previous.URL) {
			clearPrivate()
			break
		}
	}
	return nil
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		switch strings.ToLower(u.Scheme) {
		case "http":
			return "80"
		case "https":
			return "443"
		}
		return ""
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

// NewRun sends requests through a launcher callback. Each configured launcher shares a gate
// with other clients running the same model on the same computer, so consecutive full-budget
// timeouts back off and cap concurrency instead of piling onto a wedged launcher.
func NewRun(cfg Config, run func(context.Context, Request) (Reply, error)) *Client {
	if cfg.RunLauncher != "" && run != nil {
		g := gateForRun(cfg)
		return &Client{cfg: cfg, run: func(ctx context.Context, r Request) (Reply, error) {
			return g.run(ctx, cfg, r, run)
		}}
	}
	return &Client{cfg: cfg, run: run}
}

func (c *Client) key() (string, error) {
	if key := strings.TrimSpace(c.cfg.APIKey); key != "" {
		return key, nil
	}
	path := c.cfg.APIKeyFile
	if path == "" && aiwire.KeylessLoopback(c.cfg.BaseURL) {
		return "", nil
	}
	if strings.HasPrefix(path, "~/") {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, path[2:])
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("ai: read api key: %w", err)
	}
	key := strings.TrimSpace(string(b))
	if key == "" {
		return "", errNotConfigured
	}
	return key, nil
}

// Complete sends one user message with a system prompt and returns the text reply. A reply the upstream cut off at
// maxTokens comes back as far as it got.
func (c *Client) Complete(ctx context.Context, system, user string, maxTokens int) (string, error) {
	text, _, err := c.complete(ctx, system, user, maxTokens)
	return text, err
}

// complete is Complete that also says whether the reply stopped at maxTokens (the Messages API's stop_reason).
func (c *Client) complete(ctx context.Context, system, user string, maxTokens int) (text string, truncated bool, err error) {
	r, err := c.Chat(ctx, Request{System: system, Messages: []Message{{Role: RoleUser, Content: user}}, MaxTokens: maxTokens})
	return r.Text, r.Truncated, err
}

// The roles of a conversation's turns.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
)

// Supported inline image MIME types for ContentPart.
const (
	ImageMIMEJPEG = "image/jpeg"
	ImageMIMEPNG  = "image/png"
	ImageMIMEWebP = "image/webp"
	ImageMIMEGIF  = "image/gif"
)

// ContentPart is an immutable structured text or inline base64 image block attached to a turn in Request.MessageParts.
type ContentPart struct {
	isImage     bool
	text        string
	mime        string
	imageBase64 string
}

// TextPart creates a plain-text ContentPart.
func TextPart(text string) ContentPart {
	return ContentPart{text: text}
}

// ImagePart creates an inline base64 image ContentPart (mime such as "image/jpeg").
func ImagePart(mime, imageBase64 string) ContentPart {
	return ContentPart{isImage: true, mime: mime, imageBase64: imageBase64}
}

// IsImage reports whether p carries an inline image block.
func (p ContentPart) IsImage() bool { return p.isImage }

// Text returns the text payload of a text ContentPart.
func (p ContentPart) Text() string { return p.text }

// MimeType returns the MIME type of an image ContentPart.
func (p ContentPart) MimeType() string { return p.mime }

// ImageBase64 returns the base64 payload of an image ContentPart.
func (p ContentPart) ImageBase64() string { return p.imageBase64 }

// Message is one turn of a conversation: the user's, or the model's own earlier answer.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Request is a conversation to continue: a system prompt and turns that start and end with the user's.
type Request struct {
	System      string
	CacheSystem bool // Request an ephemeral breakpoint on the full Messages system prompt.
	Messages    []Message
	// MessageParts optionally supplies structured multimodal content blocks for Messages[i]. When MessageParts[i]
	// contains any image block, adapters serialize turn i as multimodal blocks instead of a plain string; text-only
	// turns keep their exact string wire format.
	MessageParts [][]ContentPart
	MaxTokens    int // output limit for Messages and Chat Completions
	// SessionID optionally scopes session-routed gateways (such as OpenCode Go) across turns; empty falls back to ctx
	// (WithSessionID) or the client's stable session identifier.
	SessionID string
	// BoundOutput also enforces MaxTokens on Responses. Cost-sensitive background calls
	// fail closed when a relay refuses the bound; legacy callers keep their existing behavior.
	BoundOutput bool
	// DisableThinking asks the API to turn extended thinking/reasoning off for this call, through each protocol's
	// standard "off" encoding (Messages thinking.type=disabled with the model-specific fallback, Chat Completions
	// reasoning_effort="none", Responses reasoning.effort="none"). Short deterministic tasks such as title naming
	// set it: a thinking model spends the small output room on reasoning and a relay that surfaces that reasoning
	// as text can leak cut-off monologue fragments into the answer. It wins over Config.ReasoningEffort for this
	// request only; protocols and models that cannot express "off" keep ApplyReasoningEffort's compatibility rules.
	DisableThinking bool
	lowEffortRetry  bool
	filteredEffort  bool
	// thoughtThrough: an earlier attempt of this call spent its whole budget on thinking with no answer, so a catalog
	// that says the model takes no thinking level (ModelNoEffort) is wrong about it and thinking-off is sent anyway
	// on Messages and Chat Completions. Responses keeps the catalog: its cut-off replies end as errors, not as text
	// to retry, and its whole-field refusal of reasoning would need a classifier of its own.
	thoughtThrough bool
	// Temperature optionally overrides sampling temperature when non-nil and finite. Nil omits the field
	// for full backwards compatibility; Anthropic Messages and OpenAI Responses also omit it whenever
	// extended thinking or non-off reasoning is active.
	Temperature *float64
	// OnConfig observes each concrete executor after resolution and delegation.
	OnConfig func(Config)
	// OnEffort observes the logical level sent on each HTTP attempt, including
	// compatibility retries. An empty level means no effort was encoded.
	OnEffort func(string)
	// Schema, when set, is the JSON Schema the answer must match, sent as the protocol's strict structured output where
	// it has one (Responses, Chat Completions; schema.go). Elsewhere the answer follows the prompt alone.
	Schema *Schema
	// OnText, when set, is told each piece of the answer's text as the stream brings it, in order: the Messages
	// API's text deltas, the Responses API's output_text deltas, Chat Completions' content. Thinking and refusals are
	// never told. A reply that arrives whole (a server that ignores "stream", a launcher's CLI) tells nothing: the
	// caller reads Reply.Text. A stream that fails after some text has told that text, so a caller that shows it
	// must be ready to take it back. It runs on the reading goroutine; a slow callback slows the read.
	OnText func(text string)
}

// HasImages reports whether any turn in r carries an inline image block.
func (r Request) HasImages() bool {
	for _, parts := range r.MessageParts {
		if partsHaveImages(parts) {
			return true
		}
	}
	return false
}

func partsHaveImages(parts []ContentPart) bool {
	for _, part := range parts {
		if part.isImage && part.imageBase64 != "" {
			return true
		}
	}
	return false
}

// turnParts returns the structured parts for turn i, or nil when turn i has none.
func (r Request) turnParts(i int) []ContentPart {
	if i < 0 || i >= len(r.MessageParts) {
		return nil
	}
	return r.MessageParts[i]
}

// effectiveTurnParts expands turn i into ordered text/image blocks.
func effectiveTurnParts(m Message, parts []ContentPart) []ContentPart {
	if len(parts) == 0 {
		if m.Content == "" {
			return nil
		}
		return []ContentPart{TextPart(m.Content)}
	}
	return parts
}

// WithRequestedEffort preserves an explicit choice omitted by capability filtering.
// In particular, an unsupported off must stay omitted even on a schema retry.
func (r Request) WithRequestedEffort(requested, resolved string) Request {
	r.filteredEffort = requested != "" && resolved == ""
	r.DisableThinking = ChatNoThinking(requested) && !r.filteredEffort
	return r
}

// TryLowEffort limits a structured retry to low without changing the connection
// or requesting thinking.disabled. Unknown catalogs use the usual API negotiation.
func (r *Request) TryLowEffort(cfg Config) bool {
	r.lowEffortRetry = !r.DisableThinking && !r.filteredEffort && canLowerEffort(cfg)
	return r.lowEffortRetry
}

func canLowerEffort(cfg Config) bool {
	if strings.TrimSpace(cfg.Model) == "" || cfg.RunLauncher != "" || cfg.ModelNoEffort ||
		(len(cfg.ModelEfforts) > 0 && !containsEffortFold(cfg.ModelEfforts, "low")) {
		return false
	}
	switch cfg.API {
	case "", "messages", "chat", "responses":
		if ConnectionReasoningEffort(cfg.BaseURL, cfg.API, cfg.Model, "low") == "" {
			return false
		}
	default:
		return false
	}
	switch strings.ToLower(strings.TrimSpace(cfg.ReasoningEffort)) {
	case "", "medium", "high", "xhigh", "max", "ultra":
		return true
	}
	return false
}

// effortForRequest is the reasoning effort to encode for one call. Request.DisableThinking forces the generic
// "off" level, which ApplyReasoningEffort maps to each protocol's own encoding; otherwise the connection's
// configured effort is used ("" leaves the model/provider default).
func effortForRequest(cfg Config, r Request) string {
	if r.DisableThinking {
		return "off"
	}
	if r.filteredEffort {
		return ""
	}
	// A retry can reach a different leaf after failover.
	if r.lowEffortRetry && canLowerEffort(cfg) {
		return "low"
	}
	return cfg.ReasoningEffort
}

func validTemperatureInRange(t *float64, minVal, maxVal float64) (float64, bool) {
	if t == nil || math.IsNaN(*t) || math.IsInf(*t, 0) || *t < minVal || *t > maxVal {
		return 0, false
	}
	return *t, true
}

// messagesAllowsTemperature reports whether sending a custom sampling temperature is compatible with
// the Messages API request's thinking/effort state (Anthropic requires temperature=1 when extended
// thinking is enabled or mandatory on the target model).
func messagesAllowsTemperature(bodyMap map[string]any, effective, model string) bool {
	if messagesThinkingDisabledUnsupported(model) {
		return false
	}
	if effective != "" && !ChatNoThinking(effective) {
		return false
	}
	if thinking, ok := bodyMap["thinking"].(map[string]any); ok {
		if typ, _ := thinking["type"].(string); typ != "disabled" {
			return false
		}
	}
	return true
}

type Usage = aiwire.Usage

// Reply is the model's answer: its text, whether it stopped at MaxTokens, the model the upstream says answered
// (the one asked for when it does not say) and what it spent. Unstructured: the request had a Schema the upstream
// refused, so the answer was asked for without it and follows the prompt alone.
type Reply struct {
	Text         string
	Truncated    bool
	Model        string
	Usage        Usage
	Unstructured bool
}

// TruncatedWithoutText flags a spent output budget with no visible answer.
// Reasoning may consume the budget even when the provider omits its token count.
func (r Reply) TruncatedWithoutText() bool {
	return r.Truncated && strings.TrimSpace(r.Text) == ""
}

// Chat sends a conversation and returns the reply. A context with a deadline bounds the request by it instead of the
// client's 60 seconds (a long answer).
func (c *Client) Chat(ctx context.Context, r Request) (Reply, error) {
	completed := false
	if c.onPanic != nil {
		defer func() {
			if !completed {
				c.onPanic()
			}
		}()
	}
	shortBudget := ShortTimeoutBudget(ctx)
	reply, err := c.chat(ctx, r)
	completed = true
	if c.onResult != nil {
		c.onResult(reply, err)
	}
	if c.onCallResult != nil {
		c.onCallResult(reply, err, shortBudget)
	}
	return reply, err
}

func (c *Client) chat(ctx context.Context, r Request) (Reply, error) {
	if c.resolve != nil {
		resolved, err := c.resolve(ctx)
		if err != nil {
			return Reply{}, err
		}
		return resolved.Chat(ctx, r)
	}
	if c.spendSource != "" {
		if class, existing := spendcap.CallerFromContext(ctx); existing == "" {
			ctx = spendcap.WithCaller(ctx, class, c.spendSource)
		}
	}
	if c.delegate != nil {
		return c.delegate(ctx, r)
	}
	if r.OnConfig != nil {
		r.OnConfig(c.cfg)
	}
	if c.run != nil {
		finishCap, capErr := spendcap.BeginModelCall(ctx, c.cfg.Model, "model_cli")
		if capErr != nil {
			return Reply{}, capErr
		}
		defer finishCap("", Usage{}, false, false)
		reply, err := c.run(ctx, r)
		reply.Model = cmp.Or(reply.Model, c.cfg.Model)
		ran := reply.Usage != (Usage{}) || (!IsPaused(err) && !IsNotConfigured(err) && !errors.Is(err, context.Canceled))
		finishCap(reply.Model, reply.Usage, ran, err != nil)
		return reply, err
	}
	if !c.cfg.Configured() {
		return Reply{}, errNotConfigured
	}
	route := "model_api"
	if c.cfg.ViaMachine != "" {
		route = "model_via_node"
	}
	finishCap, capErr := spendcap.BeginModelCall(ctx, c.cfg.Model, route)
	if capErr != nil {
		return Reply{}, capErr
	}
	defer finishCap("", Usage{}, false, false)
	key, err := c.key()
	if err != nil {
		return Reply{}, err
	}
	// Admit on the per-model gate first, then enforce any credential-wide hold (org/project/spend limits) with
	// single-probe recovery across sibling models sharing this credential (limit.go).
	g := gateForAPIModel(c.cfg.API, c.cfg.BaseURL, key, c.cfg.Model)
	t, err := g.admit(ctx)
	if err != nil {
		return Reply{}, err
	}
	var (
		sharedGateConn *gate
		sharedProbe    bool
	)
	// Every configured HTTP request enforces credential-wide holds, including one with a blank model; its own
	// model gate is separate, so an ordinary 429 cannot be mistaken for an account-wide limit.
	sharedGateConn = gateForAPI(c.cfg.API, c.cfg.BaseURL, key)
	sharedProbe, err = sharedGateConn.admitShared(ctx)
	if err != nil {
		_ = g.done(t, t.probe, false, context.Canceled)
		return Reply{}, err
	}
	hc := c.http
	if _, ok := ctx.Deadline(); ok && hc != nil && hc.Timeout != 0 {
		copied := *hc
		copied.Timeout = 0
		hc = &copied
	}
	var found *probeAnswer // this request finds out whether a pause is over: the gate(s) go at its 200 (limit.go)
	if (t.probe || sharedProbe) && hc != nil {
		found = &probeAnswer{next: hc.Transport}
		if t.probe {
			found.g = g
		}
		if sharedProbe {
			found.shared = sharedGateConn
		}
		copied := *hc
		copied.Transport = found
		hc = &copied
	}
	finding := func() bool { return t.probe && !(found != nil && found.let.Load()) } // still the one finding out
	findingShared := func() bool { return sharedProbe && !(found != nil && found.sharedLet.Load()) }
	// The turn goes back however the exchange ends, a panic included. One that unwound through here used to skip
	// done, and where its caller recovers and carries on (the knowledge base loop's kbRun, its job pool) the gate
	// kept counting the request as out for good: under a cap its slot was never free again, and as the request
	// finding out nobody found out after it. Every later request on the connection was then put off as busy with
	// nothing sent, until the process restarted (#6698). It is told as a failure that says nothing of the upstream.
	returned := false
	defer func() {
		if !returned {
			if sharedGateConn != nil {
				sharedGateConn.doneShared(findingShared(), false, false, "", 0)
			}
			_ = g.done(t, finding(), false, errUnwound)
		}
	}()
	if a := admissionFor(c.cfg); a != nil {
		defer a.release()
		copied := *hc
		a.next = hc.Transport
		copied.Transport = a
		hc = &copied
	}
	var reply Reply
	var breakdown outputBreakdown
	var answered bool
	switch c.cfg.API {
	case "responses":
		reply, answered, err = c.respond(ctx, hc, key, r)
	case "chat":
		reply, breakdown, answered, err = c.chatCompletionsWithBreakdown(ctx, hc, key, r)
	case "gemini":
		reply, breakdown, answered, err = c.geminiGenerateContentWithBreakdown(ctx, hc, key, r)
	default:
		reply, breakdown, answered, err = c.messagesWithBreakdown(ctx, hc, key, r)
	}
	err = c.redactError(err, key)
	returned = true
	if reply.Model == "" {
		reply.Model = c.cfg.Model
	}
	if err == nil && reply.Truncated {
		logTruncatedReply(c.cfg.API, reply.Model, r.MaxTokens, r.DisableThinking, reply, breakdown)
	}
	rawErr := err
	err = g.done(t, finding(), answered, err)
	if sharedGateConn != nil {
		credWide := !answered && isCredentialWideLimit(rawErr)
		var reason string
		var after time.Duration
		if credWide {
			reason, after, _ = classify(rawErr)
		}
		sharedGateConn.doneShared(findingShared(), answered, credWide, reason, after)
	}
	ran := reply.Usage != (Usage{}) || (!IsPaused(err) && !errors.Is(err, context.Canceled))
	finishCap(reply.Model, reply.Usage, ran, err != nil)
	return reply, err
}

// errUnwound is what the gate is told of a request a panic unwound through: it ended, with no answer to read.
var errUnwound = errors.New("ai: the request did not return")

// trimSingleEndpointPath drops one pasted endpoint suffix (e.g. /chat/completions) from the URL path of base,
// leaving scheme, host, query and fragment intact.
func trimSingleEndpointPath(base, suffix string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
		return base
	}
	authority := strings.Index(base, "//") + len("//")
	slash := strings.IndexByte(base[authority:], '/')
	if slash < 0 {
		return base
	}
	root, path := base[:authority+slash], base[authority+slash:]
	if rest, ok := strings.CutSuffix(path, suffix); ok {
		return root + strings.TrimRight(rest, "/")
	}
	return root + path
}

// trimVersionedEndpointPath drops a single pasted /v1<suffix> endpoint (e.g. /v1/messages or /v1/responses) while
// keeping the preceding /v1 and leaving bare deployment prefixes ("https://gw/messages", "https://gw/responses") intact.
func trimVersionedEndpointPath(base, suffix string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
		return base
	}
	authority := strings.Index(base, "//") + len("//")
	slash := strings.IndexByte(base[authority:], '/')
	if slash < 0 {
		return base
	}
	root, path := base[:authority+slash], base[authority+slash:]
	rest, ok := strings.CutSuffix(path, suffix)
	if !ok {
		return root + path
	}
	rest = strings.TrimRight(rest, "/")
	if !strings.HasSuffix(rest, "/v1") {
		return root + path
	}
	return root + rest
}

// apiEndpoint preserves deployment prefixes, strips a pasted endpoint suffix, and accepts bases with or without /v1.
func apiEndpoint(base, path string) string {
	switch path {
	case "messages", "responses":
		base = trimVersionedEndpointPath(base, "/"+path)
	default:
		base = trimSingleEndpointPath(base, "/"+path)
	}
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	return base + "/" + path
}

// setAPIKey leaves authentication to the local gateway when no key was supplied.
// An empty header name selects Bearer authentication unconditionally for keyed requests.
func (c *Client) setAPIKey(req *http.Request, key, header string) {
	if key == "" {
		return
	}
	if header == "" || c.cfg.Bearer {
		req.Header.Set("authorization", "Bearer "+key)
	} else {
		req.Header.Set(header, key)
	}
}

// setCustomHeaders applies provider fields before the protocol's own credentials and metadata, which always win.
func (c *Client) setCustomHeaders(req *http.Request) {
	for name, value := range c.cfg.Headers {
		req.Header.Set(name, value)
	}
	_, callerSource := spendcap.CallerFromContext(req.Context())
	modelhttp.Source{Role: "background", Purpose: modelhttp.NormalizePurpose(callerSource)}.ApplyForURL(req.Header, req.URL.String())
}

// setUserAgent gives an explicit connection value precedence over Persona's default.
func (c *Client) setUserAgent(req *http.Request) {
	if c.cfg.UserAgent != nil {
		req.Header.Set("User-Agent", *c.cfg.UserAgent)
	}
	modelhttp.SetDefaultUserAgent(req.Header)
}

// messages calls the Messages API; answered is whether the upstream said 200, Truncated whether the reply stopped at
// MaxTokens. A model that thinks spends its thinking from the same MaxTokens, so a long answer can stop half written.
// It streams (#4245): a gateway's cap on a non-streamed request's total time (often 120 s) otherwise fails every
// answer a slow model needs longer for. A server that ignores "stream" and answers one JSON message is read as before.
func (c *Client) messages(ctx context.Context, hc *http.Client, key string, r Request) (reply Reply, answered bool, err error) {
	reply, _, answered, err = c.messagesWithBreakdown(ctx, hc, key, r)
	return reply, answered, err
}

func (c *Client) messagesWithBreakdown(ctx context.Context, hc *http.Client, key string, r Request) (reply Reply, breakdown outputBreakdown, answered bool, err error) {
	turns := make([]any, 0, len(r.Messages))
	for i, m := range r.Messages {
		turns = append(turns, map[string]any{"role": m.Role, "content": encodeMessagesContent(m, r.turnParts(i))})
	}
	bodyMap := map[string]any{"model": c.cfg.Model, "max_tokens": r.MaxTokens, "system": r.System, "messages": turns, "stream": true}
	effortKey := messagesEffortCacheKey(c.cfg.BaseURL, key, c.cfg.Model, c.cfg.ViaMachine)
	if r.CacheSystem && r.System != "" {
		if !systemCacheRejections.omitMessagesEffort(effortKey, "cache_control") {
			bodyMap["system"] = []map[string]any{{"type": "text", "text": r.System, "cache_control": map[string]string{"type": "ephemeral"}}}
		}
	}
	effort := messagesEffortForRequest(c.cfg, r)
	var effective string
	droppedEffort := processMessagesEffortCache.omitMessagesEffort(effortKey, effort)
	// This gateway already refused thinking-off for the model: its weakest supported level is the closest it takes.
	if droppedEffort && effort == "off" {
		fallback := messagesOffFallback(c.cfg)
		if fallback == "" && !c.cfg.ModelNoEffort {
			fallback = processMessagesEffortCache.offFallback(effortKey)
		}
		if fallback != "" && !processMessagesEffortCache.omitMessagesEffort(effortKey, fallback) {
			effort, droppedEffort = fallback, false
		}
	}
	if !droppedEffort {
		effective = encodeReasoningEffort(bodyMap, "messages", c.cfg.Model, effort)
	}
	if temp, ok := validTemperatureInRange(r.Temperature, 0.0, 1.0); ok && !(droppedEffort && effort != "") && messagesAllowsTemperature(bodyMap, effective, c.cfg.Model) {
		bodyMap["temperature"] = temp
	}
	for {
		body, _ := json.Marshal(bodyMap)
		req, err := http.NewRequestWithContext(ctx, "POST", apiEndpoint(c.cfg.BaseURL, "messages"), bytes.NewReader(body))
		if err != nil {
			return reply, breakdown, false, err
		}
		c.setCustomHeaders(req)
		req.Header.Set("content-type", "application/json")
		req.Header.Set("accept", "text/event-stream")
		c.setAPIKey(req, key, "x-api-key")
		req.Header.Set("anthropic-version", "2023-06-01")
		c.setGatewayHeaders(ctx, req, r)
		r.reportEffort(effective)
		resp, err := hc.Do(req)
		if err != nil {
			return reply, breakdown, false, fmt.Errorf("ai: %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
			resp.Body.Close()
			_, hasThinking := bodyMap["thinking"]
			_, hasOutputConfig := bodyMap["output_config"]
			// Each refusal drops the system prompt's cache mark, narrows a refused thinking-off to the lowest declared
			// level, or drops the thinking controls, so no attempt repeats a refused one. Without a cache mark that is
			// at most three attempts; with one a gateway that takes it answers on the second (off refused, then the
			// level), and four happen only when the cache mark, off and that level are all refused on a cold cache,
			// which the rejection cache then remembers for an hour.
			badRequest := readErr == nil && (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) &&
				!HasRecognizedErrorCode(raw)
			effortForbidden := readErr == nil && resp.StatusCode == http.StatusForbidden && effort == "off" &&
				!HasRecognizedErrorCode(raw) && isEffortForbiddenError(raw)
			if _, marked := bodyMap["system"].([]map[string]any); badRequest && marked && messagesRejectsCacheSystem(raw) {
				systemCacheRejections.rememberMessagesEffortRejection(effortKey, "cache_control", true)
				bodyMap["system"] = r.System
				continue
			}
			if (badRequest || effortForbidden) && !droppedEffort && (hasThinking || hasOutputConfig) {
				rejected, fieldOnly := effortForbidden, false
				if !rejected {
					rejected, fieldOnly = MessagesRejectsEffort(raw)
				}
				if rejected {
					processMessagesEffortCache.rememberMessagesEffortRejection(effortKey, effort, fieldOnly)
					// Off sent as a level alone (a model that cannot turn thinking off): that level was refused too.
					if !fieldOnly && !hasThinking && effective != "" && effective != effort {
						processMessagesEffortCache.rememberMessagesEffortRejection(effortKey, effective, false)
					}
					delete(bodyMap, "thinking")
					delete(bodyMap, "output_config")
					delete(bodyMap, "temperature")
					// Only the off value was refused: ask once for the model's weakest supported level, which keeps
					// its thinking short, rather than for nothing, which leaves the model's default.
					if effort == "off" && !fieldOnly {
						if fallback := messagesOffFallbackForRejection(c.cfg, raw, effortForbidden); fallback != "" &&
							fallback != effective && !processMessagesEffortCache.omitMessagesEffort(effortKey, fallback) {
							if messagesOffFallback(c.cfg) == "" {
								processMessagesEffortCache.rememberOffFallback(effortKey, fallback)
							}
							effort = fallback
							effective = encodeReasoningEffort(bodyMap, "messages", c.cfg.Model, effort)
							logf("ai: messages: gateway rejected thinking-off; retrying once at effort %s", effort)
							continue
						}
					}
					droppedEffort = true
					effective = ""
					logf("ai: messages: gateway rejected thinking/output_config; retrying once without it")
					continue
				}
			}
			return reply, breakdown, false, c.newHTTPError(resp, raw, key)
		}
		defer resp.Body.Close()
		in := bufio.NewReader(resp.Body)
		if wholeMessage(in) {
			return readMessageWithBreakdown(in)
		}
		return readMessageStreamWithBreakdown(in, r.OnText)
	}
}

// encodeMessagesContent encodes one turn for the Anthropic Messages API: plain string when text-only (preserving
// exact legacy wire format), or an array of text and base64 image blocks when inline images are present.
func encodeMessagesContent(m Message, parts []ContentPart) any {
	if !partsHaveImages(parts) {
		return m.Content
	}
	blocks := make([]any, 0, len(parts))
	for _, part := range parts {
		if part.isImage {
			if part.imageBase64 == "" {
				continue
			}
			blocks = append(blocks, map[string]any{
				"type": "image",
				"source": map[string]any{
					"type":       "base64",
					"media_type": part.mime,
					"data":       part.imageBase64,
				},
			})
			continue
		}
		if part.text == "" {
			continue
		}
		blocks = append(blocks, map[string]any{"type": "text", "text": part.text})
	}
	return blocks
}

// encodeResponsesContent encodes one turn for the OpenAI Responses API: plain string when text-only, or an array of
// input_text and input_image blocks with data URIs when inline images are present.
func encodeResponsesContent(m Message, parts []ContentPart) any {
	if !partsHaveImages(parts) {
		return m.Content
	}
	blocks := make([]any, 0, len(parts))
	for _, part := range parts {
		if part.isImage {
			if part.imageBase64 == "" {
				continue
			}
			blocks = append(blocks, map[string]any{
				"type":      "input_image",
				"image_url": "data:" + part.mime + ";base64," + part.imageBase64,
			})
			continue
		}
		if part.text == "" {
			continue
		}
		blocks = append(blocks, map[string]any{"type": "input_text", "text": part.text})
	}
	return blocks
}

// wholeMessage says the answer is one JSON message rather than an event stream: its first byte past any white space
// opens an object (an event stream starts with a field or a comment). A body that can't be read is left to the stream
// reader, which reports it.
func wholeMessage(in *bufio.Reader) bool {
	for {
		b, err := in.Peek(1)
		if err != nil {
			return false
		}
		switch b[0] {
		case ' ', '\t', '\r', '\n':
			_, _ = in.ReadByte()
		default:
			return b[0] == '{'
		}
	}
}

// messageUsage is a Messages API usage object, whose fields come in parts across a stream.
type messageUsage struct {
	InputTokens              *int `json:"input_tokens"`
	OutputTokens             *int `json:"output_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	ReasoningTokens          *int `json:"reasoning_tokens"`
	ThinkingTokens           *int `json:"thinking_tokens"`
	OutputTokensDetails      *struct {
		ReasoningTokens *int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

func (u *messageUsage) reasoningTokens() int {
	if u == nil {
		return 0
	}
	if u.OutputTokensDetails != nil && u.OutputTokensDetails.ReasoningTokens != nil && *u.OutputTokensDetails.ReasoningTokens > 0 {
		return *u.OutputTokensDetails.ReasoningTokens
	}
	if u.ReasoningTokens != nil && *u.ReasoningTokens > 0 {
		return *u.ReasoningTokens
	}
	if u.ThinkingTokens != nil && *u.ThinkingTokens > 0 {
		return *u.ThinkingTokens
	}
	return 0
}

// into sets the fields u has on to: message_delta's usage carries the totals so far, of only some fields. A zero
// is not taken: some relays send input_tokens 0 in message_delta, which would wipe message_start's real count.
func (u *messageUsage) into(to *Usage) {
	if u == nil {
		return
	}
	for _, f := range []struct {
		from *int
		to   *int
	}{{u.InputTokens, &to.InputTokens}, {u.OutputTokens, &to.OutputTokens},
		{u.CacheReadInputTokens, &to.CacheReadInputTokens}, {u.CacheCreationInputTokens, &to.CacheCreationInputTokens}} {
		if f.from != nil && *f.from != 0 {
			*f.to = *f.from
		}
	}
}

// responsesUsage is a Responses API response.usage object. input_tokens counts the cached tokens too, so they are
// subtracted to match Usage.InputTokens.
type responsesUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	InputTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

func (u *responsesUsage) usage() Usage {
	if u == nil {
		return Usage{}
	}
	return Usage{InputTokens: u.InputTokens - u.InputTokensDetails.CachedTokens, OutputTokens: u.OutputTokens,
		CacheReadInputTokens: u.InputTokensDetails.CachedTokens}
}

// errorOf reads a Messages error: an object with its type, code and message, or only a message string. kind retains
// the established display/type behavior; code stays separate so new code semantics never mistake type for it.
func errorOf(raw json.RawMessage) (kind, code, msg string, ok bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", "", "", false
	}
	if json.Unmarshal(raw, &msg) == nil {
		return "error", "", msg, true
	}
	code, msg, kind, ok = gatewayErrorDetailsWithType(raw)
	if !ok {
		return "", "", "", false
	}
	return cmp.Or(kind, code, "error"), code, msg, true
}

// messageFailure is the error a Messages error reported after the 200 stands for, and whether it counts as an
// answer: a limit (overloaded_error, rate_limit_error, or an explicit limit code) holds the gate and is no answer;
// any other is a streamFailure, Transient as its type's HTTP status would be (api_error 500, timeout_error 504).
func messageFailure(kind, code, msg string) (bool, error) {
	kind = cmp.Or(kind, code, "error")
	if limit := streamLimitFor("error", code, msg); limit != nil {
		return false, limit
	}
	status := messageErrorStatus[strings.ToLower(kind)]
	failureStatus := status
	if failureStatus == 0 { // a generic stream error has no HTTP type; wording fallback uses bad-request semantics
		failureStatus = http.StatusBadRequest
	}
	// An unknown code retains the established type-based limit behavior. A recognized non-limit code (a missing model,
	// excess context or an unsupported endpoint) is not replaced by a contradictory type.
	_, recognizedNonLimit := failureKindForCode(code)
	if !recognizedNonLimit {
		if limit := streamLimitFor("error", kind, msg); limit != nil {
			return false, limit
		}
	}
	failure := &streamFailure{status: status, kind: kind, code: code, msg: msg}
	return true, withFailureKind(failure, failureKindFor(failureStatus, code, msg, kind))
}

// streamCut is the error of a stream that ended before its end event: the connection was cut, and whatever text
// came is only part of the answer (io.ErrUnexpectedEOF, so Transient), not a short reply. what names the end missed.
func streamCut(gotText bool, what string) error {
	if !gotText {
		return fmt.Errorf("ai: stream ended without a reply: %w", io.ErrUnexpectedEOF)
	}
	return fmt.Errorf("ai: stream ended before the %s completed: %w", what, io.ErrUnexpectedEOF)
}

// readMessage reads a whole Messages API answer (a server that didn't stream).
func readMessage(body io.Reader) (Reply, bool, error) {
	reply, _, answered, err := readMessageWithBreakdown(body)
	return reply, answered, err
}

func readMessageWithBreakdown(body io.Reader) (Reply, outputBreakdown, bool, error) {
	raw, err := io.ReadAll(io.LimitReader(body, 4<<20))
	if err != nil {
		return Reply{}, outputBreakdown{}, true, fmt.Errorf("ai: read response: %w", err)
	}
	var out struct {
		Type    json.RawMessage `json:"type"`
		Code    json.RawMessage `json:"code"`
		Message json.RawMessage `json:"message"`
		Model   string          `json:"model"`
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"content"`
		StopReason string          `json:"stop_reason"`
		Usage      messageUsage    `json:"usage"`
		Error      json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Reply{}, outputBreakdown{}, true, fmt.Errorf("ai: decode: %w", err)
	}
	// An error body sent with 200 (a gateway that ignored "stream" and failed) is the failure it reports.
	typ := decodeErrorString(out.Type)
	if kind, code, msg, ok := errorOf(out.Error); typ == "error" || (typ == "" && ok && len(out.Content) == 0) {
		answered, err := messageFailure(kind, cmp.Or(code, decodeErrorCode(out.Code)), cmp.Or(msg, decodeErrorString(out.Message)))
		return Reply{}, outputBreakdown{}, answered, err
	}
	var b strings.Builder
	var bd outputBreakdown
	for _, part := range out.Content {
		switch part.Type {
		case "text":
			b.WriteString(part.Text)
			bd.answerRunes += utf8.RuneCountInString(part.Text)
		case "thinking":
			bd.thinkingRunes += utf8.RuneCountInString(part.Thinking) + utf8.RuneCountInString(part.Text)
		}
	}
	var usage Usage
	out.Usage.into(&usage)
	if rt := out.Usage.reasoningTokens(); rt > 0 {
		bd.reportedThinking = rt
	}
	reply, answered, err := messageReply(b.String(), out.StopReason, out.Model, usage)
	return reply, bd, answered, err
}

// messageReply is the reply of a finished message, or the refusal it was.
func messageReply(text, stopReason, model string, usage Usage) (Reply, bool, error) {
	if stopReason == "refusal" { // declined, usually with no text at all: not a reply that lacks its JSON
		return Reply{Model: model, Usage: usage}, true, &RefusalError{StopReason: stopReason}
	}
	return Reply{Text: text, Truncated: stopReason == "max_tokens", Model: model, Usage: usage}, true, nil
}

// readMessageStream reads a Messages API event stream, framed by SSEEvents: the model and usage from message_start,
// the text of the text blocks (content_block_start, text_delta; thinking and tool input are skipped), the stop reason
// and the usage totals from message_delta. message_stop ends it. A stream that ends with neither message_stop nor a
// stop reason was cut (streamCut). An error event, read leniently (errorOf: an object or a string, with or without
// the event's own type), is the failure it reports (messageFailure). Data that isn't JSON is skipped.
func readMessageStream(body io.Reader) (Reply, bool, error) { return readMessageStreamTo(body, nil) }

// readMessageStreamTo is readMessageStream that tells onText (Request.OnText) each piece of text as it is read.
func readMessageStreamTo(body io.Reader, onText func(string)) (Reply, bool, error) {
	reply, _, answered, err := readMessageStreamWithBreakdown(body, onText)
	return reply, answered, err
}

func readMessageStreamWithBreakdown(body io.Reader, onText func(string)) (Reply, outputBreakdown, bool, error) {
	tell := func(text string) {
		if onText != nil && text != "" {
			onText(text)
		}
	}
	var (
		b              strings.Builder
		bd             outputBreakdown
		model          string
		stop           string
		usage          Usage
		failed         error
		failedAnswered bool
		stopped        bool
	)
	err := SSEEvents(body, func(data string) bool {
		var ev struct {
			Type json.RawMessage `json:"type"`
			Code json.RawMessage `json:"code"`
			// Message is message_start's message, or an error's text where a relay puts it at the top.
			Message      json.RawMessage `json:"message"`
			ContentBlock struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				Thinking string `json:"thinking"`
			} `json:"content_block"`
			Delta struct {
				Type       string `json:"type"`
				Text       string `json:"text"`
				Thinking   string `json:"thinking"`
				StopReason string `json:"stop_reason"`
			} `json:"delta"`
			Usage *messageUsage   `json:"usage"`
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return false
		}
		kind, code, msg, isError := errorOf(ev.Error)
		code = cmp.Or(code, decodeErrorCode(ev.Code))
		eventType := decodeErrorString(ev.Type)
		if eventType == "" && isError { // an error event without its type: the error is what it carries
			eventType = "error"
		}
		switch eventType {
		case "message_start":
			var m struct {
				Model string        `json:"model"`
				Usage *messageUsage `json:"usage"`
			}
			if json.Unmarshal(ev.Message, &m) == nil {
				model = m.Model
				m.Usage.into(&usage)
				if rt := m.Usage.reasoningTokens(); rt > 0 {
					bd.reportedThinking = rt
				}
			}
		case "content_block_start":
			switch ev.ContentBlock.Type {
			case "text":
				b.WriteString(ev.ContentBlock.Text)
				bd.answerRunes += utf8.RuneCountInString(ev.ContentBlock.Text)
				tell(ev.ContentBlock.Text)
			case "thinking":
				bd.thinkingRunes += utf8.RuneCountInString(ev.ContentBlock.Thinking) + utf8.RuneCountInString(ev.ContentBlock.Text)
			}
		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				b.WriteString(ev.Delta.Text)
				bd.answerRunes += utf8.RuneCountInString(ev.Delta.Text)
				tell(ev.Delta.Text)
			case "thinking_delta":
				bd.thinkingRunes += utf8.RuneCountInString(ev.Delta.Thinking) + utf8.RuneCountInString(ev.Delta.Text)
			}
		case "message_delta":
			stop = cmp.Or(ev.Delta.StopReason, stop)
			ev.Usage.into(&usage)
			if rt := ev.Usage.reasoningTokens(); rt > 0 {
				bd.reportedThinking = rt
			}
		case "message_stop":
			stopped = true
			return true
		case "error":
			if msg == "" {
				_ = json.Unmarshal(ev.Message, &msg) // a relay's {"type":"error","message":"..."}
			}
			failedAnswered, failed = messageFailure(kind, code, msg)
			return true
		}
		return false
	})
	if err != nil {
		// The stream was cut while reading (deadline, reset, EOF): keep the usage message_start/message_delta already
		// reported, so a long reply cut off here is not metered as zero tokens. No answer text is returned with the error.
		return Reply{Model: model, Usage: usage}, bd, true, fmt.Errorf("ai: read stream: %w", err)
	}
	if failed != nil {
		return Reply{}, bd, failedAnswered, failed
	}
	if !stopped && stop == "" {
		return Reply{}, bd, true, streamCut(b.Len() > 0, "message")
	}
	reply, answered, err := messageReply(b.String(), stop, model, usage)
	return reply, bd, answered, err
}

// messagesThinkingDisabledUnsupported reports models whose Messages API rejects thinking.disabled. Match the ID
// anywhere so provider-prefixed and dated variants follow the same rule; Fable/Mythos 5.x always require thinking.
func messagesThinkingDisabledUnsupported(model string) bool {
	model = strings.ToLower(model)
	for _, id := range []string{"opus-5-5", "sonnet-5-5", "fable-5", "mythos-5", "mythos-preview"} {
		if strings.Contains(model, id) {
			return true
		}
	}
	return false
}

// DisabledThinking is the Messages API's thinking object that turns thinking off. It is built here, with the rest of
// the providers' request formats, so callers that force it (the model probe) send the same bytes.
func DisabledThinking() map[string]any { return map[string]any{"type": "disabled"} }

// ApplyReasoningEffort keeps connection probes and runtime calls on the same wire format.
// False means this protocol cannot express the requested effort; Chat and Responses validate model-specific levels upstream.
func ApplyReasoningEffort(body map[string]any, api, model, effort string) bool {
	return strings.TrimSpace(effort) == "" || encodeReasoningEffort(body, api, model, effort) != ""
}

func (r Request) reportEffort(effort string) {
	if r.OnEffort != nil {
		r.OnEffort(effort)
	}
}

// encodeReasoningEffort returns the level represented by the fields it writes.
// Keep provider spellings and model-specific fallbacks in this encoder.
func encodeReasoningEffort(body map[string]any, api, model, effort string) string {
	level := strings.ToLower(strings.TrimSpace(effort))
	if level == "" {
		return ""
	}
	if ChatNoThinking(level) {
		level = "off"
	}
	switch api {
	case "chat", "responses":
		value := level
		if level == "off" {
			value = "none"
		}
		if api == "chat" {
			body["reasoning_effort"] = value
		} else {
			body["reasoning"] = map[string]any{"effort": value}
		}
	default:
		switch level {
		case "off":
			if !messagesThinkingDisabledUnsupported(model) {
				body["thinking"] = DisabledThinking()
				return level
			}
			if strings.Contains(strings.ToLower(model), "sonnet-5-5") {
				body["thinking"] = map[string]any{"type": "between_tools"}
			}
			level = "low"
		case "low", "medium", "high", "xhigh", "max":
		default:
			return ""
		}
		body["output_config"] = map[string]any{"effort": level}
	}
	return level
}

// respond calls the Responses API. It always streams: some compatible endpoints (Codex-backed relays) reject
// stream=false, and the text is just the concatenated output_text deltas. The system prompt goes in as a developer
// message rather than `instructions`, which those relays replace with their own. Events are framed as SSE
// (SSEEvents), and a stream that ends before its terminal event (completed, incomplete or failed) was cut: an error
// wrapping io.ErrUnexpectedEOF, not a short reply.
func (c *Client) respond(ctx context.Context, hc *http.Client, key string, r Request) (reply Reply, answered bool, err error) {
	input := []any{map[string]any{"role": "developer", "content": r.System}}
	for i, m := range r.Messages {
		input = append(input, map[string]any{"role": m.Role, "content": encodeResponsesContent(m, r.turnParts(i))})
	}
	req := map[string]any{"model": c.cfg.Model, "store": false, "stream": true, "input": input}
	if r.BoundOutput && r.MaxTokens > 0 {
		req["max_output_tokens"] = r.MaxTokens
	}
	effortKey := responsesEffortCacheKey(c.cfg.BaseURL, key, c.cfg.Model, c.cfg.ViaMachine)
	var effort string
	droppedOff := false
	triedOffFallback := false
	if !c.cfg.ModelNoEffort {
		requested := ConnectionReasoningEffort(c.cfg.BaseURL, "responses", c.cfg.Model, effortForRequest(c.cfg, r))
		if ChatNoThinking(requested) && processResponsesEffortCache.omitOff(effortKey) {
			fallback := responsesOffFallback(c.cfg)
			if fallback == "" {
				fallback = processResponsesEffortCache.offFallback(effortKey)
			}
			if fallback != "" && !processResponsesEffortCache.omitLevel(effortKey, fallback) {
				requested = fallback
				triedOffFallback = true
			} else {
				requested = ""
				droppedOff = true
			}
		}
		effort = encodeReasoningEffort(req, "responses", c.cfg.Model, requested)
	}
	if temp, ok := validTemperatureInRange(r.Temperature, 0.0, 2.0); ok && !droppedOff && (effort == "" || ChatNoThinking(effort)) {
		req["temperature"] = temp
	}
	unstructured := false // the upstream refused r.Schema: the answer is asked for without it
	if r.Schema.set() {
		req["text"] = r.Schema.responsesFormat()
		defer func() { reply.Unstructured = unstructured }()
	}
	for {
		got, answered, effortRetry, err := c.responsesAttempt(ctx, hc, key, r, req, &effort, triedOffFallback, &unstructured)
		if effortRetry.retry {
			delete(req, "reasoning")
			delete(req, "temperature")
			if p := HeldActive(c.cfg); p != nil {
				return Reply{}, false, &PausedError{*p}
			}
			if effortRetry.fromOff {
				fallback := effortRetry.fallback
				if fallback != "" && processResponsesEffortCache.omitLevel(effortKey, fallback) {
					fallback = ""
				}
				if responsesOffFallback(c.cfg) != "" {
					processResponsesEffortCache.rememberOffRejection(effortKey, "")
				} else {
					processResponsesEffortCache.rememberOffRejection(effortKey, fallback)
				}
				if fallback != "" {
					effort = encodeReasoningEffort(req, "responses", c.cfg.Model, fallback)
					triedOffFallback = true
					logf("ai: responses: gateway rejected reasoning.effort=none; retrying once at effort %s", effort)
					continue
				}
				effort = ""
				triedOffFallback = false
				logf("ai: responses: gateway rejected reasoning.effort=none; retrying once without reasoning")
				continue
			}
			processResponsesEffortCache.rememberLevelRejection(effortKey, effort)
			effort = "" // a subsequent rejection is final
			triedOffFallback = false
			logf("ai: responses: gateway rejected fallback reasoning.effort; retrying once without reasoning")
			continue
		}
		return got, answered, err
	}
}

type responsesEffortRetry struct {
	retry    bool
	fromOff  bool
	fallback string
}

func (c *Client) responsesAttempt(ctx context.Context, hc *http.Client, key string, r Request, req map[string]any, effort *string, triedOffFallback bool, unstructured *bool) (reply Reply, answered bool, effortRetry responsesEffortRetry, err error) {
	body, _ := json.Marshal(req)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, apiEndpoint(c.cfg.BaseURL, "responses"), bytes.NewReader(body))
	if err != nil {
		return reply, false, responsesEffortRetry{}, err
	}
	c.setCustomHeaders(hreq)
	hreq.Header.Set("content-type", "application/json")
	hreq.Header.Set("accept", "text/event-stream")
	c.setAPIKey(hreq, key, "")
	c.setGatewayHeaders(ctx, hreq, r)
	r.reportEffort(*effort)
	resp, err := hc.Do(hreq)
	if err != nil {
		return reply, false, responsesEffortRetry{}, fmt.Errorf("ai: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		badRequest := readErr == nil && ctx.Err() == nil &&
			(resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) &&
			!HasRecognizedErrorCode(raw)
		effortForbidden := readErr == nil && ctx.Err() == nil &&
			resp.StatusCode == http.StatusForbidden && ChatNoThinking(*effort) &&
			!HasRecognizedErrorCode(raw) && isEffortForbiddenError(raw)
		if (badRequest && ResponsesRejectsOff(raw, *effort)) || effortForbidden {
			return reply, false, responsesEffortRetry{
				retry:    true,
				fromOff:  true,
				fallback: responsesOffFallbackForRejection(c.cfg, raw, "", effortForbidden),
			}, nil
		}
		if badRequest && triedOffFallback && responsesRejectsFallbackEffort(raw, *effort) {
			return reply, false, responsesEffortRetry{retry: true, fromOff: false}, nil
		}
		if readErr == nil && ctx.Err() == nil && resp.StatusCode == http.StatusBadRequest && !*unstructured && req["text"] != nil &&
			rejectsSchema(raw) {
			delete(req, "text")
			*unstructured = true // a second rejection is final
			logf("ai: responses: the upstream refused text.format (structured output); asking once more without it")
			return c.responsesAttempt(ctx, hc, key, r, req, effort, triedOffFallback, unstructured)
		}
		return reply, false, responsesEffortRetry{}, c.newHTTPError(resp, raw, key)
	}

	var b strings.Builder
	var bd outputBreakdown
	refused := false // a refusal content part came: the model declined, whatever else the stream says
	// partial keeps the model/usage any event has already reported, for the read-error return below.
	var partial Reply
	// event acts on one event's data, and done says it ended the stream, with the reply and error to return. ended
	// returns them: a limit the stream reported is no answer, so it holds the gate like the HTTP 429 it stands for.
	ended := func(got Reply, err error) (Reply, bool, responsesEffortRetry, error) {
		var limit *streamLimit
		return got, !errors.As(err, &limit), responsesEffortRetry{}, err
	}
	event := func(data string) (reply Reply, done bool, err error) {
		var ev struct {
			Type    json.RawMessage `json:"type"`
			Delta   string          `json:"delta"`
			Message json.RawMessage `json:"message"`
			Code    json.RawMessage `json:"code"` // an error event's
			Param   json.RawMessage `json:"param"`
			Error   json.RawMessage `json:"error"`
			// Part is the content part of response.content_part.added/done: type output_text or refusal.
			Part struct {
				Type string `json:"type"`
			} `json:"part"`
			Response struct {
				Model             string          `json:"model"`
				Error             json.RawMessage `json:"error"`
				IncompleteDetails *struct {
					Reason string `json:"reason"`
				} `json:"incomplete_details"`
				Usage *responsesUsage `json:"usage"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return reply, false, nil
		}
		// Any event's response object can name the model and report usage (possibly partial, before the terminal
		// response.completed). Keep the latest so a stream cut by a read error still returns what was metered.
		if ev.Response.Model != "" {
			partial.Model = ev.Response.Model
		}
		if ev.Response.Usage != nil {
			partial.Usage = ev.Response.Usage.usage()
			if rt := ev.Response.Usage.OutputTokensDetails.ReasoningTokens; rt > 0 {
				bd.reportedThinking = rt
			}
		}
		finished := func() Reply {
			return Reply{Text: b.String(), Model: ev.Response.Model, Usage: ev.Response.Usage.usage()}
		}
		errorParam := func(raw json.RawMessage) string {
			var obj struct {
				Param string `json:"param"`
			}
			if len(raw) > 0 && json.Unmarshal(raw, &obj) == nil {
				return obj.Param
			}
			return ""
		}
		failureDetails := func() (code, param, msg string) {
			code, param, msg = decodeErrorCode(ev.Code), decodeErrorString(ev.Param), decodeErrorString(ev.Message)
			if _, nestedCode, nestedMsg, ok := errorOf(ev.Error); ok {
				code, msg = cmp.Or(nestedCode, code), cmp.Or(nestedMsg, msg)
			}
			param = cmp.Or(errorParam(ev.Error), param)
			if _, responseCode, responseMsg, ok := errorOf(ev.Response.Error); ok { // response.error is most specific
				code, msg = cmp.Or(responseCode, code), cmp.Or(responseMsg, msg)
			}
			param = cmp.Or(errorParam(ev.Response.Error), param)
			return code, param, msg
		}
		eventType := decodeErrorString(ev.Type)
		switch eventType {
		case "response.output_text.delta":
			b.WriteString(ev.Delta)
			bd.answerRunes += utf8.RuneCountInString(ev.Delta)
			if r.OnText != nil && ev.Delta != "" {
				r.OnText(ev.Delta)
			}
		case "response.reasoning_text.delta", "response.reasoning_summary_text.delta", "response.reasoning.delta":
			bd.thinkingRunes += utf8.RuneCountInString(ev.Delta)
		case "response.refusal.delta", "response.refusal.done":
			refused = true
		case "response.content_part.added", "response.content_part.done":
			if ev.Part.Type == "refusal" {
				refused = true
			}
		case "response.completed":
			reply = finished()
			if refused { // a refusal part, whatever text came with it: the same as the Messages API's stop_reason
				return Reply{Model: reply.Model, Usage: reply.Usage}, true, &RefusalError{StopReason: "refusal"}
			}
			return reply, true, nil
		case "response.incomplete":
			reason := ""
			if d := ev.Response.IncompleteDetails; d != nil {
				reason = d.Reason
			}
			if reason == "content_filter" || refused { // stopped by a filter: declined, not a failure to retry
				if reason != "content_filter" {
					reason = "refusal"
				}
				reply = finished()
				return Reply{Model: reply.Model, Usage: reply.Usage}, true, &RefusalError{StopReason: reason}
			}
			if reason == "max_output_tokens" {
				fin := finished()
				logTruncatedReply("responses", cmp.Or(fin.Model, c.cfg.Model), r.MaxTokens, r.DisableThinking, fin, bd)
			}
			code, _, msg := failureDetails()
			return reply, true, streamFailureError(eventType, code, msg)
		case "response.failed", "error":
			code, param, msg := failureDetails()
			if ctx.Err() == nil && b.Len() == 0 && !refused {
				if responsesStreamRejectsOff(code, param, msg, *effort) {
					effortRetry = responsesEffortRetry{
						retry:    true,
						fromOff:  true,
						fallback: responsesOffFallbackForRejection(c.cfg, nil, msg, isEffortForbiddenCode(code)),
					}
					return reply, true, nil
				}
				if triedOffFallback && responsesStreamRejectsFallbackEffort(code, param, msg, *effort) {
					effortRetry = responsesEffortRetry{retry: true, fromOff: false}
					return reply, true, nil
				}
			}
			return reply, true, streamFailureError(eventType, code, msg)
		}
		return reply, false, nil
	}
	var (
		got     Reply
		gotErr  error
		stopped bool
	)
	if readErr := SSEEvents(resp.Body, func(data string) bool {
		got, stopped, gotErr = event(data)
		return stopped
	}); readErr != nil {
		if effortRetry.retry {
			return reply, false, effortRetry, nil
		}
		return partial, true, responsesEffortRetry{}, fmt.Errorf("ai: read stream: %w", readErr)
	}
	if effortRetry.retry {
		return reply, false, effortRetry, nil
	}
	if stopped {
		return ended(got, gotErr)
	}
	return reply, true, responsesEffortRetry{}, streamCut(b.Len() > 0, "response") // no terminal event
}

// JSON asks for a JSON object and decodes the first one in the reply into out.
func (c *Client) JSON(ctx context.Context, system, user string, out any) error {
	return c.JSONMax(ctx, system, user, 1024, out)
}

// JSONMax is JSON with room for a longer answer (summaries). A reply cut off at maxTokens before its object closed is
// asked for once more with twice the room (and thinking off when the thinking took all of it, JSONRequest); cut off
// again, the error says so (ErrTruncated) instead of blaming the JSON.
func (c *Client) JSONMax(ctx context.Context, system, user string, maxTokens int, out any) error {
	return c.JSONRequest(ctx, Request{
		System:    system,
		Messages:  []Message{{Role: RoleUser, Content: user}},
		MaxTokens: maxTokens,
	}, out)
}

// JSONMaxNoThinking is JSONMax with extended thinking disabled so structured writers spend their full MaxTokens budget
// on the JSON answer instead of reasoning blocks.
func (c *Client) JSONMaxNoThinking(ctx context.Context, system, user string, maxTokens int, out any) error {
	return c.JSONRequest(ctx, Request{
		System:          system,
		Messages:        []Message{{Role: RoleUser, Content: user}},
		MaxTokens:       maxTokens,
		DisableThinking: true,
	}, out)
}

// JSONRequest asks for a JSON object using req and decodes the first one in the reply into out.
// Request options such as DisableThinking and BoundOutput are preserved across the single doubled-budget retry when a
// reply stops at MaxTokens before closing its object; cut off again, the error wraps ErrTruncated. A reply that spent
// the whole budget on thinking and has no answer text at all is asked for again with thinking off too: a model that
// thinks before answering would otherwise spend the doubled room the same way. Thinking off is then a guess, so an
// upstream that refuses it (offGuessRefused) is asked once more with the caller's own settings and the doubled room.
// A call is therefore at most three Chat calls: the first, the retry, and that one only after a refused guess.
func (c *Client) JSONRequest(ctx context.Context, req Request, out any) error {
	// A typed answer can carry its own schema through model decorators that
	// only forward the output destination. An explicit request takes precedence.
	if req.Schema == nil {
		if answer, ok := out.(interface{ JSONOutputSchema() *Schema }); ok {
			req.Schema = answer.JSONOutputSchema()
		}
	}
	req.System = prompts.RenderJSONOnly(req.System)
	if req.MaxTokens <= 0 {
		req.MaxTokens = 1024
	}
	// guessedOff: the retry asks for thinking off in the caller's place; these are the caller's own settings.
	var guessedOff *[2]bool
	for attempt := 0; ; attempt++ {
		r, err := c.Chat(ctx, req)
		if err != nil && guessedOff != nil && offGuessRefused(err) {
			// The upstream took the caller's request and refused only the guess: ask once more as the caller did,
			// with the doubled room, so the guess never turns a call that worked before into a failed one.
			logf("ai: upstream refused thinking off on the retry (%s); retrying once with the caller's settings", LogReason(err))
			req.DisableThinking, req.thoughtThrough = guessedOff[0], guessedOff[1]
			guessedOff = nil
			r, err = c.Chat(ctx, req)
		}
		if err != nil {
			return err
		}
		obj, err := FirstObject(r.Text)
		if err == nil {
			uerr := unmarshalReply([]byte(obj), out)
			if uerr == nil {
				return nil
			}
			var syntax *json.SyntaxError
			if errors.As(uerr, &syntax) {
				if alt, aerr := tolerantFirstObject(r.Text); aerr == nil && alt != obj && unmarshalReply([]byte(alt), out) == nil {
					return nil
				}
			}
			return uerr
		}
		if err == ErrUnterminated && !r.Truncated {
			if alt, aerr := tolerantFirstObject(r.Text); aerr == nil && unmarshalReply([]byte(alt), out) == nil {
				return nil
			}
		}
		if !r.Truncated {
			return err
		}
		if attempt > 0 {
			return fmt.Errorf("%w (max_tokens %d)", ErrTruncated, req.MaxTokens)
		}
		if r.TruncatedWithoutText() && !req.filteredEffort {
			if req.DisableThinking {
				logf("ai: reply spent max_tokens %d on thinking with no answer although thinking off was asked; retrying once with twice the room", req.MaxTokens)
			} else {
				logf("ai: reply spent max_tokens %d on thinking with no answer; retrying once with thinking off", req.MaxTokens)
			}
			guessedOff = &[2]bool{req.DisableThinking, req.thoughtThrough}
			req.DisableThinking, req.thoughtThrough = true, true
		}
		req.MaxTokens *= 2
	}
}

// offGuessRefused reports whether err is an upstream's refusal of a request's shape (HTTP 400 or 422) that is not about
// the conversation itself: not a prompt too long, a model it does not serve or an image it does not take, which the
// caller's own settings would meet again.
func offGuessRefused(err error) bool {
	status := HTTPStatus(err)
	return (status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) &&
		!IsContextTooLong(err) && !IsModelUnavailable(err) && !IsImageInputUnsupported(err)
}

// ErrNoObject: the reply holds no JSON object at all.
var ErrNoObject = aiwire.ErrNoObject

// ErrUnterminated: the reply's JSON object never closes (and the reply was not cut off at max_tokens).
var ErrUnterminated = aiwire.ErrUnterminated

// ErrTruncated: the reply stopped at max_tokens before the answer was complete, even with the room doubled.
var ErrTruncated = aiwire.ErrTruncated

// ErrRefused: the model declined the request (the Messages API's stop_reason "refusal", e.g. a safety classifier).
// The same input is declined again, so sending it as is once more only spends a call.
var ErrRefused = aiwire.ErrRefused

// RefusalError is ErrRefused with what the upstream said: StopReason is "refusal" (the Messages API's stop_reason, a
// Responses API refusal part or a Chat Completions refusal delta) or "content_filter" (an incomplete response's reason
// or a Chat Completions finish_reason). errors.Is(err, ErrRefused) holds for it; the Reply returned with it still has
// the call's Model and Usage.
type RefusalError struct {
	StopReason string
}

func (e *RefusalError) Error() string { return ErrRefused.Error() }
func (e *RefusalError) Unwrap() error { return ErrRefused }

// FirstObject extracts the first balanced {...} from model output (tolerating fences and chatter).
func FirstObject(s string) (string, error) {
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return "", ErrNoObject
	}
	depth, inStr, esc := 0, false, false
	for i := start; i < len(s); i++ {
		ch := s[i]
		switch {
		case esc:
			esc = false
		case ch == '\\' && inStr:
			esc = true
		case ch == '"':
			inStr = !inStr
		case inStr:
		case ch == '{':
			depth++
		case ch == '}':
			depth--
			if depth == 0 {
				return s[start : i+1], nil
			}
		}
	}
	return "", ErrUnterminated
}

// tolerantFirstObject mirrors FirstObject using container-aware string boundary detection
// when an unescaped interior quote inside a string field caused FirstObject to lose brace parity.
func tolerantFirstObject(s string) (string, error) {
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return "", ErrNoObject
	}
	data := []byte(s)
	var stack []jsonFrame
	var arrayMemo []int8
	inStr, inKey, esc := false, false, false
	for i := start; i < len(data); i++ {
		ch := data[i]
		if esc {
			esc = false
			continue
		}
		if inStr {
			if ch == '\\' {
				esc = true
				continue
			}
			if ch == '"' && closesJSONString(data, i, inKey, stack, &arrayMemo) {
				inStr = false
				finishJSONString(&stack, inKey)
				inKey = false
			}
			continue
		}
		switch ch {
		case '"':
			inStr = true
			inKey = expectingObjectKey(stack)
		case '{', '[':
			stepJSONContainerOpen(&stack, ch)
			if len(stack) == 0 {
				return "", ErrUnterminated
			}
		case '}', ']':
			stepJSONContainerClose(&stack)
			if len(stack) == 0 {
				return s[start : i+1], nil
			}
		case ':':
			if n := len(stack); n > 0 && stack[n-1].kind == '{' {
				stack[n-1].phase = jsonPhaseValue
			}
		case ',':
			stepJSONComma(&stack)
		case ' ', '\t', '\r', '\n':
		default:
			stepJSONScalar(&stack)
		}
	}
	return "", ErrUnterminated
}

type jsonFrame struct {
	kind  byte
	phase uint8
}

const (
	jsonPhaseKeyOrEnd uint8 = iota
	jsonPhaseColon
	jsonPhaseValue
	jsonPhaseCommaOrEnd
)

func expectingObjectKey(stack []jsonFrame) bool {
	n := len(stack)
	return n > 0 && stack[n-1].kind == '{' && stack[n-1].phase == jsonPhaseKeyOrEnd
}

func finishJSONString(stack *[]jsonFrame, inKey bool) {
	n := len(*stack)
	if n == 0 {
		return
	}
	if inKey && (*stack)[n-1].kind == '{' {
		(*stack)[n-1].phase = jsonPhaseColon
		return
	}
	(*stack)[n-1].phase = jsonPhaseCommaOrEnd
}

func stepJSONContainerOpen(stack *[]jsonFrame, kind byte) {
	if n := len(*stack); n > 0 {
		(*stack)[n-1].phase = jsonPhaseCommaOrEnd
	}
	phase := jsonPhaseValue
	if kind == '{' {
		phase = jsonPhaseKeyOrEnd
	}
	*stack = append(*stack, jsonFrame{kind: kind, phase: phase})
}

func stepJSONContainerClose(stack *[]jsonFrame) {
	if len(*stack) == 0 {
		return
	}
	*stack = (*stack)[:len(*stack)-1]
	if n := len(*stack); n > 0 {
		(*stack)[n-1].phase = jsonPhaseCommaOrEnd
	}
}

func stepJSONComma(stack *[]jsonFrame) {
	n := len(*stack)
	if n == 0 {
		return
	}
	if (*stack)[n-1].kind == '{' {
		(*stack)[n-1].phase = jsonPhaseKeyOrEnd
		return
	}
	(*stack)[n-1].phase = jsonPhaseValue
}

func stepJSONScalar(stack *[]jsonFrame) {
	n := len(*stack)
	if n > 0 && (*stack)[n-1].phase == jsonPhaseValue {
		(*stack)[n-1].phase = jsonPhaseCommaOrEnd
	}
}

func skipJSONSpace(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

// looksLikeObjectKeyAt reports whether data[k:] starts with `"key":` for a JSON object entry.
func looksLikeObjectKeyAt(data []byte, k int) bool {
	if k >= len(data) || data[k] != '"' {
		return false
	}
	esc := false
	for i := k + 1; i < len(data); i++ {
		if esc {
			esc = false
			continue
		}
		switch data[i] {
		case '\\':
			esc = true
		case '\n', '\r':
			return false
		case '"':
			next := skipJSONSpace(data, i+1)
			return next < len(data) && data[next] == ':'
		}
	}
	return false
}

// looksLikeArrayValueOrClose reports whether data[k:] starts either `]` or a
// valid remainder of a JSON array (one or more complete values separated by commas
// and terminated by `]`), preventing quoted comma-separated prose inside a
// single element (such as `"a", "b" 说明`) from splitting into separate items.
// Memo caches validated positions across the array so fixEscapes stays O(N).
func looksLikeArrayValueOrClose(data []byte, k int, memo *[]int8) bool {
	if k >= len(data) {
		return false
	}
	if data[k] == ']' {
		return true
	}
	if *memo == nil {
		*memo = make([]int8, len(data)+1)
	}
	var visited []int
	mark := func(valid bool) bool {
		val := int8(-1)
		if valid {
			val = 1
		}
		for _, pos := range visited {
			(*memo)[pos] = val
		}
		return valid
	}
	for {
		if state := (*memo)[k]; state != 0 {
			return mark(state > 0)
		}
		visited = append(visited, k)
		end, ok := scanJSONValueEnd(data, k)
		if !ok {
			return mark(false)
		}
		next := skipJSONSpace(data, end)
		if next >= len(data) {
			return mark(false)
		}
		switch data[next] {
		case ']':
			return mark(true)
		case ',':
			k = skipJSONSpace(data, next+1)
			if k >= len(data) {
				return mark(false)
			}
			if data[k] == ']' {
				return mark(true)
			}
		default:
			return mark(false)
		}
	}
}

func scanJSONValueEnd(data []byte, k int) (int, bool) {
	if k >= len(data) {
		return 0, false
	}
	switch ch := data[k]; ch {
	case '"':
		return scanJSONStringEnd(data, k, ",]")
	case '{', '[':
		return scanJSONContainerEnd(data, k)
	case 't':
		if bytes.HasPrefix(data[k:], []byte("true")) {
			return k + 4, true
		}
		return 0, false
	case 'f':
		if bytes.HasPrefix(data[k:], []byte("false")) {
			return k + 5, true
		}
		return 0, false
	case 'n':
		if bytes.HasPrefix(data[k:], []byte("null")) {
			return k + 4, true
		}
		return 0, false
	default:
		if ch == '-' || (ch >= '0' && ch <= '9') {
			return scanJSONNumberEnd(data, k)
		}
		return 0, false
	}
}

func scanJSONStringEnd(data []byte, k int, delims string) (int, bool) {
	esc := false
	interior := 0
	for i := k + 1; i < len(data); i++ {
		if esc {
			esc = false
			continue
		}
		switch data[i] {
		case '\\':
			esc = true
		case '"':
			next := skipJSONSpace(data, i+1)
			if next < len(data) && strings.IndexByte(delims, data[next]) >= 0 {
				if delims != ":" && interior%2 == 1 {
					return 0, false
				}
				return i + 1, true
			}
			interior++
		}
	}
	return 0, false
}

func scanJSONNumberEnd(data []byte, k int) (int, bool) {
	i := k
	if data[i] == '-' {
		i++
	}
	if i >= len(data) {
		return 0, false
	}
	if data[i] == '0' {
		i++
	} else if data[i] >= '1' && data[i] <= '9' {
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
		}
	} else {
		return 0, false
	}
	if i < len(data) && data[i] == '.' {
		i++
		if i >= len(data) || data[i] < '0' || data[i] > '9' {
			return 0, false
		}
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
		}
	}
	if i < len(data) && (data[i] == 'e' || data[i] == 'E') {
		i++
		if i < len(data) && (data[i] == '+' || data[i] == '-') {
			i++
		}
		if i >= len(data) || data[i] < '0' || data[i] > '9' {
			return 0, false
		}
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
		}
	}
	return i, true
}

func scanJSONContainerEnd(data []byte, k int) (int, bool) {
	var stack [32]byte
	var expectKey [32]bool
	depth := 1
	stack[0] = data[k]
	expectKey[0] = data[k] == '{'
	for i := k + 1; i < len(data); i++ {
		switch data[i] {
		case '"':
			delims := ",]"
			if stack[depth-1] == '{' {
				if expectKey[depth-1] {
					delims = ":"
				} else {
					delims = ",}"
				}
			}
			end, ok := scanJSONStringEnd(data, i, delims)
			if !ok {
				return 0, false
			}
			i = end - 1
		case ':':
			if stack[depth-1] == '{' {
				expectKey[depth-1] = false
			}
		case ',':
			if stack[depth-1] == '{' {
				expectKey[depth-1] = true
			}
		case '{', '[':
			if depth >= len(stack) {
				return 0, false
			}
			stack[depth] = data[i]
			expectKey[depth] = data[i] == '{'
			depth++
		case '}':
			if depth == 0 || stack[depth-1] != '{' {
				return 0, false
			}
			depth--
			if depth == 0 {
				return i + 1, true
			}
		case ']':
			if depth == 0 || stack[depth-1] != '[' {
				return 0, false
			}
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return 0, false
}

func closesJSONString(data []byte, quoteAt int, inKey bool, stack []jsonFrame, arrayMemo *[]int8) bool {
	j := skipJSONSpace(data, quoteAt+1)
	if inKey {
		return j < len(data) && data[j] == ':'
	}
	if len(stack) == 0 {
		return j == len(data)
	}
	if j >= len(data) {
		return false
	}
	switch stack[len(stack)-1].kind {
	case '{':
		if data[j] == '}' {
			return true
		}
		if data[j] == ',' {
			k := skipJSONSpace(data, j+1)
			return k < len(data) && (data[k] == '}' || looksLikeObjectKeyAt(data, k))
		}
		return false
	case '[':
		if data[j] == ']' {
			return true
		}
		if data[j] == ',' {
			return looksLikeArrayValueOrClose(data, skipJSONSpace(data, j+1), arrayMemo)
		}
		return false
	}
	return false
}

// unmarshalReply is json.Unmarshal for a model's object, whose strings may hold what JSON does not allow there: an
// escape JSON lacks (#2151: \' as JavaScript and Python write a quote, a lone backslash as in a Windows path), a
// control character written as it is (#4872: the line breaks of a summary in paragraphs, a tab), or an unescaped
// interior double quote inside a string. Those are repaired only when the object does not parse as it is, so valid
// JSON is never touched; when the repair does not help, the first error stands, as it is the one that says what the
// model wrote.
func unmarshalReply(data []byte, out any) error {
	err := json.Unmarshal(data, out)
	var syntax *json.SyntaxError
	if err == nil || !errors.As(err, &syntax) {
		return err
	}
	if fixed, changed := fixEscapes(data); changed && json.Unmarshal(fixed, out) == nil {
		return nil
	}
	return err
}

// fixEscapes rewrites, inside strings, what JSON does not allow there: \' becomes a quote, any other unknown \x a
// literal backslash followed by x, a control character (U+0000–U+001F) written as it is its escape, and unescaped
// interior double quotes become \". The escapes JSON has are kept as they are, and so is everything outside strings
// (line breaks and tabs are whitespace there).
func fixEscapes(data []byte) ([]byte, bool) {
	var b bytes.Buffer
	b.Grow(len(data) + 16)
	var stack []jsonFrame
	var arrayMemo []int8
	changed, inStr, inKey := false, false, false
	for i := 0; i < len(data); i++ {
		ch := data[i]
		if !inStr {
			switch ch {
			case '"':
				inStr = true
				inKey = expectingObjectKey(stack)
			case '{', '[':
				stepJSONContainerOpen(&stack, ch)
			case '}', ']':
				stepJSONContainerClose(&stack)
			case ':':
				if n := len(stack); n > 0 && stack[n-1].kind == '{' {
					stack[n-1].phase = jsonPhaseValue
				}
			case ',':
				stepJSONComma(&stack)
			case ' ', '\t', '\r', '\n':
			default:
				stepJSONScalar(&stack)
			}
			b.WriteByte(ch)
			continue
		}
		switch {
		case ch == '"':
			if closesJSONString(data, i, inKey, stack, &arrayMemo) {
				inStr = false
				finishJSONString(&stack, inKey)
				inKey = false
				b.WriteByte(ch)
			} else {
				b.WriteString(`\"`)
				changed = true
			}
			continue
		case ch == '\\' && i+1 < len(data):
			switch next := data[i+1]; next {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				b.WriteByte(ch)
				b.WriteByte(next)
				i++
			case 'u':
				if hasFourHex(data, i+2) {
					b.WriteByte(ch)
					b.WriteByte(next)
					i++
				} else {
					b.WriteString(`\\`)
					changed = true
				}
			case '\'':
				b.WriteByte(next)
				i++
				changed = true
			default:
				b.WriteString(`\\`)
				changed = true
			}
			continue
		case ch < 0x20:
			b.WriteString(controlEscape(ch))
			changed = true
			continue
		}
		b.WriteByte(ch)
	}
	return b.Bytes(), changed
}

func hasFourHex(data []byte, start int) bool {
	if start+4 > len(data) {
		return false
	}
	for _, c := range data[start : start+4] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// controlEscape is JSON's escape for a control character: the short one where JSON has it, \u00XX for the rest.
func controlEscape(ch byte) string {
	switch ch {
	case '\n':
		return `\n`
	case '\r':
		return `\r`
	case '\t':
		return `\t`
	case '\b':
		return `\b`
	case '\f':
		return `\f`
	}
	return fmt.Sprintf(`\u%04x`, ch)
}
