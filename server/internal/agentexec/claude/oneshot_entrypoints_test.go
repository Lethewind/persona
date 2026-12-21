package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadEntrypointsAcrossChunks(t *testing.T) {
	dir := t.TempDir()
	for pad := OneShotTail - 64; pad <= OneShotTail+64; pad++ {
		p := filepath.Join(dir, fmt.Sprint(pad)+".jsonl")
		line := `{"type":"assistant","entrypoint":"sdk-cli"}` + "\n" + `{"type":"api-request-blob","blob":"` + strings.Repeat("b", pad) + `"}` + "\n"
		if err := os.WriteFile(p, []byte(`{"type":"user","entrypoint":"sdk-cli"}`+"\n"+line), 0o600); err != nil {
			t.Fatal(err)
		}
		st, _ := os.Stat(p)
		if first, last := ReadEntrypoints(p, st.Size()); first != "sdk-cli" || last != "sdk-cli" {
			t.Fatalf("pad %d: first %q last %q", pad, first, last)
		}
	}
}

func TestReadFirstEntrypointReach(t *testing.T) {
	text := strings.Repeat("x", 120<<10) + `"entrypoint":"sdk-cli"` + "\n"
	if got := ReadFirstEntrypoint(strings.NewReader(text), 64<<10); got != "" {
		t.Fatalf("within 64 KiB: got %q, want none", got)
	}
	if got := ReadFirstEntrypoint(strings.NewReader(text), 128<<10); got != "sdk-cli" {
		t.Fatalf("within 128 KiB: got %q, want sdk-cli", got)
	}
	if got := ReadFirstEntrypoint(strings.NewReader(text), 96<<10); got != "" {
		t.Fatalf("past a bounded reach: got %q, want none", got)
	}
}

func TestReadFirstEntrypointAcrossChunks(t *testing.T) {
	for at := OneShotTail - len(`"entrypoint":"`) - 2; at <= OneShotTail+len(`"entrypoint":"`)+2; at++ {
		text := strings.Repeat("x", at) + `"entrypoint":"sdk-cli"` + "\n"
		if got := ReadFirstEntrypoint(strings.NewReader(text), FirstEntrypointReach); got != "sdk-cli" {
			t.Fatalf("key at %d: got %q, want sdk-cli", at, got)
		}
	}
}
