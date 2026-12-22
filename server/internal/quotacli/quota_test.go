package quotacli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/proto"
)

func fixedNow() time.Time {
	return time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
}

func ptrTime(t time.Time) *time.Time { return &t }
func ptrFloat(v float64) *float64    { return &v }
func ptrBool(v bool) *bool           { return &v }

func writeTempToken(t *testing.T, tok string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte(tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func testDeps(home string, now time.Time, env map[string]string) runDeps {
	return runDeps{
		now:     func() time.Time { return now },
		homeDir: func() string { return home },
		getenv: func(k string) string {
			if env != nil {
				return env[k]
			}
			return ""
		},
	}
}

func TestStatusAndEmailMasking(t *testing.T) {
	now := fixedNow()
	const secretTok = "tok-status-fixture-secret"
	tokenFile := writeTempToken(t, secretTok)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secretTok {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case usageWindowsPath:
			_ = json.NewEncoder(w).Encode(hubResponse{
				CheckedAt:  ptrTime(now.Add(-2 * time.Minute)),
				CanRefresh: ptrBool(true),
				Accounts: []usageAccountWire{
					{
						ID:           "agy-1",
						Provider:     "antigravity",
						Name:         "Antigravity Pro",
						Plan:         "pro",
						AccountLabel: "alice@example.com",
						SampledAt:    ptrTime(now.Add(-5 * time.Minute)),
						StaleAt:      ptrTime(now.Add(25 * time.Minute)),
						MachineLaunchers: map[string][]string{
							"box-a": {"agy-primary"},
						},
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 20, Model: "Gemini Models", ResetsAt: ptrTime(now.Add(2 * time.Hour))},
							{Label: "5h", WindowMinutes: 300, UsedPercent: 100, Model: "Claude and GPT models", ResetsAt: ptrTime(now.Add(3 * time.Hour))},
						},
					},
					{
						ID:           "codex-1",
						Provider:     "codex",
						Name:         "Codex Plus",
						Plan:         "plus",
						AccountLabel: "bob@example.com",
						SampledAt:    ptrTime(now.Add(-3 * time.Minute)),
						StaleAt:      ptrTime(now.Add(27 * time.Minute)),
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 35, ResetsAt: ptrTime(now.Add(90 * time.Minute))},
						},
					},
				},
			})
		case launchersHealthPath:
			_ = json.NewEncoder(w).Encode(healthResponse{
				Records: []launcherHealthWire{
					{Machine: "box-a", Launcher: "agy-primary", Agent: "antigravity", State: "ok"},
					{Machine: "box-a", Launcher: "codex-main", Agent: "codex", State: "ok"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	deps := testDeps(t.TempDir(), now, nil)

	// Default invocation (implicit status): masks emails and shows both accounts.
	var out bytes.Buffer
	if err := runWithDeps(t.Context(), []string{"--hub", srv.URL, "--token-file", tokenFile}, &out, deps); err != nil {
		t.Fatalf("default status failed: %v", err)
	}
	got := out.String()
	if strings.Contains(got, "alice@example.com") || strings.Contains(got, "bob@example.com") {
		t.Fatalf("default output leaked raw email:\n%s", got)
	}
	if !strings.Contains(got, "al***@example.com") || !strings.Contains(got, "bo***@example.com") {
		t.Fatalf("expected masked emails in output:\n%s", got)
	}
	if !strings.Contains(got, "Gemini Models [OK]") || !strings.Contains(got, "Claude and GPT models [EXHAUSTED]") {
		t.Fatalf("expected grouped model status in output:\n%s", got)
	}
	if strings.Contains(got, secretTok) {
		t.Fatalf("token leaked to output")
	}

	// Explicit --show-email + --provider + --json.
	out.Reset()
	err := runWithDeps(t.Context(), []string{
		"status", "--hub", srv.URL, "--token-file", tokenFile,
		"--provider", "agy", "--show-email", "--json",
	}, &out, deps)
	if err != nil {
		t.Fatalf("status --json failed: %v", err)
	}
	var payload struct {
		OK       bool              `json:"ok"`
		Command  string            `json:"command"`
		Source   string            `json:"source"`
		Accounts []enrichedAccount `json:"accounts"`
	}
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out.String())
	}
	if !payload.OK || payload.Command != "status" || payload.Source != "hub" || len(payload.Accounts) != 1 {
		t.Fatalf("unexpected status json payload: %+v", payload)
	}
	if payload.Accounts[0].AccountLabel != "alice@example.com" {
		t.Fatalf("expected unmasked email with --show-email, got %q", payload.Accounts[0].AccountLabel)
	}

	// --launcher filter.
	out.Reset()
	err = runWithDeps(t.Context(), []string{
		"status", "--hub", srv.URL, "--token-file", tokenFile,
		"--launcher", "codex-main", "--json",
	}, &out, deps)
	if err != nil {
		t.Fatalf("status --launcher failed: %v", err)
	}
	payload.Accounts = nil
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Accounts) != 1 || payload.Accounts[0].Provider != "codex" || payload.Accounts[0].AccountLabel != "bo***@example.com" {
		t.Fatalf("unexpected launcher-filtered accounts: %+v", payload.Accounts)
	}
}

