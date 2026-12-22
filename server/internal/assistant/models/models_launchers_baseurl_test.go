package models

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Tiered Base URLs (#36162): the hub's own computer may use a loopback gateway address, every other computer gets one
// it can reach or none at all, and everything a computer is told about a provider names the same address.

// kindDevs is a device layer that knows only each machine's kind (local: the hub's own; link, ssh: others).
type kindDevs struct {
	DeviceLayer
	kinds map[string]string
	// hubOwn are the machines one of whose paths is the hub's local entry (devices.Summary.HubOwn).
	hubOwn map[string]bool
}

func (d kindDevs) Summary(id string) (devices.Summary, bool) {
	k, ok := d.kinds[id]
	return devices.Summary{ID: id, Kind: k, HubOwn: d.hubOwn[id]}, ok
}

func (d kindDevs) Canonical(id string) string   { return id }
func (d kindDevs) Has(id string) bool           { _, ok := d.kinds[id]; return ok }
func (d kindDevs) ConnectedAt(string) time.Time { return time.Time{} }
func (d kindDevs) List() []devices.Summary      { return nil }

// tieredService is scopeService with "server" the hub's own computer and "mac" and "work" remote ones.
func tieredService(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	s, f := scopeService(t)
	f.mu.Lock()
	f.devs = kindDevs{kinds: map[string]string{"server": "local", "mac": "link", "work": "ssh"}}
	f.mu.Unlock()
	return s, f
}

func catalogEntry(t *testing.T, f *serviceHost, machine, name string) (proto.ManagedLauncher, bool) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	i := slices.IndexFunc(f.catalog[machine], func(l proto.ManagedLauncher) bool { return l.Name == name })
	if i < 0 {
		return proto.ManagedLauncher{}, false
	}
	return f.catalog[machine][i], true
}

func pull(t *testing.T, s *Component, machine, name string) (proto.ManagedLauncher, error) {
	t.Helper()
	params, _ := json.Marshal(map[string]string{"name": name})
	out, err := s.PullLauncher(context.Background(), machine, params)
	if err != nil {
		return proto.ManagedLauncher{}, err
	}
	return out.(map[string]any)["launcher"].(proto.ManagedLauncher), nil
}

func TestLoopbackBase(t *testing.T) {
	for base, want := range map[string]bool{
		"http://127.0.0.1:8088":         true,
		"http://127.1.2.3":              true,
		"http://localhost:8088/":        true,
		"http://gw.localhost":           true,
		"http://[::1]:8088":             true,
		"https://LOCALHOST.:443/api":    true,
		"https://gw.example.com":        false,
		"http://198.51.100.10:8088":     false,
		"http://203.0.113.1":            false,
		"":                              false,
		"not a url":                     false,
		"https://127.0.0.1.example.com": false,
	} {
		if got := loopbackBase(base); got != want {
			t.Errorf("loopbackBase(%q) = %v, want %v", base, got, want)
		}
	}
	if got := shownBase("http://user:secret@127.0.0.1:8088/v1?k=x"); got != "http://127.0.0.1:8088" {
		t.Errorf("shownBase kept more than the scheme and host: %q", got)
	}
}

