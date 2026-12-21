package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/toolnodewait"
)

// A model's tool call bounds the node calls it makes (internal/assistant/toolnodewait, #13196). This is the Service's
// side: the tests' own waits (the field toolNodeWait), the computer's name and its node's last report, and the names
// service.go and tools.go read.

// errNodeSilent is the cause of a bounded tool node call's deadline.
var errNodeSilent = toolnodewait.ErrNodeSilent

// nodeSilentError is a tool's node call that ran out of its bound while the caller still waited.
type nodeSilentError = toolnodewait.SilentError

// toolNodeContext is ctx bounded for a tool's call of method, and whether it was.
func (s *Service) toolNodeContext(ctx context.Context, method string) (context.Context, context.CancelFunc, bool) {
	return toolnodewait.Bound(ctx, method, s.toolNodeWait)
}

// nodeSilent is the error for a bounded node call to device that ran out of its time.
func (s *Service) nodeSilent(device, method string, err error) error {
	lastReport := time.Duration(-1) // none known
	if s.devs != nil {
		if _, sample, _ := s.devs.MachineResources(device); sample != nil && !sample.ObservedAt().IsZero() {
			lastReport = max(time.Since(sample.ObservedAt()), 0)
		}
	}
	return toolnodewait.NewSilentError(err, s.machineName(device), method, s.toolNodeWait, lastReport)
}
