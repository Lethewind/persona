package logicalhistory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

func openRewindDB(t *testing.T) *db.DB {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	dsn, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	store, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	return store
}

type transcriptNode struct {
	ports.Devices
	mu          sync.Mutex
	path        string
	file        *transcript.File
	onRewind    func(path string) // injected mutation right before rewind plans (e.g. running turn writes refusal/tool_use)
	rewindCalls []json.RawMessage
	previewErr  error
	older       bool  // it does not know report_cut
	lost        error // what the caller hears of a rewind that happened
}

func (*transcriptNode) Request(context.Context, string, json.RawMessage) (any, bool, error) {
	return nil, false, nil
}

func (n *transcriptNode) CallNode(_ context.Context, _, method string, raw json.RawMessage) (json.RawMessage, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch method {
	case assistantwire.DeviceSessionItems:
		var p struct {
			Limit     int `json:"limit"`
			BeforeSeq int `json:"before_seq"`
		}
		_ = json.Unmarshal(raw, &p)
		_, _, _ = n.file.RefreshSpan()
		items, more, span := n.file.Page(p.BeforeSeq, cmp.Or(p.Limit, 1000))
		return json.Marshal(map[string]any{"history": span.History, "items": items, "has_more": more})
	case assistantwire.DeviceSessionRewindPreview:
		if n.previewErr != nil {
			return nil, n.previewErr
		}
		var p assistantwire.RewindPreviewParams
		_ = json.Unmarshal(raw, &p)
		_, _, _ = n.file.RefreshSpan()
		plan, err := n.file.PlanRewindPoint(string(p.TargetItemID))
		if err != nil {
			return nil, err
		}
		if err := plan.Refusal("", false, nil); err != nil {
			return nil, err
		}
		return json.Marshal(plan.Preview())
	case assistantwire.DeviceSessionRewind:
		n.rewindCalls = append(n.rewindCalls, raw)
		if n.onRewind != nil {
			fn := n.onRewind
			n.onRewind = nil
			fn(n.path)
		}
		var p struct {
			TargetItemID     string `json:"target_item_id"`
			ExpectedBoundary string `json:"expected_boundary"`
			Stop             bool   `json:"stop"`
			ReportCut        bool   `json:"report_cut"`
		}
		_ = json.Unmarshal(raw, &p)
		_, _, _ = n.file.RefreshSpan()
		plan, err := n.file.PlanRewindPoint(p.TargetItemID)
		if err != nil {
			return nil, err
		}
		if err := plan.Refusal(p.ExpectedBoundary, p.Stop, nil); err != nil {
			return nil, err
		}
		shown := n.file.Shown()
		from, last, _ := plan.Cut()
		span, _ := n.file.RewoundFrom(from, last)
		if n.lost != nil {
			return nil, n.lost
		}
		return json.Marshal(transcript.CutOf(shown, n.file.Shown()).Report(p.ReportCut && !n.older, nil, map[string]any{
			"prompt":         plan.Prompt(),
			"restore":        "conversation",
			"code_restored":  false,
			"input_cleared":  true,
			"history":        span.History,
			"target_item_id": plan.TargetItemID(),
			"anchor_uuid":    plan.AnchorUUID(),
			"first_message":  plan.FirstMessage(),
			"moved":          plan.Moved(),
		}))
	case assistantwire.DeviceSessionBranches:
		return json.Marshal(map[string]any{"branches": n.file.BranchPoints()})
	case assistantwire.DeviceSessionBranchSubtree:
		var p struct {
			RootUUID string `json:"root_uuid"`
			Unfolded bool   `json:"unfolded"`
		}
		_ = json.Unmarshal(raw, &p)
		items, partial, err := n.file.BranchSubtree(p.RootUUID, !p.Unfolded)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"root_uuid": p.RootUUID, "items": items, "partial": partial})
	}
	return json.RawMessage(`{}`), nil
}

type rewindHost struct {
	fakeHost
	store      *db.DB
	node       ports.Devices
	superseded *[]string
	feeds      []assistantwire.FeedItem
}

