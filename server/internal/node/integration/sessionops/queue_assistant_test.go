package sessionops_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	sendNow   = "session.queue.send_now"
	editQueue = "session.queue.edit"
)

// codexQueue is an assistant conversation on the fake Codex, which keeps the messages that wait for the turn.
type codexQueue struct {
	*codexSegment
	queue *codexapptest.Queue

	mu   sync.Mutex
	hold chan struct{} // each read of the queue waits for it, when it is set
}

// startCodexQueue has these messages wait, behind a turn when one runs.
func startCodexQueue(t *testing.T, turn bool, texts ...string) *codexQueue {
	t.Helper()
	q := &codexQueue{codexSegment: startCodexSegment(t), queue: codexapptest.NewQueue(texts...)}
	answers := q.queue.Handler(codexThread)
	q.codex.asks(func(run *cliRun, call codexCall) bool {
		q.mu.Lock()
		hold := q.hold
		q.mu.Unlock()
		if call.Method == "thread/queue/list" && hold != nil {
			<-hold
		}
		result, refused, known := answers(call.Method, call.Params)
		if !known {
			return true
		}
		if refused != nil {
			run.says(map[string]any{"id": call.ID, "error": map[string]any{"code": refused.Code, "message": refused.Message}})
		} else {
			run.says(map[string]any{"id": call.ID, "result": result})
		}
		return false
	})
	if !turn {
		q.codex.ends("turn-1", "interrupted")
		q.until("the turn's end", func() bool { return q.row(q.id).Status != proto.StatusWorking })
	}
	q.changed()
	q.shows(texts...)
	return q
}

// changed is Codex saying that its queue is another.
func (q *codexQueue) changed() { q.codex.tells("thread/queue/changed", map[string]any{}) }

func (q *codexQueue) controls() proto.SessionCapabilities {
	q.t.Helper()
	row := q.row(q.id)
	if row.Capabilities == nil {
		q.t.Fatalf("the row says nothing of what it can: %+v", row)
	}
	return *row.Capabilities
}

// shows waits until the manager sees exactly these messages waiting, as Codex told them.
func (q *codexQueue) shows(texts ...string) {
	q.t.Helper()
	q.until("the queue "+strings.Join(texts, ", "), func() bool {
		row := q.row(q.id)
		return row.Capabilities != nil && !row.Capabilities.QueueUnverified && slices.Equal(row.Queued, texts)
	})
}

// sendsNow is a click on the queue as it is shown now.
func (q *codexQueue) sendsNow() error {
	q.t.Helper()
	entries, _, _, _, _ := q.queue.Snapshot()
	var ids []string
	for _, entry := range entries {
		ids = append(ids, entry["id"].(string))
	}
	revision := codexapptest.Revision(codexThread, ids...)
	q.changed()
	q.until("the queue to be shown as it is", func() bool {
		c := q.controls()
		return !c.QueueUnverified && c.QueueRevision == revision
	})
	return q.sendsNowAt(revision)
}

func (q *codexQueue) sendsNowAt(revision string) error {
	return refusalOf(q.ask(sendNow, q.id, map[string]any{"expected_queue_revision": revision}))
}

// refusalOf is the error the manager read, nil for none.
func refusalOf(have reply) error {
	if have.code == "" && have.message == "" {
		return nil
	}
	return &rpc.Error{Code: have.code, Message: have.message, Data: json.RawMessage(have.data)}
}

func codeOf(err error) string {
	if refused, ok := errors.AsType[*rpc.Error](err); ok {
		return refused.Code
	}
	return ""
}

func wantRefusal(t *testing.T, err error, code string) {
	t.Helper()
	if codeOf(err) != code {
		t.Fatalf("the manager read %v, want %s", err, code)
	}
}

func is(b *bool) bool { return b != nil && *b }

func TestCodexQueueKeepsTheConversationsControls(t *testing.T) {
	q := startCodexQueue(t, true)
	for _, status := range []string{proto.StatusWorking, proto.StatusDone} {
		if status == proto.StatusDone {
			q.codex.ends("turn-1", "completed")
			q.untilRow("the turn's end", q.id, func(row proto.Session) bool { return row.Status == status })
		}
		if row := q.row(q.id); row.Status != status {
			t.Fatalf("status = %q, want %q", row.Status, status)
		}
		c := q.controls()
		if !c.Read || !c.Send || !c.Interrupt || !c.Approve || c.Terminal {
			t.Errorf("%s: lost headless conversation controls: %+v", status, c)
		}
		if !is(c.QueueEdit) || !is(c.QueueSendNow) {
			t.Errorf("%s: missing queue controls: %+v", status, c)
		}
	}
}