func TestCheckVerdictsAndModelGroupSeparation(t *testing.T) {
	now := fixedNow()
	tokenFile := writeTempToken(t, "tok-check-fixture")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case usageWindowsPath:
			_ = json.NewEncoder(w).Encode(hubResponse{
				CheckedAt: ptrTime(now),
				Accounts: []usageAccountWire{
					{
						ID:       "agy-split",
						Provider: "antigravity",
						Name:     "Antigravity Seat",
						MachineLaunchers: map[string][]string{
							"box-a": {"agy-primary"},
						},
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 20, Model: "Gemini Models", ResetsAt: ptrTime(now.Add(2 * time.Hour))},
							{Label: "5h", WindowMinutes: 300, UsedPercent: 100, Model: "Claude and GPT models", ResetsAt: ptrTime(now.Add(4 * time.Hour))},
						},
					},
					{
						ID:       "claude-low",
						Provider: "claude",
						Name:     "Claude Pro",
						MachineLaunchers: map[string][]string{
							"box-a": {"claude-low"},
						},
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 90, ResetsAt: ptrTime(now.Add(30 * time.Minute))},
						},
					},
					{
						ID:       "codex-paused",
						Provider: "codex",
						Name:     "Codex Pool",
						MachineLaunchers: map[string][]string{
							"box-a": {"codex-paused"},
						},
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 85, ProtectPercent: ptrFloat(80), ResetsAt: ptrTime(now.Add(1 * time.Hour))},
						},
					},
					{
						ID:       "codex-cooldown",
						Provider: "codex",
						Name:     "Codex Cooldown",
						MachineLaunchers: map[string][]string{
							"box-a": {"codex-cooling"},
						},
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 10, ResetsAt: ptrTime(now.Add(3 * time.Hour))},
						},
					},
					{
						ID:       "codex-expired",
						Provider: "codex",
						Name:     "Codex Recovered",
						MachineLaunchers: map[string][]string{
							"box-a": {"codex-recovered"},
						},
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 25, ResetsAt: ptrTime(now.Add(3 * time.Hour))},
						},
					},
				},
			})
		case launchersHealthPath:
			_ = json.NewEncoder(w).Encode(healthResponse{
				Records: []launcherHealthWire{
					{Machine: "box-a", Launcher: "agy-primary", Agent: "antigravity", State: "ok"},
					{Machine: "box-a", Launcher: "claude-low", Agent: "claude", State: "ok"},
					{Machine: "box-a", Launcher: "codex-paused", Agent: "codex", State: "ok"},
					{
						Machine: "box-a", Launcher: "codex-cooling", Agent: "codex",
						State: "blocked", Kind: "usage_limit",
						LimitModels: []string{"o3"},
						ResetsAt:    ptrTime(now.Add(45 * time.Minute)),
					},
					{
						Machine: "box-a", Launcher: "codex-recovered", Agent: "codex",
						State: "blocked", Kind: "usage_limit",
						ResetsAt: ptrTime(now.Add(-5 * time.Minute)),
					},
				},
			})
		}
	}))
	defer srv.Close()

	deps := testDeps(t.TempDir(), now, nil)

	// 1. Model-group isolation: agy-primary has healthy Gemini (80% left) and exhausted Claude/GPT (0% left).
	// Default check must report OK for Gemini and list Claude/GPT as secondary.
	var out bytes.Buffer
	err := runWithDeps(t.Context(), []string{"check", "agy-primary", "--hub", srv.URL, "--token-file", tokenFile, "--json"}, &out, deps)
	if err != nil {
		t.Fatalf("expected agy-primary default check to succeed, got %v\n%s", err, out.String())
	}
	var res struct {
		OK       bool          `json:"ok"`
		ExitCode int           `json:"exit_code"`
		Results  []checkResult `json:"results"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.ExitCode != 0 || len(res.Results) != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.Results[0].Verdict != verdictOK || res.Results[0].ModelGroup != "Gemini Models" || len(res.Results[0].SecondaryGroups) != 1 {
		t.Fatalf("expected Gemini OK with Claude/GPT secondary, got %+v", res.Results[0])
	}

	// 2. Targeting the exhausted Claude/GPT group on the same account returns EXHAUSTED + ErrUnavailable (exit 2).
	out.Reset()
	err = runWithDeps(t.Context(), []string{"check", "agy-primary", "--model-group", "claude", "--hub", srv.URL, "--token-file", tokenFile, "--json"}, &out, deps)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable for exhausted claude group, got %v\n%s", err, out.String())
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.OK || res.ExitCode != 2 || len(res.Results) != 1 || res.Results[0].Verdict != verdictExhausted {
		t.Fatalf("expected EXHAUSTED exit 2, got %+v", res)
	}

	// 3. Multi-target check covering LOW, EXHAUSTED (paused by protect_percent), UNHEALTHY (cooldown), OK (expired cooldown), UNKNOWN.
	out.Reset()
	err = runWithDeps(t.Context(), []string{
		"check", "claude-low", "codex-paused", "codex-cooling", "codex-recovered", "missing-target",
		"--hub", srv.URL, "--token-file", tokenFile, "--json",
	}, &out, deps)
	if err != nil {
		t.Fatalf("expected mixed targets with usable ones to exit 0, got %v", err)
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	wantVerdicts := map[string]string{
		"claude-low":      verdictLOW,
		"codex-paused":    verdictExhausted,
		"codex-cooling":   verdictUnhealthy,
		"codex-recovered": verdictOK,
		"missing-target":  verdictUnknown,
	}
	for _, r := range res.Results {
		if want := wantVerdicts[r.Target]; r.Verdict != want {
			t.Errorf("target %s: got verdict %s, want %s (%+v)", r.Target, r.Verdict, want, r)
		}
	}

	// 4. All targets unavailable -> text mode prints every line and returns ErrUnavailable.
	out.Reset()
	err = runWithDeps(t.Context(), []string{
		"check", "codex-paused", "codex-cooling", "missing-target",
		"--hub", srv.URL, "--token-file", tokenFile,
	}, &out, deps)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable when all targets unavailable, got %v", err)
	}
	text := out.String()
	for _, want := range []string{"codex-paused", "EXHAUSTED", "codex-cooling", "UNHEALTHY", "missing-target", "UNKNOWN"} {
		if !strings.Contains(text, want) {
			t.Errorf("check output missing %q:\n%s", want, text)
		}
	}
}

func TestDetailsSuccessAndGracefulFallback(t *testing.T) {
	now := fixedNow()
	tokenFile := writeTempToken(t, "tok-details-fixture")

	for _, tc := range []struct {
		name           string
		detailsStatus  int
		wantFallback   bool
		wantNoticePart string
	}{
		{"ok", http.StatusOK, false, ""},
		{"forbidden_fallback", http.StatusForbidden, true, "HTTP 403"},
		{"not_found_fallback", http.StatusNotFound, true, "HTTP 404"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case usageDetailsPath:
					if tc.detailsStatus != http.StatusOK {
						w.WriteHeader(tc.detailsStatus)
						_, _ = w.Write([]byte(`{"error":"paired device scope required"}`))
						return
					}
					_ = json.NewEncoder(w).Encode(hubResponse{
						CheckedAt:       ptrTime(now),
						HiddenProviders: []string{"deepseek"},
						Accounts: []usageAccountWire{{
							ID:           "claude-1",
							Provider:     "claude",
							Name:         "Claude Max",
							Plan:         "max",
							AccountLabel: "owner@example.com",
							Machines:     []string{"workstation"},
							MachineLaunchers: map[string][]string{
								"workstation": {"claude-main"},
							},
							SampledAt: ptrTime(now.Add(-1 * time.Minute)),
							Windows:   []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 12}},
						}},
					})
				case usageWindowsPath:
					_ = json.NewEncoder(w).Encode(hubResponse{
						CheckedAt: ptrTime(now),
						Accounts: []usageAccountWire{{
							ID:        "claude-1",
							Provider:  "claude",
							Name:      "Claude",
							SampledAt: ptrTime(now.Add(-1 * time.Minute)),
							Windows:   []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 12}},
						}},
					})
				case launchersHealthPath:
					_ = json.NewEncoder(w).Encode(healthResponse{Records: []launcherHealthWire{}})
				}
			}))
			defer srv.Close()

			deps := testDeps(t.TempDir(), now, nil)
			var out bytes.Buffer
			if err := runWithDeps(t.Context(), []string{"details", "--hub", srv.URL, "--token-file", tokenFile, "--json"}, &out, deps); err != nil {
				t.Fatalf("details failed: %v", err)
			}
			var payload struct {
				OK              bool              `json:"ok"`
				DetailsFallback bool              `json:"details_fallback"`
				Notices         []string          `json:"notices"`
				Accounts        []enrichedAccount `json:"accounts"`
				Raw             hubResponse       `json:"raw"`
			}
			if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if !payload.OK || payload.DetailsFallback != tc.wantFallback || len(payload.Accounts) != 1 {
				t.Fatalf("unexpected details json: %+v", payload)
			}
			if tc.wantFallback {
				joined := strings.Join(payload.Notices, "\n")
				if !strings.Contains(joined, tc.wantNoticePart) {
					t.Fatalf("expected notice containing %q, got %q", tc.wantNoticePart, joined)
				}
			} else {
				// Even in details JSON, default must mask email in both enriched accounts and raw.
				if strings.Contains(out.String(), "owner@example.com") {
					t.Fatalf("details leaked raw email without --show-email:\n%s", out.String())
				}
				if payload.Accounts[0].AccountLabel != "ow***@example.com" || payload.Raw.Accounts[0].AccountLabel != "ow***@example.com" {
					t.Fatalf("expected masked email in details output, got %q / %q", payload.Accounts[0].AccountLabel, payload.Raw.Accounts[0].AccountLabel)
				}
			}

			// Verify text rendering as well.
			out.Reset()
			if err := runWithDeps(t.Context(), []string{"details", "--hub", srv.URL, "--token-file", tokenFile}, &out, deps); err != nil {
				t.Fatalf("details text failed: %v", err)
			}
			if !strings.Contains(out.String(), "Persona Quota Details") || !strings.Contains(out.String(), "Metadata:") {
				t.Fatalf("unexpected details text:\n%s", out.String())
			}
		})
	}
}

func TestOfflineCacheAndUnreachableFallback(t *testing.T) {
	now := fixedNow()
	home := t.TempDir()
	cachePath := filepath.Join(home, "usage", "windows.json")
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err != nil {
		t.Fatal(err)
	}

	// Node persisted map format with two source keys for the same account_key.
	nodeCache := map[string]usageAccountWire{
		"source-old": {
			Provider:     "antigravity",
			Name:         "Antigravity Pro",
			AccountKey:   "acct-123456789",
			AccountLabel: "dev@example.com",
			Launchers:    []string{"agy-a"},
			SampledAt:    ptrTime(now.Add(-20 * time.Minute)),
			Windows:      []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 70, Model: "Gemini Models"}},
		},
		"source-new": {
			Provider:     "antigravity",
			Name:         "Antigravity Pro",
			AccountKey:   "acct-123456789",
			AccountLabel: "dev@example.com",
			Launchers:    []string{"agy-b"},
			SampledAt:    ptrTime(now.Add(-5 * time.Minute)),
			Windows:      []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 25, Model: "Gemini Models"}},
		},
	}
	raw, err := json.Marshal(nodeCache)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	deps := testDeps(home, now, nil)

	// 1. Explicit --offline merges the two entries, keeps newer used_percent (25%), masks email.
	var out bytes.Buffer
	if err := runWithDeps(t.Context(), []string{"--offline", "--json"}, &out, deps); err != nil {
		t.Fatalf("--offline failed: %v", err)
	}
	var payload struct {
		Source   string            `json:"source"`
		Offline  bool              `json:"offline"`
		Accounts []enrichedAccount `json:"accounts"`
	}
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Source != "offline_cache" || !payload.Offline || len(payload.Accounts) != 1 {
		t.Fatalf("unexpected offline payload: %+v", payload)
	}
	acct := payload.Accounts[0]
	if len(acct.Launchers) != 2 || acct.Windows[0].UsedPercent != 25 || acct.AccountLabel != "de***@example.com" {
		t.Fatalf("unexpected merged offline account: %+v", acct)
	}

	// 2. Unreachable Hub falls back automatically to local cache.
	closedSrv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := closedSrv.URL
	closedSrv.Close()
	tokenFile := writeTempToken(t, "tok-unreachable-fixture")

	out.Reset()
	if err := runWithDeps(t.Context(), []string{"status", "--hub", deadURL, "--token-file", tokenFile}, &out, deps); err != nil {
		t.Fatalf("expected unreachable hub to fall back to local cache, got %v", err)
	}
	if !strings.Contains(out.String(), "[offline cache]") || !strings.Contains(out.String(), "75% left") {
		t.Fatalf("unexpected fallback output:\n%s", out.String())
	}

	// 3. Missing cache in --offline returns an error.
	emptyDeps := testDeps(t.TempDir(), now, nil)
	out.Reset()
	if err := runWithDeps(t.Context(), []string{"--offline"}, &out, emptyDeps); err == nil {
		t.Fatal("expected error when offline cache does not exist")
	}
}

func TestColdStartEmptyAccountsFallbackKeepsLiveHealth(t *testing.T) {
	now := fixedNow()
	tokenFile := writeTempToken(t, "tok-cold-start-fixture")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case usageWindowsPath:
			_ = json.NewEncoder(w).Encode(hubResponse{
				CheckedAt:  ptrTime(now),
				CanRefresh: ptrBool(true),
				Accounts:   []usageAccountWire{},
			})
		case launchersHealthPath:
			_ = json.NewEncoder(w).Encode(healthResponse{
				Records: []launcherHealthWire{
					{Machine: "box-a", Launcher: "codex-main", Agent: "codex", State: "ok"},
					{
						Machine: "box-a", Launcher: "claude-cooling", Agent: "claude",
						State: "blocked", Kind: "usage_limit",
						ResetsAt: ptrTime(now.Add(20 * time.Minute)),
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	cachePath := filepath.Join(home, "usage", "windows.json")
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err != nil {
		t.Fatal(err)
	}
	cached := hubResponse{
		CheckedAt: ptrTime(now.Add(-5 * time.Minute)),
		Accounts: []usageAccountWire{
			{
				ID:        "codex-cached",
				Provider:  "codex",
				Name:      "Codex Cached",
				Launchers: []string{"codex-main"},
				SampledAt: ptrTime(now.Add(-5 * time.Minute)),
				StaleAt:   ptrTime(now.Add(25 * time.Minute)),
				Windows:   []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 20, ResetsAt: ptrTime(now.Add(2 * time.Hour))}},
			},
			{
				ID:        "claude-cached",
				Provider:  "claude",
				Name:      "Claude Cached",
				Launchers: []string{"claude-cooling"},
				SampledAt: ptrTime(now.Add(-5 * time.Minute)),
				StaleAt:   ptrTime(now.Add(25 * time.Minute)),
				Windows:   []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 10, ResetsAt: ptrTime(now.Add(2 * time.Hour))}},
			},
		},
	}
	raw, err := json.Marshal(cached)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	deps := testDeps(home, now, nil)

	// 1. status --json falls back to local cache with notice and preserves live launcher health.
	var out bytes.Buffer
	if err := runWithDeps(t.Context(), []string{"status", "--hub", srv.URL, "--token-file", tokenFile, "--json"}, &out, deps); err != nil {
		t.Fatalf("cold-start status --json failed: %v", err)
	}
	var statusPayload struct {
		OK       bool              `json:"ok"`
		Source   string            `json:"source"`
		Offline  bool              `json:"offline"`
		Notices  []string          `json:"notices"`
		Accounts []enrichedAccount `json:"accounts"`
	}
	if err := json.Unmarshal(out.Bytes(), &statusPayload); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out.String())
	}
	if !statusPayload.OK || statusPayload.Source != "offline_cache" || statusPayload.Offline || len(statusPayload.Accounts) != 2 {
		t.Fatalf("unexpected cold-start status payload: %+v", statusPayload)
	}
	if !strings.Contains(strings.Join(statusPayload.Notices, "\n"), "hub returned no quota accounts yet; showing local cache") {
		t.Fatalf("missing cold-start fallback notice: %v", statusPayload.Notices)
	}
	liveHealthFound := 0
	for _, acct := range statusPayload.Accounts {
		if len(acct.Health) > 0 {
			liveHealthFound++
		}
	}
	if liveHealthFound != 2 {
		t.Fatalf("expected live launcher health on both cached accounts, got %+v", statusPayload.Accounts)
	}

	// 2. status text shows notice and live health (not n/a (offline)).
	out.Reset()
	if err := runWithDeps(t.Context(), []string{"status", "--hub", srv.URL, "--token-file", tokenFile}, &out, deps); err != nil {
		t.Fatalf("cold-start status text failed: %v", err)
	}
	text := out.String()
	if !strings.Contains(text, "hub returned no quota accounts yet; showing local cache") ||
		!strings.Contains(text, "codex-main=ok") ||
		strings.Contains(text, "n/a (offline)") {
		t.Fatalf("unexpected cold-start text output:\n%s", text)
	}

	// 3. check uses cached quota AND live health (codex-main OK, claude-cooling UNHEALTHY).
	out.Reset()
	if err := runWithDeps(t.Context(), []string{"check", "codex-main", "claude-cooling", "--hub", srv.URL, "--token-file", tokenFile, "--json"}, &out, deps); err != nil {
		t.Fatalf("cold-start check failed: %v", err)
	}
	var checkPayload struct {
		Source  string        `json:"source"`
		Notices []string      `json:"notices"`
		Results []checkResult `json:"results"`
	}
	if err := json.Unmarshal(out.Bytes(), &checkPayload); err != nil {
		t.Fatal(err)
	}
	if checkPayload.Source != "offline_cache" || len(checkPayload.Results) != 2 {
		t.Fatalf("unexpected cold-start check payload: %+v", checkPayload)
	}
	if checkPayload.Results[0].Verdict != verdictOK || checkPayload.Results[1].Verdict != verdictUnhealthy {
		t.Fatalf("expected OK for codex-main and UNHEALTHY for claude-cooling, got %+v", checkPayload.Results)
	}

	// 4. When local cache is missing, empty Hub response remains empty without error.
	noCacheDeps := testDeps(t.TempDir(), now, nil)
	out.Reset()
	if err := runWithDeps(t.Context(), []string{"status", "--hub", srv.URL, "--token-file", tokenFile, "--json"}, &out, noCacheDeps); err != nil {
		t.Fatalf("empty hub without cache should not fail: %v", err)
	}
	statusPayload = struct {
		OK       bool              `json:"ok"`
		Source   string            `json:"source"`
		Offline  bool              `json:"offline"`
		Notices  []string          `json:"notices"`
		Accounts []enrichedAccount `json:"accounts"`
	}{}
	if err := json.Unmarshal(out.Bytes(), &statusPayload); err != nil {
		t.Fatal(err)
	}
	if !statusPayload.OK || statusPayload.Source != "hub" || len(statusPayload.Accounts) != 0 || len(statusPayload.Notices) != 0 {
		t.Fatalf("unexpected empty-hub no-cache payload: %+v", statusPayload)
	}
}

func writeUsageCacheFile(t *testing.T, home string, cache any) {
	t.Helper()
	cachePath := filepath.Join(home, "usage", "windows.json")
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cache)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

type checkJSONPayload struct {
	Source  string        `json:"source"`
	Results []checkResult `json:"results"`
}

func runCheckJSON(t *testing.T, args []string, deps runDeps) (checkJSONPayload, error) {
	t.Helper()
	var out bytes.Buffer
	err := runWithDeps(t.Context(), args, &out, deps)
	var payload checkJSONPayload
	if jerr := json.Unmarshal(out.Bytes(), &payload); jerr != nil {
		t.Fatalf("invalid check json (%v, run error %v):\n%s", jerr, err, out.String())
	}
	return payload, err
}

// codexCacheWithResetWindow is a Codex account the node sampled two hours ago: its 5h window was full then and reset
// an hour ago, and its weekly window has room.
func codexCacheWithResetWindow(now time.Time, launcher string) proto.UsageNodeAccount {
	return proto.UsageNodeAccount{
		UsageAccount: proto.UsageAccount{
			Provider:  "codex",
			Name:      "Codex Pro",
			SampledAt: now.Add(-2 * time.Hour),
			Windows: []proto.UsageWindow{
				{Label: "5h", WindowMinutes: 300, UsedPercent: 100, ResetsAt: ptrTime(now.Add(-time.Hour))},
				{Label: "7d", WindowMinutes: 10080, UsedPercent: 40, ResetsAt: ptrTime(now.Add(72 * time.Hour))},
			},
		},
		AccountKey: "acct-codex",
		Launchers:  []string{launcher},
	}
}

// The node keeps its samples in the cache for days, so the cache holds windows that have reset since. Like the hub
// and the node, the cache path drops them: the Codex account reads as its weekly window, and an account whose only
// window reset at now is dropped, as the hub drops it.
func TestOfflineNodeCacheDropsWindowsThatHaveReset(t *testing.T) {
	now := fixedNow()
	home := t.TempDir()
	writeUsageCacheFile(t, home, map[string]proto.UsageNodeAccount{
		"codex-home": codexCacheWithResetWindow(now, "codex"),
		"claude-home": {
			UsageAccount: proto.UsageAccount{
				Provider:  "claude",
				Name:      "Claude Max",
				SampledAt: now.Add(-5 * time.Hour),
				Windows:   []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 100, ResetsAt: ptrTime(now)}},
			},
			Launchers: []string{"claude"},
		},
	})
	deps := testDeps(home, now, nil)

	payload, err := runCheckJSON(t, []string{"check", "codex", "--offline", "--json"}, deps)
	if err != nil || len(payload.Results) != 1 {
		t.Fatalf("check codex: err=%v results=%+v", err, payload.Results)
	}
	if got := payload.Results[0]; got.Verdict != verdictOK || !got.Usable || got.TightestWindow == nil || *got.TightestWindow != "7d" {
		t.Fatalf("a 5h window that reset an hour ago still decides the verdict: %+v", got)
	}

	payload, err = runCheckJSON(t, []string{"check", "claude", "--offline", "--json"}, deps)
	if !errors.Is(err, ErrUnavailable) || len(payload.Results) != 1 {
		t.Fatalf("check claude: err=%v results=%+v", err, payload.Results)
	}
	if got := payload.Results[0]; got.Verdict != verdictUnknown || got.Usable || got.Account != "" || got.TightestWindow != nil {
		t.Fatalf("an account whose only window has reset should be gone, leaving claude UNKNOWN: %+v", got)
	}

	var out bytes.Buffer
	if err := runWithDeps(t.Context(), []string{"status", "--offline"}, &out, deps); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if strings.Contains(text, "100% used") || strings.Contains(text, "(now)") || strings.Contains(text, "Claude Max") ||
		!strings.Contains(text, "60% left") {
		t.Fatalf("status still lists a window that has reset:\n%s", text)
	}
}

// A cache in the hub's response shape gets the same rule, accounts and details alike. As on the hub, a 0%-used window
// stamped with the Unix epoch has no known reset and stays, and an account with a balance stays without windows.
func TestOfflineHubShapeCacheDropsWindowsThatHaveReset(t *testing.T) {
	now := fixedNow()
	home := t.TempDir()
	epoch := time.Unix(0, 0).UTC()
	agy := usageAccountWire{
		ID:        "agy-cached",
		Provider:  "antigravity",
		Name:      "Antigravity Pro",
		Launchers: []string{"agy"},
		SampledAt: ptrTime(now.Add(-30 * time.Minute)),
		Windows: []proto.UsageWindow{
			{Label: "5h", WindowMinutes: 300, UsedPercent: 0, Model: "Gemini Models", ResetsAt: &epoch},
			{Label: "5h", WindowMinutes: 300, UsedPercent: 100, Model: "Claude and GPT models", ResetsAt: ptrTime(now.Add(-10 * time.Minute))},
		},
	}
	codex := usageAccountWire{
		ID:        "codex-cached",
		Provider:  "codex",
		Name:      "Codex Cached",
		Launchers: []string{"codex"},
		SampledAt: ptrTime(now.Add(-30 * time.Minute)),
		Windows: []proto.UsageWindow{
			{Label: "5h", WindowMinutes: 300, UsedPercent: 100, ResetsAt: ptrTime(now.Add(-10 * time.Minute))},
			{Label: "7d", WindowMinutes: 10080, UsedPercent: 30, ResetsAt: ptrTime(now.Add(48 * time.Hour))},
		},
	}
	relay := usageAccountWire{
		ID:        "relay-cached",
		Provider:  "claude",
		Name:      "Relay",
		Launchers: []string{"claude-relay"},
		SampledAt: ptrTime(now.Add(-30 * time.Minute)),
		Balance:   &proto.UsageBalance{Amount: "12.50", Currency: "USD"},
		Windows:   []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 100, ResetsAt: ptrTime(now.Add(-10 * time.Minute))}},
	}
	writeUsageCacheFile(t, home, hubResponse{
		CheckedAt: ptrTime(now.Add(-30 * time.Minute)),
		Accounts:  []usageAccountWire{agy, codex, relay},
		Details:   []usageAccountWire{agy, codex, relay},
	})
	deps := testDeps(home, now, nil)

	payload, err := runCheckJSON(t, []string{"check", "codex", "--offline", "--json"}, deps)
	if err != nil || len(payload.Results) != 1 {
		t.Fatalf("check codex: err=%v results=%+v", err, payload.Results)
	}
	if got := payload.Results[0]; got.Verdict != verdictOK || got.TightestWindow == nil || *got.TightestWindow != "7d" {
		t.Fatalf("a 5h window that reset ten minutes ago still decides the verdict: %+v", got)
	}

	var out bytes.Buffer
	if err := runWithDeps(t.Context(), []string{"details", "--offline", "--json"}, &out, deps); err != nil {
		t.Fatal(err)
	}
	var details struct {
		Accounts []enrichedAccount `json:"accounts"`
		Raw      hubResponse       `json:"raw"`
	}
	if err := json.Unmarshal(out.Bytes(), &details); err != nil {
		t.Fatalf("invalid details json: %v\n%s", err, out.String())
	}
	want := map[string]string{"agy-cached": "Gemini Models/5h", "codex-cached": "/7d", "relay-cached": ""}
	if len(details.Accounts) != len(want) {
		t.Fatalf("unexpected details accounts: %+v", details.Accounts)
	}
	for _, acct := range details.Accounts {
		got := ""
		for _, w := range acct.Windows {
			got += w.Model + "/" + w.Label
		}
		if got != want[acct.ID] {
			t.Fatalf("%s should keep only its live windows %q, got %+v", acct.ID, want[acct.ID], acct.Windows)
		}
		if acct.ID == "agy-cached" && (acct.Windows[0].ResetsAt != nil || acct.ModelGroups[0].Status != verdictOK) {
			t.Fatalf("the untouched epoch-stamped Gemini window should read OK with no reset: %+v", acct.ModelGroups)
		}
	}
	for _, list := range [][]usageAccountWire{details.Raw.Accounts, details.Raw.Details} {
		if len(list) != len(want) {
			t.Fatalf("unexpected raw accounts: %+v", list)
		}
		for _, acct := range list {
			got := ""
			for _, w := range acct.Windows {
				got += w.Model + "/" + w.Label
			}
			if got != want[acct.ID] {
				t.Fatalf("raw %s should keep only its live windows %q, got %+v", acct.ID, want[acct.ID], acct.Windows)
			}
		}
	}
}

// A hub that has just started answers with no accounts, and quota shows the cache instead: its reset windows are
// dropped there too, while live launcher health still applies. A cache with nothing live left leaves the hub's empty
// answer standing.
func TestColdStartCacheFallbackDropsWindowsThatHaveReset(t *testing.T) {
	now := fixedNow()
	tokenFile := writeTempToken(t, "tok-cold-start-reset-fixture")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case usageWindowsPath:
			_ = json.NewEncoder(w).Encode(hubResponse{CheckedAt: ptrTime(now), Accounts: []usageAccountWire{}})
		case launchersHealthPath:
			_ = json.NewEncoder(w).Encode(healthResponse{Records: []launcherHealthWire{
				{Machine: "box-a", Launcher: "codex-main", Agent: "codex", State: "ok"},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	args := []string{"check", "codex-main", "--hub", srv.URL, "--token-file", tokenFile, "--json"}

	home := t.TempDir()
	writeUsageCacheFile(t, home, map[string]proto.UsageNodeAccount{
		"codex-home": codexCacheWithResetWindow(now, "codex-main"),
	})
	payload, err := runCheckJSON(t, args, testDeps(home, now, nil))
	if err != nil || payload.Source != "offline_cache" || len(payload.Results) != 1 {
		t.Fatalf("cold-start check: err=%v payload=%+v", err, payload)
	}
	if got := payload.Results[0]; got.Verdict != verdictOK || !got.HealthOK || got.TightestWindow == nil || *got.TightestWindow != "7d" {
		t.Fatalf("a 5h window that reset an hour ago still decides the cold-start verdict: %+v", got)
	}

	allResetHome := t.TempDir()
	allReset := codexCacheWithResetWindow(now, "codex-main")
	allReset.Windows = allReset.Windows[:1]
	writeUsageCacheFile(t, allResetHome, map[string]proto.UsageNodeAccount{"codex-home": allReset})
	payload, err = runCheckJSON(t, args, testDeps(allResetHome, now, nil))
	if !errors.Is(err, ErrUnavailable) || payload.Source != "hub" || len(payload.Results) != 1 || payload.Results[0].Verdict != verdictUnknown {
		t.Fatalf("a cache whose windows have all reset should leave the hub's empty answer: err=%v payload=%+v", err, payload)
	}
}

func TestLocalHubJSONDiscoveryAndRemoteTokenGuard(t *testing.T) {
	now := fixedNow()
	const localTok = "local-hub-secret-token-xyz"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+localTok {
			http.Error(w, `{"error":"bad token"}`, http.StatusUnauthorized)
			return
		}
		if r.URL.Path == usageWindowsPath {
			_ = json.NewEncoder(w).Encode(hubResponse{
				CheckedAt: ptrTime(now),
				Accounts: []usageAccountWire{{
					ID: "codex-local", Provider: "codex", Name: "Codex Local",
					Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 10}},
				}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(healthResponse{})
	}))
	defer srv.Close()

	home := t.TempDir()
	listenAddr := strings.TrimPrefix(srv.URL, "http://")
	cfgBytes, _ := json.Marshal(localHubConfig{Listen: listenAddr, Token: localTok})
	if err := os.WriteFile(filepath.Join(home, "hub.json"), cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	deps := testDeps(home, now, nil)
	var out bytes.Buffer
	if err := runWithDeps(t.Context(), []string{"status"}, &out, deps); err != nil {
		t.Fatalf("local hub.json discovery failed: %v", err)
	}
	if !strings.Contains(out.String(), "Codex Local") || strings.Contains(out.String(), localTok) {
		t.Fatalf("unexpected output or token leak:\n%s", out.String())
	}

	// Guard: explicit non-loopback --hub must NOT borrow local hub.json's master token.
	out.Reset()
	err := runWithDeps(t.Context(), []string{"status", "--hub", "https://hub.example.com"}, &out, deps)
	if err == nil || !strings.Contains(err.Error(), "missing hub token") || strings.Contains(err.Error(), localTok) {
		t.Fatalf("expected missing hub token error without leaking local token, got %v", err)
	}
}

func TestTokenNeverLeaksInErrors(t *testing.T) {
	now := fixedNow()
	const secretTok = "super-secret-bearer-token-999"
	tokenFile := writeTempToken(t, secretTok)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"upstream rejected ` + secretTok + `"}`))
	}))
	defer srv.Close()

	deps := testDeps(t.TempDir(), now, nil)
	var out bytes.Buffer
	err := runWithDeps(t.Context(), []string{"status", "--hub", srv.URL, "--token-file", tokenFile}, &out, deps)
	if err == nil {
		t.Fatal("expected HTTP 500 error")
	}
	if strings.Contains(err.Error(), secretTok) || strings.Contains(out.String(), secretTok) {
		t.Fatalf("secret token leaked: err=%q stdout=%q", err.Error(), out.String())
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("expected [redacted] in error, got %q", err.Error())
	}
}

