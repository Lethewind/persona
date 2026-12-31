package modelpool

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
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

type oracleToolKey struct {
	session string
	call    string
}

type toolGateOracle struct {
	activeSession string
	admitted      map[oracleToolKey]bool
	refused       bool
	refusalKind   string // "unreadable" or "unexpected"
	refusalTool   string
	text          strings.Builder
}

func newToolGateOracle(activeSession string) *toolGateOracle {
	return &toolGateOracle{
		activeSession: activeSession,
		admitted:      map[oracleToolKey]bool{},
	}
}

type generatedSessionEvent struct {
	raw           []byte
	sessionID     string
	sessionUpdate string
	toolCallID    string
	metaToolName  string
	hasMetaName   bool
	name          string
	title         string
	chunkText     string
	malformedKind string
}

func (o *toolGateOracle) step(ev generatedSessionEvent) {
	if ev.malformedKind != "" {
		switch ev.malformedKind {
		case "name_number", "title_bool", "toolcallid_array", "meta_string", "meta_toolname_number", "sessionid_number":
			if ev.sessionUpdate == "tool_call" || ev.sessionUpdate == "tool_call_update" {
				if !o.refused {
					o.refused = true
					o.refusalKind = "unreadable"
					o.refusalTool = ""
				}
			}
		}
		return
	}

	switch ev.sessionUpdate {
	case "agent_message_chunk":
		if ev.chunkText != "" && o.activeSession != "" {
			sid := strings.TrimSpace(ev.sessionID)
			if sid == "" || sid == o.activeSession {
				o.text.WriteString(ev.chunkText)
			}
		}
	case "tool_call", "tool_call_update":
		resolved := ""
		if ev.hasMetaName && strings.TrimSpace(ev.metaToolName) != "" {
			resolved = strings.TrimSpace(ev.metaToolName)
		} else if strings.TrimSpace(ev.name) != "" {
			resolved = strings.TrimSpace(ev.name)
		} else if strings.TrimSpace(ev.title) != "" {
			resolved = strings.TrimSpace(ev.title)
		}

		key := oracleToolKey{session: ev.sessionID, call: ev.toolCallID}
		switch {
		case strings.EqualFold(resolved, "manage_task"):
			if key.call != "" {
				o.admitted[key] = true
			}
		case resolved == "" && ev.sessionUpdate == "tool_call_update" && o.admitted[key]:
			// Tolerated progress update for a previously admitted manage_task call.
		default:
			if !o.refused {
				o.refused = true
				o.refusalKind = "unexpected"
				if resolved == "" {
					o.refusalTool = "unknown"
				} else {
					o.refusalTool = resolved
				}
			}
		}
	}
}

func drawToolNameCandidate(rt *rapid.T, label string, biasTolerated bool) string {
	if biasTolerated {
		return rapid.SampledFrom([]string{
			"",
			"   ",
			"manage_task",
			"MANAGE_TASK",
			"Manage_Task",
			"  manage_task\t",
			"\nManage_Task ",
			"run_command",
		}).Draw(rt, label)
	}
	return rapid.SampledFrom([]string{
		"",
		"   ",
		"\t\n ",
		"manage_task",
		"MANAGE_TASK",
		"Manage_Task",
		"  manage_task\t",
		"\nManage_Task ",
		"run_command",
		"read_file",
		"  bash  ",
		"manage_task_extra",
	}).Draw(rt, label)
}

func drawContentValue(rt *rapid.T, label string) (present bool, val any, chunkText string) {
	kind := rapid.SampledFrom([]string{
		"absent",
		"null",
		"text_block",
		"text_block_short",
		"text_block_empty",
		"text_block_bad_text",
		"array_empty",
		"array_content",
		"array_diff",
		"plain_string",
		"number",
		"bool",
		"nested_json",
	}).Draw(rt, label)
	switch kind {
	case "absent":
		return false, nil, ""
	case "null":
		return true, nil, ""
	case "text_block":
		txt := rapid.SampledFrom([]string{"hello", " world", "line1\n", "ok!"}).Draw(rt, label+"_txt")
		return true, map[string]any{"type": "text", "text": txt}, txt
	case "text_block_short":
		txt := rapid.SampledFrom([]string{"a", "bc", "delta"}).Draw(rt, label+"_short")
		return true, map[string]any{"text": txt}, txt
	case "text_block_empty":
		return true, map[string]any{"type": "text", "text": ""}, ""
	case "text_block_bad_text":
		return true, map[string]any{"type": "text", "text": 123}, ""
	case "array_empty":
		return true, []any{}, ""
	case "array_content":
		return true, []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "ls"}}}, ""
	case "array_diff":
		return true, []any{map[string]any{"type": "diff", "path": "/a", "newText": "x"}}, ""
	case "plain_string":
		return true, "plain-content", ""
	case "number":
		return true, 42, ""
	case "bool":
		return true, true, ""
	default:
		return true, map[string]any{"nested": map[string]any{"items": []any{1, true, nil, map[string]any{"k": "v"}}}}, ""
	}
}

