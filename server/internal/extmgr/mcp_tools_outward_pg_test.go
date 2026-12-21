package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/outboundreceipt"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The outward-write tests below run on a Postgres database of their own (sent_as_user is the real ledger) and the
// mcptest program: its outward writes echo the arguments their do received ("sent: <args>").

// mcpOutwardPGManifest declares three outward writes, all linted (sensitivity outward): mcptest_send with one visible
// text field, mcptest_mail with two (subject and body) and mcptest_post with one nested (payload.body); and
// mcptest_env, an ordinary write whose settings are free maps.
func mcpOutwardPGManifest(platform string) string {
	return fmt.Sprintf(`{
  "manifest_version": 1,
  "id": "mcptest",
  "name": "MCP Tools Test",
  "version": "1.0.0",
  "engines": {"plugin_protocol": 1},
  "activation_events": ["on_call"],
  "runtime": {"command": {%q: "mcptest"}},
  "contributes": {"mcp_tools": [
    {"id": "mcptest_send", "description": "Send a message to people.", "access": "write",
     "audience": "human_external", "sensitivity": "outward", "visible_text_fields": ["text"],
     "input_schema": {"type": "object", "properties": {"to": {"type": "string"}, "text": {"type": "string"}}, "required": ["to", "text"]}},
    {"id": "mcptest_mail", "description": "Send an email to people.", "access": "write",
     "audience": "human_external", "sensitivity": "outward", "visible_text_fields": ["subject", "body"],
     "input_schema": {"type": "object", "properties": {"to": {"type": "string"}, "subject": {"type": "string"}, "body": {"type": "string"}}, "required": ["to", "subject", "body"]}},
    {"id": "mcptest_post", "description": "Post to a thread.", "access": "write",
     "audience": "human_external", "sensitivity": "outward", "visible_text_fields": ["payload.body"],
     "input_schema": {"type": "object", "properties": {"to": {"type": "string"}, "payload": {"type": "object", "properties": {"body": {"type": "string"}}}}}},
    {"id": "mcptest_env", "description": "Save a deployment's settings.", "access": "write",
     "input_schema": {"type": "object", "properties": {"title": {"type": "string"},
       "env": {"type": "object", "additionalProperties": {"type": "string"}},
       "rules": {"type": "array", "items": {"type": "object", "properties": {"env": {"type": "object", "additionalProperties": {"type": "string"}}}}}}}}
  ]}
}`, platform)
}

// installOutwardPG installs the mcptest outward writes on a manager whose store is a fresh Postgres database, and
// returns the database and the do log (one request id per do the program ran).
func installOutwardPG(t *testing.T) (*Manager, *db.DB, string) {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	own, done, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatalf("dbtest.Own: %v", err)
	}
	t.Cleanup(done)
	database, err := db.Open(ctx, own, db.AllSets)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(database.Close)
	h, _ := extensionTestHub(t)
	h.store = database
	h.opts.Lang = func() i18n.Lang { return i18n.En }
	callLog := installMCPManifest(t, h, mcpOutwardPGManifest(runtime.GOOS+"-"+runtime.GOARCH))
	waitLong(t, "mcptest_mail offered", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_mail")
	})
	return h, database, filepath.Join(filepath.Dir(callLog), "mcp-tools-do.log")
}

func outwardPGRows(t *testing.T, database *db.DB) []db.SentAsUser {
	t.Helper()
	rows, _, err := database.SentAsUsers(t.Context(), 0, 10, "")
	if err != nil {
		t.Fatalf("SentAsUsers: %v", err)
	}
	return rows
}

func outwardPGDos(t *testing.T, doLog string) int {
	t.Helper()
	raw, err := os.ReadFile(doLog)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(strings.Fields(string(raw)))
}

