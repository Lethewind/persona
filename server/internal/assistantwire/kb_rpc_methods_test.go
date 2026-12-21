package assistantwire_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

var (
	_ assistantwire.KBEntityKind = (assistantwire.KBListParams{}).Kind
	_ assistantwire.KBEntityKind = (assistantwire.KBGetParams{}).Kind
	_ assistantwire.KBEntityID   = (assistantwire.KBGetParams{}).ID
	_ assistantwire.KBEntityID   = (assistantwire.KBDayParams{}).ID
	_ assistantwire.KBEntityKind = (assistantwire.KBUpdateParams{}).Kind
	_ assistantwire.KBEntityID   = (assistantwire.KBUpdateParams{}).ID
	_ assistantwire.KBEntityID   = (assistantwire.KBUpdateResult{}).ID
	_ wireids.ExtensionID        = (assistantwire.KBExtensionUpdate{}).StorageID

	_ func(assistantwire.KBExtensionUpdate) string = assistantwire.KBExtensionUpdate.StorageKey
	_ *bool                                        = (assistantwire.KBSearchParams{}).Messages
	_ map[string]json.RawMessage                   = (assistantwire.KBUpdateResult{}).Before
	_ json.RawMessage                              = (assistantwire.KBExtensionUpdate{}).Params
)

func TestKnowledgeBaseRPCMethodsWire(t *testing.T) {
	checkMethodWire(t, assistantwire.KBListMethod, "kb.list",
		`{"kind":"docs","tag":"example","limit":2000,"offset":2,"since":"2026-01-02T00:00:00Z","bodyless_only":true,"observed_since":"2026-01-01T00:00:00Z","exclude_source":"example-source"}`,
		`{"items":[],"tags":[],"total":4,"next_offset":3,"bodyless_only":true}`)
	checkMethodWire(t, assistantwire.KBRecentMethod, "kb.recent",
		`{"since":"2026-01-02T00:00:00Z","until":"2026-01-03T00:00:00Z","kinds":["recordings"],"limit":1}`,
		`{"items":[],"total":2,"next_offset":1}`)
	checkMethodWire(t, assistantwire.KBGetMethod, "kb.get",
		`{"kind":"chats","id":"example","recent_chars":0}`,
		`{"detail":{"kind":"chats","id":"example","path":"","meta":{},"summary":"Example"}}`)
	const dayParams = `{"id":"example-chat","day":"2026-01-02"}`
	checkMethodWire(t, assistantwire.KBDayMethod, "kb.day", dayParams,
		`{"sent_origin":"unavailable","day":"2026-01-02","messages":[{"n":1,"text":"Example"}],"prev":"","next":""}`)
	checkMethodWire(t, assistantwire.KBExtensionDayMethod, "kb.extension_day", dayParams,
		`{"sent_origin":"available","day":"2026-01-02","messages":[{"sent_by":"assistant","sent_ledger_id":7,"recalled_at":"2026-01-03T00:00:00Z","n":1,"text":"Example"}],"prev":"","next":""}`)
	checkMethodWire(t, assistantwire.KBSearchMethod, "kb.search",
		`{"query":"example","messages":false,"limit":2}`, `{"hits":[]}`)
	checkMethodWire(t, assistantwire.KBUpdateMethod, "kb.update",
		`{"kind":"projects","id":"example","summary":"Updated"}`,
		`{"id":"example","ignored":[{"field":"events","reason":"unsupported"}]}`)
	checkMethodWire(t, assistantwire.KBExtensionUpdateMethod, "kb.extension_update",
		`{"storage_id":"previous-id","extension":"example","params":{"kind":"projects","id":"example","summary":"Updated","evidence":[{"chat":"example-chat","day":"2026-01-02","n":1}],"unlock":["pinned"]}}`,
		`{"id":"example","before":{"summary":null}}`)
	checkMethodWire(t, assistantwire.KBExtensionPutRecordingMethod, "kb.extension_put_recording",
		`{"extension":"example","params":{"id":"55555555-5555-4555-8555-555555555555","started_at":"2026-01-02T00:00:00Z","minutes":{"markdown":"Example"}}}`,
		`{"id":"55555555-5555-4555-8555-555555555555","revision":1,"created":true,"minutes_version":1}`)
	checkMethodWire(t, assistantwire.KBBodylessItemsMethod, "kb.bodyless_items",
		`{"kinds":["docs","meetings"],"exclude_source":"example-source","limit":50,"observed_since":"2026-01-01T00:00:00Z"}`,
		`{"items":[{"kind":"docs","id":"example-id","source":"example-source","url":"https://example.com/doc","at":"2026-01-02T00:00:00Z","seen":"2026-01-03T00:00:00Z"}]}`)
}

func TestKBEntityKindValid(t *testing.T) {
	for _, kind := range []string{"projects", "chats", "people", "docs", "meetings", "events", "recordings", "topics"} {
		if !assistantwire.KBEntityKind(kind).Valid() {
			t.Errorf("%q must be a valid KB entity kind", kind)
		}
	}
	for _, kind := range []string{"", "items", "future-kind"} {
		if assistantwire.KBEntityKind(kind).Valid() {
			t.Errorf("%q must remain an unknown KB entity kind", kind)
		}
	}
}

func TestKBEntityKindUnknownJSONRoundTrip(t *testing.T) {
	checkJSONRoundTrip[assistantwire.KBListParams](t, `{"kind":"future-kind","tag":"example"}`)
	const raw = `{"kind":"future-kind","id":"entity-1","recent_chars":0}`
	checkJSONRoundTrip[assistantwire.KBGetParams](t, raw)
	checkJSONRoundTrip[assistantwire.KBUpdateParams](t, `{"kind":"future-kind","id":"entity-1","summary":"keep"}`)

	var get assistantwire.KBGetParams
	if err := json.Unmarshal([]byte(raw), &get); err != nil {
		t.Fatal(err)
	}
	if get.Kind.Valid() || get.Kind.String() != "future-kind" || get.ID.String() != "entity-1" {
		t.Fatalf("unknown kind did not survive decoding: %+v", get)
	}
}

func TestKBExtensionStorageKey(t *testing.T) {
	for _, tt := range []struct {
		name   string
		update assistantwire.KBExtensionUpdate
		want   string
	}{
		{name: "storage ID", update: assistantwire.KBExtensionUpdate{StorageID: "previous-install", Extension: "current-install"}, want: "previous-install"},
		{name: "extension fallback", update: assistantwire.KBExtensionUpdate{Extension: "current-install"}, want: "current-install"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.update.StorageKey(); got != tt.want {
				t.Fatalf("StorageKey() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMeetingTranscriptionChoiceMethodWire(t *testing.T) {
	checkMethodWire(t, assistantwire.MeetingTranscriptionChoiceMethod, "meeting.transcription_choice",
		`{"set":true,"use":true,"extension":"example/text"}`, `{"extension":"example/text","default":"hub"}`)
	checkJSONRoundTrip[assistantwire.MeetingTranscriptionChoose](t, `{}`)
	checkJSONRoundTrip[assistantwire.MeetingTranscriptionChoose](t, `{"set":true,"extension":"example/text"}`)
	checkJSONRoundTrip[assistantwire.MeetingTranscriptionChoice](t, `{"extension":"","default":"device"}`)
}