// A message queued on purpose shows the user's words at once, without the context the node adds, and can be edited and
// sent now (#40262). Sent again under the same id it is queued once.
func TestCodexQueueShowsAQueuedMessage(t *testing.T) {
	q := startCodexQueue(t, true)
	q.answers = func(method string, _ json.RawMessage) (any, bool) {
		return map[string]string{"text": "snapshot words"}, method == "assistant.context"
	}
	message := map[string]any{"text": "please do the thing", "steer": false, "client_msg_id": "queue-retry", "origin_known": true}
	for range 2 {
		read(t, q.ask(send, q.id, message), queued)
	}
	q.shows("please do the thing")
	if c := q.controls(); !is(c.QueueEdit) || !is(c.QueueSendNow) {
		t.Fatalf("queue controls not advertised: %+v", c)
	}
	if _, _, added, steers, _ := q.queue.Snapshot(); len(added) != 1 || len(steers) != 0 {
		t.Fatalf("queued %d times and steered %d times, want one queued", len(added), len(steers))
	}
}

// Send now puts the first waiting message into the turn whole and takes it out of the queue. Without a turn it starts
// the stored message by its id. With nothing waiting it is refused.
func TestCodexQueueSendNow(t *testing.T) {
	t.Run("into the turn", func(t *testing.T) {
		q := startCodexQueue(t, true, "first follow-up")
		if err := q.sendsNow(); err != nil {
			t.Fatal(err)
		}
		q.queue.CheckSteer(t, codexThread)
		q.shows()
	})
	t.Run("nothing waits", func(t *testing.T) {
		q := startCodexQueue(t, true)
		wantRefusal(t, q.sendsNow(), "nothing_queued")
	})
	t.Run("no turn", func(t *testing.T) {
		q := startCodexQueue(t, false, "waiting after interrupt")
		if err := q.sendsNow(); err != nil {
			t.Fatal(err)
		}
		_, _, _, _, starts := q.queue.Snapshot()
		if len(starts) != 1 || starts[0]["queuedSubmissionId"] != "qa" {
			t.Fatalf("starts = %+v, want qa", starts)
		}
		if turn := q.turnOf(q.id); turn.Status != proto.StatusWorking || turn.TurnID != "turn-2" {
			t.Fatalf("the turn it started: %+v, want turn-2 working", turn)
		}
	})
	t.Run("pictures and files", func(t *testing.T) {
		q := startCodexQueue(t, true)
		q.queue.CheckMixedSteer(t, q.sendsNow)
	})
	t.Run("one after another", func(t *testing.T) {
		q := startCodexQueue(t, true)
		q.queue.CheckConsecutiveSteers(t, q.sendsNow, codeOf)
	})
	t.Run("input nobody knows", func(t *testing.T) {
		q := startCodexQueue(t, true)
		q.queue.CheckUnsupportedInput(t, q.sendsNow, codeOf)
	})
	t.Run("two that look the same", func(t *testing.T) {
		q := startCodexQueue(t, true)
		q.queue.CheckAmbiguousInput(t, func() error { return refusalOf(q.ask(sendNow, q.id, nil)) }, codeOf)
	})
	t.Run("pictures and files, no turn", func(t *testing.T) {
		q := startCodexQueue(t, false)
		q.queue.CheckMixedStart(t, q.sendsNow)
	})
}