// The hub's own computer keeps the loopback address; a remote one gets the remote address, in the catalog, the pull
// and launchers.managed alike, its env's ANTHROPIC_BASE_URL included.
func TestTieredBaseURLLocalLoopbackRemotePublic(t *testing.T) {
	s, f := tieredService(t)
	addProviderM7(t, s, `{"name":"gate","base_url":"http://127.0.0.1:8088","remote_base_url":"https://gw.example.com/",`+
		`"env":"ANTHROPIC_BASE_URL=http://127.0.0.1:8088\nAPI_TIMEOUT_MS=60000","model":"m1","api_key":"sk-test-gate-00000"}`)

	if l, _ := s.ManagedNamed(context.Background(), "gate"); l.BaseURL != "http://127.0.0.1:8088" || l.RemoteBaseURL != "https://gw.example.com" {
		t.Fatalf("stored: base %q remote %q", l.BaseURL, l.RemoteBaseURL)
	}
	for machine, want := range map[string]string{"server": "http://127.0.0.1:8088", "mac": "https://gw.example.com", "work": "https://gw.example.com"} {
		pub, ok := catalogEntry(t, f, machine, "gate")
		if !ok || pub.BaseURL != want {
			t.Fatalf("%s's catalog: %+v (in it: %v), want base %s", machine, pub, ok, want)
		}
		full, err := pull(t, s, machine, "gate")
		if err != nil {
			t.Fatalf("%s's pull: %v", machine, err)
		}
		if full.BaseURL != want {
			t.Fatalf("%s pulled base %q, want %q", machine, full.BaseURL, want)
		}
		if got, _ := EnvValue(full.Env, "ANTHROPIC_BASE_URL"); got != want {
			t.Fatalf("%s pulled env ANTHROPIC_BASE_URL %q, want %q (env %q)", machine, got, want, full.Env)
		}
		if got, _ := EnvValue(full.Env, "API_TIMEOUT_MS"); got != "60000" {
			t.Fatalf("%s lost the rest of the env: %q", machine, full.Env)
		}
	}

	// A node from before the catalog: launchers.managed, the same addresses.
	f.mu.Lock()
	f.catalogNodes = false
	f.managed = map[string][]proto.ManagedLauncher{}
	f.mu.Unlock()
	s.PushManaged(context.Background(), "")
	f.mu.Lock()
	defer f.mu.Unlock()
	for machine, want := range map[string]string{"server": "http://127.0.0.1:8088", "mac": "https://gw.example.com"} {
		list := f.managed[machine]
		if len(list) != 1 || list[0].BaseURL != want {
			t.Fatalf("%s's launchers.managed: %+v, want base %s", machine, list, want)
		}
		if got, _ := EnvValue(list[0].Env, "ANTHROPIC_BASE_URL"); got != want {
			t.Fatalf("%s's launchers.managed env ANTHROPIC_BASE_URL %q, want %q", machine, got, want)
		}
	}
}

// A remote computer with only a loopback address for a provider does not get it, and every place that explains a
// provider missing on a computer names the address; the hub's own computer still gets it.
func TestTieredBaseURLRemoteOnlyLoopbackIsWithheldAndExplained(t *testing.T) {
	s, f := tieredService(t)
	addProviderM7(t, s, `{"name":"gate","base_url":"http://127.0.0.1:8088","model":"m1","api_key":"sk-test-gate-00000"}`)

	if _, ok := catalogEntry(t, f, "server", "gate"); !ok {
		t.Fatal("the hub's own computer lost its loopback provider")
	}
	if pub, ok := catalogEntry(t, f, "mac", "gate"); ok {
		t.Fatalf("a remote computer was given a loopback-only provider: %+v", pub)
	}
	l, _ := s.ManagedNamed(context.Background(), "gate")
	if key := s.ScopeReason(l, "mac"); key != "err_scope_loopback" {
		t.Fatalf("scope reason on mac: %q", key)
	}
	if key := s.ScopeReason(l, "server"); key != "" {
		t.Fatalf("scope reason on the hub's computer: %q", key)
	}
	_, err := pull(t, s, "mac", "gate")
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeLauncherOutOfScope || !strings.Contains(re.Message, "http://127.0.0.1:8088") {
		t.Fatalf("mac's pull: %v", err)
	}
	f.mu.Lock()
	logged := strings.Join(f.Logs(), "\n")
	f.mu.Unlock()
	if !strings.Contains(logged, "gate is not given to mac") || !strings.Contains(logged, "http://127.0.0.1:8088") {
		t.Fatalf("the hub's log does not say why: %s", logged)
	}

	// Giving it a remote address delivers it.
	if r := request(s, "PUT", "/api/v1/launchers/gate", `{"base_url":"http://127.0.0.1:8088","model":"m1","remote_base_url":"https://gw.example.com"}`); r.Code != 200 {
		t.Fatalf("edit: %d %s", r.Code, r.Body)
	}
	if pub, ok := catalogEntry(t, f, "mac", "gate"); !ok || pub.BaseURL != "https://gw.example.com" {
		t.Fatalf("mac's catalog after a remote address: %+v (%v)", pub, ok)
	}
}

