package topicprogress

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openTopicProgressDB(t *testing.T) *db.DB {
	t.Helper()
	if os.Getenv(dbtest.Env) == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	database, err := db.Open(context.Background(), os.Getenv(dbtest.Env), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := database.AdoptConversation(context.Background(), "machine", "chat", "segment", "claude", "h1"); err != nil {
		t.Fatal(err)
	}
	return database
}

func topicProgressTestKey() db.AssistantConversationTopicKey {
	return db.AssistantConversationTopicKey{MachineID: "machine", LogicalConversationID: "chat"}
}

func componentOrganize(t *testing.T, database *db.DB, current, proposed []db.AssistantConversationTopicRow, expected int64,
	board db.AssistantConversationTopicBoardRow, history []proto.Item, read JourneyReader) {
	t.Helper()
	reconciled := make([]db.AssistantConversationTopicRow, len(proposed))
	for i, row := range proposed {
		row.Progress = nil // the existing root reconciler rebuilds final rows before AttachProgress binds sidecars
		reconciled[i] = row
	}
	topics := AttachProgress(current, proposed, reconciled)
	Enrich(context.Background(), history, topics, board, read)
	key := topicProgressTestKey()
	key.Space = board.Space
	if _, err := Apply(context.Background(), database, key, expected, board, topics); err != nil {
		t.Fatal(err)
	}
}

func TestConversationTopicProgressRealPostgresOrganizerUsesCanonicalJourney(t *testing.T) {
	database := openTopicProgressDB(t)
	now := time.Now().UTC()
	if err := database.CreateTodo(context.Background(), db.TodoRow{ID: "todo-topic", Title: "Prepare the release", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	idx := testSourceIndex{history: map[string]bool{"item-1": true}, references: map[string]string{"m1": "item-1"}}
	proposed, code, err := Sanitize(context.Background(), "chat", idx, nil, idx.history, []assistantwire.ConversationTopicModelTopic{{
		ID: "topic-a", Title: "Prepare the release", Status: "handed_off", TodoID: "todo-topic", SourceItemID: "m1",
		Changed: "Implementation started.", Why: "The work is linked to the release to-do.", Next: "Ignore this model suggestion", EvidenceItemIDs: []assistantwire.ConversationItemID{"m1"},
	}}, now, func(_ context.Context, target, _ string, _ []proto.Item) string { return target }, t.Logf)
	if err != nil || code != "" || len(proposed) != 1 {
		t.Fatalf("sanitize = %+v, %q, %v", proposed, code, err)
	}
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: "chat", MachineID: "machine", CoveredThroughItemID: "item-1",
		CoveredThroughSeq: 1, History: "h1", Epoch: 1, Freshness: "fresh", UpdatedAt: now}
	componentOrganize(t, database, nil, proposed, 0, board, nil, func(_ context.Context, id string) (JourneyInput, error) {
		return JourneyInput{Todo: assistantwire.TodoJourneyTodo{ID: assistantwire.TodoJourneyID(id), CreatedAt: now, UpdatedAt: now},
			Blockers: []assistantwire.TodoJourneyBlocker{{ID: "blocker-1", Kind: topology.ManualWait, TargetRef: "Release owner approval", State: "active"}}}, nil
	})
	rows, err := database.AssistantConversationTopicProgressForBriefing(context.Background(), "", db.AssistantConversationTopicProgressMost)
	if err != nil || len(rows) != 1 {
		t.Fatalf("progress rows = %+v, %v", rows, err)
	}
	p := rows[0].Payload
	if p.Next != "" || p.NextAction == nil || p.NextAction.Action != assistantwire.TodoJourneyActionUnblock ||
		p.NextAction.Reason != assistantwire.TodoJourneyReasonBlocker || len(p.Blockers) != 1 || p.Blockers[0].Kind != topology.ManualWait ||
		p.Blockers[0].TargetRef != "Release owner approval" || len(p.EvidenceItemIDs) != 1 || p.EvidenceItemIDs[0] != "item-1" {
		t.Fatalf("progress did not use canonical Journey facts: %+v", p)
	}
}

func TestConversationTopicProgressRealPostgresInvalidAndTransientPreservePending(t *testing.T) {
	database := openTopicProgressDB(t)
	now := time.Now().UTC()
	if err := database.CreateTodo(context.Background(), db.TodoRow{ID: "todo-pending", Title: "Pending work", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	idx := testSourceIndex{history: map[string]bool{"item-1": true}}
	proposed, code, err := Sanitize(context.Background(), "chat", idx, nil, idx.history, []assistantwire.ConversationTopicModelTopic{{
		ID: "topic-pending", Title: "Pending work", Status: "handed_off", TodoID: "todo-pending", SourceItemID: "item-1",
		Changed: "A valid pending delta.", EvidenceItemIDs: []assistantwire.ConversationItemID{"item-1"},
	}}, now, func(_ context.Context, target, _ string, _ []proto.Item) string { return target }, t.Logf)
	if err != nil || code != "" {
		t.Fatal(err)
	}
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: "chat", MachineID: "machine", CoveredThroughItemID: "item-1",
		CoveredThroughSeq: 1, History: "h1", Epoch: 1, Freshness: "fresh", UpdatedAt: now}
	reader := func(context.Context, string) (JourneyInput, error) {
		return JourneyInput{Todo: assistantwire.TodoJourneyTodo{ID: "todo-pending", CreatedAt: now, UpdatedAt: now}}, nil
	}
	componentOrganize(t, database, nil, proposed, 0, board, nil, reader)
	for step := range 2 {
		current, err := database.AssistantConversationTopics(context.Background(), topicProgressTestKey())
		if err != nil {
			t.Fatal(err)
		}
		if step == 1 {
			idx.current = map[string]db.AssistantConversationTopicRow{"topic-pending": current.Topics[0]}
			proposed, code, err = Sanitize(context.Background(), "chat", idx, nil, idx.history, []assistantwire.ConversationTopicModelTopic{{
				ID: "topic-pending", Title: "Pending work", Status: "handed_off", TodoID: "todo-pending", SourceItemID: "item-1",
				Changed: "Invalid later claim.", EvidenceItemIDs: []assistantwire.ConversationItemID{"missing"},
			}}, now, func(_ context.Context, target, _ string, _ []proto.Item) string { return target }, t.Logf)
			if err != nil || code != "" || len(proposed) != 1 || proposed[0].Progress != nil {
				t.Fatalf("invalid later claim was not isolated: %+v, %q, %v", proposed, code, err)
			}
		}
		board = current.Board
		board.UpdatedAt = now.Add(time.Duration(step+1) * time.Second)
		if step == 0 {
			reader = func(context.Context, string) (JourneyInput, error) {
				return JourneyInput{}, errors.New("temporary Journey read failure")
			}
		}
		componentOrganize(t, database, current.Topics, proposed, current.Board.Version, board, nil, reader)
		rows, err := database.AssistantConversationTopicProgressForBriefing(context.Background(), "", db.AssistantConversationTopicProgressMost)
		if err != nil || len(rows) != 1 || rows[0].Payload.Changed != "A valid pending delta." {
			t.Fatalf("step %d deleted valid unbriefed progress: %+v, %v", step, rows, err)
		}
	}
}

func TestConversationTopicProgressRealPostgresInformationalFailureKeepsBoardAndRetries(t *testing.T) {
	database := openTopicProgressDB(t)
	now := time.Now().UTC()
	if err := database.CreateTodo(context.Background(), db.TodoRow{ID: "todo-oversize", Title: "Long-running work", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	idx := testSourceIndex{history: map[string]bool{"item-1": true}}
	proposed, code, err := Sanitize(context.Background(), "chat", idx, nil, idx.history, []assistantwire.ConversationTopicModelTopic{{
		ID: "topic-long", Title: "Long resolution", Status: "resolved", Resolution: strings.Repeat("r", 1000), TodoID: "todo-oversize",
		SourceItemID: "item-1", Changed: "A decision was recorded.", EvidenceItemIDs: []assistantwire.ConversationItemID{"item-1"},
	}}, now, func(_ context.Context, target, _ string, _ []proto.Item) string { return target }, t.Logf)
	if err != nil || code != "" || len(proposed) != 1 {
		t.Fatalf("sanitize = %+v, %q, %v", proposed, code, err)
	}
	reason := strings.Repeat("x", 20000)
	read := func(context.Context, string) (JourneyInput, error) {
		return JourneyInput{Todo: assistantwire.TodoJourneyTodo{ID: "todo-oversize", CreatedAt: now, UpdatedAt: now,
			Phase: assistantwire.TaskPhaseWaiting, WaitState: &assistantwire.TaskWaitState{Reason: reason}}}, nil
	}
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: "chat", MachineID: "machine", CoveredThroughItemID: "item-1",
		CoveredThroughSeq: 1, History: "h1", Epoch: 1, Freshness: "fresh", UpdatedAt: now}
	componentOrganize(t, database, nil, proposed, 0, board, nil, read)
	snapshot, err := database.AssistantConversationTopics(context.Background(), topicProgressTestKey())
	if err != nil || snapshot.Board.Freshness != "fresh" || len(snapshot.Topics) != 1 || snapshot.Topics[0].Resolution != strings.Repeat("r", 1000) {
		t.Fatalf("informational failure rolled back or damaged the board: %+v, %v", snapshot, err)
	}
	if rows, err := database.AssistantConversationTopicProgressForBriefing(context.Background(), "", db.AssistantConversationTopicProgressMost); err != nil || len(rows) != 0 {
		t.Fatalf("oversize informational row was accepted: %+v, %v", rows, err)
	}
	// A later organizer pass retries only the sidecar with a bounded current wait; the board stays usable throughout.
	reason = "Review the recorded wait"
	board.UpdatedAt = now.Add(time.Second)
	componentOrganize(t, database, nil, proposed, 1, board, nil, read)
	rows, err := database.AssistantConversationTopicProgressForBriefing(context.Background(), "", db.AssistantConversationTopicProgressMost)
	if err != nil || len(rows) != 1 || rows[0].Payload.Why != "" || rows[0].Payload.NextAction == nil || rows[0].Payload.NextAction.Wait == nil ||
		rows[0].Payload.NextAction.Wait.Reason != reason || rows[0].Payload.Resolution != strings.Repeat("r", 1000) {
		t.Fatalf("sidecar retry/current resolution = %+v, %v", rows, err)
	}
}

func TestConversationTopicProgressRealPostgresBriefingRefreshesJourneyAndAcknowledgesOnlyInsert(t *testing.T) {
	database := openTopicProgressDB(t)
	now := time.Now().UTC()
	if err := database.CreateTodo(context.Background(), db.TodoRow{ID: "todo-current", Title: "Current work", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	idx := testSourceIndex{history: map[string]bool{"item-1": true}}
	proposed, code, err := Sanitize(context.Background(), "chat", idx, nil, idx.history, []assistantwire.ConversationTopicModelTopic{{
		ID: "topic-current", Title: "Current work", Status: "handed_off", TodoID: "todo-current", SourceItemID: "item-1",
		Changed: "A decision is pending.", EvidenceItemIDs: []assistantwire.ConversationItemID{"item-1"},
	}}, now, func(_ context.Context, target, _ string, _ []proto.Item) string { return target }, t.Logf)
	if err != nil || code != "" || len(proposed) != 1 {
		t.Fatalf("sanitize = %+v, %q, %v", proposed, code, err)
	}
	current := JourneyInput{AskWaiting: true, AskAskedAt: now, Todo: assistantwire.TodoJourneyTodo{ID: "todo-current", CreatedAt: now, UpdatedAt: now},
		Blockers: []assistantwire.TodoJourneyBlocker{{ID: "blocker-current", Kind: topology.ManualWait, TargetRef: "Current wait", State: "active"}}}
	reader := func(context.Context, string) (JourneyInput, error) { return current, nil }
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: "chat", MachineID: "machine", CoveredThroughItemID: "item-1",
		CoveredThroughSeq: 1, History: "h1", Epoch: 1, Freshness: "fresh", UpdatedAt: now}
	componentOrganize(t, database, nil, proposed, 0, board, nil, reader)
	port := NewBriefingPort(func(context.Context, string) (string, bool) { return "", true }, func() platform.Store { return database }, t.Logf, reader, "manager", nil)
	// The owner answers the decision, the blocker resolves, and the to-do completes after organization but before briefing.
	current.AskWaiting = false
	current.Blockers[0].State = "resolved"
	current.Todo.DoneAt = now.Add(time.Minute)
	current.Todo.UpdatedAt = now.Add(time.Minute)
	rows := port.TopicProgress(context.Background(), "morning")
	if len(rows) != 1 || rows[0].NextAction == nil || rows[0].NextAction.Action != assistantwire.TodoJourneyActionClosed ||
		rows[0].NextAction.AgeSeconds != 0 || !rows[0].NextAction.Since.IsZero() || len(rows[0].Blockers) != 0 || len(rows[0].Milestones) == 0 ||
		rows[0].Milestones[len(rows[0].Milestones)-1].Code != assistantwire.TodoJourneyEventCompleted {
		t.Fatalf("briefing used frozen Journey facts: %+v", rows)
	}
	fingerprint := rows[0].Fingerprint
	feed := db.FeedRow{ID: "feed-current-topic", Conversation: "chat", At: now, Kind: "brief", Ref: "morning", Body: []byte(`{}`)}
	if err := AppendFeed(context.Background(), database, feed, modapi.BriefBody{TopicProgress: rows}); err != nil {
		t.Fatal(err)
	}
	if stored, err := database.AssistantConversationTopicProgressForBriefing(context.Background(), "", db.AssistantConversationTopicProgressMost); err != nil || len(stored) != 0 {
		item, feedErr := database.FeedItem(context.Background(), feed.ID)
		t.Fatalf("actual feed insert did not acknowledge current fingerprint: %+v, %v; refs=%+v feed=%+v feedErr=%v", stored, err, BriefRefs(rows), item, feedErr)
	}
	// A to-do-only milestone after acknowledgement must not re-brief the old Changed/Why/Evidence as new conversation progress.
	current.Todo.DoneAt = now.Add(2 * time.Minute)
	current.Todo.UpdatedAt = now.Add(2 * time.Minute)
	if rows = port.TopicProgress(context.Background(), "morning"); len(rows) != 0 {
		t.Fatalf("Journey-only change re-briefed old prose: %+v", rows)
	}
	// A genuinely new organizer delta is reportable. Redelivering its old feed ID through a BriefBody pointer must not
	// acknowledge it: only an actual new atomic feed insert can do so.
	currentSnapshot, err := database.AssistantConversationTopics(context.Background(), topicProgressTestKey())
	if err != nil {
		t.Fatal(err)
	}
	idx.history["item-2"] = true
	proposed, code, err = Sanitize(context.Background(), "chat", idx, nil, idx.history, []assistantwire.ConversationTopicModelTopic{{
		ID: "topic-current", Title: "Current work", Status: "handed_off", TodoID: "todo-current", SourceItemID: "item-2",
		Changed: "A genuinely new organizer delta.", EvidenceItemIDs: []assistantwire.ConversationItemID{"item-2"},
	}}, now, func(_ context.Context, target, _ string, _ []proto.Item) string { return target }, t.Logf)
	if err != nil || code != "" || len(proposed) != 1 {
		t.Fatalf("new organizer delta = %+v, %q, %v", proposed, code, err)
	}
	board = currentSnapshot.Board
	board.CoveredThroughItemID, board.CoveredThroughSeq, board.UpdatedAt = "item-2", 2, now.Add(3*time.Minute)
	componentOrganize(t, database, currentSnapshot.Topics, proposed, currentSnapshot.Board.Version, board, nil, reader)
	rows = port.TopicProgress(context.Background(), "morning")
	if len(rows) != 1 || rows[0].Fingerprint == fingerprint || rows[0].Changed != "A genuinely new organizer delta." {
		t.Fatalf("new organizer delta was not reportable: %+v", rows)
	}
	if err := AppendFeed(context.Background(), database, feed, &modapi.BriefBody{TopicProgress: rows}); err == nil {
		t.Fatal("duplicate feed insert unexpectedly succeeded")
	}
	stored, err := database.AssistantConversationTopicProgressForBriefing(context.Background(), "", db.AssistantConversationTopicProgressMost)
	if err != nil || len(stored) != 1 || stored[0].LatestFingerprint != rows[0].Fingerprint {
		t.Fatalf("duplicate/no-op acknowledged a newer organizer fingerprint: %+v, %v", stored, err)
	}
}

func TestConversationTopicProgressRealPostgresReadFencesLegacyContentAndGeneration(t *testing.T) {
	database := openTopicProgressDB(t)
	now := time.Now().UTC()
	idx := testSourceIndex{history: map[string]bool{"item-1": true}}
	proposed, code, err := Sanitize(context.Background(), "chat", idx, nil, idx.history, []assistantwire.ConversationTopicModelTopic{{
		ID: "topic-fence", Title: "Current title", Status: "needs_action", SourceItemID: "item-1",
		Changed: "Fresh current delta.", EvidenceItemIDs: []assistantwire.ConversationItemID{"item-1"},
	}}, now, func(_ context.Context, target, _ string, _ []proto.Item) string { return target }, t.Logf)
	if err != nil || code != "" {
		t.Fatal(err)
	}
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: "chat", MachineID: "machine", CoveredThroughItemID: "item-1",
		CoveredThroughSeq: 1, History: "h1", Epoch: 1, Freshness: "fresh", UpdatedAt: now}
	componentOrganize(t, database, nil, proposed, 0, board, nil, nil)
	var title string
	if err := database.QueryRow(context.Background(), `UPDATE assistant_conversation_topics SET title='Legacy retitle'
		WHERE logical_conversation_id='chat' AND id='topic-fence' RETURNING title`).Scan(&title); err != nil {
		t.Fatal(err)
	}
	if rows, err := database.AssistantConversationTopicProgressForBriefing(context.Background(), "", db.AssistantConversationTopicProgressMost); err != nil || len(rows) != 0 {
		t.Fatalf("legacy retitle leaked stale content: %+v, %v", rows, err)
	}
	if err := database.QueryRow(context.Background(), `UPDATE assistant_conversation_topics SET title='Current title'
		WHERE logical_conversation_id='chat' AND id='topic-fence' RETURNING title`).Scan(&title); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRow(context.Background(), `UPDATE logical_conversations SET history='h2',projection_version=projection_version+1
		WHERE machine_id='machine' AND session_id='chat' RETURNING history`).Scan(new(string)); err != nil {
		t.Fatal(err)
	}
	if rows, err := database.AssistantConversationTopicProgressForBriefing(context.Background(), "", db.AssistantConversationTopicProgressMost); err != nil || len(rows) != 0 {
		t.Fatalf("live conversation generation change leaked old evidence: %+v, %v", rows, err)
	}
}

func TestConversationTopicProgressRealPostgresFullBoardProseCap(t *testing.T) {
	database := openTopicProgressDB(t)
	now := time.Now().UTC()
	idx := testSourceIndex{history: map[string]bool{}}
	raw := make([]assistantwire.ConversationTopicModelTopic, 0, 30)
	for i := range 30 {
		id := fmt.Sprintf("item-%02d", i)
		idx.history[id] = true
		raw = append(raw, assistantwire.ConversationTopicModelTopic{ID: assistantwire.ConversationTopicID(fmt.Sprintf("topic-%02d", i)),
			Title: fmt.Sprintf("Topic %02d", i), Status: "needs_action", SourceItemID: assistantwire.ConversationItemID(id),
			Changed: "A fresh evidence-grounded delta.", EvidenceItemIDs: []assistantwire.ConversationItemID{assistantwire.ConversationItemID(id)}})
	}
	proposed, code, err := Sanitize(context.Background(), "chat", idx, nil, idx.history, raw, now,
		func(_ context.Context, target, _ string, _ []proto.Item) string { return target }, t.Logf)
	if err != nil || code != "" || len(proposed) != 30 {
		t.Fatalf("full-board sanitize = %d, %q, %v", len(proposed), code, err)
	}
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: "chat", MachineID: "machine", CoveredThroughItemID: "item-29",
		CoveredThroughSeq: 30, History: "h1", Epoch: 1, Freshness: "fresh", UpdatedAt: now}
	componentOrganize(t, database, nil, proposed, 0, board, nil, nil)
	snapshot, err := database.AssistantConversationTopics(context.Background(), topicProgressTestKey())
	if err != nil || len(snapshot.Topics) != 30 || snapshot.Board.Freshness != "fresh" {
		t.Fatalf("prose cap damaged full board: %+v, %v", snapshot, err)
	}
	rows, err := database.AssistantConversationTopicProgressForBriefing(context.Background(), "", db.AssistantConversationTopicProgressMost)
	if err != nil || len(rows) != assistantwire.ConversationTopicOrganizerProseTopicsMax {
		t.Fatalf("prose-carrying topics = %d, %v; want %d", len(rows), err, assistantwire.ConversationTopicOrganizerProseTopicsMax)
	}
}

func TestConversationTopicProgressRealPostgresUnchangedEchoStaysQuiet(t *testing.T) {
	database := openTopicProgressDB(t)
	now := time.Now().UTC()
	topic := db.AssistantConversationTopicRow{LogicalConversationID: "chat", ID: "topic-existing", Title: "Existing topic",
		Status: "needs_action", SourceItemID: "item-1", UpdatedAt: now}
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: "chat", MachineID: "machine", CoveredThroughItemID: "item-1",
		CoveredThroughSeq: 1, History: "h1", Epoch: 1, Freshness: "fresh", UpdatedAt: now}
	if _, err := database.ApplyAssistantConversationTopicsAutomatic(context.Background(), topicProgressTestKey(), 0, board, []db.AssistantConversationTopicRow{topic}); err != nil {
		t.Fatal(err)
	}
	idx := testSourceIndex{history: map[string]bool{"item-1": true}, references: map[string]string{"c1": "item-1"},
		current: map[string]db.AssistantConversationTopicRow{topic.ID: topic}}
	proposed, code, err := Sanitize(context.Background(), "chat", idx, nil, idx.history, []assistantwire.ConversationTopicModelTopic{{
		ID: assistantwire.ConversationTopicID(topic.ID), Title: topic.Title, Status: assistantwire.ConversationTopicStatus(topic.Status), SourceItemID: "c1",
	}}, now, func(_ context.Context, target, _ string, _ []proto.Item) string { return target }, t.Logf)
	if err != nil || code != "" || len(proposed) != 1 {
		t.Fatalf("sanitize = %+v, %q, %v", proposed, code, err)
	}
	board.UpdatedAt = now.Add(time.Second)
	componentOrganize(t, database, []db.AssistantConversationTopicRow{topic}, proposed, 1, board, nil, nil)
	rows, err := database.AssistantConversationTopicProgressForBriefing(context.Background(), "", db.AssistantConversationTopicProgressMost)
	if err != nil || len(rows) != 0 {
		t.Fatalf("pre-sidecar unchanged echo created a fresh claim: %+v, %v", rows, err)
	}
}

func TestConversationTopicProgressRealPostgresBriefingKeepsFreshEvidenceAfterReopen(t *testing.T) {
	database := openTopicProgressDB(t)
	reopened := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	if err := database.CreateTodo(context.Background(), db.TodoRow{ID: "todo-fresh-reopen", Title: "Fresh reopened work", CreatedAt: reopened.Add(-time.Hour),
		UpdatedAt: reopened, ReopenedAt: &reopened}); err != nil {
		t.Fatal(err)
	}
	idx := testSourceIndex{history: map[string]bool{"item-1": true}}
	proposed, code, err := Sanitize(context.Background(), "chat", idx, nil, idx.history, []assistantwire.ConversationTopicModelTopic{{
		ID: "topic-fresh-reopen", Title: "Fresh reopened work", Status: "resolved", Resolution: "A new decision after reopen.", TodoID: "todo-fresh-reopen",
		SourceItemID: "item-1", Changed: "A fresh decision followed the reopen.", Why: "Post-reopen evidence supports it.", EvidenceItemIDs: []assistantwire.ConversationItemID{"item-1"},
	}}, reopened, func(_ context.Context, target, _ string, _ []proto.Item) string { return target }, t.Logf)
	if err != nil || code != "" || len(proposed) != 1 {
		t.Fatalf("sanitize = %+v, %q, %v", proposed, code, err)
	}
	reader := func(context.Context, string) (JourneyInput, error) {
		return JourneyInput{Todo: assistantwire.TodoJourneyTodo{ID: "todo-fresh-reopen", CreatedAt: reopened.Add(-time.Hour), UpdatedAt: reopened, ReopenedAt: reopened}}, nil
	}
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: "chat", MachineID: "machine", CoveredThroughItemID: "item-1",
		CoveredThroughSeq: 1, History: "h1", Epoch: 1, Freshness: "fresh", UpdatedAt: reopened}
	componentOrganize(t, database, nil, proposed, 0, board, []proto.Item{{ID: "item-1", TS: reopened.Add(time.Minute)}}, reader)
	port := NewBriefingPort(func(context.Context, string) (string, bool) { return "", true }, func() platform.Store { return database }, t.Logf, reader, "manager", nil)
	rows := port.TopicProgress(context.Background(), "morning")
	if len(rows) != 1 || rows[0].Status != assistantwire.ConversationTopicResolved || rows[0].Changed != "A fresh decision followed the reopen." || rows[0].ReopenGeneration == "" {
		t.Fatalf("fresh post-reopen evidence was dropped at briefing: %+v", rows)
	}
}

func TestConversationTopicProgressRealPostgresBriefingUsesResolvedNonDefaultSpace(t *testing.T) {
	database := openTopicProgressDB(t)
	now := time.Now().UTC()
	idx := testSourceIndex{history: map[string]bool{"item-1": true}}
	proposed, code, err := Sanitize(context.Background(), "chat", idx, nil, idx.history, []assistantwire.ConversationTopicModelTopic{{
		ID: "topic-space", Title: "Space-scoped work", Status: "needs_action", SourceItemID: "item-1",
		Changed: "A fresh delta in this space.", EvidenceItemIDs: []assistantwire.ConversationItemID{"item-1"},
	}}, now, func(_ context.Context, target, _ string, _ []proto.Item) string { return target }, t.Logf)
	if err != nil || code != "" || len(proposed) != 1 {
		t.Fatalf("sanitize = %+v, %q, %v", proposed, code, err)
	}
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: "chat", MachineID: "machine", Space: "health", CoveredThroughItemID: "item-1",
		CoveredThroughSeq: 1, History: "h1", Epoch: 1, Freshness: "fresh", UpdatedAt: now}
	componentOrganize(t, database, nil, proposed, 0, board, nil, nil)
	portFor := func(space string) BriefingPort {
		return NewBriefingPort(func(context.Context, string) (string, bool) { return space, true }, func() platform.Store { return database }, t.Logf, nil, "manager", nil)
	}
	if rows := portFor("health").TopicProgress(context.Background(), "morning"); len(rows) != 1 || rows[0].Changed != "A fresh delta in this space." {
		t.Fatalf("resolved non-default space omitted its own progress: %+v", rows)
	}
	for _, space := range []string{"", "other"} {
		if rows := portFor(space).TopicProgress(context.Background(), "morning"); len(rows) != 0 {
			t.Fatalf("space %q received another space's progress: %+v", space, rows)
		}
	}
}