// A refused steer keeps the message; a removal nobody confirmed is said to be in doubt, and trying again only finishes
// the removal.
func TestCodexQueueSendNowFailures(t *testing.T) {
	inDoubt := func(t *testing.T, err error) {
		t.Helper()
		wantRefusal(t, err, "send_now_in_doubt")
		refused, _ := errors.AsType[*rpc.Error](err)
		var doubt struct {
			Delivered string `json:"delivered"`
		}
		if json.Unmarshal(refused.Data, &doubt) != nil || doubt.Delivered != "unknown" {
			t.Fatalf("a send in doubt must say delivered=unknown, got %s", refused.Data)
		}
	}
	t.Run("steer refused", func(t *testing.T) {
		q := startCodexQueue(t, true, "caption")
		q.queue.SteerFail = "turn has no active turn"
		if q.sendsNow() == nil {
			t.Fatal("the refused steer was not told")
		}
		if entries, deleted, _, steers, _ := q.queue.Snapshot(); len(steers) != 1 || len(deleted) != 0 || len(entries) != 1 || entries[0]["id"] != "qa" {
			t.Fatalf("the refused steer changed the queue: entries=%#v deleted=%v steers=%v", entries, deleted, steers)
		}
	})
	t.Run("removal refused", func(t *testing.T) {
		q := startCodexQueue(t, true)
		q.queue.SeedInputs(map[string]any{
			"id": "qa", "clientUserMessageId": "client-qa",
			"input": []map[string]any{{"type": "text", "text": "caption"}, {"type": "localImage", "path": "/synthetic/shot.png"}},
		})
		kept := func() {
			t.Helper()
			if entries, deleted, _, steers, _ := q.queue.Snapshot(); len(steers) != 1 || len(deleted) != 0 || len(entries) != 1 || entries[0]["id"] != "qa" {
				t.Fatalf("a removal in doubt must keep the message: entries=%#v deleted=%v steers=%v", entries, deleted, steers)
			}
		}
		q.queue.DeleteFail = "connection closed"
		inDoubt(t, q.sendsNow())
		kept()
		revision := q.controls().QueueRevision
		q.queue.ListFail = "connection reset" // what became of it stays unknown, it is not "none"
		inDoubt(t, q.sendsNowAt(revision))
		kept()
		q.queue.ListFail, q.queue.DeleteFail = "", ""
		wantRefusal(t, q.sendsNow(), "queue_reconciled")
		if entries, deleted, _, steers, _ := q.queue.Snapshot(); len(steers) != 1 || !slices.Equal(deleted, []string{"qa"}) || len(entries) != 0 {
			t.Fatalf("trying again must only remove qa: entries=%#v deleted=%v steers=%v", entries, deleted, steers)
		}
		wantRefusal(t, q.sendsNow(), "nothing_queued") // no doubt is left
	})
	t.Run("removed, the answer lost", func(t *testing.T) {
		q := startCodexQueue(t, true, "caption")
		revision := q.controls().QueueRevision
		q.queue.DeleteMutateFail = true
		inDoubt(t, q.sendsNowAt(revision))
		if entries, _, _, steers, _ := q.queue.Snapshot(); len(steers) != 1 || len(entries) != 0 {
			t.Fatalf("Codex removed it: entries=%#v steers=%v", entries, steers)
		}
		q.queue.DeleteMutateFail = false
		wantRefusal(t, q.sendsNowAt(revision), "queue_reconciled")
		if entries, deleted, _, steers, _ := q.queue.Snapshot(); len(steers) != 1 || len(deleted) != 0 || len(entries) != 0 {
			t.Fatalf("trying again must only look: entries=%#v deleted=%v steers=%v", entries, deleted, steers)
		}
	})
	t.Run("removed, the answer lost, another behind it", func(t *testing.T) {
		q := startCodexQueue(t, true, "A", "B")
		revision := q.controls().QueueRevision
		q.queue.DeleteMutateFail = true
		inDoubt(t, q.sendsNowAt(revision))
		q.changed()
		q.until("the message behind it", func() bool { return slices.Equal(q.row(q.id).Queued, []string{"B"}) })
		wantRefusal(t, q.sendsNowAt(revision), "queue_reconciled") // it does not say that B went
		if left, _, _, steers, _ := q.queue.Snapshot(); len(steers) != 1 || len(left) != 1 || left[0]["id"] != "qb" {
			t.Fatalf("left=%v steers=%v, want B still waiting", left, steers)
		}
	})
}

