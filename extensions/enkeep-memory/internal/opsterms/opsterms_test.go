package opsterms

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	got := Parse("# comment\nhost-a, service-alpha # trailing\n\n , node-b\n")
	want := []string{"host-a", "service-alpha", "node-b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Parse = %q, want %q", got, want)
	}
}

func TestLoadMergesSourcesAndDedups(t *testing.T) {
	dataDir := t.TempDir()
	file := filepath.Join(t.TempDir(), "terms.txt")
	if err := os.WriteFile(file, []byte("node-b\nHOST-A\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, LocalFileName), []byte("service-alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvTerms, "host-a")
	t.Setenv(EnvTermsFile, file)
	got, err := Load(dataDir, "node-b, cache.v2")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"host-a", "node-b", "service-alpha", "cache.v2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Load = %q, want %q", got, want)
	}
}

func TestLoadDefaultsEmpty(t *testing.T) {
	t.Setenv(EnvTerms, "")
	t.Setenv(EnvTermsFile, filepath.Join(t.TempDir(), "absent.txt"))
	got, err := Load(t.TempDir())
	if err != nil || len(got) != 0 {
		t.Fatalf("Load with nothing configured = %q, %v", got, err)
	}
	if Compile(got) != nil {
		t.Fatal("Compile of no terms must be nil")
	}
}

func TestCompileEscapesAndBounds(t *testing.T) {
	re := Compile([]string{"host-a", "box+1[0]", "cache.v2", "构建机"})
	for _, s := range []string{"deploy to HOST-A", "restart box+1[0]", "bump cache.v2", "在构建机上跑"} {
		if !re.MatchString(s) {
			t.Errorf("should match %q", s)
		}
	}
	for _, s := range []string{"deploy to host-ab", "rehost-a", "restart boxx1[0]", "bump cacheXv2"} {
		if re.MatchString(s) {
			t.Errorf("must not match %q", s)
		}
	}
}

func TestInstallAndMatch(t *testing.T) {
	t.Cleanup(func() { Install(nil) })
	if Match("deploy to host-a") {
		t.Fatal("nothing installed must match nothing")
	}
	Install([]string{"host-a"})
	if !Match("deploy to host-a") || Match("deploy to host-b") {
		t.Fatal("installed term must match exactly")
	}
	Install(nil)
	if Active() != nil || Match("deploy to host-a") {
		t.Fatal("Install(nil) must clear")
	}
}
