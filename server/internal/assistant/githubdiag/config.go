package githubdiag

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// CLIPathEnv optionally overrides the GitHub CLI executable path (generic standard override; unset by default).
const CLIPathEnv = "PERSONA_GITHUB_CLI"

const maxTokenFileBytes = 8 << 10

var errTokenFileUnreadable = errors.New("configured GitHub token_file cannot be read")

type managerGitHubConfig struct {
	cliPath   string
	tokenFile string
}

func readManagerGitHubConfig(configPath string) (managerGitHubConfig, error) {
	configPath = strings.TrimSpace(configPath)
	if configPath == "" {
		return managerGitHubConfig{}, nil
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			return managerGitHubConfig{}, nil
		}
		return managerGitHubConfig{}, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return managerGitHubConfig{}, nil
	}
	var doc struct {
		GitHub struct {
			CLIPath   string `json:"cli_path"`
			TokenFile string `json:"token_file"`
		} `json:"github"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return managerGitHubConfig{}, err
	}
	return managerGitHubConfig{
		cliPath:   strings.TrimSpace(doc.GitHub.CLIPath),
		tokenFile: strings.TrimSpace(doc.GitHub.TokenFile),
	}, nil
}

func expandHomePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// readTokenFile reads a single-line read-only token from a configured token_file path.
// It returns ("", false, nil) when no token_file is configured, and never includes file contents in errors.
func readTokenFile(configPath string) (token string, configured bool, err error) {
	cfg, cfgErr := readManagerGitHubConfig(configPath)
	if cfgErr != nil || cfg.tokenFile == "" {
		return "", false, nil
	}
	resolved := expandHomePath(cfg.tokenFile)
	st, statErr := os.Lstat(resolved)
	if statErr != nil || !st.Mode().IsRegular() || st.Size() > maxTokenFileBytes {
		return "", true, errTokenFileUnreadable
	}
	f, openErr := os.Open(resolved)
	if openErr != nil {
		return "", true, errTokenFileUnreadable
	}
	defer f.Close()
	st, statErr = f.Stat()
	if statErr != nil || !st.Mode().IsRegular() || st.Size() > maxTokenFileBytes {
		return "", true, errTokenFileUnreadable
	}
	raw, readErr := io.ReadAll(io.LimitReader(f, maxTokenFileBytes+1))
	if readErr != nil || len(raw) > maxTokenFileBytes {
		return "", true, errTokenFileUnreadable
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" || strings.ContainsAny(tok, "\r\n\x00") {
		return "", true, errTokenFileUnreadable
	}
	return tok, true, nil
}

func envToken() string {
	if token := strings.TrimSpace(os.Getenv("GH_TOKEN")); token != "" {
		return token
	}
	return strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
}

func configuredCLIPath(configPath string) string {
	if p := strings.TrimSpace(os.Getenv(CLIPathEnv)); p != "" {
		return p
	}
	cfg, err := readManagerGitHubConfig(configPath)
	if err != nil {
		return ""
	}
	return cfg.cliPath
}