func TestConversationTopicProgressRealPostgresReopenFence(t *testing.T) {
	database := openTopicProgressDB(t)
	reopened := time.Now().UTC().Add(-time.Hour)
	if err := database.CreateTodo(context.Background(), db.TodoRow{ID: "todo-reopened", Title: "Reopened work", CreatedAt: reopened.Add(-3 * time.Hour),
		UpdatedAt: reopened, ReopenedAt: &reopened}); err != nil {
		t.Fatal(err)
	}
	idx := testSourceIndex{history: map[string]bool{"item-1": true}, references: map[string]string{"m1": "item-1"}}
	proposed, code, err := Sanitize(context.Background(), "chat", idx, nil, idx.history, []assistantwire.ConversationTopicModelTopic{{
		ID: "topic-old", Title: "Old completion", Status: "resolved", Resolution: "The old round completed.", TodoID: "todo-reopened",
		SourceItemID: "m1", Changed: "The old round completed.", Why: "Pre-reopen evidence.", EvidenceItemIDs: []assistantwire.ConversationItemID{"m1"},
	}}, reopened, func(_ context.Context, target, _ string, _ []proto.Item) string { return target }, t.Logf)
	if err != nil || code != "" || len(proposed) != 1 {
		t.Fatalf("sanitize = %+v, %q, %v", proposed, code, err)
	}
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: "chat", MachineID: "machine", CoveredThroughItemID: "item-1",
		CoveredThroughSeq: 1, History: "h1", Epoch: 1, Freshness: "fresh", UpdatedAt: reopened}
	componentOrganize(t, database, nil, proposed, 0, board, []proto.Item{{ID: "item-1", TS: reopened.Add(-time.Hour)}}, func(_ context.Context, id string) (JourneyInput, error) {
		return JourneyInput{Todo: assistantwire.TodoJourneyTodo{ID: assistantwire.TodoJourneyID(id), CreatedAt: reopened.Add(-3 * time.Hour), UpdatedAt: reopened, ReopenedAt: reopened}}, nil
	})
	rows, err := database.AssistantConversationTopicProgressForBriefing(context.Background(), "", db.AssistantConversationTopicProgressMost)
	if err != nil || len(rows) != 0 {
		t.Fatalf("pre-reopen completion became fresh: %+v, %v", rows, err)
	}
	snapshot, err := database.AssistantConversationTopics(context.Background(), topicProgressTestKey())
	if err != nil || snapshot == nil || len(snapshot.Topics) != 1 || snapshot.Topics[0].Status != "resolved" {
		t.Fatalf("reopen fencing changed topic board authority: %+v, %v", snapshot, err)
	}
}
