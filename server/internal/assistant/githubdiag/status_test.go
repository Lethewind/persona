package githubdiag

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func clearGitHubAuthEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv(CLIPathEnv, "")
	t.Setenv("GH_CONFIG_DIR", t.TempDir())
}

func writeExecutable(t *testing.T, dir, name, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func fakeShadowedGHScript(markerPath string) string {
	return fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then
	printf 'unrelated-tool version 3.2.1\n'
	exit 0
fi
printf 'invoked:%s\n' "$*" >> %q
printf 'Error: unknown subcommand\n' >&2
exit 1
`, "%s", markerPath)
}

func fakeOfficialGHScript(authenticated bool, apiBody string) string {
	authBlock := `printf 'You are not logged into any GitHub hosts. To log in, run: gh auth login\n' >&2
exit 1
`
	if authenticated {
		authBlock = `printf 'github.com\n  Logged in to github.com account octocat\n'
exit 0
`
	}
	apiBlock := `printf 'To get started with GitHub CLI, please run: gh auth login\n' >&2
exit 4
`
	if apiBody != "" {
		apiBlock = "printf 'HTTP/2.0 200 OK\\nX-RateLimit-Limit: 5000\\n\\n" + apiBody + "\\n'\nexit 0\n"
	}
	return "#!/bin/sh\n" +
		fakeGitHubCLIVersionScript +
		"if [ \"$1\" = \"auth\" ] && [ \"$2\" = \"status\" ]; then\n" + authBlock + "fi\n" +
		"if [ \"$1\" = \"api\" ]; then\n" + apiBlock + "fi\n" +
		"exit 1\n"
}

func TestProbeAuthStatusNoAuth(t *testing.T) {
	clearGitHubAuthEnv(t)
	t.Setenv("PATH", t.TempDir())

	got := ProbeAuthStatus(t.Context(), false, "")
	if got.State != assistantwire.GitHubAuthMissing || got.Reason != ReasonCLINotFound || got.CheckedAt.IsZero() {
		t.Fatalf("ProbeAuthStatus(no auth) = %+v, want missing/%s", got, ReasonCLINotFound)
	}
}

func TestProbeAuthStatusShadowedNonGitHubCLI(t *testing.T) {
	clearGitHubAuthEnv(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "invoked.log")
	writeExecutable(t, dir, "gh", fakeShadowedGHScript(marker))
	t.Setenv("PATH", dir)

	got := ProbeAuthStatus(t.Context(), false, "")
	if got.State != assistantwire.GitHubAuthMissing || got.Reason != ReasonCLIShadowed {
		t.Fatalf("ProbeAuthStatus(shadowed) = %+v, want missing/%s", got, ReasonCLIShadowed)
	}

	transport := &noAnonymousGitHub{}
	var out struct {
		Merged bool `json:"merged"`
	}
	err := GetWithConfig(t.Context(), "https://api.github.com", &http.Client{Transport: transport}, nil, "", "/repos/o/r/pulls/9", &out)
	if err == nil || !strings.Contains(err.Error(), "not the official GitHub CLI") || !strings.Contains(err.Error(), "no anonymous fallback") {
		t.Fatalf("GetWithConfig(shadowed) = %v, want non-official-CLI unconfigured error", err)
	}
	if transport.calls != 0 {
		t.Fatalf("anonymous HTTP calls = %d, want 0", transport.calls)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("non-GitHub binary was invoked past --version")
	}
}

func TestResolveCLISkipsShadowedNonGitHubBinaryOnPATH(t *testing.T) {
	clearGitHubAuthEnv(t)
	shadowDir := t.TempDir()
	realDir := t.TempDir()
	marker := filepath.Join(shadowDir, "shadow-invoked.log")
	writeExecutable(t, shadowDir, "gh", fakeShadowedGHScript(marker))
	writeExecutable(t, realDir, "gh", fakeOfficialGHScript(true, `{"merged":true,"merge_commit_sha":"`+cliTestSHA+`"}`))
	t.Setenv("PATH", shadowDir+string(os.PathListSeparator)+realDir)

	if ok, err := HasCLI(t.Context()); err != nil || !ok {
		t.Fatalf("HasCLI = (%v, %v), want (true, nil)", ok, err)
	}
	st := ProbeAuthStatus(t.Context(), false, "")
	if st.State != assistantwire.GitHubAuthReady || st.Reason != ReasonCLIAuthenticated {
		t.Fatalf("ProbeAuthStatus = %+v, want ready/%s", st, ReasonCLIAuthenticated)
	}

	transport := &noAnonymousGitHub{}
	var out struct {
		Merged bool   `json:"merged"`
		SHA    string `json:"merge_commit_sha"`
	}
	err := GetWithConfig(t.Context(), "https://api.github.com", &http.Client{Transport: transport}, nil, "", "/repos/o/r/pulls/9", &out)
	if err != nil || !out.Merged || out.SHA != cliTestSHA || transport.calls != 0 {
		t.Fatalf("GetWithConfig past shadow = (%+v, %v) http=%d", out, err, transport.calls)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("shadowed non-GitHub binary was invoked for api call")
	}
}

func TestConfiguredCLIPathOverride(t *testing.T) {
	t.Run("env override points to authenticated official gh off PATH", func(t *testing.T) {
		clearGitHubAuthEnv(t)
		t.Setenv("PATH", t.TempDir())
		offPathDir := t.TempDir()
		realBin := writeExecutable(t, offPathDir, "github-cli-bin", fakeOfficialGHScript(true, `{"merged":true,"merge_commit_sha":"`+cliTestSHA+`"}`))
		t.Setenv(CLIPathEnv, realBin)

		st := ProbeAuthStatus(t.Context(), false, "")
		if st.State != assistantwire.GitHubAuthReady || st.Reason != ReasonCLIAuthenticated {
			t.Fatalf("ProbeAuthStatus(env cli override) = %+v, want ready/%s", st, ReasonCLIAuthenticated)
		}
		var out struct {
			Merged bool   `json:"merged"`
			SHA    string `json:"merge_commit_sha"`
		}
		if err := GetWithConfig(t.Context(), "https://api.github.com", &http.Client{Transport: &noAnonymousGitHub{}}, nil, "", "/repos/o/r/pulls/9", &out); err != nil || !out.Merged {
			t.Fatalf("GetWithConfig(env cli override) = (%+v, %v)", out, err)
		}
	})

	t.Run("manager.json github.cli_path points to authenticated official gh", func(t *testing.T) {
		clearGitHubAuthEnv(t)
		t.Setenv("PATH", t.TempDir())
		offPathDir := t.TempDir()
		realBin := writeExecutable(t, offPathDir, "gh-official", fakeOfficialGHScript(true, `{"merged":true,"merge_commit_sha":"`+cliTestSHA+`"}`))
		cfgPath := filepath.Join(t.TempDir(), "manager.json")
		if err := os.WriteFile(cfgPath, []byte(fmt.Sprintf(`{"github":{"cli_path":%q}}`, realBin)), 0o600); err != nil {
			t.Fatal(err)
		}

		st := ProbeAuthStatus(t.Context(), false, cfgPath)
		if st.State != assistantwire.GitHubAuthReady || st.Reason != ReasonCLIAuthenticated {
			t.Fatalf("ProbeAuthStatus(config cli_path) = %+v, want ready/%s", st, ReasonCLIAuthenticated)
		}
	})

	t.Run("missing override path reports cli_override_missing", func(t *testing.T) {
		clearGitHubAuthEnv(t)
		t.Setenv("PATH", t.TempDir())
		t.Setenv(CLIPathEnv, filepath.Join(t.TempDir(), "missing-gh"))

		st := ProbeAuthStatus(t.Context(), false, "")
		if st.State != assistantwire.GitHubAuthMissing || st.Reason != ReasonCLIOverrideMissing {
			t.Fatalf("ProbeAuthStatus(missing override) = %+v, want missing/%s", st, ReasonCLIOverrideMissing)
		}
	})

	t.Run("non-GitHub override binary reports cli_override_not_github_cli", func(t *testing.T) {
		clearGitHubAuthEnv(t)
		t.Setenv("PATH", t.TempDir())
		dir := t.TempDir()
		badBin := writeExecutable(t, dir, "fake-gh", fakeShadowedGHScript(filepath.Join(dir, "invoked.log")))
		t.Setenv(CLIPathEnv, badBin)

		st := ProbeAuthStatus(t.Context(), false, "")
		if st.State != assistantwire.GitHubAuthMissing || st.Reason != ReasonCLIOverrideNotGitHub {
			t.Fatalf("ProbeAuthStatus(non-GitHub override) = %+v, want missing/%s", st, ReasonCLIOverrideNotGitHub)
		}
	})
}

func TestProbeAuthStatusCLINotAuthenticated(t *testing.T) {
	clearGitHubAuthEnv(t)
	dir := t.TempDir()
	writeExecutable(t, dir, "gh", fakeOfficialGHScript(false, ""))
	t.Setenv("PATH", dir)

	st := ProbeAuthStatus(t.Context(), false, "")
	if st.State != assistantwire.GitHubAuthMissing || st.Reason != ReasonCLINotAuthenticated {
		t.Fatalf("ProbeAuthStatus(unauthenticated gh) = %+v, want missing/%s", st, ReasonCLINotAuthenticated)
	}
}

func TestEnvironmentTokenReadinessDoesNotOverrideCLIReadFailure(t *testing.T) {
	clearGitHubAuthEnv(t)
	dir := t.TempDir()
	writeExecutable(t, dir, "gh", fakeOfficialGHScript(false, ""))
	t.Setenv("PATH", dir)
	t.Setenv("GH_TOKEN", "synthetic-env-token-priority")

	st := ProbeAuthStatus(t.Context(), false, "")
	if st.State != assistantwire.GitHubAuthMissing || st.Reason != ReasonCLINotAuthenticated {
		t.Fatalf("ProbeAuthStatus(env token with unauthenticated CLI) = %+v, want missing/%s", st, ReasonCLINotAuthenticated)
	}
	transport := &noAnonymousGitHub{}
	var out struct {
		Merged bool `json:"merged"`
	}
	err := GetWithConfig(t.Context(), "https://api.github.com", &http.Client{Transport: transport}, nil, "", "/repos/o/r/pulls/9", &out)
	if err == nil || !strings.Contains(err.Error(), "authenticated GitHub CLI unavailable") {
		t.Fatalf("GetWithConfig(env token with unauthenticated CLI) = %v, want CLI authentication error", err)
	}
	if transport.calls != 0 {
		t.Fatalf("HTTP calls = %d, want 0", transport.calls)
	}
}

func TestProbeAuthStatusAndGetCredentialPriorityMatrix(t *testing.T) {
	const envSecret = "synthetic-matrix-env-token"
	const fileSecret = "synthetic-matrix-file-token"

	pathCLI := func(script string) func(*testing.T) {
		return func(t *testing.T) {
			dir := t.TempDir()
			writeExecutable(t, dir, "gh", script)
			t.Setenv("PATH", dir)
		}
	}
	failedCLI := "#!/bin/sh\n" + fakeGitHubCLIVersionScript +
		"if [ \"$1\" = \"auth\" ] && [ \"$2\" = \"status\" ]; then\n" +
		"printf 'unexpected auth probe failure\\n' >&2\nexit 1\nfi\n" +
		"if [ \"$1\" = \"api\" ]; then\n" +
		"printf 'unexpected api failure\\n' >&2\nexit 1\nfi\n" +
		"exit 1\n"
	cliCases := []struct {
		name        string
		terminal    bool
		state       assistantwire.GitHubAuthState
		reason      string
		getSucceeds bool
		setup       func(*testing.T)
	}{
		{
			name: "authenticated official", terminal: true, state: assistantwire.GitHubAuthReady,
			reason: ReasonCLIAuthenticated, getSucceeds: true,
			setup: pathCLI(fakeOfficialGHScript(true, `{"merged":true}`)),
		},
		{
			name: "unauthenticated official", terminal: true, state: assistantwire.GitHubAuthMissing,
			reason: ReasonCLINotAuthenticated, setup: pathCLI(fakeOfficialGHScript(false, "")),
		},
		{
			name: "failed probe", terminal: true, state: assistantwire.GitHubAuthError,
			reason: ReasonCLIProbeFailed, setup: pathCLI(failedCLI),
		},
		{
			name: "no CLI", state: assistantwire.GitHubAuthMissing, reason: ReasonCLINotFound,
			setup: func(t *testing.T) { t.Setenv("PATH", t.TempDir()) },
		},
		{
			name: "shadowed", state: assistantwire.GitHubAuthMissing, reason: ReasonCLIShadowed,
			setup: func(t *testing.T) {
				dir := t.TempDir()
				writeExecutable(t, dir, "gh", fakeShadowedGHScript(filepath.Join(dir, "invoked.log")))
				t.Setenv("PATH", dir)
			},
		},
		{
			name: "missing override", state: assistantwire.GitHubAuthMissing, reason: ReasonCLIOverrideMissing,
			setup: func(t *testing.T) {
				t.Setenv("PATH", t.TempDir())
				t.Setenv(CLIPathEnv, filepath.Join(t.TempDir(), "missing-gh"))
			},
		},
		{
			name: "non-GitHub override", state: assistantwire.GitHubAuthMissing, reason: ReasonCLIOverrideNotGitHub,
			setup: func(t *testing.T) {
				t.Setenv("PATH", t.TempDir())
				dir := t.TempDir()
				bin := writeExecutable(t, dir, "fake-gh", fakeShadowedGHScript(filepath.Join(dir, "invoked.log")))
				t.Setenv(CLIPathEnv, bin)
			},
		},
	}
	credentialCases := []struct {
		name        string
		env         bool
		fileMode    string
		state       assistantwire.GitHubAuthState
		reason      string
		token       string
		getSucceeds bool
	}{
		{name: "none", state: assistantwire.GitHubAuthMissing},
		{name: "env", env: true, state: assistantwire.GitHubAuthReady, reason: ReasonEnvToken, token: envSecret, getSucceeds: true},
		{name: "valid token_file", fileMode: "valid", state: assistantwire.GitHubAuthReady, reason: ReasonTokenFile, token: fileSecret, getSucceeds: true},
		{name: "env+valid", env: true, fileMode: "valid", state: assistantwire.GitHubAuthReady, reason: ReasonEnvToken, token: envSecret, getSucceeds: true},
		{name: "unreadable token_file", fileMode: "unreadable", state: assistantwire.GitHubAuthError, reason: ReasonTokenFileUnreadable},
		{name: "env+unreadable", env: true, fileMode: "unreadable", state: assistantwire.GitHubAuthReady, reason: ReasonEnvToken, token: envSecret, getSucceeds: true},
	}

	combinations := 0
	for _, cli := range cliCases {
		t.Run(cli.name, func(t *testing.T) {
			for _, credential := range credentialCases {
				t.Run(credential.name, func(t *testing.T) {
					combinations++
					clearGitHubAuthEnv(t)
					if credential.env {
						t.Setenv("GH_TOKEN", envSecret)
					}
					configPath := ""
					if credential.fileMode != "" {
						dir := t.TempDir()
						tokenPath := filepath.Join(dir, "github.token")
						if credential.fileMode == "valid" {
							if err := os.WriteFile(tokenPath, []byte(fileSecret+"\n"), 0o600); err != nil {
								t.Fatal(err)
							}
						}
						configPath = filepath.Join(dir, "manager.json")
						config := fmt.Sprintf(`{"github":{"token_file":%q}}`, tokenPath)
						if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					cli.setup(t)

					wantState, wantReason := credential.state, credential.reason
					if cli.terminal {
						wantState, wantReason = cli.state, cli.reason
					} else if wantReason == "" {
						wantReason = cli.reason
					}
					st := ProbeAuthStatus(t.Context(), false, configPath)
					if st.State != wantState || st.Reason != wantReason {
						t.Errorf("ProbeAuthStatus() = %+v, want %s/%s", st, wantState, wantReason)
					}

					calls := 0
					authorization := ""
					client := &http.Client{Transport: probeRoundTrip(func(r *http.Request) (*http.Response, error) {
						calls++
						authorization = r.Header.Get("Authorization")
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     make(http.Header),
							Body:       io.NopCloser(strings.NewReader(`{"merged":true}`)),
						}, nil
					})}
					var out struct {
						Merged bool `json:"merged"`
					}
					err := GetWithConfig(t.Context(), "https://api.github.com", client, nil, configPath, "/repos/o/r/pulls/9", &out)
					wantGetSuccess := credential.getSucceeds
					if cli.terminal {
						wantGetSuccess = cli.getSucceeds
					}
					if wantGetSuccess {
						if err != nil || !out.Merged {
							t.Errorf("GetWithConfig() = (%+v, %v), want merged result", out, err)
						}
					} else {
						if err == nil || !strings.Contains(err.Error(), "no anonymous fallback") {
							t.Errorf("GetWithConfig() error = %v, want authenticated read failure", err)
						}
						if cli.terminal && strings.Contains(err.Error(), "token_file") {
							t.Errorf("terminal CLI error was replaced by token_file error: %v", err)
						}
					}
					wantCalls := 0
					wantAuthorization := ""
					if !cli.terminal && credential.token != "" {
						wantCalls = 1
						wantAuthorization = "Bearer " + credential.token
					}
					if calls != wantCalls || authorization != wantAuthorization {
						t.Errorf("HTTP calls/Authorization = %d/%q, want %d/%q", calls, authorization, wantCalls, wantAuthorization)
					}
				})
			}
		})
	}
	if combinations != 42 {
		t.Fatalf("matrix combinations = %d, want 42", combinations)
	}
}

func TestProbeAuthStatusRejectsFailedCLIWithLoggedInText(t *testing.T) {
	clearGitHubAuthEnv(t)
	dir := t.TempDir()
	writeExecutable(t, dir, "gh", "#!/bin/sh\n"+fakeGitHubCLIVersionScript+
		"if [ \"$1\" = \"auth\" ] && [ \"$2\" = \"status\" ]; then\n"+
		"printf 'Logged in to github.com account octocat\\n'\nexit 1\nfi\nexit 1\n")
	t.Setenv("PATH", dir)
	if got := ProbeAuthStatus(t.Context(), false, ""); got.State != assistantwire.GitHubAuthError || got.Reason != ReasonCLIProbeFailed {
		t.Fatalf("ProbeAuthStatus(nonzero gh auth status) = %+v, want error/%s", got, ReasonCLIProbeFailed)
	}
}

func TestTokenFileRejectsNonRegularFiles(t *testing.T) {
	writeConfig := func(t *testing.T, tokenPath string) string {
		t.Helper()
		cfgPath := filepath.Join(t.TempDir(), "manager.json")
		if err := os.WriteFile(cfgPath, []byte(fmt.Sprintf(`{"github":{"token_file":%q}}`, tokenPath)), 0o600); err != nil {
			t.Fatal(err)
		}
		return cfgPath
	}
	t.Run("symbolic link", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink fixture")
		}
		dir := t.TempDir()
		target := filepath.Join(dir, "target")
		if err := os.WriteFile(target, []byte("synthetic-token"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "token-link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readTokenFile(writeConfig(t, link)); err == nil {
			t.Fatal("token_file symlink must be rejected")
		}
	})
	t.Run("FIFO", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("FIFO fixture")
		}
		fifo := filepath.Join(t.TempDir(), "token-fifo")
		if err := exec.Command("mkfifo", fifo).Run(); err != nil {
			t.Fatal(err)
		}
		cfgPath := writeConfig(t, fifo)
		done := make(chan error, 1)
		go func() {
			_, _, err := readTokenFile(cfgPath)
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("token_file FIFO must be rejected")
			}
		case <-time.After(250 * time.Millisecond):
			writer, err := os.OpenFile(fifo, os.O_WRONLY, 0)
			if err == nil {
				_ = writer.Close()
			}
			<-done
			t.Fatal("token_file FIFO blocked the read")
		}
	})
}

func TestProbeAuthStatusExtensionEnvAndTokenFile(t *testing.T) {
	t.Run("connected extension", func(t *testing.T) {
		clearGitHubAuthEnv(t)
		t.Setenv("PATH", t.TempDir())
		st := ProbeAuthStatus(t.Context(), true, "")
		if st.State != assistantwire.GitHubAuthReady || st.Reason != ReasonExtensionConnected {
			t.Fatalf("ProbeAuthStatus(extension) = %+v, want ready/%s", st, ReasonExtensionConnected)
		}
	})

	t.Run("environment token", func(t *testing.T) {
		clearGitHubAuthEnv(t)
		t.Setenv("PATH", t.TempDir())
		t.Setenv("GITHUB_TOKEN", "synthetic-env-token-value")
		st := ProbeAuthStatus(t.Context(), false, "")
		if st.State != assistantwire.GitHubAuthReady || st.Reason != ReasonEnvToken {
			t.Fatalf("ProbeAuthStatus(env token) = %+v, want ready/%s", st, ReasonEnvToken)
		}
	})

	t.Run("manager.json token_file authenticates past shadowed gh and redacts secret in errors", func(t *testing.T) {
		clearGitHubAuthEnv(t)
		shadowDir := t.TempDir()
		writeExecutable(t, shadowDir, "gh", fakeShadowedGHScript(filepath.Join(shadowDir, "invoked.log")))
		t.Setenv("PATH", shadowDir)

		const secretToken = "synthetic-file-token-987654"
		cfgDir := t.TempDir()
		tokPath := filepath.Join(cfgDir, "github.token")
		if err := os.WriteFile(tokPath, []byte(secretToken+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(cfgDir, "manager.json")
		if err := os.WriteFile(cfgPath, []byte(fmt.Sprintf(`{"github":{"token_file":%q}}`, tokPath)), 0o600); err != nil {
			t.Fatal(err)
		}

		st := ProbeAuthStatus(t.Context(), false, cfgPath)
		if st.State != assistantwire.GitHubAuthReady || st.Reason != ReasonTokenFile {
			t.Fatalf("ProbeAuthStatus(token_file) = %+v, want ready/%s", st, ReasonTokenFile)
		}
		if strings.Contains(st.Reason, secretToken) {
			t.Fatalf("status leaked secret token: %+v", st)
		}

		var gotAuth string
		client := &http.Client{Transport: probeRoundTrip(func(r *http.Request) (*http.Response, error) {
			gotAuth = r.Header.Get("Authorization")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"merged":true,"merge_commit_sha":"` + cliTestSHA + `"}`)),
			}, nil
		})}
		var out struct {
			Merged bool   `json:"merged"`
			SHA    string `json:"merge_commit_sha"`
		}
		if err := GetWithConfig(t.Context(), "https://api.github.com", client, nil, cfgPath, "/repos/o/r/pulls/9", &out); err != nil || !out.Merged || gotAuth != "Bearer "+secretToken {
			t.Fatalf("GetWithConfig(token_file) = (%+v, %v) auth=%q", out, err, gotAuth)
		}

		// Verify token_file secret is redacted on both network and HTTP errors.
		errClient := &http.Client{Transport: probeRoundTrip(func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("transport failed with %s", secretToken)
		})}
		err := GetWithConfig(t.Context(), "https://api.github.com", errClient, nil, cfgPath, "/repos/o/r/pulls/9", &out)
		if err == nil || strings.Contains(err.Error(), secretToken) {
			t.Fatalf("network error leaked token_file secret: %v", err)
		}
	})

	t.Run("unreadable token_file reports error and never falls back anonymously", func(t *testing.T) {
		clearGitHubAuthEnv(t)
		t.Setenv("PATH", t.TempDir())
		cfgDir := t.TempDir()
		cfgPath := filepath.Join(cfgDir, "manager.json")
		missingTok := filepath.Join(cfgDir, "missing.token")
		if err := os.WriteFile(cfgPath, []byte(fmt.Sprintf(`{"github":{"token_file":%q}}`, missingTok)), 0o600); err != nil {
			t.Fatal(err)
		}

		st := ProbeAuthStatus(t.Context(), false, cfgPath)
		if st.State != assistantwire.GitHubAuthError || st.Reason != ReasonTokenFileUnreadable {
			t.Fatalf("ProbeAuthStatus(unreadable token_file) = %+v, want error/%s", st, ReasonTokenFileUnreadable)
		}
		transport := &noAnonymousGitHub{}
		var out map[string]any
		err := GetWithConfig(t.Context(), "https://api.github.com", &http.Client{Transport: transport}, nil, cfgPath, "/repos/o/r/pulls/9", &out)
		if err == nil || !strings.Contains(err.Error(), "no anonymous fallback") || transport.calls != 0 {
			t.Fatalf("GetWithConfig(unreadable token_file) = %v calls=%d", err, transport.calls)
		}
	})
}

