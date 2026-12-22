package doctor_test

// Socket reachability and self-heal hints are diagnostic rules owned by
// machineops/doctor. These tests use only temporary Unix sockets and the
// package's exported check entry points; no node ports or Node state.

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/machineops/doctor"
)

// newShortSocketDir creates a temp root with short paths: Unix socket paths are
// limited to roughly 100 bytes.
func newShortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "doc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// listenAndDropConnections accepts connections and closes them: runtime.sock
// only needs to be reachable, and this test does not speak its protocol.
func listenAndDropConnections(t *testing.T, path string) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
}

func TestDoctorRuntimeSocketReportsReachabilityWithoutRegistration(t *testing.T) {
	t.Parallel()
	path := filepath.Join(newShortSocketDir(t), "r.sock")
	listenAndDropConnections(t, path)
	check := doctor.CheckRuntimeSocketIn(t.Context(), path, "en")
	if check.Status != doctor.DoctorOK || check.Detail != "Endpoint reachable. Runtime instance registration is unverified." {
		t.Fatalf("a socket with no runtime protocol returned %+v", check)
	}
}

func TestDoctorStaleSocketHintMentionsSelfHeal(t *testing.T) {
	t.Parallel()
	dir := newShortSocketDir(t)
	nodeSock := filepath.Join(dir, "n.sock")
	runtimeSock := filepath.Join(dir, "r.sock")
	for _, path := range []string{nodeSock, runtimeSock} {
		ln, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		ln.(*net.UnixListener).SetUnlinkOnClose(false)
		_ = ln.Close()
	}
	for _, tc := range []struct {
		lang string
		want string
	}{
		{"en", "15 seconds"},
		{"zh-Hans", "15 秒"},
		{"ja", "15 秒"},
	} {
		nodeCheck := doctor.CheckNodeSocketIn(context.Background(), nodeSock, i18n.Lang(tc.lang))
		rtCheck := doctor.CheckRuntimeSocketIn(context.Background(), runtimeSock, i18n.Lang(tc.lang))
		if nodeCheck.Status != doctor.DoctorFail || !strings.Contains(nodeCheck.Hint, tc.want) {
			t.Errorf("lang=%s node.sock = %+v, want hint containing %q", tc.lang, nodeCheck, tc.want)
		}
		if rtCheck.Status != doctor.DoctorFail || !strings.Contains(rtCheck.Hint, tc.want) {
			t.Errorf("lang=%s runtime.sock = %+v, want hint containing %q", tc.lang, rtCheck, tc.want)
		}
	}
}