func TestInertTerminalOutput(t *testing.T) {
	now := fixedNow()
	tokenFile := writeTempToken(t, "tok-inert-fixture")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == usageWindowsPath {
			_ = json.NewEncoder(w).Encode(hubResponse{
				CheckedAt: ptrTime(now),
				Accounts: []usageAccountWire{{
					ID:           "a1",
					Provider:     "codex",
					Name:         "Evil\x1b[31mName\nInjected",
					AccountLabel: "ok\x1b]0;title",
					Windows:      []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 10}},
				}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(healthResponse{
			Records: []launcherHealthWire{{
				Machine: "m1", Launcher: "codex-main", Agent: "codex",
				State: "failing", Kind: "error", Error: "bad\x1b[2Jmsg",
			}},
		})
	}))
	defer srv.Close()

	deps := testDeps(t.TempDir(), now, nil)
	var out bytes.Buffer
	if err := runWithDeps(t.Context(), []string{"status", "--hub", srv.URL, "--token-file", tokenFile}, &out, deps); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Contains(got, "\x1b") {
		t.Fatalf("raw ESC leaked to terminal output: %q", got)
	}
	if !strings.Contains(got, "<ESC>") || !strings.Contains(got, "<U+000A>") {
		t.Fatalf("expected inert replacements in output: %q", got)
	}
}

