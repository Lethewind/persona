package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// A managed Codex provider's gateway may serve Codex's own model catalog: each model's context window, compaction
// limit, thinking levels and instructions, in the shape Codex reads from its backend (codex-rs ModelInfo). Without it
// Codex treats the gateway as OpenAI: its picker lists the bundled OpenAI models and a model only the gateway has runs
// on fallback metadata. Codex reads a catalog from a provider's model_catalog_url (0.156 and later; by default since
// 0.161, when api_key_model_discovery became stable), asking `<url>?client_version=<its version>` with the provider's
// key. Once a provider has one, it is the only list Codex uses: one that fails leaves Codex with no list, so the
// URL is passed only where the node found a catalog there, and kept through a probe that could not tell.
//
// The node looks for it by the answer's shape, never the gateway's name (docs/integrations/codex.md, "Gateway model
// catalog"): the probe asks what Codex would, and a catalog is an object whose `models` are Codex model entries.

// codexCatalogPaths are where, below the provider's base URL (the one ending in /v1), a gateway may serve the catalog,
// most likely first: Codex's own path for its backend's catalog (some gateways answer it in Codex's shape when the
// request carries client_version, and with OpenAI's list otherwise), then /codex/models (a gateway that keeps /models
// for OpenAI's list).
var codexCatalogPaths = []string{"/models", "/codex/models"}

// codexCatalogMinVersion is the first Codex that reads a provider's catalog without a feature switch.
var codexCatalogMinVersion = codexmodel.CatalogMinVersion

// codexCatalogTimeout bounds the whole probe (both paths at once), as Codex bounds its own catalog request.
var codexCatalogTimeout = 5 * time.Second

// codexCatalogTTL: an answer, a catalog or none, is fresh this long per gateway, key, proxy and Codex version.
const codexCatalogTTL = 10 * time.Minute

// codexCatalogStale: an answer older than codexCatalogTTL but younger than this is still given at once, and the gateway
// is asked again in the background for the next start: once a gateway has answered, a start never waits on the probe.
const codexCatalogStale = 24 * time.Hour

// codexCatalogRetry: after a probe that could not tell (no answer in time, a 5xx, 408 or 429), or a codex --version
// that failed, it is tried again this soon; a catalog found before is kept meanwhile.
const codexCatalogRetry = time.Minute

// codexCatalogMost is the most of an answer the probe reads; a larger one is not taken for a catalog.
const codexCatalogMost = 32 << 20

// codexCatalogWait is the most launcher.env waits for the whole lookup (finding codex, its version, the probe): well
// under the 10 seconds `personad launch` waits for the node (nodecmd.LaunchNodeWait), so a lookup never fails a start.
// Past it the answer has no catalog, as before, and the lookup goes on: what it finds is kept for the next start.
var codexCatalogWait = 2 * time.Second

// codexVersionTimeout bounds one `codex --version`. It is the node-side name of
// the codexdiscovery SWR timeout; the value stays injectable for the node
// managed.go comment and any node tests.
var codexVersionTimeout = codexdiscovery.VersionSWRTimeout

var codexCatalogLookups singleflight.Group

// CodexCatalogWait is codexCatalogWait, for nodecmd's check that `personad launch` waits well longer for the node.
func CodexCatalogWait() time.Duration { return codexCatalogWait }

// codexCatalogAnswer is what the probe last learned of a gateway.
type codexCatalogAnswer struct {
	url   string    // the catalog, "" for none
	at    time.Time // when the gateway said so
	fresh time.Time // until when it is not asked again
}

var codexCatalogCache = struct {
	sync.Mutex
	got    map[string]codexCatalogAnswer
	flight singleflight.Group
}{got: map[string]codexCatalogAnswer{}}

// codexCatalogInput is what a provider's catalog lookup depends on, as its codex will see it (managedEnv: the
// provider's own env included): the gateway, the key and the proxies, with id naming them for one lookup at a time.
type codexCatalogInput struct {
	name, base, key, id string
	env                 map[string]string
}

