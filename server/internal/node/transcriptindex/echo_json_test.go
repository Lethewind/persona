package transcriptindex

import (
	"encoding/json"
	"testing"
	"time"
)

func TestEchoRecordJSONOmitsInternalBookkeepingFields(t *testing.T) {
	raw, err := json.Marshal(EchoRecord{
		SessionID:   "s1",
		ClientMsgID: "m1",
		Text:        "hello",
		SentAt:      time.Unix(1700000000, 0).UTC(),
		AfterSeq:    3,
		Scanned:     7,
		OwnerSerial: 2,
		OwnerGen:    9,
	})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, internal := range []string{"Scanned", "OwnerSerial", "OwnerGen", "scanned", "ownerSerial", "ownerGen"} {
		if _, ok := fields[internal]; ok {
			t.Fatalf("serialized EchoRecord unexpectedly included internal field %q: %s", internal, raw)
		}
	}
	var roundTrip EchoRecord
	if err := json.Unmarshal([]byte(`{"session_id":"s1","client_msg_id":"m1","Scanned":5,"OwnerSerial":4,"OwnerGen":8}`), &roundTrip); err != nil {
		t.Fatal(err)
	}
	if roundTrip.Scanned != 0 || roundTrip.OwnerSerial != 0 || roundTrip.OwnerGen != 0 {
		t.Fatalf("unmarshaled EchoRecord populated internal fields: %+v", roundTrip)
	}
}
