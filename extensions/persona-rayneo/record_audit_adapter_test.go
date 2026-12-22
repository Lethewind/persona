package main

// Production wiring for the frozen record-audit harness. It points the audit
// adapter at the integrated analyzer and Inbox card builder; no shared digest
// types are declared here.

import (
	"context"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func init() {
	recordAuditAdapter.Analyze = func(ctx context.Context, h hub, recordID string, lines []digestLine) (recordDigest, bool) {
		return recordDigestAuditAnalyze(ctx, h, recordID, lines)
	}
	recordAuditAdapter.Card = func(recordID string, lines []digestLine, d recordDigest, now time.Time) (wire.ConnectorInboxThing, bool) {
		return recordDigestAuditCard(recordID, lines, d, now)
	}
}