func (h rewindHost) Store() platform.Store                     { return h.store }
func (h rewindHost) PhysicalDevices() ports.Devices            { return h.node }
func (rewindHost) IsMain(context.Context, string, string) bool { return true }
func (h rewindHost) SupersedeQuotes(_ context.Context, _ string, ids []string) {
	*h.superseded = append(*h.superseded, ids...)
}
func (h rewindHost) RawFeed(context.Context, string, time.Time) ([]assistantwire.FeedItem, error) {
	return h.feeds, nil
}

func appendJSONLine(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

// The cut moves to an earlier item after the conversation was read and before the computer rewinds it: a turn that is being stopped
// writes a tool call that nobody answers any more. The branch, its anchor, the cards and the quotes are of what really went, the
// line written last included.
func TestTheBranchIsWhatTheComputerCut(t *testing.T) {
	for _, older := range []bool{false, true} {
		t.Run(fmt.Sprintf("a computer that names only the point %v", older), func(t *testing.T) { theBranchIsWhatTheComputerCut(t, older) })
	}
}

func theBranchIsWhatTheComputerCut(t *testing.T, older bool) {
	store := openRewindDB(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "chat.jsonl")
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)

	// Turn 1: u1 -> a1
	// Turn 2 (running): u2 -> a2_text (message.id="msg2") -> a2_next (separate message.id="msg3")
	appendJSONLine(t, path, map[string]any{
		"type": "user", "uuid": "u1", "parentUuid": nil, "timestamp": t0.Format(time.RFC3339),
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Hi"}}},
	})
	appendJSONLine(t, path, map[string]any{
		"type": "assistant", "uuid": "a1", "parentUuid": "u1", "timestamp": t0.Add(time.Second).Format(time.RFC3339),
		"message": map[string]any{"id": "msg1", "role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": "Hello"}}},
	})
	appendJSONLine(t, path, map[string]any{
		"type": "user", "uuid": "u2", "parentUuid": "a1", "timestamp": t0.Add(time.Minute).Format(time.RFC3339),
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Do work"}}},
	})
	appendJSONLine(t, path, map[string]any{
		"type": "assistant", "uuid": "a2_text", "parentUuid": "u2", "timestamp": t0.Add(time.Minute + time.Second).Format(time.RFC3339),
		"message": map[string]any{"id": "msg2", "role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Step 1"}}},
	})
	appendJSONLine(t, path, map[string]any{
		"type": "assistant", "uuid": "a2_mid", "parentUuid": "a2_text", "timestamp": t0.Add(time.Minute + 2*time.Second).Format(time.RFC3339),
		"message": map[string]any{"id": "msg3", "role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Step 2"}}},
	})

	tf := transcript.NewFile(path)
	node := &transcriptNode{
		path: path, file: tf, older: older,
		onRewind: func(p string) {
			appendJSONLine(t, p, map[string]any{
				"type": "assistant", "uuid": "a2_tool", "parentUuid": "a2_mid", "timestamp": t0.Add(time.Minute + 3*time.Second).Format(time.RFC3339),
				"message": map[string]any{"id": "msg2", "role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "call_1", "name": "Bash", "input": map[string]any{}}}},
			})
		},
	}
	var superseded []string
	feeds := []assistantwire.FeedItem{
		{ID: "card-t1", At: t0.Add(2 * time.Second)},
		{ID: "card-step1", At: t0.Add(time.Minute + time.Second)},
		{ID: "card-step2", At: t0.Add(time.Minute + 2*time.Second)},
	}
	c := New(rewindHost{fakeHost: fakeHost{platformtest.NewBase(t)}, store: store, node: node, superseded: &superseded, feeds: feeds})

	// Rewind to a2_mid#0 with stop=true and expected_boundary="a2_mid" (exact preview boundary!).
	out, err := c.Rewind(t.Context(), "server", devicewire.NodeCall{
		MachineID: "server",
		Method:    assistantwire.DeviceSessionRewind,
		Params:    json.RawMessage(`{"session_id":"chat","target_item_id":"a2_mid#0","restore":"conversation","reason":"rewind","stop":true,"expected_boundary":"a2_mid"}`),
	})
	if err != nil {
		t.Fatalf("Rewind error: %v", err)
	}
	var ans struct {
		TargetItemID string         `json:"target_item_id"`
		Moved        bool           `json:"moved"`
		BranchID     proto.BranchID `json:"branch_id"`
	}
	if err := json.Unmarshal(out, &ans); err != nil {
		t.Fatal(err)
	}
	br, storedItems, err := store.GetCommittedBranch(t.Context(), "server", "chat", ans.BranchID)
	if err != nil {
		t.Fatal(err)
	}
	// Check what the node ACTUALLY left in the transcript!
	remaining, _, _ := tf.Page(0, 1000)
	var remIDs, brIDs []string
	for _, it := range remaining {
		remIDs = append(remIDs, it.ID)
	}
	for _, it := range storedItems {
		brIDs = append(brIDs, it.ID)
	}
	want := []string{"a2_text#0", "a2_mid#0", "a2_tool#0"}
	if older { // what it wrote last it does not say
		want = want[:2]
	}
	if ans.TargetItemID != "a2_text#0" || !ans.Moved || string(br.ReplacedItemID) != ans.TargetItemID || br.AnchorItemID != "u2#0" || !slices.Equal(brIDs, want) ||
		!slices.Equal(remIDs, []string{"u1#0", "a1#0", "u2#0"}) || !slices.Equal(superseded, want) || !slices.Equal(br.FeedIDs, []proto.FeedID{"card-step1", "card-step2"}) {
		t.Fatalf("the computer cut at %s (moved %v) and left %v; kept from %s after %s: %v, cards %v, quotes %v", ans.TargetItemID, ans.Moved, remIDs,
			br.ReplacedItemID, br.AnchorItemID, brIDs, br.FeedIDs, superseded)
	}
	if strings.Contains(string(out), "cut_") {
		t.Fatalf("the client is told %s", out)
	}
}

