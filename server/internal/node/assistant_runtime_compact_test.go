//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantRuntimeCompactionCancelsPendingSend(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	host.mu.Lock()
	host.answer = func(string, json.RawMessage) (any, error) {
		close(started)
		<-release
		return nil, nil
	}
	host.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- n.assistantCompact(ctx, runtimeCompactTestID, false) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("runtime did not receive the command")
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled send: %v", err)
	}
	if got := listed(t, n)[runtimeCompactTestID].Compaction; got == nil || got.State != proto.CompactionFailed || got.FinishedAt == nil {
		t.Fatalf("canceled compaction: %+v", got)
	}
}