func drawSessionEvent(rt *rapid.T, idx int, biasTolerated bool) generatedSessionEvent {
	prefix := fmt.Sprintf("ev%d_", idx)
	sessionID := rapid.SampledFrom([]string{"s1", "s2", "s3", "", " s1 "}).Draw(rt, prefix+"sessionId")
	sessionUpdate := rapid.SampledFrom([]string{
		"tool_call",
		"tool_call",
		"tool_call_update",
		"tool_call_update",
		"tool_call_update",
		"agent_message_chunk",
		"agent_message_chunk",
		"agent_thought_chunk",
		"unknown_update",
		"",
	}).Draw(rt, prefix+"sessionUpdate")
	toolCallID := rapid.SampledFrom([]string{"", "c1", "c2", "c3"}).Draw(rt, prefix+"toolCallId")

	update := map[string]any{
		"sessionUpdate": sessionUpdate,
	}
	if toolCallID != "" || rapid.Bool().Draw(rt, prefix+"emitEmptyCallID") {
		update["toolCallId"] = toolCallID
	}

	var metaToolName string
	var hasMetaName bool
	metaKind := rapid.SampledFrom([]string{"absent", "null", "empty_obj", "named"}).Draw(rt, prefix+"metaKind")
	switch metaKind {
	case "null":
		update["_meta"] = nil
	case "empty_obj":
		update["_meta"] = map[string]any{}
	case "named":
		metaToolName = drawToolNameCandidate(rt, prefix+"metaToolName", biasTolerated)
		hasMetaName = true
		update["_meta"] = map[string]any{"toolName": metaToolName}
	}

	name := ""
	if rapid.Bool().Draw(rt, prefix+"hasName") {
		name = drawToolNameCandidate(rt, prefix+"name", biasTolerated)
		update["name"] = name
	}
	title := ""
	if rapid.Bool().Draw(rt, prefix+"hasTitle") {
		title = drawToolNameCandidate(rt, prefix+"title", biasTolerated)
		update["title"] = title
	}

	contentPresent, contentVal, chunkText := drawContentValue(rt, prefix+"content")
	if contentPresent {
		update["content"] = contentVal
	}

	env := map[string]any{
		"sessionId": sessionID,
		"update":    update,
	}

	malformedKind := ""
	malformedBound := 4
	if biasTolerated {
		malformedBound = 19
	}
	if rapid.IntRange(0, malformedBound).Draw(rt, prefix+"malformedRoll") == 0 {
		malformedKind = rapid.SampledFrom([]string{
			"name_number",
			"title_bool",
			"toolcallid_array",
			"meta_string",
			"meta_toolname_number",
			"sessionid_number",
			"sessionupdate_number",
			"update_string",
			"update_array",
			"invalid_json",
		}).Draw(rt, prefix+"malformedKind")
		switch malformedKind {
		case "name_number":
			update["name"] = 7
		case "title_bool":
			update["title"] = true
		case "toolcallid_array":
			update["toolCallId"] = []string{"c1"}
		case "meta_string":
			update["_meta"] = "x"
		case "meta_toolname_number":
			update["_meta"] = map[string]any{"toolName": 9}
		case "sessionid_number":
			env["sessionId"] = 42
		case "sessionupdate_number":
			update["sessionUpdate"] = 123
		case "update_string":
			env["update"] = "tool_call"
		case "update_array":
			env["update"] = []any{"tool_call"}
		case "invalid_json":
			return generatedSessionEvent{
				raw:           []byte(`{"sessionId":"s1","update":{"sessionUpdate":"tool_call"`),
				sessionID:     sessionID,
				sessionUpdate: sessionUpdate,
				malformedKind: malformedKind,
			}
		}
	}

	raw, err := json.Marshal(env)
	if err != nil {
		rt.Fatalf("marshal event: %v", err)
	}
	return generatedSessionEvent{
		raw:           raw,
		sessionID:     sessionID,
		sessionUpdate: sessionUpdate,
		toolCallID:    toolCallID,
		metaToolName:  metaToolName,
		hasMetaName:   hasMetaName,
		name:          name,
		title:         title,
		chunkText:     chunkText,
		malformedKind: malformedKind,
	}
}

