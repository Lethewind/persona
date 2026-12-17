package agyswarm_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	testCoordUUID   = "11111111-2222-3333-4444-555555555555"
	testWorker1UUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	testWorker2UUID = "99999999-8888-7777-6666-555555555555"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func openBrainFrom(rootDir string) func(string) (*os.Root, error) {
	return func(conv string) (*os.Root, error) {
		return agyswarm.OpenBrainDir(rootDir, conv)
	}
}

func TestExtractConversationID(t *testing.T) {
	cases := []struct {
		name      string
		sessionID string
		runtimeID string
		wantConv  string
		wantPfx   string
		wantOK    bool
	}{
		{"default agy", "agy-" + testCoordUUID, "agy", testCoordUUID, "agy-", true},
		{"multi-account agy2", "agy2-" + testCoordUUID, "agy2", testCoordUUID, "agy2-", true},
		{"hyphenated runtime", "agy-work-" + testCoordUUID, "agy-work", testCoordUUID, "agy-work-", true},
		{"custom prefix mismatch runtime", "work-" + testCoordUUID, "agy2", testCoordUUID, "work-", true},
		{"underscore custom prefix", "team_a_" + testCoordUUID, "", testCoordUUID, "team_a_", true},
		{"uppercase uuid rejected? allowed", "agy2-11111111-2222-3333-4444-555555555555", "agy2", testCoordUUID, "agy2-", true},
		{"bare uuid rejected", testCoordUUID, "agy2", "", "", false},
		{"at sign rejected", "agy@2-" + testCoordUUID, "agy@2", "", "", false},
		{"path traversal rejected", "../" + testCoordUUID, "", "", "", false},
		{"short uuid rejected", "agy2-1234", "agy2", "", "", false},
		{"empty rejected", "", "agy2", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conv, pfx, ok := agyswarm.ExtractConversationID(tc.sessionID, tc.runtimeID)
			if ok != tc.wantOK || conv != tc.wantConv || pfx != tc.wantPfx {
				t.Fatalf("ExtractConversationID(%q, %q) = (%q, %q, %v), want (%q, %q, %v)",
					tc.sessionID, tc.runtimeID, conv, pfx, ok, tc.wantConv, tc.wantPfx, tc.wantOK)
			}
		})
	}
}

func TestMemberState(t *testing.T) {
	cases := []struct {
		phase, wake string
		killed      bool
		want        proto.SwarmMemberState
	}{
		{"RUNNING", "working", false, "working"},
		{"RUNNING", "mentions", false, "waiting"},
		{"RUNNING", "all", false, "waiting"},
		{"RUNNING", "working", true, "stopped"},
		{"KILLED", "working", true, "stopped"},
		{"STOPPED", "mentions", false, "stopped"},
		{"RUNNING", "", false, "unknown"},
		{"STARTING", "working", false, "unknown"},
	}
	for _, tc := range cases {
		if got := agyswarm.MemberState(tc.phase, tc.wake, tc.killed); got != tc.want {
			t.Errorf("MemberState(%q, %q, %v) = %q, want %q", tc.phase, tc.wake, tc.killed, got, tc.want)
		}
	}
}

