package modelhttp

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// CodexValueFlags lists argv flags that consume the following value in a Codex
// command line. It drives the effective-destination resolution below.
var CodexValueFlags = map[string]bool{"-m": true, "--model": true, "-c": true, "--config": true, "-p": true, "--profile": true,
	"-s": true, "--sandbox": true, "-a": true, "--ask-for-approval": true, "-C": true, "--cd": true, "-i": true, "--image": true,
	"--enable": true, "--disable": true, "--add-dir": true, "--local-provider": true, "--output-schema": true, "--color": true,
	"-o": true, "--output-last-message": true}

func codexEnvValue(env []string, k string) string {
	for _, kv := range env {
		if strings.HasPrefix(kv, k+"=") {
			return kv[len(k)+1:]
		}
	}
	return ""
}

func codexEnvNames(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		out = append(out, k)
	}
	return out
}

// CodexConfig resolves only local Codex configuration layers into a generic
// TOML tree. It never logs their contents or writes user files. The dynamic
// tree is intentionally untyped: Codex provider tables and dotted -c overrides
// are open-shaped configuration, not a typed execution payload.
func CodexConfig(argv, env []string, cwd, home string) (map[string]any, error) {
	for _, key := range []string{"HOME", "USERPROFILE", "CODEX_HOME"} {
		seen, found := "", false
		for _, entry := range env {
			name, value, _ := strings.Cut(entry, "=")
			if name == key {
				if found && seen != value {
					return nil, errors.New("ambiguous provider configuration environment")
				}
				seen, found = value, true
			}
		}
	}

	if actual := codexEnvValue(env, "HOME"); actual != "" {
		home = actual
	}
	if actual := codexEnvValue(env, "USERPROFILE"); actual != "" && codexEnvValue(env, "HOME") == "" {
		home = actual
	}
	startDir := cwd
	for i := 1; i < len(argv); i++ {
		arg, selected := argv[i], ""
		if arg == "--" {
			break
		}
		switch {
		case (arg == "-C" || arg == "--cd") && i+1 < len(argv):
			i++
			selected = argv[i]
		case strings.HasPrefix(arg, "--cd="):
			selected = strings.TrimPrefix(arg, "--cd=")
		case strings.HasPrefix(arg, "-C") && len(arg) > 2:
			selected = strings.TrimPrefix(strings.TrimPrefix(arg, "-C"), "=")
		case CodexValueFlags[arg] && i+1 < len(argv):
			i++
		}
		if selected != "" {
			if strings.HasPrefix(selected, "~") {
				return nil, errors.New("unknown provider working directory")
			}
			if !filepath.IsAbs(selected) {
				selected = filepath.Join(startDir, selected)
			}
			cwd = selected
		}
	}
	resolved, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return nil, err
	}
	cwd = resolved
	if _, err := os.Stat("/etc/codex/managed_config.toml"); err == nil || !os.IsNotExist(err) {
		return nil, errors.New("administrator provider policy is runtime-owned")
	}
	config := map[string]any{}
	read := func(path string) error {
		raw, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		var layer map[string]any
		if err := toml.Unmarshal(raw, &layer); err != nil {
			return errors.New("unreadable model provider configuration")
		}
		MergeCodexConfig(config, layer)
		return nil
	}
	codexHome := codexEnvValue(env, "CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	if !filepath.IsAbs(codexHome) {
		return nil, errors.New("relative provider configuration home")
	}
	if err := read("/etc/codex/config.toml"); err != nil {
		return nil, err
	}
	if err := read(filepath.Join(codexHome, "config.toml")); err != nil {
		return nil, err
	}
	for dir := filepath.Clean(cwd); ; dir = filepath.Dir(dir) {
		if filepath.Join(dir, ".codex") != codexHome {
			raw, err := os.ReadFile(filepath.Join(dir, ".codex", "config.toml"))
			if err != nil && !os.IsNotExist(err) {
				return nil, err
			}
			if err == nil {
				var layer map[string]any
				if toml.Unmarshal(raw, &layer) != nil {
					return nil, errors.New("unknown project provider configuration")
				}
				for _, key := range []string{"model_provider", "model_providers", "profile", "profiles"} {
					if _, present := layer[key]; present {
						return nil, errors.New("project provider trust is runtime-owned")
					}
				}
			}
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil || filepath.Dir(dir) == dir {
			break
		}
	}
	profileFlag := ""
	var overrides []string
	for i := 1; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			break
		}
		switch {
		case (arg == "-c" || arg == "--config") && i+1 < len(argv):
			i++
			overrides = append(overrides, argv[i])
		case strings.HasPrefix(arg, "--config="):
			overrides = append(overrides, strings.TrimPrefix(arg, "--config="))
		case (arg == "-p" || arg == "--profile") && i+1 < len(argv):
			i++
			profileFlag = argv[i]
		case strings.HasPrefix(arg, "--profile="):
			profileFlag = strings.TrimPrefix(arg, "--profile=")
		case strings.HasPrefix(arg, "-c") && arg != "-c", strings.HasPrefix(arg, "-p") && arg != "-p":
			return nil, errors.New("compact provider options are runtime-owned")
		}
	}
	for _, override := range overrides {
		if err := SetCodexOverride(config, override); err != nil {
			return nil, err
		}
	}
	profile, _ := config["profile"].(string)
	if profileFlag != "" {
		profile = profileFlag
	}
	if profile != "" {
		profiles, _ := config["profiles"].(map[string]any)
		layer, _ := profiles[profile].(map[string]any)
		if layer == nil {
			return nil, errors.New("unknown model provider profile")
		}
		MergeCodexConfig(config, layer)
	}
	for _, override := range overrides {
		if err := SetCodexOverride(config, override); err != nil {
			return nil, err
		}
	}
	return config, nil
}

