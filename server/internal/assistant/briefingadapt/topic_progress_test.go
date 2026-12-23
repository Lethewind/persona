package briefingadapt

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

func topicProgressFixture() assistantwire.ConversationTopicProgress {
	return assistantwire.ConversationTopicProgress{
		ConversationID: wireids.ConversationID("chat-1"), MachineID: "server", ManagerID: "manager-a", TopicID: "topic-1", Title: "Release plan",
		Status: assistantwire.ConversationTopicHandedOff, Changed: "The rollout window was confirmed.",
		Why: "The owner selected Friday.", EvidenceItemIDs: []assistantwire.ConversationItemID{"item-1"},
		TodoID: wireids.TodoID("todo-1"), SourceItemID: "item-1",
		NextAction: &assistantwire.TodoJourneyNextAction{Action: assistantwire.TodoJourneyActionAnswerDecision,
			Reason: assistantwire.TodoJourneyReasonDecision, Target: assistantwire.TodoJourneyTargetDecision},
		Blockers:     []assistantwire.ConversationTopicProgressBlocker{{ID: "blocker-1", Kind: "owner_decision", TargetRef: "Friday rollout"}},
		BlockerTotal: 1, Fingerprint: strings.Repeat("a", 64),
	}
}

func TestTopicProgressVisibleCopyTrilingual(t *testing.T) {
	row := topicProgressFixture()
	for lang, want := range map[string]string{"en": "Changed:", "zh-Hans": "变化：", "ja": "変化："} {
		lines := (&Runner{}).topicProgressLines(lang, []assistantwire.ConversationTopicProgress{row})
		if len(lines) != 1 || !strings.Contains(lines[0], want) || strings.Contains(lines[0], "assistant-briefing.") {
			t.Fatalf("%s topic copy = %q", lang, lines)
		}
	}
}

func TestTopicProgressDefeatsQuietSkipAndSharesEveryProjection(t *testing.T) {
	h := newFakeHost(t)
	row := topicProgressFixture()
	row.MachineID = "former-server" // the card links to the computer's current id
	h.tasks.topicRows = []assistantwire.ConversationTopicProgress{row}
	r := newRunner(h)
	now := time.Now().UTC()
	skipCalls := 0
	_, skipped := r.StartUnlessQuiet(context.Background(), modapi.BriefTaskInfo{ID: "morning", Label: "Morning briefing", Facts: true}, now, func() bool {
		skipCalls++
		return true
	})
	if skipped || skipCalls != 0 {
		t.Fatalf("fresh topic progress was quiet-skipped: skipped=%v calls=%d", skipped, skipCalls)
	}
	lines := h.prompts.lastBrief.TopicProgress
	if len(lines) != 1 || !strings.Contains(lines[0], "The rollout window was confirmed.") ||
		!strings.Contains(lines[0], "topic_action_answer_decision") || !strings.Contains(lines[0], "Friday rollout") {
		t.Fatalf("model topic facts = %q", lines)
	}
	run := r.ofTask("morning")
	if run == nil || len(run.Facts.TopicProgress) != 1 {
		t.Fatalf("retained run = %+v", run)
	}
	pages, plain, _ := r.RenderCards(run.Facts, "Morning briefing", "", "", "Open", "")
	if len(pages) == 0 {
		t.Fatal("topic card pages are empty")
	}
	cardJSON, _ := json.Marshal(pages[0].Card)
	if !strings.Contains(plain, "The rollout window was confirmed.") || !strings.Contains(plain, "Friday rollout") ||
		!strings.Contains(string(cardJSON), "machine=server") || !strings.Contains(string(cardJSON), "manager=manager-a") {
		t.Fatalf("card/plain fallback omitted topic facts: %q", plain)
	}
	scheduled := modapi.BriefScheduleRun{RefID: "morning", SessionID: "brief-chat", Due: now}
	r.Sent(scheduled)
	r.Sent(scheduled) // repeated completion uses the same feed occurrence; acknowledgement is atomic inside the store
	if len(h.feed.items) != 1 {
		t.Fatalf("feed items = %d", len(h.feed.items))
	}
	body, ok := h.feed.items[0].body.(modapi.BriefBody)
	if !ok || len(body.TopicProgress) != 1 || body.TopicProgress[0].Changed != "The rollout window was confirmed." {
		t.Fatalf("feed body = %#v", h.feed.items[0].body)
	}
	raw, err := json.Marshal(body)
	if err != nil || !strings.Contains(string(raw), `"topic_progress"`) || strings.Contains(string(raw), `"fingerprint"`) {
		t.Fatalf("additive old-client-safe feed JSON = %s, %v", raw, err)
	}
}

func TestTopicProgressQuietDayAndDeterministicFallback(t *testing.T) {
	quiet := newFakeHost(t)
	r := newRunner(quiet)
	now := time.Now().UTC()
	_, skipped := r.StartUnlessQuiet(context.Background(), modapi.BriefTaskInfo{ID: "morning", Facts: true}, now, func() bool { return true })
	if !skipped || r.TaskRunCount() != 0 {
		t.Fatalf("quiet day changed briefing state: skipped=%v runs=%d", skipped, r.TaskRunCount())
	}

	h := newFakeHost(t)
	h.tasks.topicRows = []assistantwire.ConversationTopicProgress{topicProgressFixture()}
	r = newRunner(h)
	task := modapi.BriefTaskInfo{ID: "morning", Label: "Morning briefing", FallbackLabel: "Morning briefing", Facts: true}
	r.Start(context.Background(), task, now)
	failed := modapi.BriefScheduleRun{RefID: "morning", Due: now}
	r.NotStarted(context.Background(), task, failed, false)
	r.NotStarted(context.Background(), task, failed, false) // the existing occurrence receipt prevents a duplicate fallback
	if len(h.delivery.fallbacks) != 1 || len(h.feed.items) != 1 {
		t.Fatalf("fallback delivery/feed = %d/%d", len(h.delivery.fallbacks), len(h.feed.items))
	}
	fallback := h.delivery.fallbacks[0]
	if len(fallback.Facts.TopicProgress) != 1 || fallback.Facts.TopicProgress[0].Changed != "The rollout window was confirmed." {
		t.Fatalf("deterministic fallback invented or lost a delta: %+v", fallback.Facts.TopicProgress)
	}
	_, plain, _ := r.RenderCards(fallback.Facts, fallback.Label, "", fallback.Header, "", "")
	if !strings.Contains(plain, "The rollout window was confirmed.") || !strings.Contains(plain, "topic_action_answer_decision") {
		t.Fatalf("fallback card disagrees with model/feed facts: %q", plain)
	}
}
