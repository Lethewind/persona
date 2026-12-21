//go:build !node_shard || node_extgate

package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func externalAdapterTestInventory() proto.ExternalInventory {
	return proto.ExternalInventory{Protocol: proto.ExternalAdapterProtocol, Targets: []proto.ExternalTarget{{
		ID: "claude-code_0123456789abcdef0123456789abcdef", Name: "Local model service", Engine: "claude-code",
		Revision: "sha256:" + strings.Repeat("a", 64), CredentialState: "configured",
		Capabilities: proto.ExternalCapabilities{Contexts: []string{"main-chat"}, Runtimes: []string{"cli"}, Platforms: []string{"posix"}},
		Models: []proto.AgentModel{{ID: "provider/model.v2@preview[1m]", Name: "Local model", Default: true,
			Efforts: []string{"low", "high"}, DefaultEffort: "high"}},
	}}}
}

func externalAdapterTestJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func externalAdapterTestCode(t *testing.T, err error, want string) {
	t.Helper()
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != want || coded.Message != want || len(coded.Data) != 0 {
		t.Fatalf("error = %#v; want only static code %q", err, want)
	}
}

func TestExternalAdapterDisabled(t *testing.T) {
	t.Setenv(externalAdapterConfigEnv, "")
	t.Setenv("PATH", "")
	r, err := loadExternalAdapterRegistry()
	if err != nil || r != nil {
		t.Fatalf("disabled registration = %v, %v", r, err)
	}
	r.SetOnChange(func() { t.Error("disabled adapter notified") })
	r.Close()
	if got := r.launchers(context.Background(), true); got != nil {
		t.Fatalf("disabled launchers = %#v", got)
	}
	if _, ok := r.lookup(proto.ExternalLauncherName("local", "target")); ok {
		t.Fatal("disabled adapter resolved a target")
	}
	_, err = r.models(context.Background(), "missing", true)
	externalAdapterTestCode(t, err, "adapter_target_not_found")
	if _, err := r.command("missing", nil, "", "", nil, nil); err == nil {
		t.Fatal("disabled adapter prepared a process")
	}
}

func TestExternalAdapterOutputBufferIsBounded(t *testing.T) {
	canceled := 0
	b := &externalAdapterBuffer{limit: 4, cancel: func() { canceled++ }}
	for _, value := range []string{"abc", "def", strings.Repeat("secret-stderr", 1<<10)} {
		if n, err := b.Write([]byte(value)); err != nil || n != len(value) {
			t.Fatalf("write = %d, %v", n, err)
		}
	}
	if string(b.data) != "abcd" || !b.overflow || canceled != 1 {
		t.Fatalf("bounded output = %q, overflow %v, canceled %d", b.data, b.overflow, canceled)
	}
	stderr := &externalAdapterBuffer{limit: externalAdapterStderrLimit}
	_, _ = stderr.Write([]byte(strings.Repeat("secret-stderr", externalAdapterStderrLimit)))
	if len(stderr.data) != externalAdapterStderrLimit || !stderr.overflow {
		t.Fatal("stderr grew beyond its bound")
	}
	if !slices.Equal(stderr.data[:6], []byte("secret")) {
		t.Fatal("fixture did not exercise stderr contents")
	}
}