// A click on a queue whose head was replaced since does nothing, whether or not the new one could be read.
func TestCodexQueueSendNowRejectsAReplacedHead(t *testing.T) {
	for _, turn := range []bool{true, false} {
		for _, failed := range []bool{false, true} {
			q := startCodexQueue(t, turn, "same")
			revision := q.controls().QueueRevision
			if revision == "" {
				t.Fatal("the queue has no revision")
			}
			if failed {
				q.queue.ListFail = "unavailable"
			}
			q.queue.SeedInputs(map[string]any{"id": "replacement", "input": []map[string]any{{"type": "text", "text": "same"}}})
			q.changed()
			q.until("the queue to be read again", func() bool {
				c := q.controls()
				return c.QueueUnverified == failed && c.QueueRevision != revision
			})
			q.queue.ListFail = ""
			wantRefusal(t, q.sendsNowAt(revision), "send_now_unrecognized")
			if left, deleted, _, steers, starts := q.queue.Snapshot(); len(steers)+len(deleted)+len(starts) != 0 || len(left) != 1 {
				t.Fatalf("turn %v, failed %v: left=%v steers=%v starts=%v", turn, failed, left, steers, starts)
			}
		}
	}
}

type editedQueue struct {
	Queue  []string        `json:"queue"`
	Images [][]proto.Image `json:"images"`
}

func (n *testNode) edits(id string, keep []int, more map[string]any) (editedQueue, error) {
	n.t.Helper()
	params := map[string]any{"keep": keep}
	for k, v := range more {
		params[k] = v
	}
	have := n.ask(editQueue, id, params)
	if err := refusalOf(have); err != nil {
		return editedQueue{}, err
	}
	var answer editedQueue
	if err := json.Unmarshal([]byte(have.result), &answer); err != nil {
		n.t.Fatal(err)
	}
	return answer, nil
}

// An edit answers with the queue it changed. Taking one out removes only that one; moving one removes from there on and
// adds the kept ones again, in the new order and under new ids.
func TestCodexQueueEdit(t *testing.T) {
	t.Run("take one out", func(t *testing.T) {
		q := startCodexQueue(t, false, "a", "b", "c")
		answer, err := q.edits(q.id, []int{0, 2}, nil)
		if err != nil || !slices.Equal(answer.Queue, []string{"a", "b", "c"}) {
			t.Fatalf("answer %q, %v", answer.Queue, err)
		}
		if _, deleted, added, _, _ := q.queue.Snapshot(); !slices.Equal(deleted, []string{"qb"}) || len(added) != 0 {
			t.Fatalf("deleted %v and added %d, want only qb deleted", deleted, len(added))
		}
	})
	t.Run("move", func(t *testing.T) {
		q := startCodexQueue(t, false, "a", "b", "c")
		answer, err := q.edits(q.id, []int{1, 0}, nil)
		if err != nil || len(answer.Queue) != 3 {
			t.Fatalf("answer %q, %v", answer.Queue, err)
		}
		_, deleted, added, _, _ := q.queue.Snapshot()
		if len(deleted) != 3 || len(added) != 2 {
			t.Fatalf("deleted %v and added %d, want all three deleted and two added", deleted, len(added))
		}
		for i, want := range []string{"b", "a"} {
			input, _ := added[i]["input"].([]any)
			first, _ := input[0].(map[string]any)
			if id := added[i]["clientUserMessageId"]; first["text"] != want || id == "" || id == "client-q"+string(rune('a'+i)) {
				t.Fatalf("added[%d] = %+v, want %s under a new id", i, added[i], want)
			}
		}
	})
	t.Run("indexes", func(t *testing.T) {
		q := startCodexQueue(t, false, "a", "b", "c")
		for _, keep := range [][]int{{5}, {0, 0}} {
			_, err := q.edits(q.id, keep, nil)
			wantRefusal(t, err, "queue_changed")
		}
		if _, err := q.edits(q.id, []int{}, nil); err != nil {
			t.Fatalf("keeping nothing: %v", err)
		}
	})
	t.Run("of another queue", func(t *testing.T) {
		q := startCodexQueue(t, false, "same")
		seen := func() map[string]any {
			row := q.row(q.id)
			return map[string]any{"expected_queue": row.Queued, "expected_queue_revision": row.Capabilities.QueueRevision}
		}
		old := seen()
		if old["expected_queue_revision"] == "" {
			t.Fatal("the queue has no revision")
		}
		q.queue.SeedInputs(map[string]any{"id": "replacement", "input": []map[string]any{{"type": "text", "text": "same"}}})
		_, err := q.edits(q.id, []int{}, old)
		wantRefusal(t, err, "queue_changed")
		q.untilRow("the replaced queue to be pushed", q.id, func(row proto.Session) bool {
			return row.Capabilities != nil && row.Capabilities.QueueRevision != "" && row.Capabilities.QueueRevision != old["expected_queue_revision"]
		})
		if _, err := q.edits(q.id, []int{}, seen()); err != nil {
			t.Fatal(err)
		}
		if entries, deleted, _, _, _ := q.queue.Snapshot(); len(entries) != 0 || !slices.Equal(deleted, []string{"replacement"}) {
			t.Fatalf("entries=%v deleted=%v", entries, deleted)
		}
	})
}

