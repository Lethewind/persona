package executionpools

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeSettings struct {
	mu   sync.Mutex
	rows map[string][]byte
}

func (f *fakeSettings) Setting(_ context.Context, key string, out any) (bool, error) {
	f.mu.Lock()
	raw, ok := f.rows[key]
	f.mu.Unlock()
	if !ok {
		return false, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return true, err
	}
	return true, nil
}

func (f *fakeSettings) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f.mu.Lock()
	if f.rows == nil {
		f.rows = map[string][]byte{}
	}
	f.rows[key] = raw
	f.mu.Unlock()
	return nil
}

type fakeVerdict struct {
	spec      proto.ExecutionSpec
	launcher  string
	wireModel string
	blocked   bool
	level     proto.CombinationLevel
	rank      int
	err       error
}

func (v fakeVerdict) Spec() proto.ExecutionSpec { return v.spec }
func (v fakeVerdict) Launcher() string          { return v.launcher }
func (v fakeVerdict) WireModel() string         { return v.wireModel }
func (v fakeVerdict) Blocked() bool             { return v.blocked }
func (v fakeVerdict) Level() proto.CombinationLevel {
	if v.level != "" {
		return v.level
	}
	if v.blocked {
		return proto.CombinationBlocked
	}
	return proto.CombinationAllowed
}
func (v fakeVerdict) Rank() int  { return v.rank }
func (v fakeVerdict) Err() error { return v.err }
func (v fakeVerdict) Format(_ i18n.Lang) proto.CombinationVerdict {
	out := proto.CombinationVerdict{Spec: v.spec, Level: v.Level(), Recommended: !v.blocked}
	if v.blocked && v.err != nil {
		out.Reasons = []proto.CombinationReason{{Code: proto.ReasonChannelNotReady, Dimension: "channel", Text: v.err.Error()}}
	}
	return out
}

type fakeModelMatch struct {
	canonical    string
	suffixEffort string
}

type fakeDecl struct {
	runtimes   map[string]bool
	channels   map[string]map[string]bool // channel -> models (nil means open)
	normalized map[string]map[string]fakeModelMatch
	aliases    map[string]proto.ExecutionSpec
	machines   map[string]bool // id -> online
	blocked    map[string]bool // "machine|launcher" or "machine|runtime|channel"
}

func (d *fakeDecl) Alias(name string) (proto.ExecutionSpec, bool) {
	s, ok := d.aliases[name]
	return s, ok
}

func (d *fakeDecl) HasRuntime(rt string) bool { return d.runtimes[rt] }

func (d *fakeDecl) CheckChannelModel(ch, model string) (string, bool, bool, bool, string, string) {
	models, ok := d.channels[ch]
	if !ok {
		return "", false, false, false, "", ""
	}
	if model == "" || len(models) == 0 {
		return ch, true, false, true, model, ""
	}
	if norm, ok := d.normalized[ch][model]; ok {
		return ch, true, true, true, norm.canonical, norm.suffixEffort
	}
	if models[model] {
		return ch, true, true, true, model, ""
	}
	return ch, true, false, false, "", ""
}

func (d *fakeDecl) Resolve(spec proto.ExecutionSpec, machine string) execVerdict {
	launcher := ""
	for name, s := range d.aliases {
		if (spec.Runtime == "" || s.Runtime == spec.Runtime) && (spec.Channel == "" || s.Channel == spec.Channel) {
			launcher = name
			if spec.Runtime == "" {
				spec.Runtime = s.Runtime
			}
			if spec.Channel == "" {
				spec.Channel = s.Channel
			}
			break
		}
	}
	if machine != "" {
		if _, known := d.machines[machine]; !known {
			return fakeVerdict{spec: spec, launcher: launcher, blocked: true, err: i18n.Err("assistant-execution.reason_machine_unknown", i18n.Args{"machine": machine})}
		}
		if d.blocked[machine+"|"+launcher] || d.blocked[machine+"|"+spec.Runtime+"|"+spec.Channel] {
			return fakeVerdict{spec: spec, launcher: launcher, blocked: true, err: i18n.Err("assistant-execution.reason_channel_not_ready", i18n.Args{"machine": machine, "runtime": spec.Runtime})}
		}
	}
	if spec.Runtime != "" && !d.runtimes[spec.Runtime] {
		return fakeVerdict{spec: spec, launcher: launcher, blocked: true, err: i18n.Err("assistant-execution.reason_runtime_unknown", i18n.Args{"runtime": spec.Runtime})}
	}
	return fakeVerdict{spec: spec, launcher: launcher}
}

func (d *fakeDecl) MachineIDs() []string { return slices.Sorted(maps.Keys(d.machines)) }

func (d *fakeDecl) MachineOnline(id string) bool { return d.machines[id] }

