package appdb_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/localpath"
)

// The Windows extended-length path table moved verbatim from the node root
// codex_win_extended_path_test.go (#33387, W10-1a2). StripWinExtendedPath is
// the shared normalization appdb applies before every rollout/thread path
// comparison; the table keeps the fail-closed cases for verbatim device paths.
func TestStripWinExtendedPath(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{`\\?\C:\Users\dev\.codex\sessions\rollout.jsonl`, `C:\Users\dev\.codex\sessions\rollout.jsonl`},
		{`\\?\c:\Users\dev\.persona\assistant`, `c:\Users\dev\.persona\assistant`},
		{`\\?\C:\`, `C:\`},
		{`\\?\UNC\files\share\.codex\sessions\rollout.jsonl`, `\\files\share\.codex\sessions\rollout.jsonl`},
		{`\\?\unc\files\share`, `\\files\share`},
		{`\\?\UNC/files/share/dir/rollout.jsonl`, `\\files\share\dir\rollout.jsonl`},
		{`//?/C:/Users/dev/.codex/sessions/rollout.jsonl`, `C:/Users/dev/.codex/sessions/rollout.jsonl`},
		{`//?/UNC/files/share/.codex/sessions/rollout.jsonl`, `//files/share/.codex/sessions/rollout.jsonl`},
		// Non-DOS verbatim / device / malformed / Unix paths must stay untouched so callers fail closed.
		{`\\?\Volume{01234567-89ab-cdef-0123-456789abcdef}\Users\dev`, `\\?\Volume{01234567-89ab-cdef-0123-456789abcdef}\Users\dev`},
		{`\\?\GLOBALROOT\Device\HarddiskVolume1\Users\dev`, `\\?\GLOBALROOT\Device\HarddiskVolume1\Users\dev`},
		{`\\?\C:`, `\\?\C:`},
		{`\\?\C:relative\foo`, `\\?\C:relative\foo`},
		{`\\?\UNC\?\C:\Users\dev`, `\\?\UNC\?\C:\Users\dev`},
		{`\\?\UNC\.\Volume{1234}\foo`, `\\?\UNC\.\Volume{1234}\foo`},
		{`\\?\UNC\files`, `\\?\UNC\files`},
		{`\\?\UNC\files\`, `\\?\UNC\files\`},
		{`\\?\UNC\files\..\other`, `\\?\UNC\files\..\other`},
		{`\\.\pipe\codex`, `\\.\pipe\codex`},
		{`/Users/dev/.codex/sessions/rollout.jsonl`, `/Users/dev/.codex/sessions/rollout.jsonl`},
		{`C:\Users\dev\.codex\sessions\rollout.jsonl`, `C:\Users\dev\.codex\sessions\rollout.jsonl`},
		{"", ""},
	} {
		if got := localpath.StripWinExtendedPath(tc.in); got != tc.want {
			t.Errorf("stripWinExtendedPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestCodexSameOrCompressedRolloutPathWinExtended moved from the node root
// codex_win_extended_path_test.go: the core comparison already normalizes
// verbatim prefixes and .zst counterparts.
func TestCodexSameOrCompressedRolloutPathWinExtended(t *testing.T) {
	const (
		home      = `C:\Users\dev\.codex`
		plain     = `C:\Users\dev\.codex\sessions\2026\12\14\rollout-2026-12-14T10-00-00-01961234-5678-7000-8000-000000000001.jsonl`
		verbatim  = `\\?\` + plain
		zst       = plain + ".zst"
		uncHome   = `\\files\share\.codex`
		uncPlain  = `\\files\share\.codex\sessions\2026\12\14\rollout-2026-12-14T10-00-00-01961234-5678-7000-8000-000000000001.jsonl`
		uncVerb   = `\\?\UNC\files\share\.codex\sessions\2026\12\14\rollout-2026-12-14T10-00-00-01961234-5678-7000-8000-000000000001.jsonl`
		guidPath  = `\\?\Volume{01234567-89ab-cdef-0123-456789abcdef}\Users\dev\.codex\sessions\rollout.jsonl`
		plainPath = `Volume{01234567-89ab-cdef-0123-456789abcdef}\Users\dev\.codex\sessions\rollout.jsonl`
	)

	if !appdb.SameOrCompressedRolloutPath(plain, verbatim, home, home) {
		t.Fatalf("expected verbatim rollout path %q to match registered %q", verbatim, plain)
	}
	if !appdb.SameOrCompressedRolloutPath(zst, verbatim, home, home) {
		t.Fatalf("expected verbatim .jsonl %q to match compressed %q", verbatim, zst)
	}
	if !appdb.SameOrCompressedRolloutPath(verbatim, plain, home, home) {
		t.Fatalf("expected registered verbatim %q to match plain %q", verbatim, plain)
	}
	if !appdb.SameOrCompressedRolloutPath(uncPlain, uncVerb, uncHome, uncHome) {
		t.Fatalf("expected verbatim UNC %q to match %q", uncVerb, uncPlain)
	}
	if appdb.SameOrCompressedRolloutPath(plainPath, guidPath, home, home) {
		t.Fatalf("volume GUID verbatim path %q must not be stripped into %q", guidPath, plainPath)
	}
}