// What Codex says of its queue replaces what is shown. A read that failed, or has not come back, is said to be
// unverified and never looks like an empty queue.
func TestCodexQueueIsReadAgain(t *testing.T) {
	q := startCodexQueue(t, true)
	q.queue.SeedInputs(map[string]any{"id": "qz", "input": []map[string]any{{"type": "text", "text": "arrived out of band"}}})
	q.changed()
	q.shows("arrived out of band")

	q.queue.ListFail = "unavailable"
	q.changed()
	q.until("the failed read", func() bool { return q.controls().QueueUnverified })
	if waiting := q.row(q.id).Queued; len(waiting) != 0 {
		t.Fatalf("a queue that could not be read shows %q", waiting)
	}
	q.queue.ListFail = ""
	hold := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(letGo)
	q.mu.Lock()
	q.hold = hold
	q.mu.Unlock()
	read(t, q.ask(send, q.id, map[string]any{"text": "B", "steer": false, "client_msg_id": "m-b", "origin_known": true}), queued)
	if c, waiting := q.controls(), q.row(q.id).Queued; !c.QueueUnverified || c.QueueRevision != "" || !slices.Equal(waiting, []string{"B"}) {
		t.Fatalf("before the queue was read: %q %+v", waiting, c)
	}
	letGo()
	q.shows("arrived out of band", "B")
	if q.controls().QueueRevision == "" {
		t.Fatal("the queue that was read has no revision")
	}
}

// A new thread's queue is empty and nobody asks; a resumed one's is unverified until Codex told it, which it is asked
// once however often the list is read, and says nothing of on its own.
func TestCodexQueueOfAResumedThread(t *testing.T) {
	for name, waiting := range map[string][]string{"empty": nil, "queued": {"A"}} {
		t.Run(name, func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			q := &codexQueue{codexSegment: &codexSegment{testNode: n, codex: n.installCodex()}, queue: codexapptest.NewQueue()}
			path := writeRollout(t, n.codexHome, codexThread, startAssistantDir())
			thread := threadAt(path)
			q.codex.finds("thread/start", thread)
			q.codex.finds("thread/resume", thread)
			q.codex.finds("thread/queue/list", map[string]any{"data": []any{}})
			q.id = n.startCodex(q.codex, nil)
			if c := q.controls(); c.QueueUnverified {
				t.Fatalf("a new thread: %+v", c)
			}
			n.restart(func(map[string]any) {})
			n.configure()
			list := []any{}
			for _, text := range waiting {
				list = append(list, map[string]any{"id": "q-" + text, "input": []map[string]any{{"type": "text", "text": text}}})
			}
			q.codex.finds("thread/queue/list", map[string]any{"data": list})
			before := q.codex.count("thread/queue/list")
			reading, letGo := q.codex.holds("thread/queue/list")
			if have := n.ask("assistant.send", q.id, map[string]any{"text": "again", "origin_known": true}); have.code != "" {
				t.Fatalf("%+v", have)
			}
			if len(q.codex.got("thread/resume")) != 1 {
				t.Fatal("the restarted node did not resume the thread")
			}
			for range 3 {
				if c := q.controls(); !c.QueueUnverified || c.QueueRevision != "" || len(q.row(q.id).Queued) != 0 {
					t.Fatalf("a resumed thread nobody asked: %+v", c)
				}
			}
			awaited(t, "the queue to be read", reading)
			letGo()
			q.shows(waiting...)
			if got := q.codex.count("thread/queue/list") - before; got != 1 {
				t.Fatalf("the queue was read %d times", got)
			}
		})
	}
}

// Clicks, edits and lists at once are served one at a time.
func TestCodexQueueAtOnce(t *testing.T) {
	q := startCodexQueue(t, true, "a", "b", "c")
	revision := q.controls().QueueRevision
	var all sync.WaitGroup
	for range 8 {
		all.Go(func() { q.call("sessions.list", map[string]any{}) })
		all.Go(func() { _ = q.sendsNowAt(revision) })
		all.Go(func() { q.ask(editQueue, q.id, map[string]any{"keep": []int{0}}) })
	}
	all.Wait()
}