// The env's loopback ANTHROPIC_BASE_URL is the hub's own way in: a remote computer gets the stored public address in
// its place; with no public address at all it gets nothing, rather than Anthropic's API.
func TestTieredBaseURLEnvLoopback(t *testing.T) {
	s, f := tieredService(t)
	addProviderM7(t, s, `{"name":"pub","base_url":"https://gw.example.com","env":"ANTHROPIC_BASE_URL=http://localhost:8088","model":"m1","api_key":"sk-test-pub-000000"}`)
	full, err := pull(t, s, "mac", "pub")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := EnvValue(full.Env, "ANTHROPIC_BASE_URL"); got != "https://gw.example.com" || full.BaseURL != "https://gw.example.com" {
		t.Fatalf("mac: base %q env %q", full.BaseURL, full.Env)
	}
	if full, _ := pull(t, s, "server", "pub"); !strings.Contains(full.Env, "http://localhost:8088") {
		t.Fatalf("the hub's computer lost its loopback env: %q", full.Env)
	}

	putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "official", Model: "m1"}, EnvSealed: mustSeal(t, s, "ANTHROPIC_BASE_URL=http://127.0.0.1:8088")})
	l, _ := s.ManagedNamed(context.Background(), "official")
	if key := s.ScopeReason(l, "mac"); key != "err_scope_loopback" {
		t.Fatalf("an env-only loopback address on mac: %q", key)
	}
	_ = f
}

// A computer's own address wins over both; the API checks the addresses and the computers named.
func TestTieredBaseURLMachineOverrideAndValidation(t *testing.T) {
	s, f := tieredService(t)
	addProviderM7(t, s, `{"name":"gate","base_url":"http://127.0.0.1:8088","remote_base_url":"https://gw.example.com",`+
		`"machine_base_urls":{"work":"https://gw-work.example.com","server":"http://127.0.0.1:9099"},"model":"m1","api_key":"sk-test-gate-00000"}`)
	for machine, want := range map[string]string{"server": "http://127.0.0.1:9099", "mac": "https://gw.example.com", "work": "https://gw-work.example.com"} {
		if pub, ok := catalogEntry(t, f, machine, "gate"); !ok || pub.BaseURL != want {
			t.Fatalf("%s: %+v (%v), want %s", machine, pub, ok, want)
		}
	}
	// Removing one computer's address keeps the others'.
	if r := request(s, "PUT", "/api/v1/launchers/gate", `{"base_url":"http://127.0.0.1:8088","model":"m1","machine_base_urls":{"work":""}}`); r.Code != 200 {
		t.Fatalf("edit: %d %s", r.Code, r.Body)
	}
	if l, _ := s.ManagedNamed(context.Background(), "gate"); len(l.MachineBaseURLs) != 1 || l.MachineBaseURLs["server"] == "" || l.RemoteBaseURL == "" {
		t.Fatalf("after removing work's address: %+v %q", l.MachineBaseURLs, l.RemoteBaseURL)
	}
	for _, body := range []string{
		`{"name":"bad1","base_url":"https://gw.example.com","model":"m1","api_key":"k","remote_base_url":"ftp://gw.example.com"}`,
		`{"name":"bad2","base_url":"https://gw.example.com","model":"m1","api_key":"k","remote_base_url":"https://user:pw@gw.example.com"}`,
		`{"name":"bad3","base_url":"https://gw.example.com","model":"m1","api_key":"k","machine_base_urls":{"mac":"nope"}}`,
		`{"name":"bad4","base_url":"https://gw.example.com","model":"m1","api_key":"k","machine_base_urls":{"nowhere":"https://gw.example.com"}}`,
	} {
		if r := request(s, "POST", "/api/v1/launchers", body); r.Code != 400 {
			t.Errorf("%s: %d %s", body, r.Code, r.Body)
		}
	}
}

