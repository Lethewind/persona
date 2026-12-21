//go:build !node_shard || node_runtime

package node

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

// runtimePushBudget is what a push of 300 sessions may allocate (TestRuntimeSessionsPushAllocatesOneList).
// 627,526 measured (666,020 before the rows' extras were read into a slice of their size, #4495); not checked with -race,
// whose instrumentation allocates.
const runtimePushBudget = 646_000

// runtimePush is a runtime.sessions push of rows sessions as the runtime SDK sends them (the fleet soak's machines: a
// title, a directory, a status, the last 200 characters said, a model), and a host with that runtime connected and no
// hub: what the push costs on its own.
func runtimePush(tb testing.TB, rows int) (*RuntimeHost, *runtimeConn, json.RawMessage) {
	tb.Helper()
	rh := testRuntimeHost(tb, "test", "")
	rh.logger = log.New(io.Discard, "", 0)
	h := rh.reg.add(nil)
	h.hello = runtimeHello{Runtime: "load", Name: "Load"}
	h.hello.Caps.Send = true
	h.ready = true
	text := strings.Repeat("the quick brown fox jumps over the lazy dog. ", 5)[:200]
	list := make([]map[string]any, rows)
	for i := range list {
		list[i] = map[string]any{"session_id": listID(i), "title": fmt.Sprintf("Task %d", i), "cwd": fmt.Sprintf("/work/project-%d", i%12),
			"status": "done", "updated_at": listT0.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano), "rev": 40 + i,
			"space_id": fmt.Sprintf("/work/project-%d", i%12), "space_name": fmt.Sprintf("project-%d", i%12), "last_text": text, "model": "load-model"}
	}
	params, err := json.Marshal(map[string]any{"sessions": list})
	if err != nil {
		tb.Fatal(err)
	}
	return rh, h, params
}

// BenchmarkRuntimeSessionsPush is one runtime.sessions push of 50 and of 300 sessions, its list replacing the last.
func BenchmarkRuntimeSessionsPush(b *testing.B) {
	for _, rows := range []int{50, 300} {
		b.Run(fmt.Sprint(rows), func(b *testing.B) {
			rh, h, params := runtimePush(b, rows)
			rh.event(h, "runtime.sessions", params)
			if got := len(rh.reg.appendSessions(nil)); got != rows {
				b.Fatalf("kept %d sessions, want %d", got, rows)
			}
			b.ReportAllocs()
			for b.Loop() {
				rh.event(h, "runtime.sessions", params)
			}
		})
	}
}

// A push of 300 sessions is decoded into one slice the size of the last list and kept in it (#2950, after #2826): it was
// the rows grown from nil while decoding, then copied by normalizeRuntimeSessions, 2,238,500 bytes. The bound is the
// cost measured with the change, plus 3%.
func TestRuntimeSessionsPushAllocatesOneList(t *testing.T) {
	rh, h, params := runtimePush(t, 300)
	rh.event(h, "runtime.sessions", params)
	if raceEnabled {
		t.Skip("race instrumentation allocates")
	}
	if per := bytesPerRun(20, func() { rh.event(h, "runtime.sessions", params) }); per > runtimePushBudget {
		t.Errorf("a push of 300 sessions allocates %.0f bytes, want at most %d", per, runtimePushBudget)
	}
}