// TestRapidAgySessionUpdateToolGate drives AgyWorker.handleSessionUpdate with generated
// histories spanning multiple sessions, call IDs, name precedence/case/whitespace, content
// shapes and malformed fields, asserting step-by-step equivalence with an independent
// allow/deny and text-accumulation oracle.
func TestRapidAgySessionUpdateToolGate(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		activeSession := rapid.SampledFrom([]string{"s1", "s2", ""}).Draw(rt, "activeSession")
		turn := newTurnCollector()
		if activeSession != "" {
			turn.setSessionID(activeSession)
		}
		w := &AgyWorker{
			turn:          turn,
			dynamicCmds:   map[string]struct{}{},
			commandsReady: make(chan struct{}),
		}
		oracle := newToolGateOracle(activeSession)
		var firstObservedErr string
		biasTolerated := rapid.Bool().Draw(rt, "biasTolerated")

		steps := rapid.IntRange(1, 24).Draw(rt, "steps")
		for i := range steps {
			ev := drawSessionEvent(rt, i, biasTolerated)
			oracle.step(ev)
			w.handleSessionUpdate(ev.raw)

			gotErr := turn.securityErr()
			var chClosed bool
			select {
			case <-turn.violationCh:
				chClosed = true
			default:
			}

			if !oracle.refused {
				if gotErr != nil || chClosed {
					rt.Fatalf("step %d: unexpected refusal err=%v chClosed=%v on raw=%s", i, gotErr, chClosed, ev.raw)
				}
			} else {
				if gotErr == nil || !chClosed {
					rt.Fatalf("step %d: expected refusal (%s/%q), got err=%v chClosed=%v on raw=%s",
						i, oracle.refusalKind, oracle.refusalTool, gotErr, chClosed, ev.raw)
				}
				msg := gotErr.Error()
				if firstObservedErr == "" {
					firstObservedErr = msg
				} else if msg != firstObservedErr {
					rt.Fatalf("step %d: sticky refusal changed from %q to %q", i, firstObservedErr, msg)
				}
				switch oracle.refusalKind {
				case "unreadable":
					if !strings.Contains(msg, "unreadable") {
						rt.Fatalf("step %d: refusal = %q, want unreadable category (raw=%s)", i, msg, ev.raw)
					}
				case "unexpected":
					wantToken := fmt.Sprintf("unexpected tool call %q", oracle.refusalTool)
					if !strings.Contains(msg, wantToken) {
						rt.Fatalf("step %d: refusal = %q, want substring %q (raw=%s)", i, msg, wantToken, ev.raw)
					}
				default:
					rt.Fatalf("step %d: unknown oracle refusalKind %q", i, oracle.refusalKind)
				}
			}

			if gotText, wantText := turn.getText(), oracle.text.String(); gotText != wantText {
				rt.Fatalf("step %d: accumulated text = %q, want %q (raw=%s)", i, gotText, wantText, ev.raw)
			}
		}
	})
}

// TestRapidAgySessionUpdateArbitraryPayloadsNoPanic verifies handleSessionUpdate is total
// on arbitrary byte sequences both with an active turn and when w.turn is nil.
func TestRapidAgySessionUpdateArbitraryPayloadsNoPanic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hasTurn := rapid.Bool().Draw(rt, "hasTurn")
		w := &AgyWorker{
			dynamicCmds:   map[string]struct{}{},
			commandsReady: make(chan struct{}),
		}
		if hasTurn {
			turn := newTurnCollector()
			turn.setSessionID("s1")
			w.turn = turn
		}
		n := rapid.IntRange(1, 8).Draw(rt, "frames")
		for i := range n {
			raw := rapid.SliceOfN(rapid.Byte(), 0, 256).Draw(rt, fmt.Sprintf("raw%d", i))
			w.handleSessionUpdate(raw)
		}
	})
}

