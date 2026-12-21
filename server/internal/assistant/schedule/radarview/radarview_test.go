package radarview

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestAlertIDRoundTripAndAckAudit(t *testing.T) {
	at := time.Date(2030, 1, 2, 4, 0, 0, 123, time.UTC)
	id := string(assistantwire.RadarAlertMissed) + ":" + "1893556800"
	kind, parsed, ok := ParseAlertID(id)
	if !ok || kind != assistantwire.RadarAlertMissed || !parsed.Equal(time.Unix(1893556800, 0).UTC()) {
		t.Fatalf("parse %q: kind=%q at=%s ok=%v", id, kind, parsed, ok)
	}
	for _, bad := range []string{"", "failure:", "other:1", "failure:not-a-number", "failure:-1"} {
		if _, _, ok := ParseAlertID(bad); ok {
			t.Fatalf("accepted invalid alert id %q", bad)
		}
	}
	now := at.Add(time.Hour)
	ack := NewAck(parsed, now, "conv_supervisor", "confirmed by the supervisor")
	if ack.By != "conv_supervisor" || !ack.At.Equal(now) || !ack.AlertAt.Equal(parsed) || ack.Note == "" {
		t.Fatalf("ack audit=%+v", ack)
	}
	if !Acknowledged(ack, at) || Acknowledged(ack, now.Add(time.Second)) {
		t.Fatalf("ack boundary mismatch: %+v", ack)
	}
}