func (d *fakeDecl) LaunchersForChannel(ch string) []string {
	var out []string
	for name, s := range d.aliases {
		if s.Channel == ch {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

type fakeHost struct {
	t        testing.TB
	settings *fakeSettings
	decl     *fakeDecl
	names    map[string]string
	sessions map[string][]proto.Session
	headroom map[string]float64 // "machine|launcher|model" -> H

	claimsMu   sync.Mutex
	claims     map[string]int
	claimFreed chan string

	ownersMu sync.Mutex
	owners   map[[2]string]string // (machine, session) -> pool that started it
}

func newFakeHost(t testing.TB) *fakeHost {
	return &fakeHost{
		t:        t,
		settings: &fakeSettings{},
		decl: &fakeDecl{
			runtimes: map[string]bool{"claude": true, "codex": true},
			channels: map[string]map[string]bool{"gw": {"m1": true}},
			aliases: map[string]proto.ExecutionSpec{
				"claude":    {Runtime: "claude", Channel: "native:claude"},
				"codex":     {Runtime: "codex", Channel: "native:codex"},
				"gw-claude": {Runtime: "claude", Channel: "gw"},
				"gw-codex":  {Runtime: "codex", Channel: "gw"},
			},
			machines: map[string]bool{"m1": true, "m2": true, "m3": false},
			blocked:  map[string]bool{},
		},
		names:      map[string]string{"box-1": "m1", "box-2": "m2"},
		sessions:   map[string][]proto.Session{},
		headroom:   map[string]float64{},
		claims:     map[string]int{},
		claimFreed: make(chan string, 16),
	}
}

func (h *fakeHost) Logf(format string, args ...any) { h.t.Logf(format, args...) }
func (h *fakeHost) Settings() settingsStore         { return h.settings }
func (h *fakeHost) Setting(ctx context.Context, key string, out any) (bool, error) {
	return h.settings.Setting(ctx, key, out)
}
func (h *fakeHost) PutSettings(ctx context.Context, values map[string]any) error {
	for _, k := range slices.Sorted(maps.Keys(values)) {
		if err := h.settings.PutSetting(ctx, k, values[k]); err != nil {
			return err
		}
	}
	return nil
}
func (h *fakeHost) ExecDecl(_ context.Context) execDecl { return h.decl }
func (h *fakeHost) DeviceIDs(_ context.Context) []string {
	return h.decl.MachineIDs()
}
func (h *fakeHost) MachineIDByName(_ context.Context, name string) (string, bool) {
	if _, ok := h.decl.machines[name]; ok {
		return name, true
	}
	id, ok := h.names[name]
	return id, ok
}
func (h *fakeHost) Sessions(_ context.Context, machineID string) ([]proto.Session, error) {
	return h.sessions[machineID], nil
}
func (h *fakeHost) HeadroomChecker(_ context.Context) func(machine, launcher, model string, now time.Time) (bool, float64, float64) {
	return func(machine, launcher, model string, _ time.Time) (bool, float64, float64) {
		val, ok := h.headroom[machine+"|"+launcher+"|"+model]
		if !ok {
			return false, 0, 0
		}
		return true, val, val * 100
	}
}
func (h *fakeHost) GroupClaims(group string) int {
	h.claimsMu.Lock()
	defer h.claimsMu.Unlock()
	return h.claims[group]
}
func (h *fakeHost) TryClaimGroup(group string, active, capVal int) (func(), int, bool) {
	h.claimsMu.Lock()
	defer h.claimsMu.Unlock()
	inFlight := active + h.claims[group]
	if inFlight >= capVal {
		return nil, inFlight, false
	}
	h.claims[group]++
	var done bool
	return func() {
		h.claimsMu.Lock()
		defer h.claimsMu.Unlock()
		if done {
			return
		}
		done = true
		if h.claims[group] > 0 {
			h.claims[group]--
		}
		select {
		case h.claimFreed <- group:
		default:
		}
	}, inFlight, true
}
func (h *fakeHost) PoolOwner(_ context.Context) func(machineID, sessionID string) string {
	return func(machineID, sessionID string) string {
		h.ownersMu.Lock()
		defer h.ownersMu.Unlock()
		return h.owners[[2]string{machineID, sessionID}]
	}
}
func (h *fakeHost) NotePoolSession(_ context.Context, machineID, sessionID, poolID string) {
	h.ownersMu.Lock()
	defer h.ownersMu.Unlock()
	if h.owners == nil {
		h.owners = map[[2]string]string{}
	}
	h.owners[[2]string{machineID, sessionID}] = poolID
}
func (h *fakeHost) RequestLang(_ *http.Request) i18n.Lang         { return i18n.En }
func (h *fakeHost) AppLang(_ context.Context, _ string) i18n.Lang { return i18n.En }

func callRoute(t *testing.T, svc *Service, method, path, body, role string) (int, string) {
	t.Helper()
	mux := http.NewServeMux()
	svc.Routes(func(pattern string, fn http.HandlerFunc) { mux.HandleFunc(pattern, fn) })
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if role != "" {
		req.Header.Set("X-Persona-Role", role)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}