// claudeQueue is an assistant conversation on the fake Claude, whose first turn runs. Claude queues each message behind
// it and answers the requests about the queue.
type claudeQueue struct {
	*testNode
	claude *claudeCLI
	id     string

	mu       sync.Mutex
	taken    map[string]bool // the ids Claude started meanwhile: it does not give them back
	sendNow  string          // what it answers an interrupt that sends now
	refuses  string          // the error of each request
	asks     []map[string]any
	onAsk    func(request map[string]any) // before a request is answered
	silently bool                         // it does not say that it queued a message
}

type claudeMessage struct{ id, text string }

func startClaudeQueue(t *testing.T, texts ...string) *claudeQueue {
	t.Helper()
	q := &claudeQueue{testNode: startNode(t, nil), taken: map[string]bool{}}
	q.configure()
	q.claude = q.installClaude(func(run *cliRun, _ string) {
		said := q.messagesOf(run)
		q.mu.Lock()
		silently := q.silently
		q.mu.Unlock()
		if last := said[len(said)-1]; len(said) == 1 {
			q.becomes(run, last.id, "started")
		} else if !silently {
			q.becomes(run, last.id, "queued")
		}
	})
	q.claude.control = q.answersControl
	q.id = startAssistantReplyOf(t, q.call("assistant.send", map[string]any{"launcher": "claude", "cwd": startAssistantDir(), "text": "hello"})).SessionID
	q.until("the first turn", func() bool { return len(q.claude.all()) == 1 && len(q.claude.last().users()) == 1 })
	for _, text := range texts {
		q.waits(text, nil)
	}
	q.shows(texts...)
	return q
}

func (q *claudeQueue) answersControl(request map[string]any) (map[string]any, string) {
	switch request["subtype"] {
	case "cancel_async_message", "interrupt":
	default:
		return nil, ""
	}
	q.mu.Lock()
	q.asks = append(q.asks, request)
	onAsk := q.onAsk
	refuses, answer := q.refuses, map[string]any{"send_now": q.sendNow}
	if id, _ := request["message_uuid"].(string); request["subtype"] == "cancel_async_message" {
		answer = map[string]any{"cancelled": !q.taken[id]}
	}
	q.mu.Unlock()
	if refuses != "" {
		return nil, refuses
	}
	if onAsk != nil {
		onAsk(request)
	}
	return answer, ""
}

func (q *claudeQueue) set(change func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	change()
}

func (q *claudeQueue) requests() []map[string]any {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.asks)
}

func (q *claudeQueue) becomes(run *cliRun, id, state string) {
	run.says(map[string]any{"type": "command_lifecycle", "command_uuid": id, "state": state})
}

