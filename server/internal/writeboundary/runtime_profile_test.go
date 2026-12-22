package writeboundary

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"testing"
)

func TestRuntimeProfileApply(t *testing.T) {
	t.Run("verified off sends false and generation when supported", func(t *testing.T) {
		params := map[string]any{}
		ApplyRuntimeProfile(params, NewRuntimeProfile(false, true, 42, nil).WithConfinementKey("ignored"), true)
		if params["assistant_write_boundary"] != false {
			t.Fatalf("boundary = %v, want false", params["assistant_write_boundary"])
		}
		if params["assistant_write_generation"] != int64(42) {
			t.Fatalf("generation = %v, want 42", params["assistant_write_generation"])
		}
		if _, ok := params["assistant_write_profile"]; ok {
			t.Fatalf("inactive profile leaked confinement key: %v", params)
		}
	})

	t.Run("unverified policy drops generation", func(t *testing.T) {
		params := map[string]any{}
		ApplyRuntimeProfile(params, NewRuntimeProfile(false, false, 42, nil), true)
		if _, ok := params["assistant_write_generation"]; ok {
			t.Fatalf("seed/unverified profile leaked a generation: %v", params)
		}
	})

	t.Run("zero generation never sends authority", func(t *testing.T) {
		params := map[string]any{}
		ApplyRuntimeProfile(params, NewRuntimeProfile(true, true, 0, nil), true)
		if _, ok := params["assistant_write_generation"]; ok {
			t.Fatalf("zero generation sent: %v", params)
		}
	})

	t.Run("runtime without profiles cap omits generation but keeps sandbox and confinement key", func(t *testing.T) {
		roots := []string{"/tmp/root"}
		params := map[string]any{}
		ApplyRuntimeProfile(params, NewRuntimeProfile(true, true, 7, roots).WithConfinementKey("k1"), false)
		if params["assistant_write_boundary"] != true {
			t.Fatalf("boundary = %v, want true", params["assistant_write_boundary"])
		}
		if _, ok := params["assistant_write_generation"]; ok {
			t.Fatal("generation sent without the profiles capability")
		}
		if got := params["assistant_sandbox"]; !reflect.DeepEqual(got, roots) {
			t.Fatalf("sandbox = %#v, want %#v", got, roots)
		}
		if got := params["assistant_write_profile"]; got != "k1" {
			t.Fatalf("profile = %#v, want k1", got)
		}
	})

	t.Run("active profile carries sandbox", func(t *testing.T) {
		roots := []string{"/a", "/b"}
		params := map[string]any{}
		ApplyRuntimeProfile(params, NewRuntimeProfile(true, true, 9, roots).WithConfinementKey("k2"), true)
		if got := params["assistant_sandbox"]; !reflect.DeepEqual(got, roots) {
			t.Fatalf("sandbox = %#v, want %#v", got, roots)
		}
		if got := params["assistant_write_profile"]; got != "k2" {
			t.Fatalf("profile = %#v, want k2", got)
		}
	})
}

func TestConfinementKeyCanonicalAndSensitiveToTightening(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("canonical roots require Darwin or Linux")
	}
	home := t.TempDir()
	dirA := filepath.Join(home, "a")
	dirB := filepath.Join(home, "b")
	for _, d := range []string{dirA, dirB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	aliasA := filepath.Join(home, "alias-a")
	if err := os.Symlink(dirA, aliasA); err != nil {
		t.Fatal(err)
	}
	if got := ConfinementKey(home, false, true, []string{dirA}); got != "" {
		t.Fatalf("inactive key = %q, want empty", got)
	}
	if got := ConfinementKey(home, true, false, []string{dirA}); got != "" {
		t.Fatalf("unsandboxed key = %q, want empty", got)
	}
	if got := ConfinementKey(home, true, true, nil); got != "" {
		t.Fatalf("empty roots key = %q, want empty", got)
	}
	wide1 := ConfinementKey(home, true, true, []string{"~/a", dirB})
	wide2 := ConfinementKey(home, true, true, []string{dirB, aliasA, dirA})
	tight := ConfinementKey(home, true, true, []string{dirA})
	if wide1 == "" || wide1 != wide2 {
		t.Fatalf("equivalent roots produced mismatched keys: %q vs %q", wide1, wide2)
	}
	if tight == "" || tight == wide1 {
		t.Fatalf("tightened roots kept the same key: %q vs %q", tight, wide1)
	}
	var m sync.Map
	StoreConfinement(&m, "s1", wide1)
	if got := LoadConfinement(&m, "s1"); got != wide1 {
		t.Fatalf("LoadConfinement = %q, want %q", got, wide1)
	}
	SyncConfinementMap(&m, true, map[string]int{"s1": 100, "s2": 200}, map[string]bool{"s1": true, "s2": true}, map[string]string{"s1": tight}, func(id string) bool { return id != "bad" })
	if got := LoadConfinement(&m, "s1"); got != tight {
		t.Fatalf("SyncConfinementMap did not update s1: %q", got)
	}
	if got := LoadConfinement(&m, "s2"); got != "" {
		t.Fatalf("SyncConfinementMap kept empty profile s2: %q", got)
	}
	SyncConfinementMap(&m, false, map[string]int{"s1": 100}, map[string]bool{"s1": true}, map[string]string{"s1": tight}, func(string) bool { return true })
	if got := LoadConfinement(&m, "s1"); got != "" {
		t.Fatalf("SyncConfinementMap kept s1 when disallowed: %q", got)
	}
	StoreConfinement(&m, "s1", wide1)
	StoreConfinement(&m, "s1", "")
	if got := LoadConfinement(&m, "s1"); got != "" {
		t.Fatalf("StoreConfinement empty did not delete: %q", got)
	}
}
