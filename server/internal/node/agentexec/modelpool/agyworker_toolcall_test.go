package modelpool

import (
	"strings"
	"testing"
)

// toolGuard feeds session updates to a worker in the middle of a turn of session s1 and returns the turn's refusal.
func toolGuard(updates ...string) error {
	turn := newTurnCollector()
	turn.setSessionID("s1")
	w := &AgyWorker{turn: turn}
	for _, update := range updates {
		session := "s1"
		if rest, ok := strings.CutPrefix(update, "s2:"); ok {
			session, update = "s2", rest
		}
		w.handleSessionUpdate([]byte(`{"sessionId":"` + session + `","update":` + update + `}`))
	}
	return turn.securityErr()
}

func wantToolGuard(t *testing.T, err error, refused string) {
	t.Helper()
	if refused == "" && err != nil {
		t.Fatalf("the turn was refused: %v", err)
	}
	if refused != "" && (err == nil || !strings.Contains(err.Error(), refused)) {
		t.Fatalf("refusal = %v, want one naming %q", err, refused)
	}
}

// ACP gives a message chunk one content block and a tool call an array of them: a tool call is refused whatever its
// content looks like, and in a shape that does not decode too.
func TestAgyToolCallIsRefusedInEveryShape(t *testing.T) {
	const call = `{"sessionUpdate":"tool_call","toolCallId":"c1","_meta":{"toolName":"run_command"}`
	for name, tc := range map[string]struct{ update, refused string }{
		"no content":           {call + `}`, "run_command"},
		"empty content":        {call + `,"content":[]}`, "run_command"},
		"text content":         {call + `,"content":[{"type":"content","content":{"type":"text","text":"ls"}}]}`, "run_command"},
		"diff content":         {call + `,"content":[{"type":"diff","path":"/a","newText":"x"}]}`, "run_command"},
		"one content block":    {call + `,"content":{"type":"text","text":"ls"}}`, "run_command"},
		"name of another type": {`{"name":7,"sessionUpdate":"tool_call","toolCallId":"c1"}`, "unreadable"},
		"meta of another type": {`{"_meta":"x","toolCallId":"c1","sessionUpdate":"tool_call_update"}`, "unreadable"},
	} {
		t.Run(name, func(t *testing.T) { wantToolGuard(t, toolGuard(tc.update), tc.refused) })
	}
}

// manage_task is agy's own bookkeeping and tolerated. Its updates may leave the name out; nothing else may.
func TestAgyManageTaskUpdatesNeedNoName(t *testing.T) {
	const (
		task   = `{"sessionUpdate":"tool_call","toolCallId":"c1","_meta":{"toolName":"manage_task"},"content":[]}`
		update = `{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed"}`
	)
	for name, tc := range map[string]struct {
		updates []string
		refused string
	}{
		"its own update":              {[]string{task, update}, ""},
		"its own update with content": {[]string{task, strings.Replace(update, `}`, `,"content":[]}`, 1)}, ""},
		"an unknown call":             {[]string{task, strings.Replace(update, "c1", "c2", 1)}, "unknown"},
		"another session's call":      {[]string{task, "s2:" + update}, "unknown"},
		"no call id":                  {[]string{strings.Replace(task, "c1", "", 1), strings.Replace(update, "c1", "", 1)}, "unknown"},
		"another name in an update":   {[]string{task, strings.Replace(update, `}`, `,"name":"run_command"}`, 1)}, "run_command"},
		"a new call without a name":   {[]string{task, strings.Replace(update, "tool_call_update", "tool_call", 1)}, "unknown"},
	} {
		t.Run(name, func(t *testing.T) { wantToolGuard(t, toolGuard(tc.updates...), tc.refused) })
	}
}
