package db

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A row is read back as it was written, newest first; empty JSON fields come back as empty objects.
func TestSentAsUserRecord(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 6, 8, 0, 0, 0, time.UTC)
	id, err := d.RecordSentAsUser(ctx, SentAsUser{At: at, Connector: "github", Action: "github_comment",
		Target: json.RawMessage(`{"ref":"example-org/example-repo#12"}`), Text: "Looks good.", Summary: "comment on example-org/example-repo#12",
		Origin:     json.RawMessage(`{"machine_id":"mac","session_id":"s1"}`),
		LetThrough: json.RawMessage(`{"kind":"card","interaction_id":"ix_1"}`)})
	if err != nil || id == 0 {
		t.Fatalf("record: %d %v", id, err)
	}
	if _, err := d.RecordSentAsUser(ctx, SentAsUser{At: at.Add(time.Minute), Connector: "mail", Action: "mail_send"}); err != nil {
		t.Fatal(err)
	}
	rows, next, err := d.SentAsUsers(ctx, 0, 0, "")
	if err != nil || next != 0 || len(rows) != 2 || rows[0].Connector != "mail" || rows[1].ID != id {
		t.Fatalf("rows %+v next %d %v", rows, next, err)
	}
	if string(rows[0].Target) != `{}` || string(rows[0].Origin) != `{}` || string(rows[0].LetThrough) != `{}` {
		t.Fatalf("empty fields: %s %s %s", rows[0].Target, rows[0].Origin, rows[0].LetThrough)
	}
	got := rows[1]
	var target struct{ Ref string }
	_ = json.Unmarshal(got.Target, &target)
	var through map[string]string
	_ = json.Unmarshal(got.LetThrough, &through)
	if !got.At.Equal(at) || got.Text != "Looks good." || got.Summary == "" || target.Ref != "example-org/example-repo#12" ||
		through["kind"] != "card" || through["interaction_id"] != "ix_1" || got.RecalledAt != nil || got.MessageRef != "" {
		t.Fatalf("read back %+v", got)
	}
}