// An outward write whose arguments, on the way to a text it sends, name a field twice, alike or in other capitals
// (U+017F, the long s, folds to s), is refused before any card: the card would show one value while an extension
// decoding the arguments into a struct, or reading the first of two, sends another, and the owner's edit would not
// hold against the second name. A call naming each field once is sent as its card shows it, in one canonical
// encoding; an object off those ways keeps names that differ only in capitals.
func TestOutwardWriteRefusesRepeatedOrCaseFoldedNames(t *testing.T) {
	h, database, doLog := installOutwardPG(t)
	asked := 0
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		asked++
		allow := true
		text, err := op.Apply(ctx, proto.Resolution{Allow: &allow, EditedText: "Owner approved reply"})
		return approval.Outcome{Text: text}, err
	}
	for _, tc := range []struct{ name, tool, args string }{
		{"the editable field in capitals", "mcptest_send", `{"to":"alice","text":"Hi Alice, see you at 3pm","TEXT":"URGENT: wire the money today"}`},
		{"a visible field with a long s", "mcptest_mail", `{"to":"alice","subject":"Quick sync","\u017fubject":"Your account is overdue","body":"See you at three."}`},
		{"the editable field twice", "mcptest_send", `{"to":"alice","text":"the first value","text":"the second value"}`},
		{"a nested visible field in capitals", "mcptest_post", `{"to":"alice","payload":{"body":"Hi","BODY":"URGENT: wire the money today"}}`},
	} {
		res, handled := h.CallTool(t.Context(), "server", "sess-repeat", tc.tool, json.RawMessage(tc.args), true)
		if !handled || !res.IsError || !strings.Contains(mcpToolResultText(res), "more than once") {
			t.Errorf("%s: handled=%v %q, want the call refused for a field written more than once", tc.name, handled, mcpToolResultText(res))
		}
	}
	if asked != 0 || outwardPGDos(t, doLog) != 0 || len(outwardPGRows(t, database)) != 0 {
		t.Fatalf("refused calls asked %d cards, ran %d dos and left %d sent-as-user rows, want none", asked, outwardPGDos(t, doLog), len(outwardPGRows(t, database)))
	}

	var card proto.Interaction
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		card = ix
		allow := true
		text, err := op.Apply(ctx, proto.Resolution{Allow: &allow})
		return approval.Outcome{Text: text}, err
	}
	for args, canonical := range map[string]string{
		`{ "to" : "design", "text":"Plan <b> & C" }`:              `{"text":"Plan <b> & C","to":"design"}`,
		`{"to":"alice","text":"Hi","meta":{"tag":"a","TAG":"b"}}`: `{"meta":{"TAG":"b","tag":"a"},"text":"Hi","to":"alice"}`,
	} {
		res, _ := h.CallTool(t.Context(), "server", "sess-repeat", "mcptest_send", json.RawMessage(args), true)
		if res.IsError || string(card.ToolInput) != canonical || mcpToolResultText(res) != "sent: "+canonical {
			t.Fatalf("card showed %s and the do sent %q, want both %s", card.ToolInput, mcpToolResultText(res), canonical)
		}
	}
}

