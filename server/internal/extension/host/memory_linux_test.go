package host

import (
	"os"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extension"
)

func TestSandboxMemoryEnvironment(t *testing.T) {
	const container = "PERSONA_CONTAINER_MEMORY_LIMIT_BYTES"
	const quota = "PERSONA_EXTENSION_MEMORY_LIMIT_BYTES"
	_, containerAlias := compat.EnvNames(container)
	_, quotaAlias := compat.EnvNames(quota)
	for _, tc := range []struct {
		name      string
		limit     int64
		resources *extension.Resources
		want      []string
	}{
		{"both", 8589934592, &extension.Resources{MemoryMB: 8192}, []string{container + "=8589934592", quota + "=8589934592"}},
		{"undeclared", 123456789, nil, []string{container + "=123456789"}},
		{"no cgroup", 0, &extension.Resources{MemoryMB: 96}, []string{quota + "=100663296"}},
		{"zero", 0, &extension.Resources{}, nil},
		{"negative", -1, &extension.Resources{MemoryMB: -1}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Spec{
				CleanEnv: true, Resources: tc.resources,
				Env:      []string{"CUSTOM=ok", containerAlias + "=1", quotaAlias + "=2"},
				StartEnv: func() []string { return []string{container + "=3", quota + "=4"} },
				Wrap:     func(string, []string) (string, []string, []string, error) { return "", nil, nil, nil },
			}
			base := []string{"HOME=/tmp", "PRIVATE=hidden", container + "=5", quota + "=6"}
			wrap := []string{"PROXY=ok", quota + "=7"}
			want := append([]string{"HOME=/tmp", "CUSTOM=ok", "PROXY=ok"}, tc.want...)
			check := func() {
				t.Helper()
				got := s.launchEnv(base, wrap, func() int64 { return tc.limit })
				if !slices.Equal(got, want) {
					t.Fatalf("launch environment = %q, want %q", got, want)
				}
			}
			check()
			s.Wrap = nil
			s.Prepare = func(string, []string) (string, []string, []string, []*os.File, func(), error) {
				return "", nil, nil, nil, nil, nil
			}
			check()
		})
	}
}

func TestUnwrappedMemoryEnvironment(t *testing.T) {
	_, quotaAlias := compat.EnvNames(extensionMemoryEnv)
	s := Spec{Env: []string{quotaAlias + "=1"}}
	got := s.launchEnv([]string{containerMemoryEnv + "=2", "CUSTOM=ok"}, nil, func() int64 {
		t.Fatal("unexpected cgroup read")
		return 0
	})
	if !slices.Equal(got, []string{"CUSTOM=ok"}) {
		t.Fatalf("unexpected inherited limits in %q", got)
	}
}