func TestReadInfoAndWorkersActiveSemantics(t *testing.T) {
	root := t.TempDir()
	swarmDir := filepath.Join(root, "brain", testCoordUUID, ".system_generated", "swarm")
	writeFile(t, filepath.Join(swarmDir, "swarm.json"), `{"version":1,"backend":"local","swarm_id":"`+testCoordUUID+`","created_at":"2026-12-17T06:52:08Z"}`)

	// Coordinator is still RUNNING/mentions while all workers are KILLED -> active MUST be false!
	writeFile(t, filepath.Join(swarmDir, "members.json"), `{
		"title": "Finished Swarm",
		"members": {
			"coordinator": {"role":"coordinator","phase":"RUNNING","wake_mode":"mentions","killed":false,"conversation_id":"`+testCoordUUID+`"},
			"worker-b": {"role":"worker","phase":"KILLED","wake_mode":"working","killed":true,"conversation_id":"`+testWorker2UUID+`"},
			"worker-a": {"role":"worker","phase":"KILLED","wake_mode":"mentions","killed":true,"conversation_id":"`+testWorker1UUID+`"}
		}
	}`)

	workers, summary := agyswarm.ReadInfo(openBrainFrom(root), testCoordUUID)
	if summary == nil || !summary.Present || summary.Active {
		t.Fatalf("finished swarm summary = %+v, want present=true active=false", summary)
	}
	if summary.SwarmID != testCoordUUID || summary.Title != "Finished Swarm" ||
		summary.MemberCount != 3 || summary.WorkerCount != 2 || summary.StoppedCount != 2 ||
		summary.WorkingCount != 0 || summary.WaitingCount != 0 {
		t.Fatalf("unexpected finished summary: %+v", summary)
	}
	if len(workers) != 2 || workers[0] != (proto.SwarmWorker{Name: "worker-a", State: "stopped"}) ||
		workers[1] != (proto.SwarmWorker{Name: "worker-b", State: "stopped"}) {
		t.Fatalf("unexpected sorted workers: %+v", workers)
	}

	// Backward-compatible JSON check: swarm_workers entries have ONLY name and state.
	rawW, _ := json.Marshal(workers)
	var arr []map[string]any
	if err := json.Unmarshal(rawW, &arr); err != nil || len(arr[0]) != 2 {
		t.Fatalf("swarm_workers wire shape drifted: %s", rawW)
	}

	// Now make worker-a RUNNING/working -> active becomes true.
	writeFile(t, filepath.Join(swarmDir, "members.json"), `{
		"title": "Active Swarm",
		"members": {
			"coordinator": {"role":"coordinator","phase":"RUNNING","wake_mode":"mentions","killed":false},
			"worker-a": {"role":"worker","phase":"RUNNING","wake_mode":"working","killed":false},
			"worker-b": {"role":"worker","phase":"RUNNING","wake_mode":"all","killed":false}
		}
	}`)
	workers, summary = agyswarm.ReadInfo(openBrainFrom(root), testCoordUUID)
	if summary == nil || !summary.Active || summary.WorkingCount != 1 || summary.WaitingCount != 1 || len(workers) != 2 {
		t.Fatalf("active summary = %+v workers=%+v", summary, workers)
	}
}

