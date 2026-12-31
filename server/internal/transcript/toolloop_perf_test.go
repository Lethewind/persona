package transcript

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

// decodedLoopHash is loopHash by decoding the value and writing it again: the definition the one-pass form must keep.
func decodedLoopHash(raw json.RawMessage) [32]byte {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) == nil {
		if normalized, err := json.Marshal(value); err == nil {
			return sha256.Sum256(normalized)
		}
	}
	return sha256.Sum256(raw)
}

func decodedLoopResultHash(tool string, output json.RawMessage) [32]byte {
	if tool == "exec_command" || tool == "functions.exec_command" {
		var text string
		if json.Unmarshal(output, &text) == nil {
			if m := failedCommandHeader.FindStringSubmatch(text); m != nil {
				return sha256.Sum256([]byte("failed:" + m[1] + "\n" + text[len(m[0]):]))
			}
		}
	}
	return decodedLoopHash(output)
}

// loopStep is what one line does to a detector.
type loopStep struct {
	op            string // reset, call or result
	id, name      string
	input, output json.RawMessage
	at            time.Time
}

// decodedLoopSteps reads a line with json.Unmarshal and copied raw values, a level at a time.
func decodedLoopSteps(line []byte) (steps []loopStep) {
	reset := func() { steps = append(steps, loopStep{op: "reset"}) }
	var l struct {
		Type, Subtype                         string
		Timestamp                             time.Time
		IsSidechain, IsMeta, IsCompactSummary bool
		Message                               *struct {
			Role    string
			Content json.RawMessage
		}
		Attachment *struct {
			Type, CommandMode string
			Origin            struct{ Kind string }
		}
		Payload json.RawMessage
	}
	if json.Unmarshal(line, &l) != nil || l.IsSidechain {
		return nil
	}
	switch l.Type {
	case "system":
		if l.Subtype == "turn_duration" {
			reset()
		}
	case "attachment":
		if l.Attachment != nil && l.Attachment.Type == "queued_command" && l.Attachment.CommandMode == "prompt" && l.Attachment.Origin.Kind == "human" {
			reset()
		}
	case "user", "assistant":
		if l.Message == nil || l.IsMeta || l.IsCompactSummary {
			return
		}
		var rawBlocks []json.RawMessage
		if json.Unmarshal(l.Message.Content, &rawBlocks) != nil {
			if l.Type == "user" {
				reset()
			}
			return
		}
		hasResult, hasPrompt := false, false
		for _, raw := range rawBlocks {
			var b struct {
				Type      string          `json:"type"`
				ID        string          `json:"id"`
				Name      string          `json:"name"`
				ToolUseID string          `json:"tool_use_id"`
				Input     json.RawMessage `json:"input"`
				Content   json.RawMessage `json:"content"`
				IsError   bool            `json:"is_error"`
			}
			if json.Unmarshal(raw, &b) != nil {
				continue
			}
			switch b.Type {
			case "text", "image":
				hasPrompt = true
			case "tool_use":
				steps = append(steps, loopStep{op: "call", id: b.ID, name: b.Name, input: b.Input, at: l.Timestamp})
			case "tool_result":
				hasResult = true
				r, _ := json.Marshal(struct {
					Content json.RawMessage `json:"content"`
					Error   bool            `json:"error"`
				}{b.Content, b.IsError})
				steps = append(steps, loopStep{op: "result", id: b.ToolUseID, output: r, at: l.Timestamp})
			}
		}
		if l.Type == "user" && (!hasResult || hasPrompt) {
			reset()
		}
	case "event_msg":
		var p struct {
			Type string
			Item *struct {
				Type     string
				ClientID string `json:"client_id"`
			}
		}
		if json.Unmarshal(l.Payload, &p) == nil && (p.Type == "task_started" || p.Type == "task_complete" || p.Type == "turn_aborted" || p.Type == "user_message" || p.Type == "item_completed" && p.Item != nil && p.Item.Type == "UserMessage" && !strings.HasPrefix(p.Item.ClientID, prompts.RefusalID)) {
			reset()
		}
	case "response_item":
		var p struct {
			Type, Name               string
			Arguments, Input, Output json.RawMessage
			CallID                   string `json:"call_id"`
		}
		if json.Unmarshal(l.Payload, &p) != nil {
			return
		}
		switch p.Type {
		case "function_call", "custom_tool_call":
			raw := p.Arguments
			if p.Type == "custom_tool_call" {
				raw = p.Input
			}
			var in string
			if json.Unmarshal(raw, &in) == nil && json.Valid([]byte(in)) {
				raw = json.RawMessage(in)
			}
			steps = append(steps, loopStep{op: "call", id: p.CallID, name: p.Name, input: raw, at: l.Timestamp})
		case "function_call_output", "custom_tool_call_output":
			steps = append(steps, loopStep{op: "result", id: p.CallID, output: p.Output, at: l.Timestamp})
		}
	}
	return steps
}

