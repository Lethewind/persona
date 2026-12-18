package telemetry

import (
	"context"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"

	"github.com/nwverse/persona/server/internal/errreport"
)

// line takes one message the program logged (its time stamp cut off), as errreport.ObserveLines hands it over: it
// becomes a log record (ERROR when errreport counts it an error, INFO otherwise); a totals line also adds to the
// metrics, and a send_timing line to the sends' spans and histograms. It runs inside the logging call, under the
// logger's lock: it never logs, blocks or asks the program for its names. The record's text is scrubbed on the way out
// (logExporter), not here.
func (r *Run) line(message string) {
	if strings.HasPrefix(message, "send_timing ") {
		r.sendTiming(fields(message))
	} else if r.inst != nil {
		r.inst.totals(message)
	}
	if r.logger == nil {
		return
	}
	var rec otellog.Record
	now := time.Now()
	rec.SetTimestamp(now)
	rec.SetObservedTimestamp(now)
	rec.SetSeverity(otellog.SeverityInfo)
	if errreport.IsErrorLine(message) {
		rec.SetSeverity(otellog.SeverityError)
	}
	rec.SetBody(attribute.StringValue(message))
	r.logger.Emit(context.Background(), rec)
}
