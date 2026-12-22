package assistantwire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestOutboxResultPreservesNotificationOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{name: "held", raw: `{"done":["ntf_1"],"notifications":[{"id":"ntf_1","result":{"ok":true,"held":true,"reason":"quiet"}}]}`, want: `"held":true`},
		{name: "unknown duplicate", raw: `{"done":["ntf_1"],"notifications":[{"id":"ntf_1","result":{"ok":true,"unknown":true}}]}`, want: `"unknown":true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var result OutboxResult
			if err := json.Unmarshal([]byte(tc.raw), &result); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(encoded), tc.want) {
				t.Fatalf("outcome lost during replay decoding: %s", encoded)
			}
		})
	}
}