// loopHashPairs checks that two hash functions tell the same values apart: each hash of one goes with one of the other.
type loopHashPairs struct{ there, back map[[32]byte][32]byte }

func (p *loopHashPairs) same(t *testing.T, want, got [32]byte, what string) {
	t.Helper()
	if p.there == nil {
		p.there, p.back = map[[32]byte][32]byte{}, map[[32]byte][32]byte{}
	}
	if g, ok := p.there[want]; ok && g != got {
		t.Fatalf("equal values now differ: %s", what)
	}
	if w, ok := p.back[got]; ok && w != want {
		t.Fatalf("different values are now equal: %s", what)
	}
	p.there[want], p.back[got] = got, want
}

// Values that decode alike hash alike and others do not, as when each was decoded and written again: spacing, escapes,
// member order, repeated names (at any depth, with names that only match once decoded), numbers as written, bytes that
// are not UTF-8, lone surrogates, and input that is no value at all.
func TestToolLoopHashMatchesDecoded(t *testing.T) {
	values := []string{
		``, ` `, `null`, ` null `, `"null"`, `true`, `false`, `0`, `-0`, `0.0`, `1`, `1.0`, `1e0`, `1E0`, `10e-1`,
		`12345678901234567890`, `12345678901234567891`, `""`, `"a"`, `"\u0061"`, `"\/"`, `"/"`, `"<>&"`, `"\u003c\u003e\u0026"`,
		`"\u2028"`, "\"\u2028\"", `"\b\f\n\r\t"`, `"\u0008\u000c\u000a\u000d\u0009"`, `"\u0000"`, `"\u007f"`, "\"\x7f\"", `"\\n"`, `"\n"`,
		"\"\xff\"", "\"\xfe\"", "\"\xff\xff\"", `"\ufffd"`, "\"\ufffd\"", `"\ud800"`, `"\udc00\ud800"`, `"\ud83d\ude00"`, "\"\U0001f600\"", "\"\xed\xa0\x80\"",
		`[]`, `[ ]`, `{}`, `{ }`, `[{}]`, `[[]]`, `[null]`, `[1,2]`, `[1, 2]`, `[2,1]`, `{"a":1}`, `{"A":1}`, `{ "a" : 1 }`, `{"\u0061":1}`,
		`{"a":1,"b":2}`, `{"b":2,"a":1}`, `{"b":2,"a":1,"b":3}`, `{"a":1,"b":3}`, `{"a":{"x":1},"a":{"y":2}}`, `{"a":{"y":2}}`, `{"a":{"x":1,"y":2}}`,
		`[{"a":1,"a":2}]`, `[{"a":2}]`, `{"a":1,"\u0061":2}`, `{"a":2}`, `{"o":{"b":1,"a":[{"d":1,"c":2}]}}`, `{"o":{"a":[{"c":2,"d":1}],"b":1}}`,
		"{\"\xff\":1,\"\xfe\":2}", "{\"\ufffd\":2}", "{\"\xff\":2}", `{"\ud800":2}`,
		"{\"\ue000\":1,\"\U0001f600\":2}", "{\"\U0001f600\":2,\"\ue000\":1}", "{\"\ue000\":0,\"\U0001f600\":2,\"\ue000\":1}", "{\"\U0001f600\":2,\"\ue000\":0,\"\ue000\":1}",
		`{"":1}`, `{"":1,"":1}`, `[1`, `[1]]`, `{"a"}`, `{"a":1,}`, `"a`, `nul`, `01`, `1 2`, "\r\n1\r\n",
		`{"content":"x","error":false}`, `{"error":false,"content":"x"}`, `{"content":null,"error":false}`,
		strings.Repeat("[", 9999) + strings.Repeat("]", 9999), strings.Repeat("[", 10001) + strings.Repeat("]", 10001),
	}
	r := rand.New(rand.NewSource(3))
	names := []string{`"a"`, `"b"`, `"\u0061"`, `"A"`, "\"\ue000\"", "\"\U0001f600\"", "\"\xff\"", `""`}
	leaves := []string{`1`, `1.0`, `"x"`, `"\u0078"`, "\"\xfe\"", `null`, `[]`, `{}`}
	var random func(depth int) string
	random = func(depth int) string {
		if depth == 0 || r.Intn(3) == 0 {
			return leaves[r.Intn(len(leaves))]
		}
		var parts []string
		object := r.Intn(3) > 0
		for range r.Intn(4) {
			v := random(depth - 1)
			if object {
				v = names[r.Intn(len(names))] + []string{":", " : "}[r.Intn(2)] + v
			}
			parts = append(parts, v)
		}
		if object {
			return "{" + strings.Join(parts, ",") + "}"
		}
		return "[" + strings.Join(parts, " , ") + "]"
	}
	for range 20000 {
		values = append(values, random(3))
	}
	var pairs loopHashPairs
	for _, v := range values {
		pairs.same(t, decodedLoopHash([]byte(v)), loopHash([]byte(v)), fmt.Sprintf("%.200q", v))
	}
	if len(pairs.there) < 2000 || len(pairs.there) > len(values)/2 {
		t.Fatalf("%d kinds among %d values: too few or too rarely repeated to compare", len(pairs.there), len(values))
	}
}