// The list a push replaces is left as it was: the next push is decoded into an array of its own, so rows read before
// it (appendSessions, row) are never written under their reader.
func TestRuntimeSessionsPushKeepsTheLastList(t *testing.T) {
	rh, h, params := runtimePush(t, 3)
	rh.event(h, "runtime.sessions", params)
	last := h.sessions
	want := slices.Clone(last)
	rh.event(h, "runtime.sessions", json.RawMessage(`{"sessions":[{"session_id":"other-1","title":"x"},{"session_id":"bad id"}]}`))
	if !reflect.DeepEqual(last, want) {
		t.Errorf("the list replaced was written over: %+v", last[0])
	}
	if len(h.sessions) != 1 || h.sessions[0].SessionID != "other-1" || cap(h.sessions) > 2*len(h.sessions)+8 {
		t.Errorf("kept %d sessions (capacity %d), want other-1 alone", len(h.sessions), cap(h.sessions))
	}
	// Concurrent noteRuntimeWorking and markClosed must copy-on-write so callers reading list after takeSessionList never race.
	n := &Node{runtimes: rh.reg}
	for _, mutate := range []func(){func() { n.noteRuntimeWorking(h, "s-1", nil) }, func() { rh.reg.markClosed(h, "s-1") }} {
		list := []proto.Session{{SessionID: "s-1", Status: proto.StatusDone}, {SessionID: "s-2", Status: proto.StatusIdle}}
		rh.reg.takeSessionList(h, list, agyRowExtras{}, nil)
		var wg sync.WaitGroup
		wg.Go(mutate)
		wg.Go(func() {
			for i := range list {
				_, _, _ = list[i].SessionID, list[i].Status, list[i].UpdatedAt
			}
		})
		wg.Wait()
	}
}