// Without a device layer, or for a computer it does not know, the address goes as stored (as before #36162).
func TestTieredBaseURLUnknownMachineKeepsStored(t *testing.T) {
	s, f := scopeService(t)
	addProviderM7(t, s, `{"name":"gate","base_url":"http://127.0.0.1:8088","remote_base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-gate-00000"}`)
	if pub, ok := catalogEntry(t, f, "mac", "gate"); !ok || pub.BaseURL != "http://127.0.0.1:8088" {
		t.Fatalf("mac without a device layer: %+v (%v)", pub, ok)
	}
}

// The hub's own computer listed under a link entry (#36529: Persona Link and the node service on the hub's machine,
// merged with its local entry by machine_uid) is not a remote one: it keeps a loopback-only provider, and the address
// as stored when the provider has a remote one too. A link or SSH computer elsewhere is still refused it, or gets the
// remote address, and a computer the device layer does not know keeps the stored address as before.
func TestTieredBaseURLHubOwnLinkEntryKeepsLoopback(t *testing.T) {
	s, f := scopeService(t)
	f.mu.Lock()
	f.sessions["box"], f.sessions["elsewhere"] = nil, nil
	f.devs = kindDevs{kinds: map[string]string{"server": "local", "box": "link", "mac": "link", "work": "ssh"}, hubOwn: map[string]bool{"box": true}}
	f.mu.Unlock()
	addProviderM7(t, s, `{"name":"gate","base_url":"http://localhost:18417","model":"m1","api_key":"sk-test-gate-00000"}`)
	addProviderM7(t, s, `{"name":"tiered","base_url":"http://127.0.0.1:8088","remote_base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-tier-00000"}`)

	for machine, want := range map[string]string{"box": "http://localhost:18417", "elsewhere": "http://localhost:18417"} {
		pub, ok := catalogEntry(t, f, machine, "gate")
		if !ok || pub.BaseURL != want {
			t.Fatalf("%s's catalog: %+v (in it: %v), want base %s", machine, pub, ok, want)
		}
		full, err := pull(t, s, machine, "gate")
		if err != nil || full.BaseURL != want {
			t.Fatalf("%s's pull: %+v %v, want base %s", machine, full, err, want)
		}
	}
	l, _ := s.ManagedNamed(context.Background(), "gate")
	for machine, want := range map[string]string{"box": "", "server": "", "mac": "err_scope_loopback", "work": "err_scope_loopback"} {
		if key := s.ScopeReason(l, machine); key != want {
			t.Fatalf("scope reason on %s: %q, want %q", machine, key, want)
		}
	}
	for _, machine := range []string{"mac", "work"} {
		if pub, ok := catalogEntry(t, f, machine, "gate"); ok {
			t.Fatalf("a remote computer (%s) was given a loopback-only provider: %+v", machine, pub)
		}
	}
	for machine, want := range map[string]string{"box": "http://127.0.0.1:8088", "server": "http://127.0.0.1:8088", "mac": "https://gw.example.com", "work": "https://gw.example.com", "elsewhere": "http://127.0.0.1:8088"} {
		if pub, ok := catalogEntry(t, f, machine, "tiered"); !ok || pub.BaseURL != want {
			t.Fatalf("%s's catalog for a provider with a remote address: %+v (%v), want %s", machine, pub, ok, want)
		}
	}
}

func mustSeal(t *testing.T, s *Component, v string) string {
	t.Helper()
	sealed, err := s.SealKey(v)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}