// A detector fed lines goes through the states it went through when every level of a line was decoded from a copy:
// lines cut short, repeated, missing, null and wrongly typed members, other letter cases, spacing, a carriage return,
// bytes that are not UTF-8, blocks in one message.
func TestToolLoopLinesMatchDecoded(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	pick := func(of ...string) string { return of[r.Intn(len(of))] }
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	outputs := []string{`"ok"`, `"o\u006b"`, `[{"type":"input_text","text":"ok"}]`, `[ {"text":"ok", "type":"input_text"} ]`, `{"a":1,"a":2}`, `{"a":2}`, "\"\xff\"", `null`,
		`"Chunk ID: ab12\nWall time: 0.1 seconds\nProcess exited with code 2\nOutput:\nno"`, `"Chunk ID: ab13\nWall time: 9.1 seconds\nProcess exited with code 2\nOutput:\nno"`}
	next := func(n int) string {
		// Every other stretch repeats one call, written in different ways, so that loops form and are broken.
		calm, claude := n/40%2 == 0, n/80%2 == 0
		at = at.Add(time.Duration(r.Intn(3)) * time.Second)
		ts := fmt.Sprintf(`"timestamp":%q`, at.Format(time.RFC3339Nano))
		if !calm && r.Intn(40) == 0 {
			ts = pick(`"timestamp":null`, `"timestamp":"now"`, `"Timestamp":"2026-01-01T00:00:00Z"`)
		}
		id := fmt.Sprintf("c%d", n/2)
		tool, in, out := pick("Read", "Read", "Read", "exec_command"), pick(`{"path":"a"}`, `{"path":"a"}`, `{ "path" : "\u0061" }`), outputs[r.Intn(2)]
		if calm {
			tool = "Read"
		} else if r.Intn(6) == 0 {
			out = outputs[r.Intn(len(outputs))]
		}
		str, _ := json.Marshal(in)
		switch {
		case !calm && r.Intn(30) == 0:
			return pick(`{"type":"system","subtype":"turn_duration"}`, `{"type":"event_msg","payload":{"type":"task_started"}}`, `{"type":"event_msg","payload":null}`, `{"type":"event_msg"}`,
				`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage"}}}`, `{"type":"event_msg","payload":{"type":"item_completed","item":5}}`,
				`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage"},"item":{"client_id":"`+prompts.RefusalID+`1"}}}`,
				`{"type":"user","message":{"content":"hi"}}`, `{"type":"user","message":{}}`, `{"type":"user","message":{"content":null}}`, `{"type":"user"}`, `{"type":"assistant","message":{"content":"hi"}}`,
				`{"type":"response_item","payload":[]}`, `{"type":"response_item","payload":"x"}`, `{"type":"compacted","payload":{"message":"x"}}`, `{"type":"event_msg","payload":{"type":"task_started","item":5}}`,
				`{"type":"response_item","timestamp":"2026-01-01T00:00:00Z","payload":{"type":"function_call","call_id":"c9","name":5}}`, `{"type":7}`, `[]`, `null`, `{}`, `x`)
		case calm && !claude && n%2 == 0:
			return `{` + ts + `,"type":"response_item","payload":{` + pick(`"type":"function_call","arguments":`+string(str), `"type":"custom_tool_call","input":`+in) + `,"name":"Read","call_id":"` + id + `"}}`
		case n%2 == 0 && (calm || r.Intn(4) == 0):
			return `{"type":"assistant",` + ts + `,"message":{"role":"assistant","content":[{"type":"text","text":"t"},null,5,{"type":"tool_use","id":"` + id + `","name":"` + tool + `","input":` + in + `}]}}`
		case calm && claude || !calm && r.Intn(4) == 0:
			result := `{"type":"tool_result","tool_use_id":"` + id + `","content":` + out + pick(``, `,"is_error":false`, `,"is_error":null`) + `}`
			if !calm && r.Intn(4) == 0 {
				result = strings.TrimSuffix(result, "}") + pick(`,"is_error":true`, `,"is_error":"x"`) + `}`
			}
			if !calm && r.Intn(8) == 0 {
				result = `{"type":"tool_result","tool_use_id":"` + id + `"}` + pick(``, `,{"type":"text","text":"and"}`)
			}
			return `{"type":"user",` + ts + `,"message":{"content":[ ` + result + ` ]}` + pick(``, `,"message":{"role":"user"}`) + pick(``, ``, ``, ``, ``, ``, ``, `,"isMeta":true`, `,"isSidechain":true`) + `}`
		case n%2 == 0:
			args := pick(`"type":"function_call","arguments":`+string(str), `"type":"custom_tool_call","input":`+string(str), `"type":"custom_tool_call","input":`+in, `"type":"function_call","ARGUMENTS":`+in,
				`"type":"function_call","arguments":[],"arguments":`+string(str), `"type":"function_call"`)
			return `{` + ts + `,"type":"response_item","payload" : {` + args + `,"name":"` + tool + `","call_id":"` + id + `"}}`
		}
		return `{` + ts + `,"type":"response_item","payload":{"type":"` + pick("function_call_output", "custom_tool_call_output") + `","call_id":"` + id + `","output": ` + out + pick(``, ``, `,"output":"ok"`) + `}` + pick(``, ``, ``, ``, ``, ``, ``, `,"payload":{}`, `,"payload":null`) + `}`
	}
	var pairs loopHashPairs
	var want, got LoopDetector
	candidates := 0
	for n := range 20000 {
		line := []byte(next(n))
		switch r.Intn(60) {
		case 0:
			line = line[:r.Intn(len(line)+1)]
		case 1:
			line = append(line, '\r')
		case 2:
			line = append(line, "}"...)
		case 3:
			line[r.Intn(len(line))] = 0xff
		}
		before := bytes.Clone(line)
		for _, s := range decodedLoopSteps(line) {
			switch s.op {
			case "reset":
				want.reset()
			case "call":
				want.call(s.id, s.name, s.input, s.at)
			case "result":
				want.result(s.id, s.output, s.at)
				if s.at.IsZero() {
					continue
				}
				// The oracle's detector hashes as the code under test does; the hash itself is compared with the decoded one.
				for _, tool := range []string{"Read", "exec_command"} {
					pairs.same(t, decodedLoopResultHash(tool, s.output), loopResultHash(tool, s.output), string(line))
				}
			}
			if s.op == "call" {
				pairs.same(t, decodedLoopHash(s.input), loopHash(s.input), string(line))
			}
		}
		got.Line(line)
		if !bytes.Equal(before, line) {
			t.Fatalf("the line was written to: %q", before)
		}
		if !slices.Equal(want.pending, got.pending) || !slices.Equal(want.history, got.history) || want.period != got.period {
			t.Fatalf("line %d %q\nwant %+v\ngot  %+v", n, line, want, got)
		}
		w, g := want.Candidate(), got.Candidate()
		if (w == nil) != (g == nil) || w != nil && *w != *g {
			t.Fatalf("line %d %q: candidate %+v, want %+v", n, line, g, w)
		}
		if g != nil {
			candidates++
		}
	}
	t.Logf("%d candidates, %d kinds of values", candidates, len(pairs.there))
	if candidates < 1000 {
		t.Fatalf("only %d lines left a candidate", candidates)
	}
}

