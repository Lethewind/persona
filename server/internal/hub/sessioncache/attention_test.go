package sessioncache

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A whole list and a delta carry no background_ended (full session info only, docs/protocol/protocol.md): the rows the
// paged index keeps for full info (raw) still do, and a session without ended work is the same bytes either way.
func TestListedRowsLeaveBackgroundEndedOut(t *testing.T) {
	ended := proto.Session{SessionID: "s-ended", Status: proto.StatusIdle, Agent: "agy"}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ended.SetBackgroundEnded([]proto.BackgroundTask{{ID: "t1", Kind: "shell", Command: strings.Repeat("c", 400),
		Description: "ENDED_TASK_DESCRIPTION", StartedAt: at, EndedAt: &at, Status: proto.BackgroundTaskStatusCompleted}})
	plain := proto.Session{SessionID: "s-plain", Status: proto.StatusWorking, LastText: "hi"}
	list := []proto.Session{ended, plain}

	var m KeptBook
	raws := map[string]string{"s-ended": "raw-ended", "s-plain": "raw-plain"}
	for name, enc := range map[string][]SentRow{
		"encodeStamped":        EncodeStamped(list, "mgr"),
		"encodeKept":           m.Encode(list, "mgr", raws),
		"encodeKept, kept row": m.Encode(list, "mgr", raws), // the second time from Machine.rows
	} {
		if !strings.Contains(string(enc[0].Raw), "ENDED_TASK_DESCRIPTION") {
			t.Fatalf("%s: the full row lost background_ended: %s", name, enc[0].Raw)
		}
		if enc[1].List != nil {
			t.Fatalf("%s: a row without ended work was encoded twice", name)
		}
		whole := SessionsMessage("box", enc)
		delta, have := Delta("box", enc, nil)
		for kind, b := range map[string][]byte{"sessions": whole, "sessions_delta": delta, "have": have["s-ended"]} {
			if strings.Contains(string(b), "background_ended") || strings.Contains(string(b), "ENDED_TASK_DESCRIPTION") {
				t.Fatalf("%s: %s carries background_ended: %s", name, kind, b)
			}
		}
		var msg struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := json.Unmarshal(whole, &msg); err != nil || len(msg.Sessions) != 2 || msg.Sessions[0].SessionID != "s-ended" ||
			msg.Sessions[0].Manager != "mgr" || msg.Sessions[0].Agent != "agy" || msg.Sessions[1].LastText != "hi" {
			t.Fatalf("%s: whole list %s (%v)", name, whole, err)
		}
		if again, _ := Delta("box", enc, have); again != nil {
			t.Fatalf("%s: an unchanged list sent a delta: %s", name, again)
		}
	}
}

func TestEligibilityProjectionKeepsWireAndReaderIsolation(t *testing.T) {
	for _, key := range []string{"rpc-errors.agy_eligibility", "hub-transcript_text.agy_first_eligibility"} {
		for _, source := range i18n.Langs {
			reason := i18n.T(source, key)
			row := func(translated string) string {
				return `{"session_id":"s1","title":"` + reason + `","opaque":{"attention_reason":"` + reason + `"},"attention_reason":"` + translated + `","unknown":9007199254740993}`
			}
			raw := json.RawMessage(row(reason))
			for _, lang := range i18n.Langs {
				want := row(i18n.T(lang, key))
				rows := []any{raw, json.RawMessage(`{"title":"unchanged"}`)}
				LocalizePage(lang, rows)
				if string(rows[0].(json.RawMessage)) != want || string(raw) != row(reason) {
					t.Fatalf("page projection %s to %s", source, lang)
				}
				for _, field := range []string{"sessions", "upsert"} {
					envelope := func(r string) string { return `{"` + field + `":[` + r + `,` + r + `],"remove":[]}` }
					frame := []byte(envelope(row(reason)))
					var cache AttentionFrames
					got := cache.For(lang, frame)
					if string(got) != envelope(want) || string(frame) != envelope(row(reason)) {
						t.Fatalf("%s projection %s to %s", field, source, lang)
					}
					if &cache.For(lang, frame)[0] != &got[0] {
						t.Fatal("did not share translated frame")
					}
					if string(cache.For(source, frame)) != string(frame) {
						t.Fatal("language leaked into the source reader")
					}
				}
			}
		}
	}
}

func TestEligibilityProjectionLeavesUnrecognizedTextAlone(t *testing.T) {
	const key = "rpc-errors.agy_eligibility"
	msg := i18n.T(i18n.En, key)
	for _, input := range []string{
		`{"sessions":[{"attention_reason":"` + msg + ` extra"}]}`,
		`{"sessions":[{"nested":{"attention_reason":"` + msg + `"}}]}`,
		`{"other":[{"attention_reason":"` + msg + `"}]}`,
		`{"sessions":[{"attention_reason":"` + msg + `"}`,
		`{"sessions":[{"title":"attention_reason","attention_reason":false}]}`,
	} {
		b := []byte(input)
		var cache AttentionFrames
		if got := cache.For(i18n.Ja, b); &got[0] != &b[0] || string(got) != input {
			t.Fatalf("changed %s", input)
		}
	}
}
