package modelswitch

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// ModelStartKey is what a start of l on model takes beyond the model name: the
// provider environment with session-model-only variables removed plus the
// declared context window.
func ModelStartKey(l proto.ManagedLauncher, model string) []byte {
	env, window := ModelStartEnv(l, model)
	raw, _ := json.Marshal(struct {
		Env    map[string]string
		Window int
	}{env, window})
	return raw
}

// ModelStartEnv builds the process-key environment and window for l on model.
func ModelStartEnv(l proto.ManagedLauncher, model string) (map[string]string, int) {
	env := ProviderEnv(l, model, "", true)
	gateway := !AnthropicEndpoint(ManagedBaseURL(l))
	explicitEnv := map[string]bool{}
	for _, kv := range LauncherEnvOverrides(l.Env) {
		if kv[1] != "" {
			explicitEnv[kv[0]] = true
		}
	}
	for _, k := range TierModelVars {
		if k == "ANTHROPIC_MODEL" || (ConfiguredClaudeRoute(l, k, gateway) == "" && !explicitEnv[k]) {
			delete(env, k)
		}
	}
	pm, _ := ProviderModel(l, cmp.Or(model, l.Model))
	return env, pm.ContextWindow
}

// FingerprintBytes assembles the sha256 fingerprint of a prepared execution, the
// source-hosts allowlist and the managed catalog entry bytes. The caller has
// already applied FingerprintFields and supplies the catalog's start-key/model
// bytes and marshaled catalog entry (nil when absent).
func FingerprintBytes(m Execution, model string, catalog proto.ManagedLauncher, hasCatalog bool) string {
	raw, _ := json.Marshal(m)
	if hosts := os.Getenv(modelhttp.SourceHostsEnv); hosts != "" {
		raw = append(raw, []byte(hosts)...)
	}
	if hasCatalog {
		raw = append(raw, ModelStartKey(catalog, model)...)
		if catalog.ProcRev != "" {
			catalog.Models, catalog.Rev = nil, ""
		}
		v, _ := json.Marshal(catalog)
		raw = append(raw, v...)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// CatalogFingerprintBytes is the catalog-only fingerprint (empty execution).
func CatalogFingerprintBytes(catalog proto.ManagedLauncher, hasCatalog bool) string {
	raw, _ := json.Marshal(Execution{})
	if hosts := os.Getenv(modelhttp.SourceHostsEnv); hosts != "" {
		raw = append(raw, []byte(hosts)...)
	}
	if hasCatalog {
		v, _ := json.Marshal(catalog)
		raw = append(raw, v...)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ProcessKeyDiffCategory classifies why two process keys differ. The catalog
// snapshot is optional; changedFields is the privacy-safe field-name diff of
// the two fingerprint-prepared executions (already computed by the caller via
// the node nodekit helper, which is the JSON-diff authority).
func ProcessKeyDiffCategory(before, after Execution, beforeFingerprint, afterFingerprint, changedNames string, catalog proto.ManagedLauncher, hasCatalog bool) string {
	if beforeFingerprint != afterFingerprint {
		return "proc_fingerprint"
	}
	if changedNames != "" {
		return "execution_fields" + changedNames
	}
	if hasCatalog {
		eb, wb := ModelStartEnv(catalog, before.Model)
		ea, wa := ModelStartEnv(catalog, after.Model)
		if wb != wa {
			return "window"
		}
		if eb[MaxOutputEnv] != ea[MaxOutputEnv] {
			return "max_output_tokens"
		}
		if eb["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] != ea["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] ||
			eb["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] != ea["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] {
			return "context_env"
		}
		if !maps.Equal(eb, ea) {
			return "model_start_env"
		}
	}
	return "catalog_rev"
}

// ChangedExecutionFields is a small local JSON field diff used by tests and the
// root ProcessKeyDiff wrapper; the root still uses nodekit.ChangedFields for the
// exact diagnostic format. This exists so leaf-side callers can classify.
func ChangedExecutionFields(before, after Execution) (string, bool) {
	rb, _ := json.Marshal(before)
	ra, _ := json.Marshal(after)
	if string(rb) == string(ra) {
		return "", false
	}
	var b, a map[string]json.RawMessage
	if json.Unmarshal(rb, &b) != nil || json.Unmarshal(ra, &a) != nil {
		return "", true
	}
	var fields []string
	for k, v := range b {
		if w, ok := a[k]; !ok || string(v) != string(w) {
			fields = append(fields, k)
		}
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			fields = append(fields, k)
		}
	}
	if len(fields) == 0 {
		return "", true
	}
	return ": " + strings.Join(fields, ","), true
}