// loopBenchLines is the end of a long session, about size bytes: calls with results from a few hundred bytes to a
// hundred KB, and in a rollout the records the detector has no use for (reasoning, token counts, the finished items
// that repeat the calls).
func loopBenchLines(size int, codex bool) (lines [][]byte, total int64) {
	r := rand.New(rand.NewSource(7))
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	text := func(n int) string {
		var b strings.Builder
		for b.Len() < n {
			fmt.Fprintf(&b, "server/internal/pkg%d/file_%d.go:%d:\treturn fmt.Errorf(\"step %d: %%w\", err)\n", r.Intn(90), r.Intn(900), r.Intn(2000), r.Intn(1e6))
		}
		return b.String()[:n]
	}
	quote := func(s string) string { q, _ := json.Marshal(s); return string(q) }
	add := func(format string, args ...any) {
		at = at.Add(400 * time.Millisecond)
		line := fmt.Appendf(nil, `{"timestamp":%q,`+format, append([]any{at.Format(time.RFC3339Nano)}, args...)...)
		lines, total = append(lines, line), total+int64(len(line))+1
	}
	sizes := []int{300, 900, 2000, 5000, 9000, 16000, 30000, 60000, 110000}
	for n := 0; total < int64(size); n++ {
		out := quote(text(sizes[r.Intn(len(sizes))]))
		if !codex {
			add(`"type":"assistant","uuid":"a%d","message":{"role":"assistant","content":[{"type":"tool_use","id":"t%d","name":"Bash","input":{"command":%s,"description":"look"}}]}}`, n, n, quote(text(300)))
			add(`"type":"user","uuid":"u%d","message":{"role":"user","content":[{"tool_use_id":"t%d","type":"tool_result","content":%s,"is_error":false}]},"toolUseResult":{"stdout":%s,"stderr":""}}`, n, n, out, out)
			continue
		}
		add(`"type":"response_item","payload":{"type":"reasoning","id":"rs%d","summary":[],"encrypted_content":%q}}`, n, strings.Repeat("gAAAAABpZ0", 220))
		add(`"type":"response_item","payload":{"type":"custom_tool_call","id":"ct%d","status":"completed","call_id":"c%d","name":"exec","input":%s}}`, n, n, quote(text(1100)))
		add(`"type":"response_item","payload":{"type":"custom_tool_call_output","id":"co%d","call_id":"c%d","output":[{"type":"input_text","text":"Script completed"},{"type":"input_text","text":%s}]}}`, n, n, out)
		add(`"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"total_tokens":%d},"model_context_window":400000}}}`, n, n)
		if n%5 < 2 {
			add(`"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c%d","status":"completed","aggregated_output":%s,"exit_code":0}}}`, n, quote(text(5100)))
		}
	}
	return lines, total
}

// BenchmarkToolLoopTail reads the 8 MB the node reads of a running session it has no position in yet.
func BenchmarkToolLoopTail(b *testing.B) {
	for _, bc := range []struct {
		name  string
		codex bool
	}{{"codex", true}, {"claude", false}} {
		b.Run(bc.name, func(b *testing.B) {
			lines, total := loopBenchLines(8<<20, bc.codex)
			b.SetBytes(total)
			b.ReportAllocs()
			for b.Loop() {
				var d LoopDetector
				for _, line := range lines {
					d.Line(line)
				}
			}
		})
	}
}

// BenchmarkToolLoopAppend is one list pass over a session at work: the detector kept for it is copied and reads the
// three lines added since.
func BenchmarkToolLoopAppend(b *testing.B) {
	for _, bc := range []struct {
		name  string
		codex bool
	}{{"codex", true}, {"claude", false}} {
		b.Run(bc.name, func(b *testing.B) {
			lines, _ := loopBenchLines(1<<20, bc.codex)
			var kept LoopDetector
			at := 0
			b.ReportAllocs()
			for b.Loop() {
				d := kept.Clone()
				for range 3 {
					d.Line(lines[at%len(lines)])
					at++
				}
				kept = d
			}
		})
	}
}
