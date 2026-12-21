package desktop

import (
	"context"
	"errors"
	"testing"
)

func TestOpenClaudeDesktopLinkWindows(t *testing.T) {
	const link = "claude://claude.ai/epitaxy/local_eeeeeeee-0000-4000-8000-000000000001"
	var opened []string
	available := true
	registered := func() bool { return available }
	opener := func(link string) error { opened = append(opened, link); return nil }
	if err := OpenSessionLink(context.Background(), link, registered, opener); err != nil || len(opened) != 1 || opened[0] != link {
		t.Fatalf("open = %v, links = %v", err, opened)
	}
	resume := "claude://resume?session=eeeeeeee-0000-4000-8000-000000000001"
	if err := OpenSessionLink(context.Background(), resume, registered, opener); err != nil || len(opened) != 2 || opened[1] != resume {
		t.Fatalf("resume = %v, links = %v", err, opened)
	}
	available = false
	if err := OpenSessionLink(context.Background(), link, registered, opener); err == nil || len(opened) != 2 {
		t.Fatalf("unregistered handler = %v, links = %v", err, opened)
	}
	available = true
	for _, bad := range []string{"https://claude.ai", "claude://claude.ai/epitaxy/local_../bad", link + "?prompt=x", resume + "&prompt=x", "claude-3p://claude.ai/epitaxy/local_eeeeeeee-0000-4000-8000-000000000001"} {
		if err := OpenSessionLink(context.Background(), bad, registered, opener); err == nil || len(opened) != 2 {
			t.Errorf("invalid link %q = %v", bad, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := OpenSessionLink(ctx, link, registered, opener); !errors.Is(err, context.Canceled) || len(opened) != 2 {
		t.Fatalf("cancelled open = %v", err)
	}
	failed := errors.New("handler unavailable")
	opener = func(string) error { return failed }
	if err := OpenSessionLink(context.Background(), link, registered, opener); !errors.Is(err, failed) {
		t.Fatalf("handler error = %v", err)
	}
}