// The ledger pages back by id, at most 200 rows at a time, and can be read for one connector.
func TestSentAsUserPaging(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	for i := range 5 {
		c := "github"
		if i%2 == 1 {
			c = "mail"
		}
		if _, err := d.RecordSentAsUser(ctx, SentAsUser{Connector: c, Action: c + "_x", Text: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	var texts []string
	var before int64
	for pages := 0; ; pages++ {
		rows, next, err := d.SentAsUsers(ctx, before, 2, "")
		if err != nil || len(rows) == 0 || len(rows) > 2 || pages > 2 {
			t.Fatalf("page %d: %+v %v", pages, rows, err)
		}
		for _, r := range rows {
			texts = append(texts, r.Text)
		}
		if next == 0 {
			break
		}
		if next != rows[len(rows)-1].ID {
			t.Fatalf("next %d is not the last id of %+v", next, rows)
		}
		before = next
	}
	if fmt.Sprint(texts) != "[4 3 2 1 0]" {
		t.Fatalf("paged: %v", texts)
	}
	rows, next, err := d.SentAsUsers(ctx, 0, 2, "mail")
	if err != nil || next != 0 || len(rows) != 2 || rows[0].Text != "3" || rows[1].Text != "1" {
		t.Fatalf("mail's: %+v next %d %v", rows, next, err)
	}
	// An exact fit has no next page.
	if rows, next, err = d.SentAsUsers(ctx, 0, 5, ""); err != nil || len(rows) != 5 || next != 0 {
		t.Fatalf("exact page: %d rows, next %d, %v", len(rows), next, err)
	}
	for i := range SentAsUserMost {
		if _, err := d.RecordSentAsUser(ctx, SentAsUser{Connector: "github", Action: "github_x", Text: fmt.Sprint("more ", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if rows, next, err = d.SentAsUsers(ctx, 0, 1000, ""); err != nil || len(rows) != SentAsUserMost || next == 0 {
		t.Fatalf("too many asked for: %d rows, next %d, %v", len(rows), next, err)
	}
}

func TestSentAsUsersForArchive(t *testing.T) {
	d, ctx := open(t), context.Background()
	// This local day starts on the previous UTC date. SQL compares instants, not dates.
	since := time.Date(2026, 11, 6, 0, 0, 0, 0, time.FixedZone("archive", 9*60*60))
	until := since.AddDate(0, 0, 1)
	record := func(connector string, at time.Time, text string) int64 {
		t.Helper()
		id, err := d.RecordSentAsUser(ctx, SentAsUser{At: at, Connector: connector, Action: "send",
			Target: json.RawMessage(`{"chat":"thread"}`), Text: text, MessageRef: "ref-" + text})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	record("example", since.Add(-time.Microsecond), "before")
	record("example", until, "until")
	record("other", since, "other connector")
	first := record("example", since.UTC(), "start")
	second := record("example", since.UTC(), "same time")
	last := record("example", until.Add(-time.Microsecond).UTC(), "end")
	// A complete day must not stop at the settings page's 200-row limit.
	for i := SentAsUserMost + 1; i > 0; i-- {
		record("example", since.Add(time.Duration(i)*time.Minute), fmt.Sprint(i))
	}
	recalled := until.Add(time.Hour)
	if ok, err := d.MarkSentAsUserRecalled(ctx, second, recalled); err != nil || !ok {
		t.Fatalf("recall: %v %v", ok, err)
	}
	rows, err := d.SentAsUsersForArchive(ctx, "example", since, until)
	if err != nil || len(rows) != SentAsUserMost+4 {
		t.Fatalf("archive: %d rows, %v", len(rows), err)
	}
	if rows[0].ID != first || rows[1].ID != second || rows[len(rows)-1].ID != last {
		t.Fatalf("boundary and tie order: %+v", rows)
	}
	if rows[1].RecalledAt == nil || !rows[1].RecalledAt.Equal(recalled) || rows[1].MessageRef != "ref-same time" ||
		string(rows[1].Target) != `{"chat": "thread"}` {
		t.Fatalf("lost matching metadata: %+v", rows[1])
	}
	for i, row := range rows {
		if row.Connector != "example" || row.At.Before(since) || !row.At.Before(until) ||
			(i > 0 && row.At.Before(rows[i-1].At)) {
			t.Fatalf("wrong candidate at %d: %+v", i, row)
		}
	}
	for _, bounds := range [][2]time.Time{{since, since}, {until, since}} {
		if rows, err := d.SentAsUsersForArchive(ctx, "example", bounds[0], bounds[1]); err != nil || len(rows) != 0 {
			t.Fatalf("empty interval: %+v %v", rows, err)
		}
	}
	if rows, err := d.SentAsUsersForArchive(ctx, "", since, until); err != nil || len(rows) != 0 {
		t.Fatalf("an empty connector must not read every connector: %+v %v", rows, err)
	}
}

// A prepared query must use both connector and time in its index conditions after pgx starts using a generic plan.
func TestSentAsUsersForArchiveIndexed(t *testing.T) {
	d, ctx := open(t), context.Background()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO sent_as_user (connector, action, at)
		SELECT 'example-' || (g % 40), 'send', '2026-11-06T00:00:00Z'::timestamptz - g * interval '1 minute'
		FROM generate_series(1, 6000) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `ANALYZE sent_as_user`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `PREPARE archive_sends(text, timestamptz, timestamptz) AS `+sentAsUsersForArchiveSQL); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = tx.Exec(ctx, `DEALLOCATE archive_sends`) }()
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = `+mode); err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(ctx, `EXPLAIN EXECUTE archive_sends('example-7', '2026-11-05T00:00:00Z', '2026-11-06T00:00:00Z')`)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		plan := strings.Join(lines, "\n")
		if !strings.Contains(plan, "sent_as_user_connector_at") || strings.Contains(plan, "Seq Scan") {
			t.Fatalf("%s did not use the archive index:\n%s", mode, plan)
		}
	}
}

// Prune deletes what is older than the cut and nothing else.
func TestSentAsUserPrune(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	now := time.Now()
	for _, age := range []time.Duration{100 * 24 * time.Hour, 91 * 24 * time.Hour, 89 * 24 * time.Hour, time.Hour} {
		if _, err := d.RecordSentAsUser(ctx, SentAsUser{At: now.Add(-age), Connector: "github", Action: "github_comment", Text: age.String()}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := d.PruneSentAsUser(ctx, now.Add(-90*24*time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("pruned %d %v", n, err)
	}
	rows, _, _ := d.SentAsUsers(ctx, 0, 10, "")
	if len(rows) != 2 {
		t.Fatalf("left %+v", rows)
	}
}

// A row is read by its id, with every column; an id that is not there is not an error.
func TestSentAsUserByID(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 6, 8, 0, 0, 0, time.UTC)
	id, err := d.RecordSentAsUser(ctx, SentAsUser{At: at, Connector: "github", Action: "github_comment", MessageRef: "3000000001",
		Target: json.RawMessage(`{"ref":"example-org/example-repo#12"}`), Text: "Looks good.", Summary: "comment on example-org/example-repo#12",
		Origin: json.RawMessage(`{"machine_id":"mac"}`), LetThrough: json.RawMessage(`{"kind":"card","interaction_id":"ix_1"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.RecordSentAsUser(ctx, SentAsUser{Connector: "mail", Action: "mail_send"}); err != nil {
		t.Fatal(err)
	}
	row, ok, err := d.SentAsUserByID(ctx, id)
	if err != nil || !ok || row.ID != id || !row.At.Equal(at) || row.Connector != "github" || row.Action != "github_comment" ||
		row.MessageRef != "3000000001" || row.Text != "Looks good." || row.Summary != "comment on example-org/example-repo#12" ||
		row.RecalledAt != nil || string(row.Target) != `{"ref": "example-org/example-repo#12"}` ||
		string(row.Origin) != `{"machine_id": "mac"}` || string(row.LetThrough) != `{"kind": "card", "interaction_id": "ix_1"}` {
		t.Fatalf("%+v %v %v", row, ok, err)
	}
	if row, ok, err := d.SentAsUserByID(ctx, id+100); err != nil || ok || row.ID != 0 {
		t.Fatalf("a row that is not there: %+v %v %v", row, ok, err)
	}
}

// Marking a row recalled sets its recalled_at once and touches nothing else: not another column, not another row, and
// not the time of the first mark when it is asked again.
func TestSentAsUserMarkRecalled(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	record := func(text string) int64 {
		t.Helper()
		id, err := d.RecordSentAsUser(ctx, SentAsUser{Connector: "github", Action: "github_comment", MessageRef: "7", Text: text})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first, other := record("first"), record("other")
	before, _, _ := d.SentAsUserByID(ctx, first)

	at := time.Date(2026, 11, 7, 9, 30, 0, 0, time.UTC)
	if done, err := d.MarkSentAsUserRecalled(ctx, first, at); err != nil || !done {
		t.Fatalf("first mark: %v %v", done, err)
	}
	row, _, _ := d.SentAsUserByID(ctx, first)
	if row.RecalledAt == nil || !row.RecalledAt.Equal(at) {
		t.Fatalf("recalled_at %v, want %v", row.RecalledAt, at)
	}
	row.RecalledAt = nil
	if gotJSON, _ := json.Marshal(row); string(gotJSON) != mustJSON(t, before) {
		t.Fatalf("another column changed:\n%s\n%s", gotJSON, mustJSON(t, before))
	}
	if done, err := d.MarkSentAsUserRecalled(ctx, first, at.Add(time.Hour)); err != nil || done {
		t.Fatalf("second mark: %v %v", done, err)
	}
	if row, _, _ := d.SentAsUserByID(ctx, first); row.RecalledAt == nil || !row.RecalledAt.Equal(at) {
		t.Fatalf("the first mark was moved to %v", row.RecalledAt)
	}
	if done, err := d.MarkSentAsUserRecalled(ctx, other+100, at); err != nil || done {
		t.Fatalf("a row that is not there: %v %v", done, err)
	}
	if row, _, _ := d.SentAsUserByID(ctx, other); row.RecalledAt != nil {
		t.Fatalf("another row was marked: %v", row.RecalledAt)
	}
	rows, _, _ := d.SentAsUsers(ctx, 0, 10, "")
	if len(rows) != 2 || rows[1].ID != first || rows[1].RecalledAt == nil || rows[0].RecalledAt != nil {
		t.Fatalf("the list: %+v", rows)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSentAsUserExactMessageReceipt(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	at := time.Now().UTC()
	_, err := d.RecordSentAsUser(ctx, SentAsUser{At: at, Connector: "larkcli", Action: "send", MessageRef: "om_example_sent"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		message string
		since   time.Time
		want    bool
	}{
		{"om_example_sent", at.Add(-time.Minute), true},
		{"om_example_other", at.Add(-time.Minute), false},
		{"om_example_sent", at.Add(time.Minute), false},
	} {
		got, err := d.HasSentAsUserMessage(ctx, tc.message, tc.since)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %v, error %v, want %v", tc.message, got, err, tc.want)
		}
	}
}

func TestSentAsUserSetResult(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	id, err := d.RecordSentAsUser(ctx, SentAsUser{
		Connector:  "larkcli",
		Action:     "message_send",
		Target:     json.RawMessage(`{"chat":"oc_example","identity":"bot"}`),
		Text:       "hello",
		LetThrough: json.RawMessage(`{"kind":"card","outcome":"pending"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetSentAsUserResult(ctx, id, "sent", "  om_example_sent  "); err != nil {
		t.Fatal(err)
	}
	row, ok, err := d.SentAsUserByID(ctx, id)
	if err != nil || !ok || row.MessageRef != "om_example_sent" {
		t.Fatalf("after first result: row=%+v ok=%v err=%v", row, ok, err)
	}
	var through map[string]string
	_ = json.Unmarshal(row.LetThrough, &through)
	if through["outcome"] != "sent" || through["kind"] != "card" {
		t.Fatalf("let_through = %s", row.LetThrough)
	}

	// Repeated updates after leaving 'pending' must be strictly idempotent:
	// neither message_ref, outcome, nor settled_seq may mutate again.
	firstSettledSeq := row.SettledSeq
	if firstSettledSeq <= 0 {
		t.Fatalf("settled_seq not allocated on pending->sent: %+v", row)
	}
	if err := d.SetSentAsUserResult(ctx, id, "sent", "om_different_ref"); err != nil {
		t.Fatal(err)
	}
	if err := d.SetSentAsUserOutcome(ctx, id, "already_delivered"); err != nil {
		t.Fatal(err)
	}
	row, _, err = d.SentAsUserByID(ctx, id)
	if err != nil || row.MessageRef != "om_example_sent" || row.SettledSeq != firstSettledSeq {
		t.Fatalf("row mutated on repeat settlement: row=%+v wantSeq=%d err=%v", row, firstSettledSeq, err)
	}
	through = nil
	_ = json.Unmarshal(row.LetThrough, &through)
	if through["outcome"] != "sent" {
		t.Fatalf("outcome mutated after terminal settlement: %s", row.LetThrough)
	}

	// Oversize or empty refs leave message_ref empty.
	id2, err := d.RecordSentAsUser(ctx, SentAsUser{
		Connector:  "larkcli",
		Action:     "message_send",
		LetThrough: json.RawMessage(`{"outcome":"pending"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetSentAsUserResult(ctx, id2, "sent", strings.Repeat("x", 201)); err != nil {
		t.Fatal(err)
	}
	row2, _, err := d.SentAsUserByID(ctx, id2)
	if err != nil || row2.MessageRef != "" {
		t.Fatalf("oversize ref was persisted: %+v %v", row2, err)
	}
}

func TestSentAsUserSetSettlement(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	id, err := d.RecordSentAsUser(ctx, SentAsUser{
		Connector:  "plugone",
		Action:     "message_send",
		Target:     json.RawMessage(`{"chat":"oc_example_group","identity":"user","connector":"plugone"}`),
		Text:       "hello plugin",
		LetThrough: json.RawMessage(`{"kind":"card","selected_sender":"plugone:user","outcome":"pending"}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Merge new recall metadata while preserving hub-owned identity/chat/connector keys and dropping command.
	if err := d.SetSentAsUserSettlement(ctx, id, "sent", "om_plug_123", "outbound_send", map[string]string{
		"conversation": "feed_example_42",
		"account":      "1",
		"identity":     "bot",      // must NOT overwrite existing hub key "user"
		"chat":         "oc_other", // must NOT overwrite existing hub key
		"command":      "evil_cmd", // reserved gate key must be stripped
		"Command":      "evil_cmd", // case-folded reserved gate key must be stripped
	}); err != nil {
		t.Fatal(err)
	}

	row, ok, err := d.SentAsUserByID(ctx, id)
	if err != nil || !ok {
		t.Fatalf("read back: ok=%v err=%v", ok, err)
	}
	if row.MessageRef != "om_plug_123" || row.Action != "outbound_send" {
		t.Fatalf("settled row = %+v", row)
	}
	var through map[string]string
	_ = json.Unmarshal(row.LetThrough, &through)
	if through["outcome"] != "sent" || through["selected_sender"] != "plugone:user" {
		t.Fatalf("let_through = %s", row.LetThrough)
	}
	var target map[string]string
	_ = json.Unmarshal(row.Target, &target)
	if target["conversation"] != "feed_example_42" || target["account"] != "1" ||
		target["chat"] != "oc_example_group" || target["identity"] != "user" || target["connector"] != "plugone" {
		t.Fatalf("merged target = %+v", target)
	}
	if _, hasCmd := target["command"]; hasCmd {
		t.Fatalf("reserved command key leaked into target: %+v", target)
	}
	if _, hasCmd := target["Command"]; hasCmd {
		t.Fatalf("reserved Command key leaked into target: %+v", target)
	}

	// Subsequent call after pending -> sent cannot overwrite action or message_ref.
	if err := d.SetSentAsUserSettlement(ctx, id, "sent", "om_other", "mutated_action", nil); err != nil {
		t.Fatal(err)
	}
	row, _, err = d.SentAsUserByID(ctx, id)
	if err != nil || row.MessageRef != "om_plug_123" || row.Action != "outbound_send" {
		t.Fatalf("after second settlement: %+v err=%v", row, err)
	}
}

func TestSentAsUserSettlementSanitizers(t *testing.T) {
	// Non-gate action token validation rejects gate-like "METHOD /path", whitespace, BiDi, and slashes.
	for _, bad := range []string{"", "POST /messages", "GET /v1/send", "action with space", "a/b", "act\u202eevil", "act\u2028x"} {
		if got := cleanSentAsUserRecallAction(bad); got != "" {
			t.Fatalf("cleanSentAsUserRecallAction(%q) = %q, want empty", bad, got)
		}
	}
	for _, good := range []string{"outbound_send", "message_send", "plug.send:v1-ok"} {
		if got := cleanSentAsUserRecallAction(good); got != good {
			t.Fatalf("cleanSentAsUserRecallAction(%q) = %q, want %q", good, got, good)
		}
	}

	// Token sanitizer filters BiDi and Unicode line/paragraph separators.
	if got := cleanSentAsUserToken("ok\u202ebad", 64); got != "" {
		t.Fatalf("BiDi token was not rejected: %q", got)
	}
	if got := cleanSentAsUserToken("ok\u2028bad", 64); got != "" {
		t.Fatalf("line separator token was not rejected: %q", got)
	}

	// Reserved keys stripped case-insensitively from target merge.
	merged := cleanSentAsUserTargetMerge(map[string]string{
		"command":      "fake",
		"Command":      "fake2",
		"chat":         "oc_spoof",
		"Identity":     "bot",
		"connector":    "other",
		"conversation": "feed_ok",
		"bad_bidi":     "val\u202e",
	})
	var got map[string]string
	if err := json.Unmarshal(merged, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["conversation"] != "feed_ok" {
		t.Fatalf("cleanSentAsUserTargetMerge = %+v, want only conversation=feed_ok", got)
	}
}

func TestSentAsUserVoiceGateColumnsRoundTripAndLegacyNulls(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	// 1. Legacy N-1 row written without the 7 new columns keeps all 7 columns SQL NULL and reads back with zero values.
	var legacyID int64
	if err := d.pool.QueryRow(ctx, `INSERT INTO sent_as_user (at, connector, action, text)
		VALUES ($1, 'lark', 'POST /conversations/c1/messages', 'legacy row') RETURNING id`, at).Scan(&legacyID); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	legacy, ok, err := d.SentAsUserByID(ctx, legacyID)
	if err != nil || !ok {
		t.Fatalf("read legacy row: ok=%v err=%v", ok, err)
	}
	if legacy.OriginKind != "" || legacy.NodeID != "" || legacy.Lang != "" || legacy.VoiceTier != "" ||
		legacy.PipelineVersion != "" || legacy.LintHits != nil || legacy.EditReason != "" {
		t.Fatalf("legacy row had non-zero voice gate fields: %+v", legacy)
	}

	// 2. Full round-trip of all 7 new columns through RecordSentAsUser, SentAsUserByID, SentAsUsers, and SentAsUsersForArchive.
	report := &proto.VoiceLintReport{
		Lang: proto.VoiceLintLangZh,
		HardBlocks: []proto.VoiceLintHardBlock{
			{Code: proto.VoiceLintHardBlockCodePOLARITYFLIP, Msg: "negation dropped", SourceClause: "not phone", OutClause: "phone"},
		},
		SoftHints: []proto.VoiceLintSoftHint{
			{Code: proto.VoiceLintSoftHintCodeZHMSGCLICHE, Msg: "cliche"},
		},
		AutoFixes: []proto.VoiceAutoFixCode{proto.VoiceAutoFixCodeTrailingPeriod},
	}
	fullID, err := d.RecordSentAsUser(ctx, SentAsUser{
		At:              at.Add(time.Minute),
		Connector:       "lark",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"oc_1","identity":"user"}`),
		Text:            "ok",
		Summary:         "ok",
		Origin:          json.RawMessage(`{"machine_id":"node-1","session_id":"s1"}`),
		LetThrough:      json.RawMessage(`{"kind":"card","outcome":"sent","edited_from":"draft"}`),
		MessageRef:      "om_1",
		OriginKind:      connectorwire.SentOriginInboxAgent,
		NodeID:          wireids.MachineID("node-1"),
		Lang:            proto.VoiceLintLangZh,
		VoiceTier:       connectorwire.VoiceTierB,
		PipelineVersion: connectorwire.SentVoicePipelineVersion,
		LintHits:        report,
		EditReason:      proto.VoiceLintEditReasonFactError,
	})
	if err != nil {
		t.Fatalf("record full row: %v", err)
	}

	checkFull := func(label string, got SentAsUser) {
		t.Helper()
		if got.ID != fullID || got.OriginKind != connectorwire.SentOriginInboxAgent || got.NodeID != wireids.MachineID("node-1") ||
			got.Lang != proto.VoiceLintLangZh || got.VoiceTier != connectorwire.VoiceTierB ||
			got.PipelineVersion != connectorwire.SentVoicePipelineVersion || got.EditReason != proto.VoiceLintEditReasonFactError {
			t.Fatalf("%s: scalar fields mismatch: %+v", label, got)
		}
		if got.LintHits == nil || got.LintHits.Lang != proto.VoiceLintLangZh ||
			len(got.LintHits.HardBlocks) != 1 || got.LintHits.HardBlocks[0].Code != proto.VoiceLintHardBlockCodePOLARITYFLIP ||
			got.LintHits.HardBlocks[0].SourceClause != "not phone" || got.LintHits.HardBlocks[0].OutClause != "phone" ||
			len(got.LintHits.SoftHints) != 1 || got.LintHits.SoftHints[0].Code != proto.VoiceLintSoftHintCodeZHMSGCLICHE ||
			len(got.LintHits.AutoFixes) != 1 || got.LintHits.AutoFixes[0] != proto.VoiceAutoFixCodeTrailingPeriod {
			t.Fatalf("%s: lint_hits mismatch: %+v", label, got.LintHits)
		}
	}

	byID, ok, err := d.SentAsUserByID(ctx, fullID)
	if err != nil || !ok {
		t.Fatalf("SentAsUserByID: ok=%v err=%v", ok, err)
	}
	checkFull("SentAsUserByID", byID)

	listed, _, err := d.SentAsUsers(ctx, 0, 10, "lark")
	if err != nil || len(listed) != 2 {
		t.Fatalf("SentAsUsers: len=%d err=%v", len(listed), err)
	}
	checkFull("SentAsUsers", listed[0])
	if listed[1].ID != legacyID || listed[1].LintHits != nil || listed[1].OriginKind != "" {
		t.Fatalf("SentAsUsers legacy row: %+v", listed[1])
	}

	archived, err := d.SentAsUsersForArchive(ctx, "lark", at.Add(-time.Minute), at.Add(5*time.Minute))
	if err != nil || len(archived) != 2 {
		t.Fatalf("SentAsUsersForArchive: len=%d err=%v", len(archived), err)
	}
	checkFull("SentAsUsersForArchive", archived[1])

	// 3. Unset fields persist as SQL NULL (not empty strings).
	emptyID, err := d.RecordSentAsUser(ctx, SentAsUser{At: at.Add(2 * time.Minute), Connector: "mail", Action: "mail_send"})
	if err != nil {
		t.Fatalf("record empty optional fields: %v", err)
	}
	var allNull bool
	if err := d.pool.QueryRow(ctx, `SELECT origin_kind IS NULL AND node_id IS NULL AND lang IS NULL AND voice_tier IS NULL
		AND pipeline_version IS NULL AND lint_hits IS NULL AND edit_reason IS NULL
		FROM sent_as_user WHERE id = $1`, emptyID).Scan(&allNull); err != nil || !allNull {
		t.Fatalf("unset optional fields were not stored as NULL: allNull=%v err=%v", allNull, err)
	}

	// 4. Invalid non-empty enum values are rejected by RecordSentAsUser.
	for name, bad := range map[string]SentAsUser{
		"origin_kind": {Connector: "lark", Action: "send", OriginKind: connectorwire.SentOriginKind("bogus")},
		"lang":        {Connector: "lark", Action: "send", Lang: proto.VoiceLintLang("ja")},
		"voice_tier":  {Connector: "lark", Action: "send", VoiceTier: connectorwire.VoiceTier("Z")},
		"edit_reason": {Connector: "lark", Action: "send", EditReason: proto.VoiceLintEditReason("made_up")},
	} {
		if _, err := d.RecordSentAsUser(ctx, bad); err == nil {
			t.Errorf("RecordSentAsUser accepted invalid %s", name)
		}
	}

	// 5. Postgres CHECK constraints enforce valid enum values and JSONB object shape directly.
	for name, sqlStmt := range map[string]string{
		"origin_kind_chk": `INSERT INTO sent_as_user (connector, action, origin_kind) VALUES ('lark', 'send', 'bogus')`,
		"lang_chk":        `INSERT INTO sent_as_user (connector, action, lang) VALUES ('lark', 'send', 'fr')`,
		"voice_tier_chk":  `INSERT INTO sent_as_user (connector, action, voice_tier) VALUES ('lark', 'send', 'G')`,
		"lint_hits_array": `INSERT INTO sent_as_user (connector, action, lint_hits) VALUES ('lark', 'send', '[]'::jsonb)`,
		"edit_reason_chk": `INSERT INTO sent_as_user (connector, action, edit_reason) VALUES ('lark', 'send', 'invalid')`,
	} {
		if _, err := d.pool.Exec(ctx, sqlStmt); err == nil {
			t.Errorf("CHECK constraint %s did not reject invalid SQL insert", name)
		}
	}
}

// Who wrote a row's text and the tone card it used (#28305) are kept and read back by every reader; an older row and
// a row that names neither keep them NULL. The Go writer refuses a value the ledger cannot keep; Postgres takes any,
// as the columns carry no CHECK for N-1 compatibility.
func TestSentAsUserAuthoredAndToneCard(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	var legacyID int64
	if err := d.pool.QueryRow(ctx, `INSERT INTO sent_as_user (at, connector, action, text)
		VALUES ($1, 'larkcli', 'message_send', 'written before the columns') RETURNING id`, at).Scan(&legacyID); err != nil {
		t.Fatal(err)
	}
	modelID, err := d.RecordSentAsUser(ctx, SentAsUser{At: at.Add(time.Minute), Connector: "larkcli", Action: "message_send",
		Text: "See you at three.", Authored: proto.SentAuthoredModelEdited, ToneCard: "tc_0123456789abcdef", ToneCardVersion: proto.ToneCardVersionMost}) // a core card's id, the highest version
	if err != nil {
		t.Fatal(err)
	}
	ownerID, err := d.RecordSentAsUser(ctx, SentAsUser{At: at.Add(2 * time.Minute), Connector: "larkcli", Action: "message_send",
		Text: "Typed by hand.", Authored: proto.SentAuthoredOwner})
	if err != nil {
		t.Fatal(err)
	}
	check := func(label string, rows []SentAsUser) {
		t.Helper()
		want := map[int64][3]string{legacyID: {"", "", "0"}, modelID: {"model_edited", "tc_0123456789abcdef", "9007199254740991"}, ownerID: {"owner", "", "0"}}
		if len(rows) != len(want) {
			t.Fatalf("%s: %d rows, want %d", label, len(rows), len(want))
		}
		for _, r := range rows {
			if w := want[r.ID]; string(r.Authored) != w[0] || string(r.ToneCard) != w[1] || fmt.Sprint(r.ToneCardVersion) != w[2] {
				t.Errorf("%s: row %d authored %q tone card %q v%d, want %q", label, r.ID, r.Authored, r.ToneCard, r.ToneCardVersion, w)
			}
		}
	}
	listed, _, err := d.SentAsUsers(ctx, 0, 10, "larkcli")
	if err != nil {
		t.Fatal(err)
	}
	check("SentAsUsers", listed)
	archived, err := d.SentAsUsersForArchive(ctx, "larkcli", at.Add(-time.Minute), at.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	check("SentAsUsersForArchive", archived)
	if one, ok, err := d.SentAsUserByID(ctx, modelID); err != nil || !ok || one.Authored != proto.SentAuthoredModelEdited || one.ToneCard != "tc_0123456789abcdef" {
		t.Fatalf("SentAsUserByID: %+v ok=%v err=%v", one, ok, err)
	}
	var null bool
	if err := d.pool.QueryRow(ctx, `SELECT tone_card IS NULL FROM sent_as_user WHERE id = $1`, ownerID).Scan(&null); err != nil || !null {
		t.Fatalf("an unset tone card is NULL: %v %v", null, err)
	}
	for name, bad := range map[string]SentAsUser{
		"authored":                {Connector: "larkcli", Action: "send", Authored: proto.SentAuthored("assistant")},
		"tone_card":               {Connector: "larkcli", Action: "send", ToneCard: proto.ToneCardID(" padded")},
		"long_card":               {Connector: "larkcli", Action: "send", ToneCard: proto.ToneCardID(strings.Repeat("x", proto.ToneCardIDMost+1))},
		"version without a card":  {Connector: "larkcli", Action: "send", ToneCardVersion: 2},
		"version below 1":         {Connector: "larkcli", Action: "send", ToneCard: "warm-brief", ToneCardVersion: -1},
		"version above the bound": {Connector: "larkcli", Action: "send", ToneCard: "warm-brief", ToneCardVersion: proto.ToneCardVersionMost + 1},
	} {
		if _, err := d.RecordSentAsUser(ctx, bad); err == nil {
			t.Errorf("RecordSentAsUser accepted an invalid %s", name)
		}
	}
	// The columns carry no CHECK (the N-1 gap rules): a row an older or foreign writer left outside the closed set reads
	// back as it is, and its authorship is not the model's to this side (outboundvoice.LedgerAuthored).
	var foreign int64
	if err := d.pool.QueryRow(ctx, `INSERT INTO sent_as_user (connector, action, authored, tone_card_version)
		VALUES ('larkcli', 'send', 'assistant', 2) RETURNING id`).Scan(&foreign); err != nil {
		t.Fatalf("a column refused a value only the writer holds: %v", err)
	}
	if one, ok, err := d.SentAsUserByID(ctx, foreign); err != nil || !ok || one.Authored != "assistant" || one.Authored.ByModel() || one.ToneCardVersion != 2 {
		t.Fatalf("a foreign row: %+v ok=%v err=%v", one, ok, err)
	}
}

func TestNullableLintHitsSanitizesNULAndInvalidUTF8(t *testing.T) {
	in := &proto.VoiceLintReport{
		Lang: proto.VoiceLintLang("z\x00h\xff"),
		HardBlocks: []proto.VoiceLintHardBlock{{
			Code:         proto.VoiceLintHardBlockCode("NEW_\x00NUMBER"),
			Msg:          "bad\x00msg\xfe",
			SourceClause: "src\x00clause\xff",
			OutClause:    "out\x00clause\xfe",
		}},
		SoftHints: []proto.VoiceLintSoftHint{{
			Code: proto.VoiceLintSoftHintCode("EMO\x00JI"),
			Msg:  "hint\x00text\xff",
		}},
		AutoFixes: []proto.VoiceAutoFixCode{proto.VoiceAutoFixCode("trailing_\x00period\xff")},
	}
	raw, err := nullableLintHits(in)
	if err != nil {
		t.Fatalf("nullableLintHits: %v", err)
	}
	b, ok := raw.([]byte)
	if !ok || bytes.Contains(b, []byte(`\u0000`)) || bytes.Contains(b, []byte{0}) {
		t.Fatalf("nullableLintHits output kept NUL: %q", string(b))
	}
	// Input must not be mutated in place.
	if in.HardBlocks[0].OutClause != "out\x00clause\xfe" {
		t.Fatalf("nullableLintHits mutated input: %q", in.HardBlocks[0].OutClause)
	}
	var got proto.VoiceLintReport
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("unmarshal sanitized lint_hits: %v", err)
	}
	if got.Lang != proto.VoiceLintLangZh ||
		got.HardBlocks[0].Code != proto.VoiceLintHardBlockCodeNEWNUMBER ||
		got.HardBlocks[0].Msg != "badmsg" ||
		got.HardBlocks[0].SourceClause != "srcclause" ||
		got.HardBlocks[0].OutClause != "outclause" ||
		got.SoftHints[0].Code != proto.VoiceLintSoftHintCodeEMOJI ||
		got.SoftHints[0].Msg != "hinttext" ||
		got.AutoFixes[0] != proto.VoiceAutoFixCodeTrailingPeriod {
		t.Fatalf("sanitized lint_hits = %+v", got)
	}
	// All-empty report normalizes to SQL NULL.
	if empty, err := nullableLintHits(&proto.VoiceLintReport{}); err != nil || empty != nil {
		t.Fatalf("empty report = (%v, %v), want (nil, nil)", empty, err)
	}
}

func TestNullableLintHitsPreservesAndSanitizesObservations(t *testing.T) {
	in := &proto.VoiceLintReport{
		Lang: proto.VoiceLintLangZh,
		Observations: []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCode("BARE_\x00NUMERIC_ID\xff"), Count: 2},
			{Code: proto.VoiceLintObservationCodeBAREMRREF, Count: 1},
			{Code: proto.VoiceLintObservationCodeBARENUMERICID, Count: 3},
			{Code: proto.VoiceLintObservationCode("BOGUS_UNKNOWN_CODE"), Count: 4},
			{Code: proto.VoiceLintObservationCodeREDUNDANTURLID, Count: 0},
			{Code: "", Count: 3},
		},
	}
	raw, err := nullableLintHits(in)
	if err != nil {
		t.Fatalf("nullableLintHits: %v", err)
	}
	b, ok := raw.([]byte)
	if !ok || bytes.Contains(b, []byte(`\u0000`)) || bytes.Contains(b, []byte{0}) {
		t.Fatalf("nullableLintHits output kept NUL: %q", string(b))
	}
	var got proto.VoiceLintReport
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Lang != proto.VoiceLintLangZh || len(got.Observations) != 2 ||
		got.Observations[0].Code != proto.VoiceLintObservationCodeBAREMRREF ||
		got.Observations[0].Count != 1 ||
		got.Observations[1].Code != proto.VoiceLintObservationCodeBARENUMERICID ||
		got.Observations[1].Count != 5 {
		t.Fatalf("sanitized observations = %+v", got)
	}

	// Observation-only report without Lang still serializes rather than dropping to NULL.
	obsOnlyRaw, err := nullableLintHits(&proto.VoiceLintReport{
		Observations: []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBAREMRREF, Count: 1},
		},
	})
	if err != nil || obsOnlyRaw == nil {
		t.Fatalf("observation-only report = (%v, %v), want non-nil JSON", obsOnlyRaw, err)
	}
	// Report containing only bogus/invalid observations and empty lang normalizes to NULL.
	if emptyObs, err := nullableLintHits(&proto.VoiceLintReport{
		Observations: []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBAREMRREF, Count: 0},
			{Code: proto.VoiceLintObservationCode("UNKNOWN_FUTURE"), Count: 2},
		},
	}); err != nil || emptyObs != nil {
		t.Fatalf("invalid-only observations = (%v, %v), want (nil, nil)", emptyObs, err)
	}
}

func TestSentAsUserLintHitsNULSanitizationAndMalformedReadFailOpen(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	// 1. NUL bytes and invalid UTF-8 inside LintHits must be stripped before JSONB write (no SQLSTATE 22P05).
	dirtyID, err := d.RecordSentAsUser(ctx, SentAsUser{
		At:        at,
		Connector: "lark-failopen",
		Action:    "message_send",
		Text:      "clean send",
		LintHits: &proto.VoiceLintReport{
			Lang: proto.VoiceLintLangZh,
			HardBlocks: []proto.VoiceLintHardBlock{{
				Code:         proto.VoiceLintHardBlockCodePOLARITYFLIP,
				Msg:          "msg\x00clean\xff",
				SourceClause: "src\x00a\xfe",
				OutClause:    "out\x00b\xff",
			}},
			SoftHints: []proto.VoiceLintSoftHint{{
				Code: proto.VoiceLintSoftHintCodeEMOJI,
				Msg:  "hint\x00c",
			}},
			AutoFixes: []proto.VoiceAutoFixCode{proto.VoiceAutoFixCode("trailing_\x00period")},
		},
	})
	if err != nil {
		t.Fatalf("RecordSentAsUser with NUL in lint_hits failed: %v", err)
	}
	dirtyRow, ok, err := d.SentAsUserByID(ctx, dirtyID)
	if err != nil || !ok || dirtyRow.LintHits == nil {
		t.Fatalf("read back sanitized row: ok=%v err=%v row=%+v", ok, err, dirtyRow)
	}
	if dirtyRow.LintHits.HardBlocks[0].Msg != "msgclean" ||
		dirtyRow.LintHits.HardBlocks[0].SourceClause != "srca" ||
		dirtyRow.LintHits.HardBlocks[0].OutClause != "outb" ||
		dirtyRow.LintHits.SoftHints[0].Msg != "hintc" ||
		dirtyRow.LintHits.AutoFixes[0] != proto.VoiceAutoFixCodeTrailingPeriod {
		t.Fatalf("sanitized round-trip mismatch: %+v", dirtyRow.LintHits)
	}

	// 2. Malformed JSONB lint_hits and empty '{}' must fail open to LintHits == nil without breaking queries.
	var badID, emptyObjID int64
	if err := d.pool.QueryRow(ctx, `INSERT INTO sent_as_user (at, connector, action, text, lint_hits)
		VALUES ($1, 'lark-failopen', 'message_send', 'malformed', '{"hard_blocks":"bad"}'::jsonb) RETURNING id`,
		at.Add(time.Minute)).Scan(&badID); err != nil {
		t.Fatalf("insert malformed lint_hits row: %v", err)
	}
	if err := d.pool.QueryRow(ctx, `INSERT INTO sent_as_user (at, connector, action, text, lint_hits)
		VALUES ($1, 'lark-failopen', 'message_send', 'empty-obj', '{}'::jsonb) RETURNING id`,
		at.Add(2*time.Minute)).Scan(&emptyObjID); err != nil {
		t.Fatalf("insert empty-object lint_hits row: %v", err)
	}

	for name, id := range map[string]int64{"malformed": badID, "empty-obj": emptyObjID} {
		row, ok, err := d.SentAsUserByID(ctx, id)
		if err != nil || !ok || row.LintHits != nil {
			t.Fatalf("SentAsUserByID(%s): ok=%v err=%v lint_hits=%+v", name, ok, err, row.LintHits)
		}
	}

	listed, _, err := d.SentAsUsers(ctx, 0, 10, "lark-failopen")
	if err != nil || len(listed) != 3 {
		t.Fatalf("SentAsUsers with malformed sibling: len=%d err=%v", len(listed), err)
	}
	if listed[0].ID != emptyObjID || listed[0].LintHits != nil ||
		listed[1].ID != badID || listed[1].LintHits != nil ||
		listed[2].ID != dirtyID || listed[2].LintHits == nil {
		t.Fatalf("SentAsUsers rows = %+v", listed)
	}

	archived, err := d.SentAsUsersForArchive(ctx, "lark-failopen", at.Add(-time.Minute), at.Add(5*time.Minute))
	if err != nil || len(archived) != 3 {
		t.Fatalf("SentAsUsersForArchive with malformed sibling: len=%d err=%v", len(archived), err)
	}
	if archived[0].ID != dirtyID || archived[0].LintHits == nil ||
		archived[1].ID != badID || archived[1].LintHits != nil ||
		archived[2].ID != emptyObjID || archived[2].LintHits != nil {
		t.Fatalf("SentAsUsersForArchive rows = %+v", archived)
	}
}

func TestQuerySendFactsLarkPrimaryAccountOneAndIsolation(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	record := func(connector, targetJSON, text string, offset time.Duration) int64 {
		t.Helper()
		id, err := d.RecordSentAsUser(ctx, SentAsUser{
			At:         now.Add(offset),
			Connector:  connector,
			Action:     "message_send",
			Target:     json.RawMessage(targetJSON),
			Text:       text,
			LetThrough: json.RawMessage(`{"outcome":"sent"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	idEmpty := record("lark", `{"chat":"oc_acct_test"}`, "empty https://tracker.example.com/item?id=empty", -4*time.Minute)
	idDefault := record("larkcli", `{"chat":"oc_acct_test","account_scope":"default"}`, "default https://tracker.example.com/item?id=default", -3*time.Minute)
	idAcct1 := record("lark", `{"chat":"oc_acct_test","account":"1"}`, "primary1 https://tracker.example.com/item?id=acct1", -2*time.Minute)
	idAcct2 := record("lark", `{"chat":"oc_acct_test","account":"2"}`, "secondary2 https://tracker.example.com/item?id=acct2", -1*time.Minute)
	idMailDefault := record("mail", `{"chat":"thread-1","account_scope":"default"}`, "maildef https://tracker.example.com/mail?id=def", -2*time.Minute)
	idMailAcct1 := record("mail", `{"chat":"thread-1","account":"1"}`, "mail1 https://tracker.example.com/mail?id=1", -1*time.Minute)

	// 1. Default Lark lookup (AccountScope="1", AllowDefaultAccount=true) includes "", "default", and "1",
	//    while strictly excluding secondary account "2".
	larkDefaultRows, err := d.QuerySendFacts(ctx, SendFactQuery{
		AccountScope:    "1",
		Since:           now.Add(-time.Hour),
		DeliveredOnly:   true,
		ExcludeRecalled: true,
		NewestFirst:     true,
		Limit:           20,
		Targets: []SendFactTargetFilter{
			{Connector: "lark", Target: "oc_acct_test", AccountScope: "1", AllowDefaultAccount: true},
			{Connector: "larkcli", Target: "oc_acct_test", AccountScope: "1", AllowDefaultAccount: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var gotLarkIDs []int64
	for _, r := range larkDefaultRows {
		gotLarkIDs = append(gotLarkIDs, r.ID)
	}
	if want := []int64{idEmpty, idDefault, idAcct1}; !slices.Equal(gotLarkIDs, want) {
		t.Fatalf("Lark default+primary1 IDs = %v, want %v (must exclude acct2=%d)", gotLarkIDs, want, idAcct2)
	}

	// 2. Explicit secondary Lark account ("2", AllowDefaultAccount=false) sees ONLY "2".
	larkAcct2Rows, err := d.QuerySendFacts(ctx, SendFactQuery{
		AccountScope:    "2",
		Since:           now.Add(-time.Hour),
		DeliveredOnly:   true,
		ExcludeRecalled: true,
		Targets: []SendFactTargetFilter{
			{Connector: "lark", Target: "oc_acct_test", AccountScope: "2", AllowDefaultAccount: false},
			{Connector: "larkcli", Target: "oc_acct_test", AccountScope: "2", AllowDefaultAccount: false},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(larkAcct2Rows) != 1 || larkAcct2Rows[0].ID != idAcct2 {
		t.Fatalf("Lark acct2 rows = %+v, want only ID=%d", larkAcct2Rows, idAcct2)
	}

	// 3. Default non-Lark lookup (AccountScope="default", AllowDefaultAccount=true) includes ONLY ""/"default" (NOT "1").
	mailDefaultRows, err := d.QuerySendFacts(ctx, SendFactQuery{
		AccountScope:    "default",
		Since:           now.Add(-time.Hour),
		DeliveredOnly:   true,
		ExcludeRecalled: true,
		Targets: []SendFactTargetFilter{
			{Connector: "mail", Target: "thread-1", AccountScope: "default", AllowDefaultAccount: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(mailDefaultRows) != 1 || mailDefaultRows[0].ID != idMailDefault {
		t.Fatalf("mail default rows = %+v, want only ID=%d (must exclude mail acct1=%d)", mailDefaultRows, idMailDefault, idMailAcct1)
	}
}