func TestReadBoardPaginationIncrementalAndSummary(t *testing.T) {
	root := t.TempDir()
	swarmDir := filepath.Join(root, "brain", testCoordUUID, ".system_generated", "swarm")
	// Also create worker1 brain dir so ResolveWorkerSession resolves it, leaving worker2 unresolved.
	if err := os.MkdirAll(filepath.Join(root, "brain", testWorker1UUID), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(swarmDir, "swarm.json"), `{"version":1,"backend":"local","swarm_id":"`+testCoordUUID+`","created_at":"2026-12-17T06:52:08Z"}`)
	writeFile(t, filepath.Join(swarmDir, "plan.json"), `{
		"goal": {"title":"Speed Audit","line":"Find top bottlenecks"},
		"tasks": {"worker-a":"Audit pipeline","worker-b":"Profile UDF"},
		"threads": [{"id":"t-1","title":"Core","goal":"Core perf","tasks":["worker-a","worker-b"]}]
	}`)
	writeFile(t, filepath.Join(swarmDir, "members.json"), `{
		"title": "Speed Audit",
		"members": {
			"worker-b": {"role":"worker","phase":"KILLED","wake_mode":"working","killed":true,"model":"gemini-4","conversation_id":"`+testWorker2UUID+`","last_read_seq":10},
			"coordinator": {"role":"coordinator","phase":"RUNNING","wake_mode":"mentions","killed":false,"model":"gemini-4","conversation_id":"`+testCoordUUID+`","last_read_seq":12},
			"worker-a": {"role":"worker","phase":"RUNNING","wake_mode":"working","killed":false,"model":"gemini-4","applied_model":"gemini-4","conversation_id":"`+testWorker1UUID+`","last_read_seq":11}
		}
	}`)

	var lines []string
	for i := 1; i <= 12; i++ {
		agent := "worker-a"
		kind := ""
		if i <= 2 {
			agent = "coordinator"
			kind = "brief"
		} else if i%3 == 0 {
			agent = "worker-b"
		}
		lines = append(lines, fmt.Sprintf(`{"seq":%d,"agent":%q,"text":"msg-%d","time":"2026-12-17 01:53:%02d","kind":%q,"request_id":"req-%d"}`, i, agent, i, i, kind, i))
	}
	// Inject malformed JSON line and seq=0 line to verify resilient tolerance.
	lines = append(lines, `{bad json line`, `{"seq":0,"agent":"ghost","text":"ignored"}`)
	writeFile(t, filepath.Join(swarmDir, "board.jsonl"), strings.Join(lines, "\n")+"\n")

	resolver := func(conv string) string {
		return agyswarm.ResolveWorkerSession(testCoordUUID, "agy2-"+testCoordUUID, "agy2-", root, conv, nil)
	}

	t.Run("full read sorts coordinator first, resolves sessions, computes last_post_seq", func(t *testing.T) {
		b := agyswarm.ReadBoard(openBrainFrom(root), testCoordUUID, "agy2-"+testCoordUUID, proto.SwarmQuery{}, resolver)
		if !b.Present || !b.Active || b.LatestSeq != 12 || b.HasMore || b.Truncated {
			t.Fatalf("unexpected board header: present=%v active=%v latest=%d hasMore=%v trunc=%v", b.Present, b.Active, b.LatestSeq, b.HasMore, b.Truncated)
		}
		if b.Swarm == nil || b.Swarm.Title != "Speed Audit" || b.Swarm.SwarmID != testCoordUUID {
			t.Fatalf("unexpected meta: %+v", b.Swarm)
		}
		if b.Plan == nil || b.Plan.Goal == nil || b.Plan.Goal.Title != "Speed Audit" || len(b.Plan.Threads) != 1 {
			t.Fatalf("unexpected plan: %+v", b.Plan)
		}
		if len(b.Members) != 3 || b.Members[0].Name != "coordinator" || b.Members[1].Name != "worker-a" || b.Members[2].Name != "worker-b" {
			t.Fatalf("unexpected member ordering: %+v", b.Members)
		}
		if b.Members[0].SessionID != "agy2-"+testCoordUUID || b.Members[1].SessionID != "agy2-"+testWorker1UUID || b.Members[2].SessionID != "" {
			t.Fatalf("unexpected member session resolution: %+v", b.Members)
		}
		if b.Members[0].LastPostSeq != 2 || b.Members[1].LastPostSeq != 11 || b.Members[2].LastPostSeq != 12 {
			t.Fatalf("unexpected last_post_seq: %+v", b.Members)
		}
		if len(b.Messages) != 12 || b.Messages[0].Time != "2026-12-17 01:53:01" || b.Messages[0].Kind != "brief" {
			t.Fatalf("unexpected messages: len=%d first=%+v", len(b.Messages), b.Messages[0])
		}
	})

	t.Run("tail read with since_seq=0 and limit=3 returns seq 10..12", func(t *testing.T) {
		lim := 3
		b := agyswarm.ReadBoard(openBrainFrom(root), testCoordUUID, "agy2-"+testCoordUUID, proto.SwarmQuery{Limit: &lim}, resolver)
		if len(b.Messages) != 3 || b.Messages[0].Seq != 10 || b.Messages[2].Seq != 12 || !b.HasMore || b.LatestSeq != 12 {
			t.Fatalf("tail read: len=%d hasMore=%v latest=%d msgs=%+v", len(b.Messages), b.HasMore, b.LatestSeq, b.Messages)
		}
	})

	t.Run("explicit limit=0 returns no messages but preserves latest_seq", func(t *testing.T) {
		zero := 0
		b := agyswarm.ReadBoard(openBrainFrom(root), testCoordUUID, "agy2-"+testCoordUUID, proto.SwarmQuery{Limit: &zero}, resolver)
		if len(b.Messages) != 0 || b.LatestSeq != 12 || !b.HasMore {
			t.Fatalf("limit=0: len=%d latest=%d hasMore=%v", len(b.Messages), b.LatestSeq, b.HasMore)
		}
	})

	t.Run("incremental since_seq returns strict seq > since_seq ascending", func(t *testing.T) {
		lim := 2
		b := agyswarm.ReadBoard(openBrainFrom(root), testCoordUUID, "agy2-"+testCoordUUID, proto.SwarmQuery{SinceSeq: 8, Limit: &lim}, resolver)
		if len(b.Messages) != 2 || b.Messages[0].Seq != 9 || b.Messages[1].Seq != 10 || !b.HasMore || b.LatestSeq != 12 {
			t.Fatalf("incremental 8+2: %+v", b.Messages)
		}
		b2 := agyswarm.ReadBoard(openBrainFrom(root), testCoordUUID, "agy2-"+testCoordUUID, proto.SwarmQuery{SinceSeq: 12}, resolver)
		if len(b2.Messages) != 0 || b2.HasMore || b2.LatestSeq != 12 || b2.Plan == nil || len(b2.Members) != 3 {
			t.Fatalf("incremental caught-up: len=%d hasMore=%v latest=%d plan=%v", len(b2.Messages), b2.HasMore, b2.LatestSeq, b2.Plan)
		}
	})

	t.Run("summary=1 skips plan and board bodies", func(t *testing.T) {
		b := agyswarm.ReadBoard(openBrainFrom(root), testCoordUUID, "agy2-"+testCoordUUID, proto.SwarmQuery{Summary: true}, resolver)
		if !b.Present || !b.Active || b.Plan != nil || len(b.Messages) != 0 || b.LatestSeq != 0 || len(b.Members) != 3 {
			t.Fatalf("summary read: present=%v active=%v plan=%v msgs=%d latest=%d members=%d",
				b.Present, b.Active, b.Plan, len(b.Messages), b.LatestSeq, len(b.Members))
		}
		for _, m := range b.Members {
			if m.LastPostSeq != 0 {
				t.Fatalf("summary mode must not scan board for last_post_seq: %+v", m)
			}
		}
	})
}