// Reading resume_argv, transcript, earlier_transcripts, codex_thread and agy_conversation in one pass gives what
// reading them one at a time gives, also for a push where one of the fields has the wrong type and only the others read.
func TestRuntimeRowExtrasReadsAsEachAlone(t *testing.T) {
	const id, tr = `"0e000000-0000-4000-8000-000000000001"`, `"0e000000-0000-4000-8000-0000000000ff"`
	const e1, e2 = `"0e000000-0000-4000-8000-0000000000e1"`, `"0e000000-0000-4000-8000-0000000000e2"`
	const agyUpper = `"2586FBD7-0A15-45B4-88D9-C9900C30A2F1"`
	for _, params := range []string{
		`{"sessions":[{"session_id":` + id + `,"transcript":` + tr + `,"earlier_transcripts":[` + e1 + `,` + tr + `,"not an id",` + e1 + `,` + e2 + `]}]}`,
		`{"sessions":[{"session_id":` + id + `,"earlier_transcripts":[` + e1 + `]}]}`,
		`{"sessions":[{"session_id":` + id + `,"transcript":` + tr + `,"earlier_transcripts":` + e1 + `}]}`,
		`{"sessions":[{"session_id":` + id + `,"transcript":` + tr + `,"earlier_transcripts":[7]},{"session_id":"paseo-c1","transcript":` + e2 + `,"earlier_transcripts":[` + e1 + `]}]}`,
		`{"sessions":[{"session_id":` + id + `,"transcript":` + tr + `,"earlier_transcripts":null}]}`,
		`{"sessions":[{"session_id":` + id + `,"resume_argv":["pi","--resume"],"transcript":` + tr + `},{"session_id":"bad id","transcript":` + tr + `}]}`,
		`{"sessions":[{"session_id":` + id + `,"resume_argv":"pi","transcript":` + tr + `}]}`,
		`{"sessions":[{"session_id":` + id + `,"resume_argv":["pi"],"transcript":7}]}`,
		`{"sessions":[{"session_id":` + id + `,"resume_argv":["pi",""]},{"session_id":` + id + `,"resume_argv":["pi","x"]}]}`,
		`{"sessions":[{"session_id":"paseo-c1","codex_thread":` + tr + `},{"session_id":"bad id","codex_thread":` + tr + `},{"session_id":"paseo-c2","codex_thread":"not a thread"}]}`,
		`{"sessions":[{"session_id":"paseo-c1","codex_thread":7,"transcript":` + tr + `}]}`,
		`{"sessions":[{"session_id":"paseo-c1","codex_thread":` + tr + `,"resume_argv":"pi"}]}`,
		`{"sessions":[{"session_id":"paseo-a1","agy_conversation":` + agyUpper + `},{"session_id":"bad id","agy_conversation":` + agyUpper + `},{"session_id":"paseo-a2","agy_conversation":"not a uuid"},{"session_id":"agy-2586fbd7-0a15-45b4-88d9-c9900c30a2f1","agy_conversation":` + agyUpper + `}]}`,
		`{"sessions":[{"session_id":"paseo-a1","agy_conversation":7,"codex_thread":` + tr + `}]}`,
		`{"sessions":[{"session_id":"paseo-a1","agy_conversation":` + agyUpper + `,"resume_argv":"pi"}]}`,
		`{"sessions":[{"session_id":` + id + `,"transcript":` + tr + `}],"unlisted_transcripts":[` + tr + `,"not an id",` + id + `]}`,
		`{"sessions":[{"session_id":` + id + `,"transcript":` + tr + `}],"unlisted_transcripts":` + tr + `}`,
		`{"sessions":[{"session_id":` + id + `,"resume_argv":"pi"}],"unlisted_transcripts":[` + tr + `]}`,
		`{"sessions":[{"session_id":` + id + `}],"unlisted_transcripts":[]}`,
		`{"sessions":[{"session_id":` + id + `}],"unlisted_transcripts":null}`,
		`{"sessions":null}`, `{"sessions":{}}`, `{}`, `[`,
	} {
		got := runtimeRowExtras(json.RawMessage(params), 4)
		unlisted, said := unlistedTranscripts(json.RawMessage(params))
		each := rowExtras{resumeArgvs(json.RawMessage(params)), runtimeextras.Transcripts(json.RawMessage(params), namesTranscript),
			runtimeextras.EarlierTranscripts(json.RawMessage(params), namesTranscript, validID),
			runtimeCodexThreads(json.RawMessage(params)), runtimeAgyConversations(json.RawMessage(params)), unlisted, said, nil}
		if !reflect.DeepEqual(got, each) {
			t.Errorf("%s:\nread %+v\nwas  %+v", params, got, each)
		}
	}
	// An empty list says "none"; a push without the field, or with something else there, says nothing.
	for params, want := range map[string]bool{`{"unlisted_transcripts":[]}`: true, `{"unlisted_transcripts":["x"]}`: true, `{}`: false,
		`{"unlisted_transcripts":null}`: false, `{"unlisted_transcripts":"x"}`: false} {
		if _, said := unlistedTranscripts(json.RawMessage(params)); said != want {
			t.Errorf("%s: said %v, want %v", params, said, want)
		}
	}
	if got := runtimeCodexThreads(json.RawMessage(`{"sessions":[{"session_id":"paseo-c1","codex_thread":` + tr + `},{"session_id":"paseo-c2","codex_thread":"x"}]}`)); len(got) != 1 || got["paseo-c1"] != "0e000000-0000-4000-8000-0000000000ff" {
		t.Errorf("codex threads read as %v", got)
	}
	if got := runtimeAgyConversations(json.RawMessage(`{"sessions":[{"session_id":"paseo-a1","agy_conversation":` + agyUpper + `},{"session_id":"paseo-a2","agy_conversation":"x"},{"session_id":"agy-2586fbd7-0a15-45b4-88d9-c9900c30a2f1","agy_conversation":` + agyUpper + `}]}`)); len(got) != 1 || got["paseo-a1"] != "2586fbd7-0a15-45b4-88d9-c9900c30a2f1" {
		t.Errorf("agy conversations read as %v", got)
	}
	// The earlier sessions a row names: each once, never its transcript, ids Claude uses only, and only beside a transcript.
	got := runtimeRowExtras(json.RawMessage(`{"sessions":[{"session_id":`+id+`,"transcript":`+tr+`,"earlier_transcripts":[`+e1+`,`+tr+`,"not an id",`+e1+`,`+e2+`]},{"session_id":"paseo-c1","earlier_transcripts":[`+e1+`]}]}`), 2).earlier
	if want := map[string][]string{"0e000000-0000-4000-8000-000000000001": {"0e000000-0000-4000-8000-0000000000e1", "0e000000-0000-4000-8000-0000000000e2"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("earlier transcripts read as %v, want %v", got, want)
	}
}