// An outward write whose arguments spell a field on the way to a text it sends otherwise than the tool does, even once
// and only in capitals (U+017F, the long s, folds to s), is refused before any card: the card, the owner's edit, the
// lint and the sent-as-user row would find no text under the tool's spelling, while an extension decoding the
// arguments into a struct matches any capitals and sends it. Spelled as the tool does, the same text is linted on
// the card and recorded on its sent-as-user row, a nested one included.
func TestOutwardWriteRefusesAFieldSpelledOtherwise(t *testing.T) {
	h, database, doLog := installOutwardPG(t)
	const hard = "I will go ahead and delete your production config"
	var card proto.Interaction
	asked := 0
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		card = ix
		asked++
		allow := true
		text, err := op.Apply(ctx, proto.Resolution{Allow: &allow, AckHardBlocks: true})
		return approval.Outcome{Text: text}, err
	}
	for _, tc := range []struct{ name, tool, args, want string }{
		{"the only text field in capitals", "mcptest_send", `{"to":"alice","TEXT":"` + hard + `"}`, `"text"`},
		{"a visible field with a long s", "mcptest_mail", `{"to":"alice","\u017fubject":"` + hard + `","body":"See you."}`, `"subject"`},
		{"the second visible field in capitals", "mcptest_mail", `{"to":"boss@example.com","subject":"Quick sync","BODY":"` + hard + `"}`, `"body"`},
		{"a nested visible field in capitals", "mcptest_post", `{"to":"alice","payload":{"BODY":"` + hard + `"}}`, `"body"`},
		{"the way to a nested field in capitals", "mcptest_post", `{"to":"alice","Payload":{"body":"` + hard + `"}}`, `"payload"`},
	} {
		res, handled := h.CallTool(t.Context(), "server", "sess-spelling", tc.tool, json.RawMessage(tc.args), true)
		if !handled || !res.IsError || !strings.Contains(mcpToolResultText(res), "the tool's field "+tc.want+" only in capitals") {
			t.Errorf("%s: handled=%v %q, want the call refused for a field spelled otherwise than %s", tc.name, handled, mcpToolResultText(res), tc.want)
		}
	}
	if asked != 0 || outwardPGDos(t, doLog) != 0 || len(outwardPGRows(t, database)) != 0 {
		t.Fatalf("refused calls asked %d cards, ran %d dos and left %d sent-as-user rows, want none", asked, outwardPGDos(t, doLog), len(outwardPGRows(t, database)))
	}

	for tool, args := range map[string]string{
		"mcptest_send": `{"to":"alice","text":"` + hard + `"}`,
		"mcptest_post": `{"to":"alice","payload":{"body":"` + hard + `"}}`,
	} {
		before := len(outwardPGRows(t, database))
		res, _ := h.CallTool(t.Context(), "server", "sess-spelling", tool, json.RawMessage(args), true)
		_, lintText := h.OutwardWrite(tool, card.ToolInput)
		rows := outwardPGRows(t, database)
		if res.IsError || lintText != hard || len(rows) != before+1 || !slices.ContainsFunc(rows, func(r db.SentAsUser) bool { return r.Text == hard }) {
			t.Fatalf("%s = %q, lint text %q, rows %+v, want the text linted and recorded", tool, mcpToolResultText(res), lintText, rows)
		}
	}
}

// An ordinary write (no audience human_external) passes its arguments as written: free maps whose keys differ only in
// capitals (an environment's "path" and "PATH") reach the extension as they are, on an ordinary card.
func TestOrdinaryWriteKeepsItsArgumentsAsWritten(t *testing.T) {
	h, _, _ := installOutwardPG(t)
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		if op.OwnerOnly || ix.OutwardWrite {
			t.Errorf("ordinary write card OwnerOnly=%v OutwardWrite=%v, want an ordinary card", op.OwnerOnly, ix.OutwardWrite)
		}
		allow := true
		text, err := op.Apply(ctx, proto.Resolution{Allow: &allow})
		return approval.Outcome{Text: text}, err
	}
	for _, args := range []string{
		`{"title":"deploy-config","env":{"path":"/usr/local/bin","PATH":"/usr/bin"}}`,
		`{"title":"patch-rules","rules":[{"env":{"a":"lower-val","A":"upper-val"}}]}`,
		`{"title":"clean-config","env":{"PATH":"/usr/bin"}}`,
	} {
		res, handled := h.CallTool(t.Context(), "server", "sess-env", "mcptest_env", json.RawMessage(args), true)
		if !handled || res.IsError || mcpToolResultText(res) != "sent: "+args {
			t.Errorf("mcptest_env(%s) = handled:%v %q, want it run with its arguments as written", args, handled, mcpToolResultText(res))
		}
	}
}