func TestReadBoardCapsUTF8ClippingAndSecurity(t *testing.T) {
	t.Run("oversized single line and multibyte UTF-8 text clip safely", func(t *testing.T) {
		root := t.TempDir()
		swarmDir := filepath.Join(root, "brain", testCoordUUID, ".system_generated", "swarm")
		writeFile(t, filepath.Join(swarmDir, "swarm.json"), `{"version":1,"swarm_id":"`+testCoordUUID+`"}`)

		// Line 1: normal. Line 2: >512KiB single line (skipped, truncated=true). Line 3: >128KiB 3-byte UTF-8 text (clipped safely).
		hugeLine := fmt.Sprintf(`{"seq":2,"agent":"a","text":"%s"}`, strings.Repeat("x", agyswarm.BoardMaxLineBytes+100))
		bigMultiByte := strings.Repeat("\u2603\u2713\u2605", (agyswarm.MessageMaxTextBytes/9)+500)
		line3 := fmt.Sprintf(`{"seq":3,"agent":"a","text":%q}`, bigMultiByte)
		writeFile(t, filepath.Join(swarmDir, "board.jsonl"),
			`{"seq":1,"agent":"a","text":"ok"}`+"\n"+hugeLine+"\n"+line3+"\n")

		b := agyswarm.ReadBoard(openBrainFrom(root), testCoordUUID, "agy2-"+testCoordUUID, proto.SwarmQuery{}, nil)
		if !b.Present || !b.Truncated {
			t.Fatalf("expected present=true truncated=true, got %+v", b)
		}
		if len(b.Messages) != 2 || b.Messages[0].Seq != 1 || b.Messages[1].Seq != 3 {
			t.Fatalf("expected seq 1 and 3, got %+v", b.Messages)
		}
		if !utf8.ValidString(b.Messages[1].Text) || len(b.Messages[1].Text) > agyswarm.MessageMaxTextBytes {
			t.Fatalf("clipped text invalid UTF-8 or over cap: valid=%v len=%d", utf8.ValidString(b.Messages[1].Text), len(b.Messages[1].Text))
		}
	})

	t.Run("2MiB response payload budget marks truncated and has_more", func(t *testing.T) {
		root := t.TempDir()
		swarmDir := filepath.Join(root, "brain", testCoordUUID, ".system_generated", "swarm")
		writeFile(t, filepath.Join(swarmDir, "swarm.json"), `{"version":1,"swarm_id":"`+testCoordUUID+`"}`)
		payload := strings.Repeat("A", 120<<10) // 120 KiB each; 25 messages = 3 MiB > 2 MiB budget
		var lines []string
		for i := 1; i <= 25; i++ {
			lines = append(lines, fmt.Sprintf(`{"seq":%d,"agent":"w","text":%q}`, i, payload))
		}
		writeFile(t, filepath.Join(swarmDir, "board.jsonl"), strings.Join(lines, "\n")+"\n")

		b := agyswarm.ReadBoard(openBrainFrom(root), testCoordUUID, "agy2-"+testCoordUUID, proto.SwarmQuery{}, nil)
		if !b.Truncated || !b.HasMore || len(b.Messages) == 0 || len(b.Messages) >= 25 || b.LatestSeq != 25 {
			t.Fatalf("tail budget: trunc=%v hasMore=%v len=%d latest=%d", b.Truncated, b.HasMore, len(b.Messages), b.LatestSeq)
		}

		// Incremental from seq 1 also stops at 2MiB budget and marks truncated + has_more.
		b2 := agyswarm.ReadBoard(openBrainFrom(root), testCoordUUID, "agy2-"+testCoordUUID, proto.SwarmQuery{SinceSeq: 1}, nil)
		if !b2.Truncated || !b2.HasMore || len(b2.Messages) == 0 || b2.Messages[0].Seq != 2 {
			t.Fatalf("inc budget: trunc=%v hasMore=%v len=%d", b2.Truncated, b2.HasMore, len(b2.Messages))
		}
	})

	t.Run("oversized metadata/plan/members capped without panic", func(t *testing.T) {
		root := t.TempDir()
		swarmDir := filepath.Join(root, "brain", testCoordUUID, ".system_generated", "swarm")
		writeFile(t, filepath.Join(swarmDir, "swarm.json"), strings.Repeat(" ", 70<<10))
		writeFile(t, filepath.Join(swarmDir, "plan.json"), strings.Repeat(" ", 300<<10))
		writeFile(t, filepath.Join(swarmDir, "members.json"), strings.Repeat(" ", 300<<10))

		b := agyswarm.ReadBoard(openBrainFrom(root), testCoordUUID, "agy2-"+testCoordUUID, proto.SwarmQuery{}, nil)
		if !b.Present || !b.Truncated {
			t.Fatalf("oversized files: present=%v truncated=%v", b.Present, b.Truncated)
		}
	})

	t.Run("symlinks and path traversal rejected", func(t *testing.T) {
		outside := t.TempDir()
		secret := filepath.Join(outside, "secret.json")
		writeFile(t, secret, `{"version":1,"swarm_id":"leaked"}`)

		// Case 1: invalid conversation IDs.
		root := t.TempDir()
		for _, bad := range []string{"", ".", "..", "../outside", "a/b"} {
			b := agyswarm.ReadBoard(openBrainFrom(root), bad, "agy2-x", proto.SwarmQuery{}, nil)
			if b.Present {
				t.Fatalf("bad conv %q unexpectedly present", bad)
			}
		}

		// Case 2: symlinked swarm directory.
		if err := os.MkdirAll(filepath.Join(root, "brain", testCoordUUID, ".system_generated"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(root, "brain", testCoordUUID, ".system_generated", "swarm")); err != nil {
			t.Fatal(err)
		}
		if b := agyswarm.ReadBoard(openBrainFrom(root), testCoordUUID, "agy2-"+testCoordUUID, proto.SwarmQuery{}, nil); b.Present {
			t.Fatalf("symlinked swarm dir must be rejected: %+v", b)
		}

		// Case 3: symlinked file inside real swarm dir.
		swarmDir2 := filepath.Join(root, "brain", testWorker1UUID, ".system_generated", "swarm")
		if err := os.MkdirAll(swarmDir2, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secret, filepath.Join(swarmDir2, "swarm.json")); err != nil {
			t.Fatal(err)
		}
		if b := agyswarm.ReadBoard(openBrainFrom(root), testWorker1UUID, "agy2-"+testWorker1UUID, proto.SwarmQuery{}, nil); b.Present {
			t.Fatalf("symlinked swarm.json must be rejected: %+v", b)
		}
	})
}

func TestRootHelpersAndScanGate(t *testing.T) {
	if got := agyswarm.DataDirFromEnvMap(map[string]string{
		"HOME":                       "/tmp/home1",
		"ANTIGRAVITY_CLI_CONFIG_DIR": "/tmp/custom-agy",
	}); got != "/tmp/custom-agy" {
		t.Fatalf("DataDirFromEnvMap = %q, want /tmp/custom-agy", got)
	}
	if got := agyswarm.DataDirFromEnvSlice([]string{"FOO=bar", "HOME=/tmp/home2"}); got != "/tmp/home2/.gemini/antigravity-cli" {
		t.Fatalf("DataDirFromEnvSlice = %q", got)
	}
	if got := agyswarm.RootFromEnvBytes([]byte("HOME=/tmp/h\x00ANTIGRAVITY_CLI_CONFIG_DIR=/tmp/cfg\x00")); got != "/tmp/cfg" {
		t.Fatalf("RootFromEnvBytes = %q", got)
	}

	root2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root2, "brain"), 0o755); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var extra []string
	var gate agyswarm.ScanGate
	now := time.Now()
	var calls atomic.Int32
	readPID := func(int) string {
		calls.Add(1)
		return root2
	}
	gate.ScanPID(&mu, &extra, "/tmp/default", 1234, func() time.Time { return now }, 30*time.Second, readPID)
	gate.ScanPID(&mu, &extra, "/tmp/default", 1234, func() time.Time { return now.Add(5 * time.Second) }, 30*time.Second, readPID)
	if calls.Load() != 1 || len(extra) != 1 || extra[0] != root2 {
		t.Fatalf("ScanPID calls=%d extra=%v", calls.Load(), extra)
	}

	pfx := agyswarm.PrefixForRoot("/tmp/default", root2, "agy", func(yield func(string, string, string) bool) {
		yield("agy2", root2, "work-"+testCoordUUID)
	}, func(a, b string) bool { return a == b })
	if pfx != "work-" {
		t.Fatalf("PrefixForRoot = %q, want work-", pfx)
	}
}