// codexCatalogInputOf is l's lookup input; false when l is no Codex provider with a gateway and a key of Persona's to
// describe (its arguments choose their own provider or profile).
func codexCatalogInputOf(l proto.ManagedLauncher) (codexCatalogInput, bool) {
	if l.AgentType() != "codex" || modelpool.ChoosesProvider(l.Args) {
		return codexCatalogInput{}, false
	}
	own := managedEnv(l)
	base, key := strings.TrimRight(envValue(own, "OPENAI_BASE_URL"), "/"), envValue(own, "OPENAI_API_KEY")
	if u, err := url.Parse(base); base == "" || key == "" || err != nil || u.RawQuery != "" || u.Fragment != "" {
		return codexCatalogInput{}, false
	}
	env := map[string]string{}
	for _, kv := range append(os.Environ(), own...) {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	sum := sha256.Sum256([]byte(key))
	id := strings.Join([]string{base, hex.EncodeToString(sum[:]), env["http_proxy"], env["HTTP_PROXY"], env["https_proxy"],
		env["HTTPS_PROXY"], env["no_proxy"], env["NO_PROXY"]}, "\x00")
	return codexCatalogInput{name: l.Name, base: base, key: key, id: id, env: env}, true
}

// codexCatalogFor is codexCatalog as launcher.env asks for it: waited for at most codexCatalogWait, after which l's
// codex starts without a catalog while the lookup goes on (one per gateway, key and proxy at a time).
func (n *Node) codexCatalogFor(l proto.ManagedLauncher) (catalog, codex string) {
	in, ok := codexCatalogInputOf(l)
	if !ok {
		return "", ""
	}
	got := codexCatalogLookups.DoChan(in.id, func() (any, error) {
		var v [2]string
		defer n.survive(in.name, "looking for its gateway's Codex model catalog") // a goroutine of singleflight's
		v[0], v[1] = n.codexCatalogOf(context.Background(), in)
		return v, nil
	})
	wait := time.NewTimer(codexCatalogWait)
	defer wait.Stop()
	select {
	case r := <-got:
		v, _ := r.Val.([2]string)
		return v[0], v[1]
	case <-wait.C:
		n.logf("launcher %s: no answer on its gateway's Codex model catalog within %s; starting without it, still asking", l.Name, codexCatalogWait)
		return "", ""
	}
}

// survive, deferred in a goroutine of the lookup's own, logs a panic there instead of ending the node with it: the
// lookup then found nothing.
func (n *Node) survive(launcher, what string) {
	if r := recover(); r != nil {
		n.logf("launcher %s: %s failed: %v", launcher, what, r)
	}
}

// codexCatalog is the model catalog URL for l's codex (no client_version: Codex adds its own) and the codex executable
// whose version allowed it; "" when l is no Codex provider with a gateway and a key, this computer's codex is too old
// to read one, or its gateway serves none. It waits for the lookup; launcher.env uses codexCatalogFor.
func (n *Node) codexCatalog(ctx context.Context, l proto.ManagedLauncher) (catalog, codex string) {
	in, ok := codexCatalogInputOf(l)
	if !ok {
		return "", ""
	}
	return n.codexCatalogOf(ctx, in)
}

func (n *Node) codexCatalogOf(ctx context.Context, in codexCatalogInput) (catalog, codex string) {
	exe, version := codexVersion(ctx)
	if !codexReadsCatalog(version) {
		return "", ""
	}
	cacheKey := version + "\x00" + in.id
	ask := func() (v any, err error) {
		v = "" // what a panic below leaves
		defer n.survive(in.name, "asking its gateway for Codex's model catalog")
		found, sure := probeCodexCatalog(context.WithoutCancel(ctx), in.base, in.key, version, in.env)
		now := time.Now()
		codexCatalogCache.Lock()
		defer codexCatalogCache.Unlock()
		prev, had := codexCatalogCache.got[cacheKey]
		a := codexCatalogAnswer{url: found, at: now, fresh: now.Add(codexCatalogTTL)}
		if found == "" && !sure {
			a.fresh = now.Add(codexCatalogRetry)
			if had && prev.url != "" { // a gateway that did not answer this time still has the catalog it had
				a.url, a.at = prev.url, prev.at
			}
		}
		if found != "" && prev.url != found { // the path only: a base URL can carry credentials
			n.logf("launcher %s: its gateway serves Codex's model catalog (%s below its base URL)", in.name, strings.TrimPrefix(found, in.base))
		}
		if !had && len(codexCatalogCache.got) >= 64 {
			codexCatalogCache.got = map[string]codexCatalogAnswer{}
		}
		codexCatalogCache.got[cacheKey] = a
		return a.url, nil
	}
	codexCatalogCache.Lock()
	a, ok := codexCatalogCache.got[cacheKey]
	codexCatalogCache.Unlock()
	switch now := time.Now(); {
	case ok && now.Before(a.fresh):
	case ok && now.Sub(a.at) < codexCatalogStale:
		codexCatalogCache.flight.DoChan(cacheKey, ask) // for the next start; one already asking is joined
	default:
		v, _, _ := codexCatalogCache.flight.Do(cacheKey, ask)
		a.url, _ = v.(string)
	}
	if a.url == "" {
		return "", ""
	}
	return a.url, exe
}

// probeCodexCatalog asks each of codexCatalogPaths below base at once, as Codex would ask its model_catalog_url, and
// is the first, in that order, that answers with a catalog. With none, sure says whether every path answered (an
// answer that is no catalog), not an error, no answer in time, a body that did not arrive whole in time or a status
// that may pass (5xx, 408, 429).
func probeCodexCatalog(ctx context.Context, base, key, version string, env map[string]string) (catalog string, sure bool) {
	const (
		none = iota
		found
		unsure
	)
	ctx, cancel := context.WithTimeout(ctx, codexCatalogTimeout)
	defer cancel()
	client := gatewayClient(env) // no redirect: Codex follows none for a catalog either
	got := make([]chan int, len(codexCatalogPaths))
	for i, path := range codexCatalogPaths {
		got[i] = make(chan int, 1)
		go func() {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path+"?"+url.Values{"client_version": {codexCatalogClientVersion(version)}}.Encode(), nil)
			if err != nil {
				got[i] <- none
				return
			}
			req.Header.Set("Authorization", "Bearer "+key)
			req.Header.Set("Accept", "application/json")
			modelhttp.SetDefaultUserAgent(req.Header) // Persona's own request, as its other gateway requests (#8775)
			modelhttp.SetOpenCodeSession(req.Header, req.URL.String(), env[openCodeSessionEnv])
			resp, err := client.Do(req)
			switch {
			case err != nil:
				got[i] <- unsure
				return
			case resp.StatusCode >= 500, resp.StatusCode == http.StatusRequestTimeout, resp.StatusCode == http.StatusTooManyRequests:
				resp.Body.Close()
				got[i] <- unsure
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				got[i] <- none
				return
			}
			body, err := io.ReadAll(io.LimitReader(resp.Body, codexCatalogMost+1))
			switch {
			case err != nil: // cut off, or past the probe's time: an answer that did not arrive says nothing
				got[i] <- unsure
			case len(body) <= codexCatalogMost && isCodexCatalog(body):
				got[i] <- found
			default:
				got[i] <- none
			}
		}()
	}
	sure = true
	for i, path := range codexCatalogPaths {
		switch <-got[i] {
		case found:
			return base + path, true
		case unsure:
			sure = false
		}
	}
	return "", sure
}

