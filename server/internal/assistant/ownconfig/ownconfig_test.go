package ownconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// maxBatch is the bound these tests read manager.json with. The root passes its own (supervise_batch.go), and the
// root's TestOwnConfigReadsWithTheSupervisionBatchBound pins that one.
const maxBatch = 1440

// The manager's manager.json goes over the hub's hello section by section; what it lacks keeps the hello's (an older
// hub still sends them), and a machine it names that the hub doesn't have is not used.
func TestOwnConfigOverTheHello(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	mine := `{"id":"x","token":"bus","assistant":{"owner":" Example ","machine":"laptop","launcher":"codex","memory_dreaming":true,"outbound_voice_gate":"advisory","outbound_compose_mode":"shadow","outbound_doc_brief_mode":"enforce","complete_agentless_todos":true,"auto_approve_reversible_settings":true,"internal_fleet_autonomy":true,"supervision_batch_minutes":45,"closed_worktree_ttl_hours":72},
		"agents":{"triage":{"max_retries":2,"account_exhaustion_max_retries":3}},"kb":{"enabled":false,"read_only":true,"text_days":30,"trash_days":15,"select_days":7,"ai":{"model":"k"},"attachment_days_by_source":{"chat":3650,"off":0,"neg":-1}},
		"ai":{"base_url":"https://gateway.example.com","model":"m"},
		"inbox":{"triage_ai":{"model":"t"},"agent":{"machine":"gone"}},"hook_timeout_minutes":0}`
	if err := os.WriteFile(file, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Read(file, maxBatch)
	if err != nil {
		t.Fatal(err)
	}
	hub := assistantwire.Hello{OwnerNotes: "the hub's notes", Assistant: assistantwire.Placement{MachineID: "server", Machines: []string{"server", "laptop"}},
		Models: assistantwire.HubModels{JudgeAI: &aiwire.Config{Model: "old"}, InboxAgentMachine: "server"},
		Notify: assistantwire.NotifyTimings{LongTurnMS: 5}}
	h := c.Over(hub)
	if h.Owner != "Example" || h.OwnerNotes != "the hub's notes" || h.Assistant.MachineID != "laptop" || h.Assistant.Launcher != "codex" ||
		!h.Assistant.MemoryDreaming || h.Assistant.OutboundVoiceGate != proto.OutboundVoiceGateModeAdvisory || h.Assistant.OutboundComposeMode != "shadow" || h.Assistant.OutboundDocBriefMode != "enforce" || !h.Assistant.CompleteAgentlessTodos || !h.Assistant.AutoApproveReversibleSettings || !h.Assistant.InternalFleetAutonomy || h.Assistant.SupervisionBatchMinutes == nil ||
		*h.Assistant.SupervisionBatchMinutes != 45 || h.Assistant.ClosedWorktreeTTLHours == nil || *h.Assistant.ClosedWorktreeTTLHours != 72 {
		t.Fatalf("assistant %+v %q %q", h.Assistant, h.Owner, h.OwnerNotes)
	}
	if h.Agents.Triage.MaxRetries != 2 || h.Agents.Triage.AccountExhaustionMaxRetries != 3 || h.KB == nil || !h.KB.Off || !h.KB.ReadOnly || h.KB.TextDays != 30 || h.Models.KBAI == nil || h.Models.KBAI.Model != "k" {
		t.Fatalf("agents/kb %+v %+v %+v", h.Agents, h.KB, h.Models.KBAI)
	}
	if len(h.KB.AttachmentDaysBySource) != 1 || h.KB.AttachmentDaysBySource["chat"] != 3650 || h.KB.AttachmentDays != 0 || h.KB.TrashDays != 15 || h.KB.SelectDays != 7 {
		t.Fatalf("attachment/gc days %+v", h.KB)
	}
	// Of inbox each of the hello's keys is replaced only when manager.json has it: its judge model stays the hello's.
	if h.Models.AI.Model != "m" || h.Models.TriageAI == nil || h.Models.TriageAI.Model != "t" || h.Models.JudgeAI == nil ||
		h.Models.JudgeAI.Model != "old" || h.Models.InboxAgentMachine != "" {
		t.Fatalf("models %+v", h.Models)
	}
	if h.Notify.HookTimeoutMS != 1800000 || h.Notify.LongTurnMS != 5 {
		t.Fatalf("notify %+v", h.Notify)
	}
	// Nothing in manager.json: the hello as it came, with the knowledge base's defaults. The manager-only approval
	// switch is the exception: a hello cannot enable it, even one from a newer or modified hub.
	fromHub := hub
	fromHub.Assistant.AutoApproveReversibleSettings, fromHub.Assistant.InternalFleetAutonomy = true, true
	none, _ := Read(filepath.Join(t.TempDir(), "manager.json"), maxBatch)
	if h := none.Over(fromHub); h.OwnerNotes != "the hub's notes" || h.Models.JudgeAI.Model != "old" || h.KB == nil || h.KB.Off || h.KB.AttachmentDaysBySource != nil || h.Assistant.OutboundVoiceGate != "" || h.Assistant.OutboundComposeMode != "" || h.Assistant.OutboundDocBriefMode != "" || h.Assistant.CompleteAgentlessTodos || h.Assistant.AutoApproveReversibleSettings || h.Assistant.InternalFleetAutonomy {
		t.Fatalf("empty %+v", h)
	}
	// A machine the hub doesn't have keeps the hub's default; invalid outbound_voice_gate or TTL fails closed.
	if os.WriteFile(file, []byte(`{"assistant":{"outbound_voice_gate":"bogus"}}`), 0o600) != nil || func() bool { _, err := Read(file, maxBatch); return err == nil }() ||
		os.WriteFile(file, []byte(`{"assistant":{"outbound_compose_mode":"bogus"}}`), 0o600) != nil || func() bool { _, err := Read(file, maxBatch); return err == nil }() ||
		os.WriteFile(file, []byte(`{"assistant":{"outbound_doc_brief_mode":"bogus"}}`), 0o600) != nil || func() bool { _, err := Read(file, maxBatch); return err == nil }() ||
		os.WriteFile(file, []byte(`{"assistant":{"closed_worktree_ttl_hours":8761}}`), 0o600) != nil || func() bool { _, err := Read(file, maxBatch); return err == nil }() || os.WriteFile(file, []byte(`{"assistant":{"machine":"elsewhere"}}`), 0o600) != nil {
		t.Fatal("a closed_worktree_ttl_hours over a year was read, or manager.json did not write")
	}
	c, _ = Read(file, maxBatch)
	if h := c.Over(hub); h.Assistant.MachineID != "server" {
		t.Fatalf("machine %q", h.Assistant.MachineID)
	}
}

// assistant.auto_memory (#31570) is on unless manager.json says false; null or a missing key keeps the memory.
func TestOwnConfigAutoMemorySwitch(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	for _, tc := range []struct {
		body string
		off  bool
	}{
		{`{"assistant":{"owner":"Example"}}`, false},
		{`{"assistant":{"auto_memory":true}}`, false},
		{`{"assistant":{"auto_memory":null}}`, false},
		{`{"assistant":{"auto_memory":false}}`, true},
	} {
		if err := os.WriteFile(file, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Read(file, maxBatch)
		if err != nil {
			t.Fatalf("%s: %v", tc.body, err)
		}
		if got := c.Over(assistantwire.Hello{}).Assistant.AutoMemoryOff; got != tc.off {
			t.Errorf("%s: AutoMemoryOff = %v, want %v", tc.body, got, tc.off)
		}
	}
	if err := os.WriteFile(file, []byte(`{"assistant":{"auto_memory":"no"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(file, maxBatch); err == nil {
		t.Fatal("a non-boolean assistant.auto_memory was read")
	}
}

func TestOwnConfigKBProjectsExistingOnly(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(file, []byte(`{"kb":{"projects_existing_only":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Read(file, maxBatch)
	if err != nil {
		t.Fatal(err)
	}
	h := c.Over(assistantwire.Hello{})
	if h.KB == nil || !h.KB.ProjectsExistingOnly {
		t.Fatalf("expected KB.ProjectsExistingOnly=true, got %+v", h.KB)
	}

	if err := os.WriteFile(file, []byte(`{"kb":{"text_days":30}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = Read(file, maxBatch)
	if err != nil {
		t.Fatal(err)
	}
	h = c.Over(assistantwire.Hello{})
	if h.KB == nil || h.KB.ProjectsExistingOnly {
		t.Fatalf("expected KB.ProjectsExistingOnly=false when omitted, got %+v", h.KB)
	}
}

func TestOwnConfigSupervisionBatchRange(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	write := func(value string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(`{"assistant":{"supervision_batch_minutes":`+value+`}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range []string{"-1", "1441"} {
		write(value)
		if _, err := Read(file, maxBatch); err == nil {
			t.Fatalf("accepted out-of-range supervision batch %s", value)
		}
	}
	for _, test := range []struct {
		value string
		want  int
	}{{"0", 0}, {"45", 45}, {"1440", 1440}} {
		write(test.value)
		c, err := Read(file, maxBatch)
		if err != nil || c.Assistant == nil || c.Assistant.SupervisionBatchMinutes == nil ||
			*c.Assistant.SupervisionBatchMinutes != test.want {
			t.Fatalf("valid supervision batch %s: %+v, %v", test.value, c.Assistant, err)
		}
	}
}

// assistant.info_tag_exit_timeout_seconds is parsed, range-checked and carried onto the hello placement.
func TestOwnConfigInfoTagExitTimeout(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	write := func(value string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(`{"assistant":{"info_tag_exit_timeout_seconds":`+value+`}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range []string{"0", "-1", "31", "100"} {
		write(value)
		if _, err := Read(file, maxBatch); err == nil {
			t.Fatalf("accepted out-of-range info_tag_exit_timeout_seconds %s", value)
		}
	}
	for _, value := range []string{"1", "8", "30"} {
		write(value)
		want, _ := strconv.Atoi(value)
		c, err := Read(file, maxBatch)
		if err != nil || c.Assistant == nil || c.Assistant.InfoTagExitTimeoutSeconds == nil ||
			*c.Assistant.InfoTagExitTimeoutSeconds != want {
			t.Fatalf("valid info_tag_exit_timeout_seconds %s: %+v, %v", value, c.Assistant, err)
		}
		h := c.Over(assistantwire.Hello{})
		if h.Assistant.InfoTagExitTimeoutSeconds == nil || *h.Assistant.InfoTagExitTimeoutSeconds != want {
			t.Fatalf("Over dropped info_tag_exit_timeout_seconds %s: %+v", value, h.Assistant.InfoTagExitTimeoutSeconds)
		}
	}
}

func TestTaskExecutionCompatibilityManagerConfig(t *testing.T) {
	t.Run("manager values reach the assistant configuration", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "manager.json")
		raw := `{"assistant":{"task_execution_wait_seconds":45,"task_execution_legacy_fallback":false}}`
		if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Read(file, maxBatch)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(c.Over(assistantwire.Hello{}).Assistant)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(encoded, &got); err != nil {
			t.Fatal(err)
		}
		if got["task_execution_wait_seconds"] != float64(45) || got["task_execution_legacy_fallback"] != false {
			t.Fatalf("manager.json scheduling policy was dropped: %s", encoded)
		}
	})

	// The configuration contract is 0–3600 seconds, default 600; zero refuses immediately. Legacy fallback defaults on and is a boolean.
	for _, value := range []string{"-1", "3601", "1.5", `"45"`} {
		t.Run("invalid wait "+value, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "manager.json")
			raw := `{"assistant":{"task_execution_wait_seconds":` + value + `}}`
			if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Read(file, maxBatch); err == nil {
				t.Fatalf("accepted task_execution_wait_seconds=%s", value)
			}
		})
	}
	t.Run("invalid fallback policy", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "manager.json")
		if err := os.WriteFile(file, []byte(`{"assistant":{"task_execution_legacy_fallback":"sometimes"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(file, maxBatch); err == nil {
			t.Fatal("accepted a non-boolean legacy fallback policy")
		}
	})
}

func TestNodeUpdateHandoffManagerConfig(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "configured", value: "45", want: 45 * time.Second},
		{name: "natural idle only", value: "0", want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "manager.json")
			raw := `{"assistant":{"node_update_handoff_grace_seconds":` + tc.value + `}}`
			if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			c, err := Read(file, maxBatch)
			if err != nil {
				t.Fatal(err)
			}
			if got := c.Over(assistantwire.Hello{}).Assistant.NodeUpdateHandoffGraceSeconds; got == nil || time.Duration(*got)*time.Second != tc.want {
				t.Fatalf("node_update_handoff_grace_seconds %s did not reach the hello as %s", tc.value, tc.want) // bounds, default: nodeupdate's test
			}
		})
	}
	for _, value := range []string{"-1", "86401", "1.5", `"45"`} {
		t.Run("invalid grace "+value, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "manager.json")
			raw := `{"assistant":{"node_update_handoff_grace_seconds":` + value + `}}`
			if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Read(file, maxBatch); err == nil {
				t.Fatalf("accepted node_update_handoff_grace_seconds=%s", value)
			}
		})
	}
}

func TestProjectReviewRejectsInvalidConfig(t *testing.T) {
	c := ProjectReviewConfig{Enabled: true, Target: assistantwire.SessionRef{MachineID: "box", SessionID: "review"},
		Model: "gpt-6.2-sol", Projects: []string{"alpha project"}, AppInputs: true}
	if err := c.validate(); err == nil {
		t.Fatal("invalid project reference accepted")
	}
	c.Enabled = false
	if err := c.validate(); err != nil {
		t.Fatalf("disabled configuration: %v", err)
	}
}

// Read checks the project_review section it reads: an enabled one with an invalid project fails the whole read, and a
// valid one reads as written.
func TestOwnConfigReadChecksTheProjectReview(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	for _, c := range []struct {
		project string
		ok      bool
	}{{"alpha project", false}, {"alpha", true}} {
		section := `{"project_review":{"enabled":true,"target":{"machine_id":"box","session_id":"review"},` +
			`"model":"gpt-6.2-sol","projects":["` + c.project + `"]}}`
		if err := os.WriteFile(file, []byte(section), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := Read(file, maxBatch)
		if (err == nil) != c.ok || c.ok && (!got.ProjectReview.Enabled || len(got.ProjectReview.Projects) != 1) {
			t.Fatalf("project %q: %+v, %v", c.project, got.ProjectReview, err)
		}
	}
}

// IsProjectReviewRef accepts a plain reference of up to 256 characters and refuses anything else.
func TestIsProjectReviewRef(t *testing.T) {
	for ref, want := range map[string]bool{
		"todo_42": true, "box:review/7@main": true, strings.Repeat("a", 256): true,
		"": false, "-leading": false, "alpha project": false, "line\nbreak": false, strings.Repeat("a", 257): false,
	} {
		if got := IsProjectReviewRef(ref); got != want {
			t.Fatalf("IsProjectReviewRef(%q) = %v, want %v", ref, got, want)
		}
	}
}

// A manager.json that is not there yet is no command gate policy, not an error.
func TestReadCommandGatePolicyMissingFile(t *testing.T) {
	got, err := ReadCommandGatePolicy(filepath.Join(t.TempDir(), "manager.json"), maxBatch)
	if err != nil || !got.IsZero() {
		t.Fatalf("missing file: policy=%+v err=%v", got, err)
	}
}
