//go:build windows && (!node_shard || node_extgate)

package node

import "testing"

func TestExternalAdapterWindowsRefusesConfiguration(t *testing.T) {
	t.Setenv(externalAdapterConfigEnv, `C:\example\registry.json`)
	t.Setenv("PATH", "")
	r, err := loadExternalAdapterRegistry()
	if r != nil {
		r.Close()
		t.Fatal("Windows enabled a local adapter")
	}
	externalAdapterTestCode(t, err, "adapter_platform_unsupported")
}

func TestRepoAdapterWindowsRefusesConfiguration(t *testing.T) {
	home := t.TempDir()
	t.Setenv(repoAdapterConfigEnv, "")
	if reg, err := loadRepoAdapterRegistry(home); reg != nil || err != nil {
		t.Fatalf("unconfigured registry = %v, %v", reg, err)
	}
	t.Setenv(repoAdapterConfigEnv, `C:\example\repo-adapters.json`)
	if reg, err := loadRepoAdapterRegistry(home); reg != nil || err == nil {
		t.Fatalf("configured registry = %v, %v, want a platform refusal", reg, err)
	}
}
