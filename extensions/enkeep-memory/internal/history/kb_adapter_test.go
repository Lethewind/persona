package history

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
)

// TestKBSourceAdapterWithFixture drives the adapter through the real kbsrc.Fixture layout
// (synthetic English data only), proving the DTO mapping, meta message count, source and
// the prev-chain wiring the discovery layer relies on.
func TestKBSourceAdapterWithFixture(t *testing.T) {
	root := t.TempDir()
	chatDir := filepath.Join(root, "chats", "eng-dm-1")
	if err := os.MkdirAll(filepath.Join(chatDir, "messages"), 0o700); err != nil {
		t.Fatal(err)
	}
	meta := `{
  "source": "openwechat",
  "kind": "dm",
  "name": "Synthetic English DM",
  "messages": 3,
  "last_at": "2025-06-15T10:00:00Z"
}
`
	if err := os.WriteFile(filepath.Join(chatDir, "meta.json"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	day14 := "- 09:00 SynthPol: Hello from the older day\n"
	day15 := "- 09:00 SynthPol: Good morning\n- 09:01 Rho: Hello back\n"
	if err := os.WriteFile(filepath.Join(chatDir, "messages", "2025-06-14.md"), []byte(day14), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chatDir, "messages", "2025-06-15.md"), []byte(day15), 0o600); err != nil {
		t.Fatal(err)
	}

	fx, err := kbsrc.LoadFixture(root)
	if err != nil {
		t.Fatal(err)
	}
	adapter := NewKBSourceAdapter(fx)
	ctx := context.Background()

	chats, err := adapter.ListChats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The kbsrc.Fixture list projection does not copy meta.source onto KBEntry (the real Hub
	// does); the authoritative source is read via GetChatMeta below, which is exactly where
	// RunDiscover applies the source allow-list.
	if len(chats) != 1 || chats[0].ID != "eng-dm-1" {
		t.Fatalf("ListChats = %+v", chats)
	}
	if chats[0].Updated.IsZero() {
		t.Fatal("fixture list entry should carry an updated time")
	}

	metaOut, err := adapter.GetChatMeta(ctx, "eng-dm-1")
	if err != nil {
		t.Fatal(err)
	}
	if metaOut.Source != "openwechat" || metaOut.Messages != 3 {
		t.Fatalf("GetChatMeta = %+v", metaOut)
	}
	if got := metaOut.LastAt.Format("2006-01-02T15:04:05Z07:00"); got != "2025-06-15T10:00:00Z" {
		t.Fatalf("LastAt = %q", got)
	}

	day, err := adapter.ReadDay(ctx, "eng-dm-1", "2025-06-15")
	if err != nil {
		t.Fatal(err)
	}
	if len(day.Messages) != 2 || day.Prev != "2025-06-14" {
		t.Fatalf("day 06-15 = %+v", day)
	}
	if day.Messages[0].Text != "09:00 SynthPol: Good morning" {
		t.Fatalf("first message text = %q", day.Messages[0].Text)
	}
	older, err := adapter.ReadDay(ctx, "eng-dm-1", "2025-06-14")
	if err != nil {
		t.Fatal(err)
	}
	if len(older.Messages) != 1 || older.Prev != "" {
		t.Fatalf("day 06-14 = %+v", older)
	}

	if _, err := adapter.ReadDay(ctx, "eng-dm-1", "2025-06-13"); err != ErrDayNotFound {
		t.Fatalf("missing day should map to ErrDayNotFound, got %v", err)
	}
	if _, err := adapter.GetChatMeta(ctx, "missing-chat"); err != ErrKBChatNotFound {
		t.Fatalf("missing chat should map to ErrKBChatNotFound, got %v", err)
	}
}