// The catalog shape validation and Codex version comparison live in
// agentexec/codex/codexmodel; the node wrappers below keep the historical names.
var codexCatalogFields = codexmodel.CatalogFields

func jsonKind(raw json.RawMessage) byte { return codexmodel.JSONKind(raw) }

// isCodexCatalog: body is a catalog Codex can read, `{"models":[…]}` with at least one entry, each with a unique,
// non-empty slug and every required field, and one at least that its picker lists.
func isCodexCatalog(body []byte) bool { return codexmodel.IsCatalog(body) }

// codexProbe is the node binding of the node-free codexdiscovery version
// state machine: the single-slot stale-while-revalidate cache and the
// missing-executable backoff gate. The runner reads the injectable
// codexVersionTimeout at call time.
var codexProbe = codexdiscovery.NewCodexProbe(agentExecutable,
	codexdiscovery.WithProbeSWR(codexdiscovery.NewVersionSWR(
		codexdiscovery.WithSWRRunner(func(ctx context.Context, exe string) ([]byte, error) {
			run, cancel := context.WithTimeout(ctx, codexVersionTimeout)
			defer cancel()
			cmd := exec.CommandContext(run, exe, "--version")
			cmd.WaitDelay = time.Second // a wrapper's child that keeps stdout open does not hold the answer past the timeout
			return cmd.Output()
		}),
	)),
)

// codexVersion is this computer's codex (agentExecutable's) and its version
// (codexVersionAt).
func codexVersion(ctx context.Context) (exe, version string) {
	return codexProbe.Lookup(ctx)
}

// codexVersionAt is the version of the codex at exe as Codex sends it with a
// catalog request (major.minor.patch, from `codex --version`), with a "-"
// suffix for a prerelease; "" when it says none or cannot be run within ctx and
// codexVersionTimeout. The cache state machine lives in codexdiscovery.
func codexVersionAt(ctx context.Context, exe string) string {
	return codexProbe.VersionAt(ctx, exe)
}

// parseCodexVersion reads `codex --version`'s version word ("0.167.0", or
// "0.168.0-" for a prerelease); "" when none.
func parseCodexVersion(out string) string { return codexmodel.ParseVersion(out) }

// codexReadsCatalog reports whether a codex of version reads a provider's catalog by default.
func codexReadsCatalog(version string) bool { return codexmodel.ReadsCatalog(version) }

// codexCatalogClientVersion is the client_version Codex sends for version: major.minor.patch, no prerelease.
func codexCatalogClientVersion(version string) string { return codexmodel.ClientVersion(version) }

// sameFile: paths a and b name one file (a link and its target too); false when either is empty or missing.
func sameFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	sa, err := os.Stat(a)
	if err != nil {
		return false
	}
	sb, err := os.Stat(b)
	return err == nil && os.SameFile(sa, sb)
}
