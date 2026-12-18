package taskapp

import (
	"errors"
	"strings"
	"testing"
)

func TestDeliveryPRRepairCommandShape(t *testing.T) {
	got := DeliveryPRRepairCommand("todo-1", "https://github.com/example/demo/pull/9")
	want := `todo_repository_links_add {"id":"todo-1","role":"delivery","urls":["https://github.com/example/demo/pull/9"]}`
	if got != want {
		t.Fatalf("command = %q, want %q", got, want)
	}
}

func TestDeliveryPRAgentError(t *testing.T) {
	base := errors.Join(ErrDeliveryAssociation, ErrDeliveryUnbound, errors.New("needs a bound delivery link"))
	t.Run("unbound carries command and role guidance and keeps the chain", func(t *testing.T) {
		err := DeliveryPRAgentError(base, "todo-1", "https://github.com/example/demo/pull/9")
		if !errors.Is(err, ErrDeliveryAssociation) || !errors.Is(err, ErrDeliveryUnbound) {
			t.Fatalf("error chain lost sentinels: %v", err)
		}
		msg := err.Error()
		for _, want := range []string{
			DeliveryPRRepairCommand("todo-1", "https://github.com/example/demo/pull/9"),
			`"role":"delivery"`,
			"acceptance or research",
			"omit delivery_pr",
			"needs a bound delivery link",
		} {
			if !strings.Contains(msg, want) {
				t.Fatalf("error %q lacks %q", msg, want)
			}
		}
	})
	t.Run("reference failure gets role guidance without a blind command", func(t *testing.T) {
		ref := errors.Join(ErrDeliveryAssociation, errors.New("delivery_pr is recorded as a reference"))
		err := DeliveryPRAgentError(ref, "todo-1", "https://github.com/example/demo/pull/9")
		msg := err.Error()
		if !errors.Is(err, ErrDeliveryAssociation) {
			t.Fatalf("association chain lost: %v", err)
		}
		if strings.Contains(msg, "todo_repository_links_add") {
			t.Fatalf("reference PR must not get a blind add command: %v", err)
		}
		if !strings.Contains(msg, "acceptance or research") {
			t.Fatalf("role guidance missing: %v", err)
		}
	})
	t.Run("non association error passes through unchanged", func(t *testing.T) {
		plain := errors.New("permission denied by repository provider")
		if got := DeliveryPRAgentError(plain, "todo-1", "https://github.com/x/y/pull/1"); got != plain {
			t.Fatalf("non-association error changed: %v", got)
		}
	})
}