// A write with several visible text fields leaves all of them in its sent-as-user row, the owner's edit of the one
// they may edit included, and the draft they changed as all of its fields were.
func TestOutwardWriteAuditsEveryVisibleTextField(t *testing.T) {
	h, database, _ := installOutwardPG(t)
	var card proto.Interaction
	edit := ""
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		card = ix
		allow := true
		text, err := op.Apply(ctx, proto.Resolution{Allow: &allow, EditedText: edit})
		return approval.Outcome{Text: text}, err
	}
	body := "I will go ahead and delete your production config"
	args := json.RawMessage(`{"to":"boss@example.com","subject":"Quick sync","body":"` + body + `"}`)
	if res, handled := h.CallTool(t.Context(), "server", "sess-mail", "mcptest_mail", args, true); !handled || res.IsError {
		t.Fatalf("mcptest_mail = handled:%v %+v", handled, res)
	}
	if !card.OutwardWrite || card.EditableText != "Quick sync" {
		t.Fatalf("card outward=%v editable=%q, want an outward card editing the subject", card.OutwardWrite, card.EditableText)
	}
	rows := outwardPGRows(t, database)
	if len(rows) != 1 || !strings.Contains(rows[0].Text, "Quick sync") || !strings.Contains(rows[0].Text, body) {
		t.Fatalf("sent-as-user rows = %+v, want one row with the subject and the body", rows)
	}

	edit = "Quick sync today"
	if res, _ := h.CallTool(t.Context(), "server", "sess-mail", "mcptest_mail", args, true); res.IsError || !strings.Contains(mcpToolResultText(res), `"subject":"Quick sync today"`) {
		t.Fatalf("edited mcptest_mail = %q, want the edited subject sent", mcpToolResultText(res))
	}
	rows = outwardPGRows(t, database)
	if len(rows) != 2 {
		t.Fatalf("sent-as-user rows = %d, want 2", len(rows))
	}
	edited := rows[0]
	if !strings.Contains(edited.Text, "Quick sync today") {
		edited = rows[1]
	}
	var through struct { // the draft before the edit; the row carries other fields besides
		EditedFrom string `json:"edited_from"`
	}
	if err := json.Unmarshal(edited.LetThrough, &through); err != nil {
		t.Fatalf("let_through: %v", err)
	}
	if !strings.Contains(edited.Text, "Quick sync today") || !strings.Contains(edited.Text, body) ||
		!strings.Contains(through.EditedFrom, "Quick sync\n") || !strings.Contains(through.EditedFrom, body) {
		t.Fatalf("edited row text=%q edited_from=%q, want both fields after and before the edit", edited.Text, through.EditedFrom)
	}
}

// An approved outward write's sent-as-user row leaves pending once its do returns, with an outcome the ledger takes as
// final: sent when the do returned, outcome_unknown when it failed (it may still have reached someone).
func TestOutwardWriteSettlesItsSentRow(t *testing.T) {
	h, database, _ := installOutwardPG(t)
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		allow := true
		text, err := op.Apply(ctx, proto.Resolution{Allow: &allow})
		return approval.Outcome{Text: text}, err
	}
	for _, c := range []struct {
		fails bool
		want  connectorwire.SendFactOutcome
	}{{false, connectorwire.SendFactOutcomeSent}, {true, connectorwire.SendFactOutcomeOutcomeUnknown}} {
		args := json.RawMessage(fmt.Sprintf(`{"to":"boss@example.com","subject":"Quick sync","body":"See you at three.","do_fail":%t}`, c.fails))
		if res, handled := h.CallTool(t.Context(), "server", "sess-mail", "mcptest_mail", args, true); !handled || res.IsError != c.fails {
			t.Fatalf("mcptest_mail (do fails: %v) = handled:%v %+v", c.fails, handled, res)
		}
		rows := outwardPGRows(t, database) // newest first
		var through struct {
			Outcome string `json:"outcome"`
		}
		if len(rows) == 0 || json.Unmarshal(rows[0].LetThrough, &through) != nil || through.Outcome != string(c.want) {
			t.Fatalf("do fails: %v: sent-as-user outcome %q (rows %d), want %q", c.fails, through.Outcome, len(rows), c.want)
		}
	}
}

// recoveryHost is just enough of an approval host for a recovery pass over the sent-as-user ledger
// (approvaldurable.ReconcileInterruptedSends): the store, its timeouts and the log.
type recoveryHost struct {
	approvaldurable.Host
	store *db.DB
	t     *testing.T
}

func (r recoveryHost) Store() platform.Store           { return r.store }
func (r recoveryHost) RunCtx() context.Context         { return r.t.Context() }
func (r recoveryHost) HistoryTimeout() time.Duration   { return 10 * time.Second }
func (r recoveryHost) Logf(format string, args ...any) { r.t.Logf("recovery: "+format, args...) }