func TestStatusCacheTTLHitExpiryInvalidationAndRecovery(t *testing.T) {
	clearGitHubAuthEnv(t)
	t.Setenv("PATH", t.TempDir())

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var probes atomic.Int32
	currentState := assistantwire.GitHubAuthMissing
	currentReason := ReasonCLINotFound

	cache := NewStatusCache(30*time.Second, func() time.Time { return now }, func(_ context.Context, ext bool, _ string) assistantwire.GitHubAuthStatus {
		probes.Add(1)
		if ext {
			return assistantwire.GitHubAuthStatus{State: assistantwire.GitHubAuthReady, Reason: ReasonExtensionConnected, CheckedAt: now}
		}
		return assistantwire.GitHubAuthStatus{State: currentState, Reason: currentReason, CheckedAt: now}
	})

	// First call populates cache; second call within TTL hits cache without re-probing.
	first := cache.Status(t.Context(), false, "")
	now = now.Add(10 * time.Second)
	second := cache.Status(t.Context(), false, "")
	if probes.Load() != 1 || first != second {
		t.Fatalf("cache hit failed: probes=%d first=%+v second=%+v", probes.Load(), first, second)
	}
	if cache.CheckRecovered(first) {
		t.Fatal("initial missing status must not report recovery")
	}

	// Advancing past TTL triggers a fresh probe.
	now = now.Add(25 * time.Second)
	_ = cache.Status(t.Context(), false, "")
	if probes.Load() != 2 {
		t.Fatalf("after TTL expiry probes=%d, want 2", probes.Load())
	}

	// Changing extension connectivity invalidates immediately within TTL.
	ready := cache.Status(t.Context(), true, "")
	if probes.Load() != 3 || ready.State != assistantwire.GitHubAuthReady || ready.Reason != ReasonExtensionConnected {
		t.Fatalf("extension flip did not bypass cache: probes=%d status=%+v", probes.Load(), ready)
	}
	if !cache.CheckRecovered(ready) {
		t.Fatal("missing -> ready must report recovery once")
	}
	if cache.CheckRecovered(ready) {
		t.Fatal("ready -> ready must not report recovery again")
	}

	// Changing GH_TOKEN invalidates immediately within TTL.
	t.Setenv("GH_TOKEN", "synthetic-token")
	_ = cache.Status(t.Context(), false, "")
	if probes.Load() != 4 {
		t.Fatalf("GH_TOKEN change did not invalidate cache: probes=%d, want 4", probes.Load())
	}

	// Updating GH_CONFIG_DIR/hosts.yml invalidates immediately within TTL.
	hostsPath := filepath.Join(os.Getenv("GH_CONFIG_DIR"), "hosts.yml")
	if err := os.WriteFile(hostsPath, []byte("github.com:\n  user: octocat\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = cache.Status(t.Context(), false, "")
	if probes.Load() != 5 {
		t.Fatalf("gh hosts.yml change did not invalidate cache: probes=%d, want 5", probes.Load())
	}

	// Explicit Invalidate forces re-probe within TTL.
	currentState, currentReason = assistantwire.GitHubAuthError, ReasonCLIProbeFailed
	cache.Invalidate()
	errStatus := cache.Status(t.Context(), false, "")
	if probes.Load() != 6 || errStatus.State != assistantwire.GitHubAuthError {
		t.Fatalf("Invalidate did not force probe: probes=%d status=%+v", probes.Load(), errStatus)
	}
	if cache.CheckRecovered(errStatus) {
		t.Fatal("ready -> error must not report recovery")
	}
	currentState, currentReason = assistantwire.GitHubAuthReady, ReasonCLIAuthenticated
	cache.Invalidate()
	recoveredAgain := cache.Status(t.Context(), false, "")
	if !cache.CheckRecovered(recoveredAgain) {
		t.Fatal("error -> ready must report recovery")
	}
}

func TestStatusCacheConcurrentAccess(t *testing.T) {
	clearGitHubAuthEnv(t)
	t.Setenv("PATH", t.TempDir())

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	cache := NewStatusCache(30*time.Second, func() time.Time { return now }, func(_ context.Context, ext bool, _ string) assistantwire.GitHubAuthStatus {
		if ext {
			return assistantwire.GitHubAuthStatus{State: assistantwire.GitHubAuthReady, Reason: ReasonExtensionConnected, CheckedAt: now}
		}
		return assistantwire.GitHubAuthStatus{State: assistantwire.GitHubAuthMissing, Reason: ReasonCLINotFound, CheckedAt: now}
	})

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 25 {
				st := cache.Status(t.Context(), (id+j)%2 == 0, "")
				_ = cache.CheckRecovered(st)
				if j%7 == 0 {
					cache.Invalidate()
				}
			}
		}(i)
	}
	wg.Wait()
}