func TestHelpAndUsageErrors(t *testing.T) {
	deps := testDeps(t.TempDir(), fixedNow(), nil)

	for _, args := range [][]string{
		{"-h"},
		{"--help"},
		{"-help"},
		{"help"},
		{"status", "-h"},
		{"status", "--help"},
		{"check", "-h"},
		{"details", "--help"},
	} {
		var out bytes.Buffer
		if err := runWithDeps(t.Context(), args, &out, deps); err != nil {
			t.Errorf("help %v returned error: %v", args, err)
		}
		if !strings.Contains(out.String(), "usage:") || !strings.Contains(out.String(), "quota") {
			t.Errorf("help %v missing usage text: %q", args, out.String())
		}
	}

	for _, args := range [][]string{
		{"bogus"},
		{"-h", "extra"},
		{"help", "extra"},
		{"status", "extra"},
		{"details", "extra"},
		{"--bogus"},
		{"check", "--bogus"},
		{"check", "--low-threshold", "150"},
		{"status", "--hub", "http://public.example.com"},
	} {
		var out bytes.Buffer
		err := runWithDeps(t.Context(), args, &out, deps)
		var ue clitext.UsageError
		if !errors.As(err, &ue) {
			t.Errorf("bad args %v: got %T (%v), want clitext.UsageError", args, err, err)
		}
	}
}

