//go:build linux || darwin

package agyprofiletest_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

func TestAgyEnforcedReadonlyFollowsOSSandboxSupport(t *testing.T) {
	t.Run("unsupported OS sandbox omits hello enforce_readonly, launcher flag, and refuses start", func(t *testing.T) {
		restore := ossandbox.SetSupportedForTest(func() bool { return false })
		defer restore()

		hub, sock, cleanup := startResidentAgyPeer(t, nil)
		defer cleanup()

		fr := dialFakeAgy(t, sock, map[string]any{"enforce_readonly": true})
		feats, _ := fr.helloR["features"].([]any)
		if slices.Contains(feats, any("enforce_readonly")) {
			t.Fatalf("runtime.hello advertised enforce_readonly without OS sandbox support: %v", feats)
		}
		if fr.helloR["readonly_sandbox"] != nil {
			t.Fatalf("runtime.hello returned readonly_sandbox without OS sandbox support: %#v", fr.helloR["readonly_sandbox"])
		}

		rawLaunchers, err := hubCallRaw(t, hub, "launchers.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		var listed struct{ Launchers []proto.Launcher }
		if err := json.Unmarshal(rawLaunchers, &listed); err != nil {
			t.Fatal(err)
		}
		foundAgy := false
		for _, l := range listed.Launchers {
			if l.Agent == "agy" {
				foundAgy = true
			}
			if l.EnforceReadonly {
				t.Fatalf("launcher advertised EnforceReadonly without OS sandbox support: %+v", l)
			}
		}
		if !foundAgy {
			t.Fatalf("expected agy launcher in launchers.list, got %+v", listed.Launchers)
		}

		_, err = hubCallRaw(t, hub, "session.start", map[string]any{
			"cwd": t.TempDir(), "launcher": "agy", "prompt": "inspect",
			"enforce_readonly": true, "host": proto.HostAgy,
		})
		var ref *rpc.Error
		if !errors.As(err, &ref) || ref.Code != "readonly_unsupported" {
			t.Fatalf("session.start enforce_readonly without OS sandbox support = %v, want readonly_unsupported", err)
		}
	})

	t.Run("supported OS sandbox advertises hello enforce_readonly and launcher flag", func(t *testing.T) {
		restore := ossandbox.SetSupportedForTest(func() bool { return true })
		defer restore()

		hub, sock, cleanup := startResidentAgyPeer(t, nil)
		defer cleanup()

		fr := dialFakeAgy(t, sock, map[string]any{"enforce_readonly": true})
		feats, _ := fr.helloR["features"].([]any)
		if !slices.Contains(feats, any("enforce_readonly")) {
			t.Fatalf("runtime.hello omitted enforce_readonly with OS sandbox support: %v", feats)
		}
		rawSB, _ := fr.helloR["readonly_sandbox"].([]any)
		if len(rawSB) < 3 {
			t.Fatalf("runtime.hello readonly_sandbox = %#v, want env + sandbox prefix", fr.helloR["readonly_sandbox"])
		}

		rawLaunchers, err := hubCallRaw(t, hub, "launchers.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		var listed struct{ Launchers []proto.Launcher }
		if err := json.Unmarshal(rawLaunchers, &listed); err != nil {
			t.Fatal(err)
		}
		enforced := false
		for _, l := range listed.Launchers {
			if l.Name == "agy" && l.EnforceReadonly {
				enforced = true
			}
		}
		if !enforced {
			t.Fatalf("expected agy launcher with EnforceReadonly=true, got %+v", listed.Launchers)
		}
	})
}