// TestAgyToolGateMinimizedRegressions pins boundary combinations around session/call
// isolation, tool-name precedence, case/whitespace normalization, sticky first refusal and
// interleaved message chunks.
func TestAgyToolGateMinimizedRegressions(t *testing.T) {
	run := func(frames ...string) (error, string) {
		turn := newTurnCollector()
		turn.setSessionID("s1")
		w := &AgyWorker{
			turn:          turn,
			dynamicCmds:   map[string]struct{}{},
			commandsReady: make(chan struct{}),
		}
		for _, frame := range frames {
			w.handleSessionUpdate([]byte(frame))
		}
		return turn.securityErr(), turn.getText()
	}

	for name, tc := range map[string]struct {
		frames   []string
		refused  string
		wantText string
	}{
		"cross-session same callId stays isolated": {
			frames: []string{
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"c1","_meta":{"toolName":"manage_task"}}}`,
				`{"sessionId":"s2","update":{"sessionUpdate":"tool_call","toolCallId":"c1","_meta":{"toolName":"manage_task"}}}`,
				`{"sessionId":"s2","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1"}}`,
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1"}}`,
				`{"sessionId":"s3","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1"}}`,
			},
			refused: `unexpected tool call "unknown"`,
		},
		"blank meta toolName falls back to name allow": {
			frames: []string{
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"c1","_meta":{"toolName":"  \t "},"name":"manage_task"}}`,
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1"}}`,
			},
		},
		"blank meta toolName falls back to name deny": {
			frames: []string{
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"c1","_meta":{"toolName":"   "},"name":"run_command","title":"manage_task"}}`,
			},
			refused: `unexpected tool call "run_command"`,
		},
		"blank meta and name fall back to title": {
			frames: []string{
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"c1","_meta":{"toolName":" "},"name":"\t","title":"  Manage_Task  "}}`,
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1"}}`,
			},
		},
		"meta toolName takes precedence over name": {
			frames: []string{
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"c1","_meta":{"toolName":"run_command"},"name":"manage_task"}}`,
			},
			refused: `unexpected tool call "run_command"`,
		},
		"manage_task case and whitespace admit unnamed update": {
			frames: []string{
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"c1","_meta":{"toolName":"  MaNaGe_TaSk \n"},"content":[{"type":"diff","path":"/a","newText":"x"}]}}`,
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","content":[]}}`,
			},
		},
		"manage_task admitted via tool_call_update admits later unnamed update": {
			frames: []string{
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","name":"MANAGE_TASK"}}`,
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1"}}`,
			},
		},
		"empty sessionId admission does not leak to s1": {
			frames: []string{
				`{"sessionId":"","update":{"sessionUpdate":"tool_call","toolCallId":"c1","name":"manage_task"}}`,
				`{"sessionId":"","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1"}}`,
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1"}}`,
			},
			refused: `unexpected tool call "unknown"`,
		},
		"sticky first refusal keeps unexpected tool over later unreadable": {
			frames: []string{
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"c1","name":"read_file"}}`,
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":["c2"]}}`,
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"c3","name":"manage_task"}}`,
			},
			refused: `unexpected tool call "read_file"`,
		},
		"sticky first refusal keeps unreadable over later unexpected tool": {
			frames: []string{
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":["c1"],"_meta":{"toolName":"manage_task"}}}`,
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"c2","name":"run_command"}}`,
			},
			refused: "unreadable",
		},
		"malformed sessionId on manage_task is refused as unreadable": {
			frames: []string{
				`{"sessionId":42,"update":{"sessionUpdate":"tool_call","toolCallId":"c1","_meta":{"toolName":"manage_task"}}}`,
			},
			refused: "unreadable",
		},
		"interleaved message chunks survive tool arrays and malformed chunk content": {
			frames: []string{
				`{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hello "}}}`,
				`{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":[{"type":"text","text":"ignored-array"}]}}`,
				`{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":123}}}`,
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"c1","_meta":{"toolName":"manage_task"},"content":[{"type":"content","content":{"type":"text","text":"ok"}}]}}`,
				`{"sessionId":"s2","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"wrong-session"}}}`,
				`{"sessionId":"","update":{"sessionUpdate":"agent_message_chunk","content":{"text":"world"}}}`,
				`{"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","content":null}}`,
			},
			wantText: "hello world",
		},
	} {
		t.Run(name, func(t *testing.T) {
			err, gotText := run(tc.frames...)
			wantToolGuard(t, err, tc.refused)
			if tc.wantText != "" && gotText != tc.wantText {
				t.Fatalf("text = %q, want %q", gotText, tc.wantText)
			}
		})
	}
}