type fakeRoundTripper struct {
	fn func(*http.Request) (*http.Response, error)
}

func (f fakeRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f.fn(r)
}

func TestRemoteHubDoesNotFallbackToLocalCache(t *testing.T) {
	now := fixedNow()
	home := t.TempDir()
	const remoteURL = "https://remote-hub.example.com"
	tokenFile := writeTempToken(t, "tok-remote-fixture")

	// Populate a healthy local cache and local hub.json so any unintended fallback returns OK.
	writeUsageCacheFile(t, home, hubResponse{
		CheckedAt: ptrTime(now.Add(-2 * time.Minute)),
		Accounts: []usageAccountWire{{
			ID:        "local-codex",
			Provider:  "codex",
			Name:      "Local Workstation Codex",
			Launchers: []string{"codex-main"},
			SampledAt: ptrTime(now.Add(-2 * time.Minute)),
			StaleAt:   ptrTime(now.Add(28 * time.Minute)),
			Windows:   []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 10, ResetsAt: ptrTime(now.Add(2 * time.Hour))}},
		}},
	})
	cfgBytes, _ := json.Marshal(localHubConfig{Listen: "127.0.0.1:18660", Token: "local-hub-secret"})
	if err := os.WriteFile(filepath.Join(home, "hub.json"), cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	origTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = origTransport })

	// 1. Unreachable remote hub (primary transport error) must fail, not fall back to local cache.
	http.DefaultTransport = fakeRoundTripper{fn: func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp: connection refused")
	}}
	deps := testDeps(home, now, nil)
	var out bytes.Buffer
	if err := runWithDeps(t.Context(), []string{"status", "--hub", remoteURL, "--token-file", tokenFile}, &out, deps); err == nil {
		t.Fatalf("unreachable remote hub fell back to local cache:\n%s", out.String())
	}
	out.Reset()
	if err := runWithDeps(t.Context(), []string{"check", "codex-main", "--hub", remoteURL, "--token-file", tokenFile}, &out, deps); err == nil {
		t.Fatalf("check against unreachable remote hub exited 0 from local cache:\n%s", out.String())
	}

	// 2. Remote hub details 404 followed by transport failure on /windows must also fail, not fall back to local cache.
	http.DefaultTransport = fakeRoundTripper{fn: func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == usageDetailsPath {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":"not found"}`)),
				Request:    r,
			}, nil
		}
		return nil, errors.New("dial tcp: connection reset")
	}}
	out.Reset()
	if err := runWithDeps(t.Context(), []string{"details", "--hub", remoteURL, "--token-file", tokenFile}, &out, deps); err == nil {
		t.Fatalf("remote details fallback transport error fell back to local cache:\n%s", out.String())
	}

	// 3. Reachable remote hub returning zero accounts must keep empty remote answer, not mix in local cache.
	http.DefaultTransport = fakeRoundTripper{fn: func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case usageWindowsPath:
			body, _ := json.Marshal(hubResponse{CheckedAt: ptrTime(now), Accounts: []usageAccountWire{}})
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(body)),
				Request:    r,
			}, nil
		case launchersHealthPath:
			body, _ := json.Marshal(healthResponse{Records: []launcherHealthWire{
				{Machine: "remote-box", Launcher: "codex-main", Agent: "codex", State: "ok"},
			}})
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(body)),
				Request:    r,
			}, nil
		default:
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":"not found"}`)),
				Request:    r,
			}, nil
		}
	}}
	out.Reset()
	if err := runWithDeps(t.Context(), []string{"status", "--hub", remoteURL, "--token-file", tokenFile, "--json"}, &out, deps); err != nil {
		t.Fatalf("remote empty status failed: %v", err)
	}
	var statusPayload struct {
		Source   string            `json:"source"`
		Accounts []enrichedAccount `json:"accounts"`
	}
	if err := json.Unmarshal(out.Bytes(), &statusPayload); err != nil {
		t.Fatal(err)
	}
	if statusPayload.Source != "hub" || len(statusPayload.Accounts) != 0 {
		t.Fatalf("remote empty hub substituted local cache: %+v", statusPayload)
	}
	checkPayload, err := runCheckJSON(t, []string{"check", "codex-main", "--hub", remoteURL, "--token-file", tokenFile, "--json"}, deps)
	if !errors.Is(err, ErrUnavailable) || checkPayload.Source != "hub" || len(checkPayload.Results) != 1 || checkPayload.Results[0].Verdict != verdictUnknown {
		t.Fatalf("remote empty check substituted local cache: err=%v payload=%+v", err, checkPayload)
	}

	// 4. Explicit PERSONA_HUB_URL / PERSONA_QUOTA_TOKEN config errors must fail directly even when local cache exists.
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"remote_env_missing_token", map[string]string{"PERSONA_HUB_URL": remoteURL}, "missing hub token"},
		{"remote_env_invalid_scheme", map[string]string{"PERSONA_HUB_URL": "http://remote-hub.example.com"}, "invalid hub URL"},
		{"invalid_env_token", map[string]string{"PERSONA_QUOTA_TOKEN": "bad\ntoken"}, "invalid token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			err := runWithDeps(t.Context(), []string{"status"}, &out, testDeps(home, now, tc.env))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("env %v: got err=%v stdout=%q, want error containing %q", tc.env, err, out.String(), tc.want)
			}
		})
	}
}