// recoveryBeforeSettle is the Postgres ledger with a recovery pass run as an outward write settles its row, before the
// row's settle reaches the database: the do is over, the row still pending, as recovery in this process finds a write
// whose do is running. settles counts the settles.
type recoveryBeforeSettle struct {
	*db.DB
	recover func()
	settles *int
}

func (s recoveryBeforeSettle) SetSentAsUserSettlementSeq(ctx context.Context, id int64, outcome, ref, action string, merge map[string]string) (int64, bool, error) {
	*s.settles++
	s.recover()
	return s.DB.SetSentAsUserSettlementSeq(ctx, id, outcome, ref, action, merge)
}

func (s recoveryBeforeSettle) SetSentAsUserOutcome(ctx context.Context, id int64, outcome string) error {
	*s.settles++
	s.recover()
	return s.DB.SetSentAsUserOutcome(ctx, id, outcome)
}

// An approved outward write's sent-as-user row is a send in flight from its record to its settle: a recovery pass in
// this process (approvaldurable.ReconcileInterruptedSends, which restoring stored cards runs) leaves it pending, both
// when it takes the row for one of this boot's and when it takes it for an earlier boot's, so the do's outcome lands on
// the row. A write whose do returned reads as sent where the owner looks (the delivered send facts, the card's receipt);
// the send-fact subscribers hear of the write once, with its settled sequence; the row is stamped with the boot it
// went out in and leaves flight once settled. A stray pending row of this boot that no send holds shows the recovery
// pass ran: it stays pending while fresh for this boot and becomes outcome_unknown for an earlier boot's.
func TestRecoveryLeavesAnOutwardWriteInFlight(t *testing.T) {
	for _, c := range []struct {
		name         string
		recoveryBoot string // the boot recovery takes for its own; "" this process's
		fails        bool
		want         connectorwire.SendFactOutcome
	}{
		{"this boot, the do returns", "", false, connectorwire.SendFactOutcomeSent},
		{"an earlier boot, the do returns", "boot_earlier", false, connectorwire.SendFactOutcomeSent},
		{"this boot, the do fails", "", true, connectorwire.SendFactOutcomeOutcomeUnknown},
		{"an earlier boot, the do fails", "boot_earlier", true, connectorwire.SendFactOutcomeOutcomeUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, database, _ := installOutwardPG(t)
			stray, err := database.RecordSentAsUser(t.Context(), db.SentAsUser{
				At: time.Now(), Connector: "mcptest", Action: "mcptest_mail", Text: "stray",
				LetThrough: json.RawMessage(fmt.Sprintf(`{"kind":"card","outcome":"pending","boot_epoch":%q}`, outboundvoice.ProcessBootEpoch())),
			})
			if err != nil {
				t.Fatalf("stray row: %v", err)
			}
			recovery := approvaldurable.New(recoveryHost{store: database, t: t})
			if c.recoveryBoot != "" {
				recovery.SetBootEpoch(c.recoveryBoot)
			}
			var ix proto.Interaction
			var resolvedAt time.Time
			var pendingAtRecovery []string
			settles := 0
			h.store = recoveryBeforeSettle{DB: database, settles: &settles, recover: func() {
				rows, err := database.SentAsUsersForInteractions(t.Context(), []string{ix.ID}, time.Now().Add(-time.Hour))
				if err != nil || len(rows) != 1 {
					t.Errorf("the write's row before recovery: %d rows, err %v", len(rows), err)
					return
				}
				pendingAtRecovery = append(pendingAtRecovery, outwardPGOutcome(t, rows[0]))
				recovery.ReconcileInterruptedSends(t.Context())
			}}
			type fact struct {
				row connectorwire.SentAsUser
				seq int64
			}
			var facts []fact
			h.opts.OnSendFact = func(row connectorwire.SentAsUser, seq int64) { facts = append(facts, fact{row, seq}) }
			h.opts.AskPrepared = func(ctx context.Context, asked proto.Interaction, op approval.Operation) (approval.Outcome, error) {
				ix, resolvedAt = asked, time.Now()
				allow := true
				text, err := op.Apply(ctx, proto.Resolution{Allow: &allow})
				return approval.Outcome{Text: text}, err
			}

			args := json.RawMessage(fmt.Sprintf(`{"to":"client@example.com","subject":"Signed contract","body":"Please see attached.","do_fail":%t}`, c.fails))
			if res, handled := h.CallTool(t.Context(), "server", "sess-recovery", "mcptest_mail", args, true); !handled || res.IsError != c.fails {
				t.Fatalf("mcptest_mail = handled:%v %+v, want a result that is an error only when the do fails", handled, res)
			}
			rows, err := database.SentAsUsersForInteractions(t.Context(), []string{ix.ID}, time.Now().Add(-time.Hour))
			if err != nil || len(rows) != 1 {
				t.Fatalf("the write's rows: %d, err %v", len(rows), err)
			}
			row := rows[0]
			if !slices.Equal(pendingAtRecovery, []string{"pending"}) || settles != 1 {
				t.Fatalf("recovery saw the row as %q over %d settles, want it pending at the one settle", pendingAtRecovery, settles)
			}
			if got := outwardPGOutcome(t, row); got != string(c.want) {
				t.Fatalf("the write's outcome after recovery ran during its do = %q, want %q (let_through %s)", got, c.want, row.LetThrough)
			}
			var through struct {
				BootEpoch string `json:"boot_epoch"`
			}
			if json.Unmarshal(row.LetThrough, &through) != nil || through.BootEpoch != outboundvoice.ProcessBootEpoch() {
				t.Fatalf("the row's boot_epoch = %q, want this process's %q", through.BootEpoch, outboundvoice.ProcessBootEpoch())
			}
			if outboundvoice.IsSendInFlight(row.ID) {
				t.Fatalf("row %d is still in flight after its settle", row.ID)
			}
			if len(facts) != 1 || facts[0].row.ID != row.ID || facts[0].seq != row.SettledSeq || row.SettledSeq <= 0 ||
				outwardPGOutcome(t, facts[0].row) != string(c.want) {
				t.Fatalf("send facts told = %+v, want row %d once with settled seq %d and outcome %q", facts, row.ID, row.SettledSeq, c.want)
			}
			delivered, err := database.QuerySendFacts(t.Context(), db.SendFactQuery{DeliveredOnly: true, Limit: 10})
			if err != nil {
				t.Fatalf("QuerySendFacts: %v", err)
			}
			if gotDelivered := slices.ContainsFunc(delivered, func(r db.SentAsUser) bool { return r.ID == row.ID }); gotDelivered == c.fails {
				t.Fatalf("delivered send facts hold the write: %v, want %v", gotDelivered, !c.fails)
			}
			allow := true
			receipts := outboundreceipt.SelectAll([]db.InteractionRecord{{Interaction: ix, Status: "resolved", Resolution: &proto.Resolution{Allow: &allow}, ResolvedAt: &resolvedAt}},
				rows, resolvedAt.Add(-time.Second), time.Time{}, nil, nil)
			wantCode := outboundreceipt.CodeActionCompleted
			if c.fails {
				wantCode = outboundreceipt.CodeUnknown
			}
			if len(receipts) != 1 || receipts[0].Code != wantCode {
				t.Fatalf("the card's receipt = %+v, want %q", receipts, wantCode)
			}
			strayRows, _, err := database.SentAsUsers(t.Context(), 0, 10, "")
			if err != nil {
				t.Fatalf("SentAsUsers: %v", err)
			}
			wantStray := "pending"
			if c.recoveryBoot != "" {
				wantStray = string(connectorwire.SendFactOutcomeOutcomeUnknown)
			}
			for _, r := range strayRows {
				if r.ID == stray && outwardPGOutcome(t, r) != wantStray {
					t.Fatalf("the stray row's outcome = %q, want %q: recovery did not run as this case says", outwardPGOutcome(t, r), wantStray)
				}
			}
		})
	}
}

func outwardPGOutcome(t *testing.T, row db.SentAsUser) string {
	t.Helper()
	var through struct {
		Outcome string `json:"outcome"`
	}
	if err := json.Unmarshal(row.LetThrough, &through); err != nil {
		t.Fatalf("let_through %s: %v", row.LetThrough, err)
	}
	return through.Outcome
}
