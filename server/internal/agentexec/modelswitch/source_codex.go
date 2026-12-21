package modelswitch

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/modelhttp"
)

// ModelSourceBinEnv is the environment variable naming the model-source launch
// binary hop.
const ModelSourceBinEnv = "PERSONA_MODEL_SOURCE_BIN"

// ModelSourceEnv is the environment variable carrying the JSON source object.
const ModelSourceEnv = "PERSONA_MODEL_SOURCE"

// ModelSourceEnvironment builds the env entries carrying the source JSON and binary hop.
func ModelSourceEnvironment(source modelhttp.Source, bin string) []string {
	raw, _ := json.Marshal(source.Safe())
	return []string{ModelSourceEnv + "=" + string(raw), ModelSourceBinEnv + "=" + bin}
}

// SourceHostsFor is the node's allowlist for a start that carries source, "" for one that does not.
func SourceHostsFor(source modelhttp.Source) string {
	if source.Role == "" {
		return ""
	}
	return strings.TrimSpace(os.Getenv(modelhttp.SourceHostsEnv))
}

// AdoptSourceHosts makes hosts, the node's allowlist handed to a process in a pane, this process's own.
func AdoptSourceHosts(hosts string) string {
	hosts = strings.TrimSpace(hosts)
	if hosts == "" {
		return ""
	}
	if err := os.Setenv(modelhttp.SourceHostsEnv, hosts); err != nil {
		return ""
	}
	return modelhttp.SourceHostsEnv + "=" + hosts
}

// SourceSession stamps the session id onto a source and returns its safe form.
func SourceSession(source modelhttp.Source, id string) modelhttp.Source {
	if id != "" {
		source.Session = id
	}
	return source.Safe()
}

// AssistantModelSource resolves the attribution source for an execution that did not carry one explicitly.
func AssistantModelSource(isMain, strict bool, origin string) modelhttp.Source {
	role := "main"
	switch {
	case isMain:
	case origin == OriginInbox:
		role = "background"
	case strict:
		role = "routine"
	case origin == "task":
		role = "background"
	}
	return modelhttp.Source{Role: role}
}

// OriginInbox is the inbox origin class whose tools differ from ordinary chat.
const OriginInbox = "inbox"

// AssistantOriginToolPolicy is the only origin distinction that changes a process's built-in tools.
func AssistantOriginToolPolicy(origin string) string {
	if origin == OriginInbox {
		return origin
	}
	return ""
}

// CodexModelSource rewrites a codex argv/env pair so a non-built-in provider's
// attribution headers travel as environment bindings instead of argv. It never
// injects speculatively when the effective destination is unknown.
func CodexModelSource(argv, env []string, cwd, home string) ([]string, []string) {
	var source modelhttp.Source
	if os.Getenv(modelhttp.SourceHostsEnv) == "" || json.Unmarshal([]byte(envValue(env, ModelSourceEnv)), &source) != nil || source.Role == "" || codexstart.OnRemote(argv) {
		return argv, env
	}
	provider, err := modelhttp.CodexProviderForSource(argv, env, cwd, home)
	if err != nil || provider == nil {
		return argv, env // unknown destination / built-in provider: never inject speculatively
	}
	if !CodexBareKey(provider.Name) {
		return argv, env
	}
	if !modelhttp.SourceAllowed(provider.BaseURL) {
		return argv, env
	}
	bindings := map[string]string{}
	for name, variable := range provider.EnvHTTPHeaders {
		if !modelhttp.SourceHeader(name) {
			bindings[http.CanonicalHeaderKey(name)] = variable
		}
	}
	values := map[string]string{}
	for name, text := range provider.HTTPHeaders {
		if modelhttp.SourceHeader(name) {
			continue
		}
		if variable := bindings[http.CanonicalHeaderKey(name)]; variable != "" && envValue(env, variable) != "" {
			continue
		}
		values[http.CanonicalHeaderKey(name)] = text
	}
	source = source.Safe()
	values[modelhttp.RoleHeader] = source.Role
	if source.Todo != "" {
		values[modelhttp.TodoHeader] = source.Todo
	}
	if source.Routine != "" {
		values[modelhttp.RoutineHeader] = source.Routine
	}
	if source.Session != "" {
		values[modelhttp.SessionHeader] = source.Session
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	for i, name := range names {
		variable := "PERSONA_SOURCE_HEADER_" + strconv.Itoa(i)
		for slices.Contains(envNames(env), variable) {
			variable += "_"
		}
		env = append(env, variable+"="+values[name])
		bindings[http.CanonicalHeaderKey(name)] = variable
	}
	names = names[:0]
	for name := range bindings {
		names = append(names, name)
	}
	sort.Strings(names)
	var entries []string
	for _, name := range names {
		entries = append(entries, modelhttp.CodexTomlString(name)+"="+modelhttp.CodexTomlString(bindings[name]))
	}
	prefix := "model_providers." + provider.Name
	flags := []string{"-c", prefix + ".http_headers={}", "-c", prefix + ".env_http_headers={" + strings.Join(entries, ",") + "}"}
	at := len(argv)
	for i, arg := range argv {
		if arg == "--" || arg == "-" {
			at = i
			break
		}
	}
	out := append(slices.Clone(argv[:at]), flags...)
	return append(out, argv[at:]...), env
}

// CodexBareKey reports whether key is a TOML bare key.
func CodexBareKey(key string) bool {
	if key == "" {
		return false
	}
	for _, r := range key {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func envValue(env []string, k string) string { return modelhttp.CodexEnvValue(env, k) }
func envNames(env []string) []string         { return modelhttp.CodexEnvNames(env) }

// TomlString JSON-quotes a string for TOML inline tables.
func TomlString(s string) string { return modelhttp.CodexTomlString(s) }
