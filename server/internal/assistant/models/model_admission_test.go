package models

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Budgets outlive individual clients, including repeated runs in this process.
var admissionFixtureID atomic.Uint64

func TestModelAdmissionAcrossRoutes(t *testing.T) {
	s, host := tieredService(t)
	name := fmt.Sprintf("relay-%d", admissionFixtureID.Add(1))
	var agents assistantwire.AgentsConfig
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{"triage":{"channel_429":{"model_limits":[
		{"provider":"launcher.%s","model":"GW/SMALL","rpm":1}
	]}}}`, name)), &agents); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	host.hello.Agents = agents
	host.mu.Unlock()
	key, err := s.SealKey("fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	l := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: name, Kind: "api", API: "messages", Model: "gw/small",
		BaseURL: "https://local.example", SonnetModel: "gw/small",
	}, RemoteBaseURL: "https://remote.example", KeySealed: key}
	sends := 0
	call := func(model, via, wantBase string) error {
		t.Helper()
		l.ViaMachine = via
		putLaunchers(t, s, l)
		cfg, err := s.ApiConfig(t.Context(), assistantwire.ModelBinding{Provider: LauncherProvider(name), Model: model})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.BaseURL != wantBase || cfg.ViaMachine != via {
			t.Fatalf("route = %q via %q, want %q via %q", cfg.BaseURL, cfg.ViaMachine, wantBase, via)
		}
		client := ai.NewWith(cfg, probeRoundTrip(func(req *http.Request) (*http.Response, error) {
			defer req.Body.Close()
			sends++
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"content":[{"type":"text","text":"ok"}]}`))}, nil
		}))
		_, err = client.Complete(t.Context(), "system", "test", 32)
		return err
	}
	if err := call("sonnet", "", l.BaseURL); err != nil {
		t.Fatal(err)
	}
	if err := call("gw/small", "mac", l.RemoteBaseURL); !ai.IsPaused(err) || sends != 1 {
		t.Fatalf("second request across routes = %v, sends = %d, want deferred after one send", err, sends)
	}
	if err := call("gw/other", "mac", l.RemoteBaseURL); err != nil || sends != 2 {
		t.Fatalf("sibling = %v, sends = %d", err, sends)
	}
	host.mu.Lock()
	host.hello.Agents.Triage.Channel429 = &assistantwire.ChannelPacePolicy{
		Mode: assistantwire.ChannelPaceModeDisabled, ModelLimits: agents.Triage.Channel429.ModelLimits,
	}
	host.mu.Unlock()
	if err := call("gw/small", "", l.BaseURL); err != nil || sends != 3 {
		t.Fatalf("disabled policy = %v, sends = %d", err, sends)
	}
}
