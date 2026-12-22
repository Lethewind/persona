package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type launcherInventoryMemoKey struct{}

type launcherInventoryReply struct {
	Devices []assistantwire.Device `json:"devices"`
}

type launcherInventoryHost struct {
	Host
	device assistantwire.Device
	cache  *devicelist.Cache[launcherInventoryReply]
	reads  int
	calls  []bool
	mux    *http.ServeMux
}

// PhysicalDeviceLayer is absent from this lightweight test host.
func (launcherInventoryHost) PhysicalDeviceLayer() DeviceLayer { return nil }

func newLauncherInventoryHost() *launcherInventoryHost {
	now := time.Now()
	return &launcherInventoryHost{
		device: assistantwire.Device{ID: "server", Online: true, ExternalInventory: true},
		cache:  devicelist.New[launcherInventoryReply](func() time.Time { return now }),
		mux:    http.NewServeMux(),
	}
}

func (h *launcherInventoryHost) WithRequestDeviceMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, launcherInventoryMemoKey{}, new(devicelist.Memo[launcherInventoryReply]))
}

func (h *launcherInventoryHost) WithoutRequestDeviceMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, launcherInventoryMemoKey{}, nil)
}

func (h *launcherInventoryHost) InRequestDeviceMemo(ctx context.Context) bool {
	return ctx.Value(launcherInventoryMemoKey{}) != nil
}

func (h *launcherInventoryHost) Store() platform.Store                 { return nil }
func (h *launcherInventoryHost) DeviceLayer() DeviceLayer              { return nil }
func (h *launcherInventoryHost) Canonical(machine string) string       { return machine }
func (h *launcherInventoryHost) Lang(context.Context) i18n.Lang        { return i18n.En }
func (h *launcherInventoryHost) RequestLang(*http.Request) i18n.Lang   { return i18n.En }
func (h *launcherInventoryHost) Settings(context.Context) SettingsView { return SettingsView{} }
func (h *launcherInventoryHost) Hello(context.Context) assistantwire.Hello {
	return assistantwire.Hello{}
}

func (h *launcherInventoryHost) Handle(pattern string, fn http.HandlerFunc) {
	h.mux.HandleFunc(pattern, fn)
}

func (h *launcherInventoryHost) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	for _, d := range h.DeviceList(ctx) {
		if d.ID == id {
			return d, true
		}
	}
	return assistantwire.Device{}, false
}

func (h *launcherInventoryHost) DeviceList(ctx context.Context) []assistantwire.Device {
	fetch := func(ctx context.Context) (launcherInventoryReply, error) {
		var reply launcherInventoryReply
		err := h.Call(ctx, assistantwire.DeviceAll, assistantwire.DeviceDevicesList, nil, &reply)
		return reply, err
	}
	if memo, ok := ctx.Value(launcherInventoryMemoKey{}).(*devicelist.Memo[launcherInventoryReply]); ok {
		reply, _ := memo.Read(ctx, h.cache, fetch)
		return reply.Devices
	}
	reply, _ := h.cache.Read(ctx, fetch)
	return reply.Devices
}

func (h *launcherInventoryHost) Call(_ context.Context, device string, method string, params, out any) error {
	if device == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
		h.reads++
		out.(*launcherInventoryReply).Devices = []assistantwire.Device{h.device}
		return nil
	}
	p, ok := params.(map[string]any)
	if !ok || device != h.device.ID || method != assistantwire.DeviceLaunchersList {
		return errors.New("expected launchers.list for the test machine")
	}
	refresh := p["refresh"] == true
	if !h.device.ExternalInventory && p["source"] == nil {
		h.calls = append(h.calls, refresh)
		*out.(*json.RawMessage) = json.RawMessage(`{"launchers":[]}`)
		return nil
	}
	if p["source"] != proto.ExternalLauncherSource {
		return errors.New("expected external launchers.list")
	}
	h.calls = append(h.calls, refresh)
	list := out.(*LauncherListing)
	list.Source = proto.ExternalLauncherSource
	if refresh {
		e := &proto.ExternalLauncher{AdapterID: "adapter", ExternalTarget: proto.ExternalTarget{
			ID: "target", Revision: "r1", CredentialState: "configured", Engine: "claude-code",
			Capabilities: proto.ExternalCapabilities{Contexts: []string{"main-chat"}, Platforms: []string{"posix"}, Runtimes: []string{"cli"}},
		}}
		list.Launchers = []proto.Launcher{{Name: proto.ExternalLauncherName(e.AdapterID, e.ID), Source: proto.ExternalLauncherSource, External: e}}
	}
	return nil
}

