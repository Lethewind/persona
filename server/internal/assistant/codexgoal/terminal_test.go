package codexgoal

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestClassifyCodexGoalFailureCode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply assistantwire.GoalSyncReply
		err   error
		want  assistantwire.GoalSyncErrorCode
	}{
		{"node code wins", assistantwire.GoalSyncReply{Code: assistantwire.GoalSyncErrorThreadMissing}, nil, assistantwire.GoalSyncErrorThreadMissing},
		{"chinese finished", assistantwire.GoalSyncReply{Error: "电脑上这个 Agent 的终端已经结束，这次什么都没输入"}, nil, assistantwire.GoalSyncErrorTerminalFinished},
		{"english finished", assistantwire.GoalSyncReply{Error: "terminal finished"}, nil, assistantwire.GoalSyncErrorTerminalFinished},
		{"thread missing text", assistantwire.GoalSyncReply{Error: "thread 01a24183 not found"}, nil, assistantwire.GoalSyncErrorThreadMissing},
		{"no goal text", assistantwire.GoalSyncReply{Error: "no goal exists"}, nil, assistantwire.GoalSyncErrorNoGoal},
		{"manager timeout transient", assistantwire.GoalSyncReply{}, context.DeadlineExceeded, ""},
		{"busy transient", assistantwire.GoalSyncReply{Error: "another message is being typed"}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := FailureCode(tc.reply, tc.err); got != tc.want {
				t.Fatalf("classify = %q, want %q", got, tc.want)
			}
		})
	}
}

// legacyRecord is the record as #30083 declared it in the assistant root package (codexGoalTerminalRecord), kept to
// prove the document's bytes did not change with the move.
type legacyRecord struct {
	Code        assistantwire.GoalSyncErrorCode `json:"code"`
	Detail      string                          `json:"detail,omitempty"`
	Generation  string                          `json:"generation,omitempty"`
	Incarnation string                          `json:"incarnation,omitempty"`
	At          time.Time                       `json:"at"`
	Alerted     bool                            `json:"alerted,omitempty"`
}

func TestRecordJSONMatchesTheRootPackagesRecord(t *testing.T) {
	at := time.Date(2026, 12, 12, 5, 6, 7, 123456789, time.UTC)
	cases := map[string]legacyRecord{
		"full":    {Code: assistantwire.GoalSyncErrorThreadMissing, Detail: "thread 01a2 not found", Generation: "g7", Incarnation: "2026-12-12T04:00:00Z", At: at, Alerted: true},
		"minimal": {Code: assistantwire.GoalSyncErrorNoGoal, At: at},
		"zero":    {},
	}
	legacy := map[string]legacyRecord{}
	moved := doc{}
	for k, r := range cases {
		legacy[k] = r
		moved[k] = record{code: r.Code, detail: r.Detail, generation: r.Generation, incarnation: r.Incarnation, at: r.At, alerted: r.Alerted}
	}
	want, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(moved)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("document bytes changed:\n got %s\nwant %s", got, want)
	}
	// A document the root package wrote reads back into the same records, and writes the same bytes again.
	var back doc
	if err := json.Unmarshal(want, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, moved) {
		t.Fatalf("read back %+v, want %+v", back, moved)
	}
	again, _ := json.Marshal(back)
	if string(again) != string(want) {
		t.Fatalf("rewritten bytes %s, want %s", again, want)
	}
}

// memStore keeps settings as JSON, as the manager's database does.
type memStore struct{ vals map[string][]byte }

