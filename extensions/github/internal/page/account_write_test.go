package page

import (
	"context"
	"encoding/json"
	"testing"
)

func TestSendAfterLoginSelectionChangeRequiresAFreshPreview(t *testing.T) {
	p, _ := signedIn(t)
	ctx := context.Background()
	w := state{V: viewWrite, W: "comment", Repo: "example-org/example-repo", Number: 12}
	res, err := p.Action(ctx, req(3, w, "preview", map[string]string{"b": "preview before switching"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(res.View.State), &w); err != nil || w.Epoch == 0 {
		t.Fatalf("preview state %q: %v", res.View.State, err)
	}

	p.c.UseMachine(ctx, "other", "Other laptop", func(context.Context, string) (string, error) {
		return "gho_example", nil
	})
	writes.mu.Lock()
	before := len(writes.sent)
	writes.mu.Unlock()
	res, _ = p.Action(ctx, req(3, w, "send", nil))
	if res.Pop || res.Toast != "GitHub 账号或登录已切换，请重新预览" {
		t.Fatalf("stale preview result: %+v", res)
	}
	writes.mu.Lock()
	after := len(writes.sent)
	writes.mu.Unlock()
	if after != before {
		t.Fatalf("the old preview sent %d writes after the login changed", after-before)
	}

	res, _ = p.Action(ctx, req(3, w, "preview", map[string]string{"b": "preview after switching"}))
	if err := json.Unmarshal([]byte(res.View.State), &w); err != nil {
		t.Fatal(err)
	}
	res, _ = p.Action(ctx, req(3, w, "send", nil))
	if !res.Pop {
		t.Fatalf("a fresh preview did not send: %+v", res)
	}
}
