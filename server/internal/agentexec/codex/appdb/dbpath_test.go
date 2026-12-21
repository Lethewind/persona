package appdb_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
)

func TestCodexAppDBPathTakesTheNewestSchema(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"state_5.sqlite", "state_12.sqlite", "state_x.sqlite", "logs_2.sqlite"} {
		if err := os.WriteFile(filepath.Join(home, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := appdb.StateDBPath(home, filepath.Glob); !strings.HasSuffix(got, "state_12.sqlite") {
		t.Fatalf("db = %s", got)
	}
	if got := appdb.StateDBPath(t.TempDir(), filepath.Glob); got != "" {
		t.Fatalf("db without one = %q", got)
	}
}