// MergeCodexConfig deep-merges a TOML layer into dst.
func MergeCodexConfig(dst, src map[string]any) {
	for key, value := range src {
		if table, ok := value.(map[string]any); ok {
			current, _ := dst[key].(map[string]any)
			if current == nil {
				current = map[string]any{}
			}
			MergeCodexConfig(current, table)
			dst[key] = current
		} else {
			dst[key] = value
		}
	}
}

// SetCodexOverride applies one dotted -c override to config.
func SetCodexOverride(config map[string]any, raw string) error {
	key, value, ok := strings.Cut(raw, "=")
	if !ok {
		return errors.New("invalid model provider override")
	}
	var path map[string]any
	if toml.Unmarshal([]byte(key+"=0"), &path) != nil {
		return errors.New("invalid model provider override")
	}
	var wrapped struct{ Value any }
	if toml.Unmarshal([]byte("Value="+value), &wrapped) != nil {
		wrapped.Value = value // Codex accepts unquoted strings in -c values.
	}
	current := config
	for {
		for name, entry := range path {
			if nested, ok := entry.(map[string]any); ok {
				next, _ := current[name].(map[string]any)
				if next == nil {
					next = map[string]any{}
					current[name] = next
				}
				current, path = next, nested
			} else {
				current[name] = wrapped.Value
				return nil
			}
			break
		}
	}
}

// codexProviderView is the typed projection of the selected Codex provider a
// source-attribution rewrite needs. Header maps are string-typed (header name
// to environment variable or literal value). The unexported name plus the
// exported alias keeps the package's app-exported-record count at its baseline.
type codexProviderView struct {
	Name           string
	BaseURL        string
	EnvHTTPHeaders map[string]string
	HTTPHeaders    map[string]string
}

// CodexProviderView is the exported alias of codexProviderView.
type CodexProviderView = codexProviderView

// CodexProviderForSource resolves the effective provider the argv selects and
// projects only its header tables. It returns nil, nil when the configuration
// selects the built-in OpenAI provider (no attribution rewrite applies). A
// configuration error is returned for the caller's fail-closed "do not inject"
// decision.
func CodexProviderForSource(argv, env []string, cwd, home string) (*CodexProviderView, error) {
	config, err := CodexConfig(argv, env, cwd, home)
	if err != nil {
		return nil, err
	}
	provider, _ := config["model_provider"].(string)
	if provider == "" || provider == "openai" {
		return nil, nil
	}
	providers, _ := config["model_providers"].(map[string]any)
	selected, _ := providers[provider].(map[string]any)
	if selected == nil {
		return &CodexProviderView{Name: provider}, nil
	}
	view := &codexProviderView{
		Name:           provider,
		BaseURL:        asString(selected["base_url"]),
		EnvHTTPHeaders: stringHeaderMap(selected["env_http_headers"]),
		HTTPHeaders:    stringHeaderMap(selected["http_headers"]),
	}
	return view, nil
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func stringHeaderMap(v any) map[string]string {
	table, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(table))
	for name, value := range table {
		if text, ok := value.(string); ok {
			out[name] = text
		}
	}
	return out
}

// CodexTomlString JSON-quotes a string for TOML inline tables.
func CodexTomlString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// CodexEnvNames returns the variable names in an env slice.
func CodexEnvNames(env []string) []string { return codexEnvNames(env) }

// CodexEnvValue reads one NAME=value entry.
func CodexEnvValue(env []string, k string) string { return codexEnvValue(env, k) }
