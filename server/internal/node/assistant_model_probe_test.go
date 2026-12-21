//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLauncherModelProbeUserAgent(t *testing.T) {
	oldModels := assistantRecoveryModels
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		return proto.LauncherModels{}, nil
	}
	t.Cleanup(func() { assistantRecoveryModels = oldModels })

	for _, tc := range []struct {
		name, launcherHeaders, userHeaders, flagHeaders, want string
		userHeadersSet, flagHeadersSet                        bool
	}{
		{name: "default", want: modelhttp.UserAgent()},
		{name: "launcher", launcherHeaders: "User-Agent: launcher", want: "launcher"},
		{name: "user settings override launcher", launcherHeaders: "User-Agent: launcher", userHeaders: "user-agent: user", want: "user"},
		{name: "flag overrides user", launcherHeaders: "User-Agent: launcher", userHeaders: "User-Agent: user", flagHeaders: "X-Unrelated: private\nUSER-AGENT: flag\nx-api-key: wrong", want: "flag"},
		{name: "empty user headers override launcher", launcherHeaders: "User-Agent: launcher", userHeadersSet: true, want: modelhttp.UserAgent()},
		{name: "empty flag headers override user and launcher", launcherHeaders: "User-Agent: launcher", userHeaders: "User-Agent: user", flagHeadersSet: true, want: modelhttp.UserAgent()},
		{name: "empty user agent suppresses default", flagHeaders: "uSeR-aGeNt:   ", want: ""},
		{name: "no user agent in selected headers", launcherHeaders: "User-Agent: launcher", flagHeaders: "X-Unrelated: private", want: modelhttp.UserAgent()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got http.Header
			gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Clone()
				w.WriteHeader(http.StatusOK)
			}))
			defer gw.Close()

			home := t.TempDir()
			writeSettings := func(path, headers string, set bool) {
				t.Helper()
				if headers == "" && !set {
					return
				}
				data, err := json.Marshal(map[string]any{"env": map[string]string{"ANTHROPIC_CUSTOM_HEADERS": headers}})
				if err != nil {
					t.Fatal(err)
				}
				writeFile(t, path, string(data))
			}
			writeSettings(filepath.Join(home, ".claude", "settings.json"), tc.userHeaders, tc.userHeadersSet)
			flagPath := filepath.Join(home, "launcher-settings.json")
			writeSettings(flagPath, tc.flagHeaders, tc.flagHeadersSet)
			scriptPath := filepath.Join(home, "launcher")
			script := fmt.Sprintf("#!/bin/sh\nexport ANTHROPIC_BASE_URL=%q\nexport ANTHROPIC_API_KEY=probe-key\nexport ANTHROPIC_CUSTOM_HEADERS=%q\nexec claude --settings %q \"$@\"\n", gw.URL, tc.launcherHeaders, flagPath)
			writeScript(t, scriptPath, script, 0o755)
			withScripts(t, map[string]string{"probe-launcher": scriptPath})
			n := &Node{home: home, dir: filepath.Join(home, ".persona")}
			if !assistantModelProbe(context.Background(), n, "probe-launcher", "primary-model") {
				t.Fatal("probe failed to reach the gateway")
			}
			if got.Get("User-Agent") != tc.want {
				t.Errorf("User-Agent = %q, want %q", got.Get("User-Agent"), tc.want)
			}
			if tc.want == "" && len(got.Values("User-Agent")) != 0 {
				t.Errorf("empty User-Agent should not be sent, got %q", got.Values("User-Agent"))
			}
			wantUnrelated := ""
			for _, configured := range []string{tc.launcherHeaders, tc.userHeaders, tc.flagHeaders} {
				if strings.Contains(configured, "X-Unrelated:") {
					wantUnrelated = "private"
				}
			}
			if got.Get("X-Unrelated") != wantUnrelated || got.Get("X-Api-Key") != "probe-key" {
				t.Errorf("custom headers or credential: %v", got)
			}
		})
	}
}