// A reply that begins with its thinking is cut there, which is not further back than asked: whether a rewind moved is the computer's word.
func TestARewindToAThinkingReplyDidNotMove(t *testing.T) {
	store := openRewindDB(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "chat.jsonl")
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)

	appendJSONLine(t, path, map[string]any{
		"type": "user", "uuid": "u1", "parentUuid": nil, "timestamp": t0.Format(time.RFC3339),
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Hi"}}},
	})
	appendJSONLine(t, path, map[string]any{
		"type": "assistant", "uuid": "a1_think", "parentUuid": "u1", "timestamp": t0.Add(time.Second).Format(time.RFC3339),
		"message": map[string]any{"id": "msg1", "role": "assistant", "content": []any{map[string]any{"type": "thinking", "thinking": "considering..."}}},
	})
	appendJSONLine(t, path, map[string]any{
		"type": "assistant", "uuid": "a1_text", "parentUuid": "a1_think", "timestamp": t0.Add(2 * time.Second).Format(time.RFC3339),
		"message": map[string]any{"id": "msg1", "role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": "Hello"}}},
	})

	tf := transcript.NewFile(path)
	_, _, _ = tf.RefreshSpan()
	plan, err := tf.PlanRewindPoint("a1_text#0")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Moved() || plan.TargetItemID() != "a1_think#0" {
		t.Fatalf("the fixture: %q, moved %v", plan.TargetItemID(), plan.Moved())
	}
	node := &transcriptNode{path: path, file: tf}
	var superseded []string
	c := New(rewindHost{fakeHost: fakeHost{platformtest.NewBase(t)}, store: store, node: node, superseded: &superseded})

	out, err := c.Rewind(t.Context(), "server", devicewire.NodeCall{
		MachineID: "server",
		Method:    assistantwire.DeviceSessionRewind,
		Params:    json.RawMessage(`{"session_id":"chat","target_item_id":"a1_text#0","restore":"conversation","reason":"rewind"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var ans struct {
		Moved        bool   `json:"moved"`
		TargetItemID string `json:"target_item_id"`
	}
	_ = json.Unmarshal(out, &ans)
	if ans.Moved || ans.TargetItemID != "a1_think#0" {
		t.Fatalf("answer %s", out)
	}
}

// Two rewinds of one conversation at once are done one after the other, so nothing that went is kept twice.
func TestRewindsOfOneConversationTakeTurns(t *testing.T) {
	store := openRewindDB(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "chat.jsonl")
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)

	for _, l := range []map[string]any{
		{"type": "user", "uuid": "u1", "parentUuid": nil, "timestamp": t0.Format(time.RFC3339), "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "T1"}}}},
		{"type": "assistant", "uuid": "a1", "parentUuid": "u1", "timestamp": t0.Add(time.Second).Format(time.RFC3339), "message": map[string]any{"id": "m1", "role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": "A1"}}}},
		{"type": "user", "uuid": "u2", "parentUuid": "a1", "timestamp": t0.Add(time.Minute).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "T2"}}}},
		{"type": "assistant", "uuid": "a2", "parentUuid": "u2", "timestamp": t0.Add(time.Minute + time.Second).Format(time.RFC3339), "message": map[string]any{"id": "m2", "role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": "A2"}}}},
		{"type": "user", "uuid": "u3", "parentUuid": "a2", "timestamp": t0.Add(2 * time.Minute).Format(time.RFC3339), "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "T3"}}}},
		{"type": "assistant", "uuid": "a3", "parentUuid": "u3", "timestamp": t0.Add(2*time.Minute + time.Second).Format(time.RFC3339), "message": map[string]any{"id": "m3", "role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": "A3"}}}},
	} {
		appendJSONLine(t, path, l)
	}

	// Both read the conversation before either rewinds it, when they are let, and the later message is rewound to first.
	moment := func(c <-chan struct{}) {
		select {
		case <-c:
		case <-time.After(500 * time.Millisecond):
		}
	}
	tf := transcript.NewFile(path)
	itemsCount := 0
	bothSnapshotted := make(chan struct{})
	u3Done := make(chan struct{})
	var closed sync.Once
	var mu sync.Mutex

	gatedNode := &gatedNode{
		inner: &transcriptNode{path: path, file: tf},
		onCall: func(method string, raw json.RawMessage) {
			if method == assistantwire.DeviceSessionItems {
				mu.Lock()
				itemsCount++
				if itemsCount == 2 {
					close(bothSnapshotted)
				}
				mu.Unlock()
				moment(bothSnapshotted)
			}
			if method == assistantwire.DeviceSessionRewind {
				var p struct {
					TargetItemID string `json:"target_item_id"`
				}
				_ = json.Unmarshal(raw, &p)
				if p.TargetItemID == "u2#0" {
					moment(u3Done)
				}
			}
		},
		afterCall: func(method string, raw json.RawMessage) {
			if method == assistantwire.DeviceSessionRewind {
				var p struct {
					TargetItemID string `json:"target_item_id"`
				}
				_ = json.Unmarshal(raw, &p)
				if p.TargetItemID == "u3#0" {
					closed.Do(func() { close(u3Done) })
				}
			}
		},
	}
	var superseded []string
	c := New(rewindHost{fakeHost: fakeHost{platformtest.NewBase(t)}, store: store, node: gatedNode, superseded: &superseded})

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errs[0] = c.Rewind(t.Context(), "server", devicewire.NodeCall{
			MachineID: "server", Method: assistantwire.DeviceSessionRewind,
			Params: json.RawMessage(`{"session_id":"chat","target_item_id":"u3#0","restore":"conversation","reason":"rewind"}`),
		})
	}()
	go func() {
		defer wg.Done()
		_, errs[1] = c.Rewind(t.Context(), "server", devicewire.NodeCall{
			MachineID: "server", Method: assistantwire.DeviceSessionRewind,
			Params: json.RawMessage(`{"session_id":"chat","target_item_id":"u2#0","restore":"conversation","reason":"rewind"}`),
		})
	}()
	wg.Wait()
	for _, err := range errs { // the second one may find its message gone
		var re *rpc.Error
		if err != nil && (!errors.As(err, &re) || re.Code != "rewind_mismatch") {
			t.Fatal(err)
		}
	}
	branches, err := store.ListCommittedBranches(t.Context(), "server", "chat")
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]int{}
	for _, b := range branches {
		_, items, err := store.GetCommittedBranch(t.Context(), "server", "chat", b.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			kept[it.ID]++
		}
	}
	if want := map[string]int{"u2#0": 1, "a2#0": 1, "u3#0": 1, "a3#0": 1}; !maps.Equal(kept, want) {
		t.Fatalf("kept %v in %d branches, want %v", kept, len(branches), want)
	}
}

type gatedNode struct {
	ports.Devices
	inner     *transcriptNode
	onCall    func(method string, raw json.RawMessage)
	afterCall func(method string, raw json.RawMessage)
}

func (*gatedNode) Request(context.Context, string, json.RawMessage) (any, bool, error) {
	return nil, false, nil
}
func (g *gatedNode) CallNode(ctx context.Context, m, method string, raw json.RawMessage) (json.RawMessage, error) {
	if g.onCall != nil {
		g.onCall(method, raw)
	}
	out, err := g.inner.CallNode(ctx, m, method, raw)
	if g.afterCall != nil {
		g.afterCall(method, raw)
	}
	return out, err
}

// A computer from before the preview is rewound all the same, whichever way it says that it does not know it.
func TestAComputerWithoutPreviewsIsRewound(t *testing.T) {
	store := openRewindDB(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "chat.jsonl")
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	appendJSONLine(t, path, map[string]any{
		"type": "user", "uuid": "u1", "parentUuid": nil, "timestamp": t0.Format(time.RFC3339),
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Hi"}}},
	})
	appendJSONLine(t, path, map[string]any{
		"type": "assistant", "uuid": "a1", "parentUuid": "u1", "timestamp": t0.Add(time.Second).Format(time.RFC3339),
		"message": map[string]any{"id": "m1", "role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": "Hello"}}},
	})
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"plain old node", &rpc.Error{Message: "unknown method session.rewind_preview"}},
		{"code unknown_method", &rpc.Error{Code: "unknown_method", Message: "method not found"}},
		{"prefixed unsupported", &rpc.Error{Code: "unsupported", Message: "unsupported: unknown method session.rewind_preview"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tf := transcript.NewFile(path)
			node := &transcriptNode{path: path, file: tf, previewErr: tc.err}
			var superseded []string
			c := New(rewindHost{fakeHost: fakeHost{platformtest.NewBase(t)}, store: store, node: node, superseded: &superseded})
			_, err := c.Rewind(t.Context(), "server", devicewire.NodeCall{
				MachineID: "server", Method: assistantwire.DeviceSessionRewind,
				Params: json.RawMessage(`{"session_id":"chat","target_item_id":"u1#0","restore":"conversation","reason":"rewind"}`),
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
}

// The computer rewound the conversation, and this process ended, or lost it, before anything of that was kept: what went is still
// there, once, as the branch the computer itself lists.
func TestABranchNobodyKeptIsStillListed(t *testing.T) {
	store := openRewindDB(t)
	path := filepath.Join(t.TempDir(), "chat.jsonl")
	parent := any(nil)
	for i, uuid := range []string{"u1", "a1", "u2", "a2"} {
		role := map[byte]string{'u': "user", 'a': "assistant"}[uuid[0]]
		appendJSONLine(t, path, map[string]any{"type": role, "uuid": uuid, "parentUuid": parent, "timestamp": time.Date(2026, 1, 2, 10, i, 0, 0, time.UTC).Format(time.RFC3339),
			"message": map[string]any{"id": "m" + uuid, "role": role, "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": "words of " + uuid}}}})
		parent = uuid
	}
	node := &transcriptNode{path: path, file: transcript.NewFile(path), lost: errors.New("connection lost")}
	var superseded []string
	host := rewindHost{fakeHost: fakeHost{platformtest.NewBase(t)}, store: store, node: node, superseded: &superseded}
	if _, err := New(host).Rewind(t.Context(), "server", devicewire.NodeCall{MachineID: "server", Method: assistantwire.DeviceSessionRewind,
		Params: json.RawMessage(`{"session_id":"chat","target_item_id":"u2#0","restore":"conversation","reason":"rewind"}`)}); err == nil {
		t.Fatal("the lost answer was heard")
	}
	next := New(host) // the next process
	params := json.RawMessage(`{"session_id":"chat","limit":80}`)
	page, err := node.CallNode(t.Context(), "server", assistantwire.DeviceSessionItems, params)
	if err != nil {
		t.Fatal(err)
	}
	var shown struct {
		Items []proto.Item          `json:"items"`
		Tails []proto.BranchSummary `json:"tail_branches"`
	}
	if err := json.Unmarshal(next.OverlayBranches(t.Context(), "server", params, page), &shown); err != nil {
		t.Fatal(err)
	}
	if len(shown.Items) != 2 || len(shown.Tails) != 1 || shown.Tails[0].BranchID != "node:u2" || shown.Tails[0].ItemCount != 2 {
		t.Fatalf("shows %d items and the branches %+v", len(shown.Items), shown.Tails)
	}
	sub, err := next.readNodeSubtree(t.Context(), "server", "chat", "u2", false)
	if err != nil || len(sub.items) != 2 || sub.items[0].Text != "words of u2" {
		t.Fatalf("the branch has %+v, %v", sub, err)
	}
}

// A conversation longer than one read goes on after the item before the cut, wherever a read ends and wherever the computer moves the
// cut to; and all that went is counted and superseded, also what is too much to be kept whole.
func TestTheBranchOfALongConversation(t *testing.T) {
	const turns = 1002 // two items each; a read has 2000
	for _, tc := range []struct {
		name, target   string
		older, refused bool // it does not say what it cut; the whole first turn was refused, so the cut goes back to its beginning
		from, anchor   string
		items          int
	}{
		{name: "at the first item of a read", target: "u3#0", from: "u3#0", anchor: "a2#0", items: 2000},
		{name: "at the first item of a read, older computer", target: "u3#0", older: true, from: "u3#0", anchor: "a2#0", items: 2000},
		{name: "moved to the first item of all", target: "a1002#0", refused: true, from: "u1#0", items: 1 + 2003},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := openRewindDB(t)
			path := filepath.Join(t.TempDir(), "chat.jsonl")
			var file strings.Builder
			parent, enc := any(nil), json.NewEncoder(&file)
			say := func(role, uuid string, more map[string]any) {
				l := map[string]any{"type": role, "uuid": uuid, "parentUuid": parent, "timestamp": "2026-01-02T10:00:00Z",
					"message": map[string]any{"id": "m" + uuid, "role": role, "content": []any{map[string]any{"type": "text", "text": "words of " + uuid}}}}
				maps.Copy(l, more)
				if err := enc.Encode(l); err != nil {
					t.Fatal(err)
				}
				parent = uuid
			}
			for i := range turns {
				if role := "user"; i == 0 || !tc.refused {
					say(role, fmt.Sprintf("u%d", i+1), nil)
				} else {
					say("assistant", fmt.Sprintf("b%d", i+1), nil)
				}
				say("assistant", fmt.Sprintf("a%d", i+1), nil)
			}
			if tc.refused {
				parent = "a1001"
				lines := strings.SplitAfter(file.String(), "\n")
				file.Reset()
				file.WriteString(strings.Join(lines[:len(lines)-2], ""))
				say("assistant", "a1002", map[string]any{"isApiErrorMessage": true, "message": map[string]any{"id": "ma1002", "role": "assistant", "stop_reason": "refusal",
					"content": []any{map[string]any{"type": "text", "text": "refused"}}}})
			}
			if err := os.WriteFile(path, []byte(file.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			node := &transcriptNode{path: path, file: transcript.NewFile(path), older: tc.older}
			var superseded []string
			c := New(rewindHost{fakeHost: fakeHost{platformtest.NewBase(t)}, store: store, node: node, superseded: &superseded})
			out, err := c.Rewind(t.Context(), "server", devicewire.NodeCall{MachineID: "server", Method: assistantwire.DeviceSessionRewind,
				Params: json.RawMessage(`{"session_id":"chat","target_item_id":"` + tc.target + `","restore":"conversation","reason":"rewind"}`)})
			if err != nil {
				t.Fatal(err)
			}
			branches, err := store.ListCommittedBranches(t.Context(), "server", "chat")
			if err != nil || len(branches) != 1 {
				t.Fatalf("branches %+v, %v; answer %s", branches, err, out)
			}
			b := branches[0]
			if string(b.ReplacedItemID) != tc.from || string(b.AnchorItemID) != tc.anchor || b.ItemCount != tc.items || b.Partial != (tc.items > db.MaxBranchSnapshotItems) {
				t.Errorf("branch from %s after %q, %d items, partial %v", b.ReplacedItemID, b.AnchorItemID, b.ItemCount, b.Partial)
			}
			if gone := slices.Compact(slices.Sorted(slices.Values(superseded))); len(superseded) != tc.items || len(gone) != tc.items {
				t.Errorf("%d quotes superseded, %d different", len(superseded), len(gone))
			}
		})
	}
}
