//go:build unix

package hubedge

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

func TestRefreshEdgeFailedExecReopensRouteAndControl(t *testing.T) {
	var attempts atomic.Int32
	var path, control string
	te := startEdge(t, "v2", func(options *Options) {
		path, control = options.Binary, options.Control
		firstCheck := true
		options.AdmitSwitch = func(request Msg) error {
			if request.Kind != KindDeploy || !firstCheck {
				return nil
			}
			firstCheck = false
			response, err := client.Get("http://" + options.Listeners[0].Addr().String() + "/busy?on=1")
			if err != nil {
				return err
			}
			return response.Body.Close()
		}
		options.ExecEdge = func(binary string, sockets []*os.File) error {
			attempts.Add(1)
			if _, err := os.Stat(control); !errors.Is(err, os.ErrNotExist) || binary != path || len(sockets) != 1 {
				t.Errorf("control: %v, binary: %s, sockets: %d", err, binary, len(sockets))
			}
			return osproc.ExecKeepingListeners(path+".missing", os.Args, os.Environ(), sockets, "")
		}
	})
	image, err := os.ReadFile(path)
	requireNoError(t, err)
	requireNoError(t, os.WriteFile(path+".new", image, 0755))
	requireNoError(t, os.Rename(path+".new", path))
	_, err = command(control, Msg{T: MsgSwitch, Kind: KindUpdate, Binary: path, Expect: 2}, 15*time.Second, nil)
	requireNoError(t, err)
	before, err := Status(control)
	requireNoError(t, err)
	if got := getBody(t, te.url+"/refresh?hold=1"); got != ErrBusy.Error() {
		t.Fatalf("preflight veto reached the unconfirmed Edge: %q", got)
	}
	if !before.EdgeReplaced || !before.EdgeRefresh || !strings.Contains(getBody(t, te.url+"/refresh"), "confirmed local slot") {
		t.Fatalf("unconfirmed refresh was not refused: %+v", before)
	}
	requireNoError(t, os.Rename(path, path+".good"))
	requireNoError(t, os.WriteFile(path, []byte("corrupt"), 0755))
	if got := getBody(t, te.url+"/refresh?confirm=1"); !strings.Contains(got, "no new confirmed executable") {
		t.Fatalf("corrupt replacement: %q", got)
	}
	status, err := Status(control)
	requireNoError(t, err)
	if status.PID != before.PID || status.Held || attempts.Load() != 0 {
		t.Fatalf("corrupt replacement interrupted the serving slot: %+v", status)
	}
	te.waitFor("v2")
	requireNoError(t, os.Rename(path+".good", path))
	for _, when := range []string{"during preflight", "before request"} {
		if got := getBody(t, te.url+"/refresh"); !strings.HasPrefix(got, ErrBusy.Error()) || !strings.Contains(got, "conversation_turn") || attempts.Load() != 0 {
			t.Fatalf("busy %s: %q, exec attempts = %d", when, got, attempts.Load())
		}
	}
	getBody(t, te.url+"/busy?on=0")
	_, _ = te.get("/refresh")
	after := waitStatus(t, control, func(status Msg) bool { return status.PID != before.PID && !status.Held }, "recovered slot")
	if !after.EdgeReplaced || after.Edge != before.Edge || after.Build != before.Build {
		t.Fatalf("lost resident or confirmed build: %+v", after)
	}
	if got := getBody(t, te.url+"/refresh?confirm=1"); !strings.Contains(got, "no new confirmed executable") || attempts.Load() != 1 {
		t.Fatalf("repeat refresh: %q, exec attempts = %d", got, attempts.Load())
	}
	te.waitFor("v2")
}

func TestRefreshEdgeAdmission(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "personad")
	requireNoError(t, os.WriteFile(path, []byte("old"), 0755))
	start, err := os.Stat(path)
	requireNoError(t, err)
	requireNoError(t, os.Rename(path, path+".prev"))
	requireNoError(t, os.WriteFile(path, []byte("not an executable image"), 0755))
	candidate, err := os.Stat(path)
	requireNoError(t, err)
	for _, scenario := range []string{"external", "unconfirmed", "pending", "rollback", "unchanged", "different slot", "missing", "broken"} {
		t.Run(scenario, func(t *testing.T) {
			attempts := 0
			invalid := errors.New("candidate did not run")
			active := &proc{binary: path, image: candidate, exited: make(chan struct{})}
			active.confirmed.Store(true)
			resident := &edge{ctx: t.Context(), startFile: start, active: active, o: Options{
				Binary:   path,
				ExecEdge: func(string, []*os.File) error { t.Fatal("unexpected exec"); return nil },
				AdmitSwitch: func(request Msg) error {
					attempts++
					if request.Kind != KindDeploy || request.Binary != path || request.AllowClientIncompat {
						t.Fatalf("wrong preflight: %+v", request)
					}
					return invalid
				},
			}}
			want := 0
			switch scenario {
			case "external":
				resident.o.ExternalSlots = true
			case "unconfirmed":
				active.confirmed.Store(false)
			case "pending":
				resident.confirmBy = time.NewTimer(time.Minute)
				defer resident.clearConfirm()
			case "rollback":
				resident.rollback = &Msg{Binary: path + ".prev"}
			case "unchanged":
				resident.startFile = candidate
			case "different slot":
				active.image = start
			case "missing":
				resident.o.Binary = path + ".missing"
			case "broken":
				want = 1
			}
			for range 2 {
				if err := resident.refreshEdge(active); err == nil {
					t.Fatal("unexpected handoff")
				}
			}
			if attempts != want || resident.held || active.released.Load() || resident.current() != active {
				t.Fatalf("preflights = %d, want %d; held = %v, released = %v", attempts, want, resident.held, active.released.Load())
			}
		})
	}
}
