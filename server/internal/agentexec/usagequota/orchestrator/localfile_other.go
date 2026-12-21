//go:build !unix

package orchestrator

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// This feature requires POSIX ownership and mode checks.
func readLocalUsageFiles(context.Context, string, time.Time) map[string]proto.UsageNodeAccount {
	return nil
}