func (m *memStore) Setting(_ context.Context, key string, out any) (bool, error) {
	raw, ok := m.vals[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (m *memStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if m.vals == nil {
		m.vals = map[string][]byte{}
	}
	m.vals[key] = raw
	return nil
}

func TestBookSuppressesAcrossARestartUntilTheIncarnationChanges(t *testing.T) {
	ctx, st, logf := context.Background(), &memStore{}, func(string, ...any) {}
	key := Key("box", "thread-1")
	var b Book
	if !b.Remember(ctx, st, logf, key, assistantwire.GoalSyncErrorTerminalFinished, "ended", "g1", "inc-1") {
		t.Fatal("the first terminal failure is not alertable")
	}
	if b.Remember(ctx, st, logf, key, assistantwire.GoalSyncErrorTerminalFinished, "ended again", "g2", "inc-1") {
		t.Fatal("the same terminal class alerted twice")
	}
	var restarted Book // a new process: the cache is empty, the document is in the store
	if !restarted.Suppressed(ctx, st, logf, key, "inc-1") {
		t.Fatal("a restart lost the suppression")
	}
	if restarted.Suppressed(ctx, st, logf, key, "inc-2") || restarted.Suppressed(ctx, st, logf, key, "inc-2") {
		t.Fatal("a reopened session stays suppressed")
	}
	restarted.Remember(ctx, st, logf, key, assistantwire.GoalSyncErrorNoGoal, "no goal", "g3", "")
	if !restarted.Suppressed(ctx, st, logf, key, "inc-3") {
		t.Fatal("a record without an incarnation was not kept")
	}
	if !(&Book{}).Suppressed(ctx, st, logf, key, "inc-3") || (&Book{}).Suppressed(ctx, st, logf, key, "inc-4") {
		t.Fatal("the record did not adopt the incarnation the node reported")
	}
	restarted.Clear(ctx, st, logf, key)
	if (&Book{}).Suppressed(ctx, st, logf, key, "") {
		t.Fatal("Clear left the record in the store")
	}
}

func TestPruneKeepsTheNewestRecords(t *testing.T) {
	d := doc{}
	start := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	for i := range docLimit + 3 {
		d[Key("m", strconv.Itoa(i))] = record{at: start.Add(time.Duration(i) * time.Minute)}
	}
	prune(d)
	if len(d) != docLimit {
		t.Fatalf("pruned to %d, want %d", len(d), docLimit)
	}
	for i := range 3 {
		if _, ok := d[Key("m", strconv.Itoa(i))]; ok {
			t.Fatalf("kept the old record %d", i)
		}
	}
}

func TestFailedRecordsOnlyTerminalClasses(t *testing.T) {
	ctx, st, logf := context.Background(), &memStore{}, func(string, ...any) {}
	var b Book
	key := Key("box", "thread-1")
	if code, terminal, alert := b.Failed(ctx, st, logf, key, assistantwire.GoalSyncReply{}, context.DeadlineExceeded, "timeout", "g1", ""); code != "" || terminal || !alert {
		t.Fatalf("transient failure = %q %v %v, want unrecorded and alerted", code, terminal, alert)
	}
	if b.Suppressed(ctx, st, logf, key, "") {
		t.Fatal("a transient failure was recorded")
	}
	finished := assistantwire.GoalSyncReply{Code: assistantwire.GoalSyncErrorTerminalFinished}
	if code, terminal, alert := b.Failed(ctx, st, logf, key, finished, nil, "ended", "g1", ""); code != assistantwire.GoalSyncErrorTerminalFinished || !terminal || !alert {
		t.Fatalf("first terminal failure = %q %v %v", code, terminal, alert)
	}
	if _, terminal, alert := b.Failed(ctx, st, logf, key, finished, nil, "ended", "g2", ""); !terminal || alert {
		t.Fatal("the same terminal episode alerted twice")
	}
	if !b.Suppressed(ctx, st, logf, key, "") {
		t.Fatal("a terminal failure was not recorded")
	}
}

func TestTerminalKeysSurviveJSONBAndLegacyMigration(t *testing.T) {
	ctx, st := context.Background(), &memStore{}
	logf := func(msg string, args ...any) { t.Fatalf(msg, args...) }
	old, key := "one\x00two", Key("one", "two")
	if Key("one\x00two", "three") == Key("one", "two\x00three") {
		t.Fatal("ambiguous session identity")
	}
	if err := st.PutSetting(ctx, SettingsKey, doc{
		old:      {at: time.Unix(1, 0), incarnation: "old"},
		key:      {at: time.Unix(2, 0), incarnation: "new"},
		"x\x00y": {incarnation: "other"},
	}); err != nil {
		t.Fatal(err)
	}
	var b Book
	if !b.Suppressed(ctx, st, logf, old, "new") || !b.Suppressed(ctx, st, logf, Key("x", "y"), "other") {
		t.Fatal("migration lost the latest suppression")
	}
	check := func() {
		var d doc
		if _, err := st.Setting(ctx, SettingsKey, &d); err != nil {
			t.Fatal(err)
		}
		for k := range d {
			if strings.ContainsRune(k, 0) {
				t.Fatal("unsafe persisted key")
			}
		}
	}
	check()
	b.Remember(ctx, st, logf, "a\x00b", assistantwire.GoalSyncErrorNoGoal, "", "", "")
	b.Remember(ctx, st, logf, Key("x\x00y", "z"), assistantwire.GoalSyncErrorNoGoal, "", "", "")
	check()
	if !(&Book{}).Suppressed(ctx, st, logf, Key("a", "b"), "") {
		t.Fatal("restart lost suppression")
	}
	b.Clear(ctx, st, logf, old)
	if (&Book{}).Suppressed(ctx, st, logf, key, "") {
		t.Fatal("legacy clear failed")
	}
}