func TestReadBoardRealReadOnlySample(t *testing.T) {
	sampleRoot := strings.TrimSpace(os.Getenv("PERSONA_SWARM_SAMPLE_ROOT"))
	sampleConv := strings.TrimSpace(os.Getenv("PERSONA_SWARM_SAMPLE_CONV"))
	if sampleRoot == "" || sampleConv == "" {
		t.Skip("set PERSONA_SWARM_SAMPLE_ROOT and PERSONA_SWARM_SAMPLE_CONV to run real read-only sample regression")
	}
	swarmDir := filepath.Join(sampleRoot, "brain", sampleConv, ".system_generated", "swarm")
	if st, err := os.Stat(swarmDir); err != nil || !st.IsDir() {
		t.Skipf("real read-only sample not present at %s: %v", swarmDir, err)
	}

	// Snapshot file metadata before reading and verify we never modify the read-only sample.
	files := []string{"swarm.json", "plan.json", "members.json", "board.jsonl"}
	before := make(map[string]os.FileInfo, len(files))
	for _, name := range files {
		info, err := os.Lstat(filepath.Join(swarmDir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		before[name] = info
	}
	t.Cleanup(func() {
		for _, name := range files {
			after, err := os.Lstat(filepath.Join(swarmDir, name))
			if err != nil {
				t.Errorf("sample file %s missing after read: %v", name, err)
				continue
			}
			if !after.ModTime().Equal(before[name].ModTime()) || after.Size() != before[name].Size() {
				t.Errorf("read-only sample %s changed!", name)
			}
		}
	})

	workers, summary := agyswarm.ReadInfo(openBrainFrom(sampleRoot), sampleConv)
	if summary == nil || !summary.Present || summary.SwarmID != proto.SwarmID(sampleConv) {
		t.Fatalf("real sample summary = %+v, want present=true swarm_id=%s", summary, sampleConv)
	}
	if summary.MemberCount < summary.WorkerCount || len(workers) != summary.WorkerCount || summary.WorkerCount == 0 {
		t.Fatalf("unexpected real sample summary/workers: summary=%+v workers=%d", summary, len(workers))
	}

	resolver := func(conv string) string {
		return agyswarm.ResolveWorkerSession(sampleConv, "agy2-"+sampleConv, "agy2-", sampleRoot, conv, nil)
	}
	board := agyswarm.ReadBoard(openBrainFrom(sampleRoot), sampleConv, "agy2-"+sampleConv, proto.SwarmQuery{}, resolver)
	if !board.Present || board.LatestSeq <= 0 || board.Swarm == nil || board.Swarm.Backend == "" || board.Swarm.Version <= 0 {
		t.Fatalf("unexpected real sample board header: present=%v latest=%d meta=%+v",
			board.Present, board.LatestSeq, board.Swarm)
	}
	if board.Plan == nil || board.Plan.Goal == nil || len(board.Members) == 0 || board.Members[0].Role != "coordinator" {
		t.Fatalf("unexpected real sample plan/members: plan=%+v members=%d", board.Plan, len(board.Members))
	}
	if len(board.Messages) == 0 || board.Messages[len(board.Messages)-1].Seq != board.LatestSeq {
		t.Fatalf("unexpected real sample messages: len=%d latest=%d", len(board.Messages), board.LatestSeq)
	}

	// Incremental read on real sample: since_seq < latest_seq returns strictly newer messages.
	if board.LatestSeq > 1 {
		since := board.LatestSeq / 2
		inc := agyswarm.ReadBoard(openBrainFrom(sampleRoot), sampleConv, "agy2-"+sampleConv, proto.SwarmQuery{SinceSeq: since}, resolver)
		if len(inc.Messages) == 0 || inc.Messages[0].Seq <= since || inc.LatestSeq != board.LatestSeq {
			t.Fatalf("real sample incremental: since=%d len=%d latest=%d", since, len(inc.Messages), inc.LatestSeq)
		}
	}

	// Summary mode on real sample skips plan & messages.
	sum := agyswarm.ReadBoard(openBrainFrom(sampleRoot), sampleConv, "agy2-"+sampleConv, proto.SwarmQuery{Summary: true}, resolver)
	if !sum.Present || sum.Plan != nil || len(sum.Messages) != 0 || len(sum.Members) != len(board.Members) {
		t.Fatalf("real sample summary: present=%v plan=%v msgs=%d members=%d",
			sum.Present, sum.Plan, len(sum.Messages), len(sum.Members))
	}
}
