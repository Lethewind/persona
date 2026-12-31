package extmgr

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension/host"
)

// An extension that says it serves sessions (host.busy) is not upgraded automatically: the upgrade waits, as for a
// call in flight, until it reports none, its report expires, or its process ends. The owner's own upgrade and restart
// do not wait.
func TestExtensionAutoUpgradeWaitsWhileBusy(t *testing.T) {
	restart, expiry := host.RestartFirst, host.BusyExpiry
	host.RestartFirst = 50 * time.Millisecond // the program that exits below starts again soon
	t.Cleanup(func() { host.RestartFirst, host.BusyExpiry = restart, expiry })
	h, mux, phone, mk, dir, mid := upgradeHub(t)
	ctx := context.Background()
	u := h.extensionUpgrades()
	release := func(v string) {
		t.Helper()
		setUIVersion(t, dir, v)
		mk.publish(dir)
		if _, err := h.marketRead(ctx, mid); err != nil {
			t.Fatal(err)
		}
	}
	proc := func() *host.Proc { return h.extensions.get("example-ui").proc }
	report := func(sessions int) {
		t.Helper()
		// The program sends the event before it answers, and the host takes events in order: it is in on return.
		if err := proc().Call(ctx, "test.busy", map[string]any{"sessions": sessions}, nil); err != nil {
			t.Fatal(err)
		}
		if got := proc().Busy(); got != int64(sessions) {
			t.Fatalf("reported %d, host has %d", sessions, got)
		}
	}
	waits := func(installed string) {
		t.Helper()
		u.upgrade(ctx)
		if v := installedVersion(h); v != installed {
			t.Fatalf("upgraded to %s while busy", v)
		}
		if up := upgradeOf(t, mux, phone); up["state"] != upgradeWaitingIdle {
			t.Fatalf("not waiting: %v", up)
		}
	}
	upgrades := func(to string) {
		t.Helper()
		u.upgrade(ctx)
		if v := installedVersion(h); v != to {
			t.Fatalf("not upgraded once free: %s, want %s", v, to)
		}
		waitLong(t, "example-ui "+to+" running", func() bool {
			hp := h.extensions.get("example-ui")
			return hp != nil && hp.proc != nil && hp.proc.Ready()
		})
	}

	// Sessions defer it; zero sessions let it go.
	release("1.1.0")
	report(2)
	waits("1.0.0")
	report(1)
	waits("1.0.0")
	report(0)
	upgrades("1.1.0")

	// A report that is not renewed expires; check the wait before shortening expiry for the final report.
	release("1.2.0")
	report(1)
	waits("1.1.0")
	if proc().Busy() == 0 {
		t.Fatal("expired before the check: the check ran too late to show the wait")
	}
	host.BusyExpiry = 50 * time.Millisecond // read when a report comes in
	if err := proc().Call(ctx, "test.busy", map[string]any{"sessions": 1}, nil); err != nil {
		t.Fatal(err)
	}
	waitLong(t, "the report to expire", func() bool { return proc().Idle() })
	upgrades("1.2.0")
	host.BusyExpiry = expiry

	// The program's exit ends what its run served.
	release("1.3.0")
	report(1)
	waits("1.2.0")
	before := proc()
	_ = before.Call(ctx, "test.exit", struct{}{}, nil)
	waitLong(t, "the program to start again", func() bool { return proc() == before && before.Ready() && before.Idle() })
	upgrades("1.3.0")

	// The owner's restart is not held back, and ends the sessions too.
	release("1.4.0")
	report(3)
	waits("1.3.0")
	before = proc()
	if code, out := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/restart", phone, `{}`); code != 200 {
		t.Fatalf("restart: %d %v", code, out)
	}
	waitLong(t, "the restarted extension", func() bool {
		hp := h.extensions.get("example-ui")
		return hp != nil && hp.proc != nil && hp.proc != before && hp.proc.Ready()
	})
	if proc().Busy() != 0 {
		t.Fatal("busy after a restart")
	}
	upgrades("1.4.0")

	// The owner's upgrade is not held back either.
	release("1.5.0")
	report(1)
	waits("1.4.0")
	_, pv := call(t, mux, "POST", "/api/v1/plugins/-/catalog/preview", phone, fmt.Sprintf(`{"market": %q, "plugin": "example-ui"}`, mid))
	if code, out := call(t, mux, "POST", "/api/v1/plugins/example-ui/-/upgrade", phone, fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"])); code != 200 {
		t.Fatalf("the owner's upgrade: %d %v", code, out)
	}
	if v := installedVersion(h); v != "1.5.0" {
		t.Fatalf("the owner's upgrade waited: %s", v)
	}
}