func TestMachineLaunchersRefreshReadsLiveInventory(t *testing.T) {
	h := newLauncherInventoryHost()
	h.device.Online, h.device.ExternalInventory = false, false
	New(h).MachineLauncherRoutes()

	const path = "/api/v1/machines/server/launchers?purpose=assistant"
	check := func(path string, wantStatus, wantReads int) {
		t.Helper()
		before := h.reads
		w := httptest.NewRecorder()
		h.mux.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		if reads := h.reads - before; w.Code != wantStatus || reads != wantReads {
			t.Fatalf("GET %s = %d %s after %d devices.list calls; want status %d and %d calls",
				path, w.Code, w.Body, reads, wantStatus, wantReads)
		}
	}
	check(path, http.StatusServiceUnavailable, 1)
	h.device.Online = true
	check(path, http.StatusServiceUnavailable, 0)
	check(path+"&refresh=1", http.StatusOK, 1)
	if !slices.Equal(h.calls, []bool{true}) {
		t.Fatalf("launchers.list refresh flags = %v; want one refresh scan", h.calls)
	}
}

func TestExternalDirectorySyncReadsInventoryOnce(t *testing.T) {
	h := newLauncherInventoryHost()
	c := New(h)
	ctx := devicelist.WithCachedDevices(t.Context())
	first := h.WithRequestDeviceMemo(ctx)
	d, _ := h.Device(first, "server")
	if err := c.SyncExternalDirectory(first, d, true); err != nil || h.reads != 1 || !slices.Equal(h.calls, []bool{true}) {
		t.Fatalf("cold directory sync: %v after %d inventory reads, external calls %v", err, h.reads, h.calls)
	}

	warm := h.WithRequestDeviceMemo(ctx)
	d, _ = h.Device(warm, "server")
	h.device.ExternalInventory = false
	var failure *rpc.Error
	if err := c.SyncExternalDirectory(warm, d, false); !errors.As(err, &failure) || failure.Code != "adapter_disabled" ||
		h.reads != 2 || len(h.calls) != 1 {
		t.Fatalf("disabled adapter sync: %v after %d inventory reads, external calls %v", err, h.reads, h.calls)
	}
	saved := c.models.Zshrc["server"]
	if len(saved) != 1 || saved[0].External == nil || !saved[0].External.Stale || saved[0].External.UnavailableCode != "adapter_disabled" {
		t.Fatalf("saved directory = %+v; want the last known target marked adapter_disabled", saved)
	}
}

func TestExternalTargetColdRetryReusesLiveInventory(t *testing.T) {
	h := newLauncherInventoryHost()
	c := New(h)
	ctx := devicelist.WithCachedDevices(t.Context())
	// Simulate an enabled adapter that has become reachable since the display cache was filled.
	h.device.Online = false
	_, _ = h.Device(ctx, "server")
	h.device.Online = true
	ctx = h.WithRequestDeviceMemo(ctx)
	_, _ = h.Device(ctx, "server")
	name := proto.ExternalLauncherName("adapter", "target")
	if agent, err := c.externalLauncherAgent(ctx, "server", name); err != nil || agent != "claude" {
		t.Fatalf("external launcher agent = %q, %v", agent, err)
	}
	if h.reads != 2 || !slices.Equal(h.calls, []bool{false, true}) {
		t.Fatalf("target lookup made %d inventory reads and external calls %v; want one recheck and one retry", h.reads, h.calls)
	}
	if _, err := c.ExternalTarget(ctx, "server", name); err != nil || h.reads != 2 {
		t.Fatalf("second target lookup: %v after %d inventory reads; want the same live inventory", err, h.reads)
	}
}