func (q *claudeQueue) messagesOf(run *cliRun) []claudeMessage {
	var out []claudeMessage
	for _, line := range run.users() {
		var m struct {
			UUID    string `json:"uuid"`
			Message struct {
				Content []map[string]any `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &m) == nil && len(m.Message.Content) > 0 {
			text, _ := m.Message.Content[len(m.Message.Content)-1]["text"].(string)
			out = append(out, claudeMessage{m.UUID, text})
		}
	}
	return out
}

// written is the messages after the first, whose turn runs.
func (q *claudeQueue) written() []claudeMessage { return q.messagesOf(q.claude.last())[1:] }

// waits sends a message that Claude queues.
func (q *claudeQueue) waits(text string, more map[string]any) {
	q.t.Helper()
	params := map[string]any{"text": text, "origin_known": true, "steer": false}
	for k, v := range more {
		params[k] = v
	}
	if have := q.ask("assistant.send", q.id, params); have.code != "" {
		q.t.Fatalf("%s: %+v", text, have)
	}
}

func (q *claudeQueue) shows(texts ...string) {
	q.t.Helper()
	q.until("the queue "+strings.Join(texts, ", "), func() bool { return slices.Equal(q.row(q.id).Queued, texts) })
}

// Claude Code notes a queued message without its words in the transcript; the node lists what it wrote and Claude said
// it queued, until Claude starts it (#4342).
func TestClaudeQueueFollowsWhatClaudeSays(t *testing.T) {
	q := startClaudeQueue(t, "first", "second")
	q.set(func() { q.silently = true })
	q.waits("never queued", nil)
	q.until("the third message", func() bool { return len(q.written()) == 3 })
	said := q.written()
	if said[0].id == "" || said[0].id == said[1].id {
		t.Fatalf("messages %+v, want each with an id of its own", said)
	}
	if row := q.row(q.id); !row.Capabilities.QueueExpected || !slices.Equal(row.Queued, []string{"first", "second"}) {
		t.Fatalf("listed %q %+v, want first and second queued", row.Queued, row.Capabilities)
	}
	q.becomes(q.claude.last(), said[0].id, "started")
	q.becomes(q.claude.last(), said[2].id, "started")
	q.shows("second")
	q.claude.last().answers("ok")
	q.until("the turn's end", func() bool { return q.row(q.id).Status == proto.StatusDone })
	if waiting := q.row(q.id).Queued; len(waiting) != 0 {
		t.Fatalf("a conversation at rest lists %q queued", waiting)
	}
}

func ids(messages []claudeMessage) []string {
	var out []string
	for _, m := range messages {
		out = append(out, m.id)
	}
	return out
}

// Taking one out cancels only that one; moving one cancels from the first moved on and writes them again in the new
// order, with new ids.
func TestClaudeQueueEditTouchesOnlyWhatChanges(t *testing.T) {
	q := startClaudeQueue(t, "a", "b", "c")
	was := ids(q.written())
	answer, err := q.edits(q.id, []int{0, 2}, nil)
	if err != nil || !slices.Equal(answer.Queue, []string{"a", "b", "c"}) {
		t.Fatalf("answer %q, %v; want the queue it changed", answer.Queue, err)
	}
	if asked := q.requests(); len(asked) != 1 || asked[0]["subtype"] != "cancel_async_message" || asked[0]["message_uuid"] != was[1] {
		t.Fatalf("requests %v, want b's cancel only", asked)
	}
	if len(q.written()) != 3 {
		t.Fatal("taking one out wrote messages again")
	}
	q.shows("a", "c")

	if _, err := q.edits(q.id, []int{1, 0}, nil); err != nil {
		t.Fatal(err)
	}
	asked := q.requests()[1:]
	if len(asked) != 2 || asked[0]["message_uuid"] != was[0] || asked[1]["message_uuid"] != was[2] {
		t.Fatalf("requests %v, want a's and c's cancels", asked)
	}
	q.until("the moved messages", func() bool { return len(q.written()) == 5 })
	if again := q.written()[3:]; again[0].text != "c" || again[1].text != "a" || again[0].id == was[2] || again[1].id == was[0] {
		t.Fatalf("written again %+v, want c then a with new ids", again)
	}
	q.shows("c", "a")
}

// A message Claude took in meanwhile is never written twice; taking it out says it went in already.
func TestClaudeQueueEditLeavesWhatClaudeTook(t *testing.T) {
	q := startClaudeQueue(t, "a", "b")
	q.set(func() { q.taken[q.written()[0].id] = true })
	_, err := q.edits(q.id, []int{1}, nil)
	wantRefusal(t, err, "queue_taken")
	if _, err := q.edits(q.id, []int{1, 0}, nil); err != nil {
		t.Fatalf("moving = %v", err)
	}
	q.until("b again", func() bool { return len(q.written()) == 3 })
	if again := q.written()[2]; again.text != "b" {
		t.Fatalf("written again %+v, want b only (a was taken)", again)
	}
	_, err = q.edits(q.id, []int{5}, nil)
	wantRefusal(t, err, "queue_changed")
}

// An edit waits for a message on its way in, and is refused when that message made the queue another than it was chosen
// on.
func TestClaudeQueueEditWaitsForAMessageOnItsWayIn(t *testing.T) {
	q := startClaudeQueue(t, "a")
	asked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	q.testNode.mu.Lock()
	q.answers = func(method string, _ json.RawMessage) (any, bool) {
		if method == "assistant.context" {
			once.Do(func() { close(asked) })
			<-release
		}
		return nil, false
	}
	q.testNode.mu.Unlock()
	sent := make(chan reply, 1)
	go func() {
		sent <- q.ask("assistant.send", q.id, map[string]any{"text": "b", "origin_known": true, "steer": false})
	}()
	awaited(t, "the message to be on its way", asked)
	edited := make(chan error, 1)
	go func() {
		_, err := q.edits(q.id, []int{}, map[string]any{"expected_queue": []string{"a"}})
		edited <- err
	}()
	select {
	case err := <-edited:
		t.Fatalf("the edit did not wait: %v", err)
	case <-time.After(noCallWindow):
	}
	letGo()
	if have := awaited(t, "the message", sent); have.code != "" {
		t.Fatalf("%+v", have)
	}
	wantRefusal(t, awaited(t, "the edit", edited), "queue_changed")
	if asked := q.requests(); len(asked) != 0 {
		t.Fatalf("the refused edit asked Claude %v", asked)
	}
	q.shows("a", "b")
}

// Pulled back, a message's photos come back with it for the composer.
func TestClaudeQueueEditAnswersPhotos(t *testing.T) {
	q := startClaudeQueue(t, "words")
	photo := proto.Image{Mime: "image/png", Data: "iVBORw0KGgo="}
	q.waits("with a photo", map[string]any{"images": []proto.Image{photo}})
	q.until("both messages", func() bool { return len(q.row(q.id).Queued) == 2 })
	answer, err := q.edits(q.id, []int{0}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Images) != 2 || len(answer.Images[0]) != 0 || len(answer.Images[1]) != 1 || answer.Images[1][0].Mime != photo.Mime || answer.Images[1][0].Data != photo.Data {
		t.Fatalf("images %+v", answer.Images)
	}
}

// Send now is Claude Code's own: an interrupt with send_now. Nothing waiting is said so, and a Claude Code without
// these requests refuses.
func TestClaudeQueueSendNow(t *testing.T) {
	q := startClaudeQueue(t, "a")
	now := func() error { return refusalOf(q.ask(sendNow, q.id, nil)) }
	q.set(func() { q.sendNow = "stopped" })
	if err := now(); err != nil {
		t.Fatal(err)
	}
	if asked := q.requests(); len(asked) != 1 || asked[0]["subtype"] != "interrupt" || asked[0]["send_now"] != true {
		t.Fatalf("requests %v", asked)
	}
	q.set(func() { q.sendNow = "nothing_waiting" })
	wantRefusal(t, now(), "nothing_queued")
	q.set(func() { q.refuses = "unsupported control request: cancel_async_message" })
	_, err := q.edits(q.id, []int{}, nil)
	wantRefusal(t, err, "assistant_control_failed")
	q.becomes(q.claude.last(), q.written()[0].id, "started")
	q.shows()
	before := len(q.requests())
	if wantRefusal(t, now(), "nothing_queued"); len(q.requests()) != before {
		t.Fatal("an empty queue, and it asked Claude anyway")
	}
}

// When taking messages back fails halfway, the kept ones that were taken back are written again, the ones to delete stay
// deleted, and the manager is told the queue as it is.
func TestClaudeQueueEditThatFailsHalfway(t *testing.T) {
	for _, c := range []struct {
		name     string
		keep     []int
		last     int // the message whose cancel is the last one answered
		restored bool
		left     []string
	}{
		{"moved", []int{1, 0, 2}, 0, true, []string{"b", "c", "a"}},
		{"moved, one deleted", []int{2, 0}, 1, true, []string{"c", "a"}},
		{"deleted", []int{0}, 1, false, []string{"a", "c"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			q := startClaudeQueue(t, "a", "b", "c")
			was := ids(q.written())
			q.set(func() {
				q.onAsk = func(request map[string]any) {
					if request["message_uuid"] == was[c.last] {
						q.set(func() { q.refuses = "cancel failed" })
					}
				}
			})
			_, err := q.edits(q.id, c.keep, nil)
			wantRefusal(t, err, "assistant_control_failed")
			q.untilRow("the queue as it is to be pushed", q.id, func(row proto.Session) bool { return slices.Equal(row.Queued, c.left) })
			again := q.written()[3:]
			if !c.restored && len(again) != 0 {
				t.Fatalf("written again %+v, want nothing", again)
			}
			if c.restored && (len(again) != 1 || again[0].text != "a" || again[0].id == was[0]) {
				t.Fatalf("written again %+v, want a with a new id", again)
			}
		})
	}
}
