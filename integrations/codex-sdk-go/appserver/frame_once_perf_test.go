package appserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

// oracleParseFrame classifies a line with one decode for key presence, one for
// the head and one for the typed frame.
func oracleParseFrame(line []byte) (*Frame, error) {
	var present map[string]json.RawMessage
	if err := json.Unmarshal(line, &present); err != nil {
		return nil, err
	}
	var head struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		return nil, err
	}
	hasID := len(head.ID) > 0 && string(head.ID) != "null"
	_, hasResultKey := present["result"]
	_, hasErrorKey := present["error"]
	hasError := hasErrorKey && string(head.Error) != "null"

	switch {
	case head.Method != "" && hasID:
		var req ServerRequest
		if err := json.Unmarshal(line, &req); err != nil {
			return nil, err
		}
		return &Frame{ServerRequest: &req}, nil
	case head.Method != "":
		var n Notification
		if err := json.Unmarshal(line, &n); err != nil {
			return nil, err
		}
		return &Frame{Notification: &n}, nil
	case hasID && (hasResultKey || hasError):
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			return nil, err
		}
		return &Frame{Response: &resp}, nil
	default:
		return nil, errors.New("appserver: frame has neither method nor response result/error")
	}
}

// oracleEventParams decodes event params and keeps a separate copy as Raw.
func oracleEventParams(n *Notification) EventParams {
	var params EventParams
	if !isJSONNull(n.Params) {
		_ = json.Unmarshal(n.Params, &params)
		params.Raw = append(json.RawMessage(nil), n.Params...)
	}
	return params
}

// frameKind names the outcome of a parse for coverage checks.
func frameKind(f *Frame, err error) string {
	switch {
	case err != nil:
		return fmt.Sprintf("%T", err)
	case f.Notification != nil:
		return "notification"
	case f.ServerRequest != nil:
		return "request"
	default:
		return "response"
	}
}

// requireSameFrame parses line both ways and returns the outcome. The parsed
// buffer is overwritten before comparing, so a frame that aliases it differs.
func requireSameFrame(t *testing.T, line string) string {
	t.Helper()
	want, wantErr := oracleParseFrame([]byte(line))
	buf := []byte(line)
	got, gotErr := ParseFrame(buf)
	for i := range buf {
		buf[i] = '#'
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseFrame(%.200q)\n got %s\nwant %s", line, frameText(got), frameText(want))
	}
	if !reflect.DeepEqual(gotErr, wantErr) || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
		t.Fatalf("ParseFrame(%.200q) error\n got %T %v\nwant %T %v", line, gotErr, gotErr, wantErr, wantErr)
	}
	return frameKind(want, wantErr)
}

func frameText(f *Frame) string {
	if f == nil {
		return "<nil>"
	}
	return fmt.Sprintf("response=%+v notification=%+v request=%+v", f.Response, f.Notification, f.ServerRequest)
}

func TestParseFrameOnceMatchesOracle(t *testing.T) {
	const (
		syntaxErr = "*json.SyntaxError"
		typeErr   = "*json.UnmarshalTypeError"
		noFrame   = "*errors.errorString"
	)
	cases := []struct {
		name, line, kind string
	}{
		{"delta", `{"jsonrpc":"2.0","method":"item/agentMessage/delta","params":{"delta":"a"}}`, "notification"},
		{"no params", `{"jsonrpc":"2.0","method":"m"}`, "notification"},
		{"null params", `{"method":"m","params":null}`, "notification"},
		{"scalar params", `{"method":"m","params": 1 }`, "notification"},
		{"spaced params", " {\"method\":\"m\",\"params\": { \"a\" : [ 1 ] } }\r\n", "notification"},
		{"null id", `{"id":null,"method":"m","params":{}}`, "notification"},
		{"id then null", `{"id":7,"id":null,"method":"m"}`, "notification"},
		{"method with result", `{"method":"m","result":1,"error":{"code":"x"}}`, "notification"},
		{"duplicate params", `{"method":"m","params":{"aaaa":1},"params":{"b":2}}`, "notification"},
		{"params then null", `{"method":"m","params":{"a":1},"params":null}`, "notification"},
		{"duplicate method", `{"method":"a","method":"b"}`, "notification"},
		{"method then null", `{"method":"a","method":null}`, "notification"},
		{"folded keys", `{"JSONRPC":"2.0","Method":"m","PARAMS":{"a":1}}`, "notification"},
		{"folded duplicate", `{"method":"a","Method":"b","params":1,"Params":2}`, "notification"},
		{"non-ASCII fold", "{\"method\":\"m\",\"param\u017f\":{\"a\":1}}", "notification"},
		{"escaped key", `{"\u006dethod":"m"}`, "notification"},
		{"invalid UTF-8", "{\"jsonrpc\":\"\xff\",\"method\":\"m\xfe\",\"params\":{\"delta\":\"\xff\"}}", "notification"},
		{"invalid UTF-8 key", "{\"\xff\":1,\"\xfe\":2,\"method\":\"m\"}", "notification"},
		{"lone surrogate", `{"method":"\ud800","params":"\udc00"}`, "notification"},
		{"request", `{"jsonrpc":"2.0","id":"r1","method":"m","params":{"a":1}}`, "request"},
		{"request no params", `{"id":1,"method":"m"}`, "request"},
		{"request null params", `{"id":1,"method":"m","params":null}`, "request"},
		{"request object id", `{"id": { "a" : 1 } ,"method":"m"}`, "request"},
		{"request null then id", `{"id":null,"id":7,"method":"m"}`, "request"},
		{"request duplicate id", `{"id":"longer","ID":7,"method":"m"}`, "request"},
		{"response", `{"jsonrpc":"2.0","id":1,"result":{"a":1}}`, "response"},
		{"response null result", `{"id":1,"result":null}`, "response"},
		{"response error", `{"id":1,"error":{"code":-1,"message":"x","data":[1]}}`, "response"},
		{"response null error", `{"id":1,"result":1,"error":null}`, "response"},
		{"response empty method", `{"id":1,"method":"","result":1}`, "response"},
		{"response bad error", `{"id":1,"error":{"code":"x"}}`, typeErr},
		{"folded result only", `{"id":1,"Result":1}`, noFrame},
		{"folded error only", `{"id":1,"Error":{"code":1}}`, noFrame},
		{"null error only", `{"id":1,"error":null}`, noFrame},
		{"result without id", `{"result":1}`, noFrame},
		{"result null id", `{"id":null,"result":1}`, noFrame},
		{"empty object", `{}`, noFrame},
		{"null", `null`, noFrame},
		{"array", `[]`, typeErr},
		{"array of frames", `[{"method":"m"}]`, typeErr},
		{"string", `"method"`, typeErr},
		{"number", `1`, typeErr},
		{"bool", `true`, typeErr},
		{"numeric method", `{"method":1,"params":{}}`, typeErr},
		{"numeric version", `{"jsonrpc":2,"method":"m"}`, typeErr},
		{"two type errors", `{"jsonrpc":2,"method":{},"id":1}`, typeErr},
		{"type then syntax", `{"method":1,"params":{]}`, syntaxErr},
		{"truncated", `{"method":"m","params":{"a":1}`, syntaxErr},
		{"bad params", `{"method":"m","params":{a}}`, syntaxErr},
		{"bad number", `{"method":"m","params":01}`, syntaxErr},
		{"control byte", "{\"method\":\"m\",\"params\":\"\x01\"}", syntaxErr},
		{"trailing data", `{"method":"m"}x`, syntaxErr},
		{"two frames", `{"method":"m"}{"method":"m"}`, syntaxErr},
		{"array trailing data", `[]x`, syntaxErr},
		{"empty", ``, syntaxErr},
		{"blank", ` `, syntaxErr},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if kind := requireSameFrame(t, tc.line); kind != tc.kind {
				t.Fatalf("outcome = %s, want %s", kind, tc.kind)
			}
		})
	}
}

func TestParseFrameOnceDepthLimit(t *testing.T) {
	kinds := map[string]bool{}
	for depth := 9997; depth <= 10002; depth++ {
		value := strings.Repeat("[", depth) + strings.Repeat("]", depth)
		kinds[requireSameFrame(t, `{"method":"m","params":`+value+`}`)] = true
		requireSameFrame(t, `{"method":"m","unknown":`+value+`}`)
		requireSameFrame(t, `{"id":`+value+`,"method":"m"}`)
		requireSameFrame(t, `{"id":1,"result":`+value+`}`)
	}
	if !kinds["notification"] || len(kinds) != 2 {
		t.Fatalf("outcomes around the depth limit = %v, want accepted and rejected", kinds)
	}
}

func TestParseFrameOnceRandom(t *testing.T) {
	keys := []string{
		`"jsonrpc"`, `"id"`, `"id"`, `"ID"`, `"method"`, `"method"`, `"method"`, `"Method"`, `"\u006dethod"`,
		`"params"`, `"params"`, `"Params"`, `"result"`, `"Result"`, `"error"`, `"Error"`, `"x"`,
	}
	values := []string{
		`null`, `null`, `true`, `1`, `-0`, `1e400`, `1.5`, `""`, `"a"`, `"m"`, `"m"`, `"m"`, ` "x" `, `"\u2028<&>"`,
		"\"\xff\xfe\"", `"\ud800"`, `{}`, `[]`, `[null]`, `{"code":1,"message":"m"}`, `{"code":"1"}`, `{"a":{"b":[1, 2]}}`,
	}
	r := rand.New(rand.NewPCG(3, 9))
	kinds := map[string]int{}
	for range 30000 {
		var sb strings.Builder
		sb.WriteString("{")
		for i := range r.IntN(6) {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString(keys[r.IntN(len(keys))] + ":" + values[r.IntN(len(values))])
		}
		sb.WriteString("}")
		line := sb.String()
		switch r.IntN(20) {
		case 0:
			line = line[:r.IntN(len(line))]
		case 1:
			line += "x"
		case 2:
			line = "[" + line + "]"
		case 3:
			b := []byte(line)
			b[r.IntN(len(b))] = byte(r.IntN(256))
			line = string(b)
		}
		kinds[requireSameFrame(t, line)]++
	}
	for _, kind := range []string{
		"notification", "request", "response", "*json.SyntaxError", "*json.UnmarshalTypeError", "*errors.errorString",
	} {
		if kinds[kind] < 100 {
			t.Errorf("only %d random lines ended as %s: %v", kinds[kind], kind, kinds)
		}
	}
}

// reusedBufferTransport returns every frame in the same buffer, so a frame is
// overwritten by the next read.
type reusedBufferTransport struct {
	lines []string
	buf   []byte
}

func (t *reusedBufferTransport) ReadFrame() ([]byte, error) {
	for i := range t.buf {
		t.buf[i] = '#'
	}
	if len(t.lines) == 0 {
		return nil, io.EOF
	}
	t.buf = append(t.buf[:0], t.lines[0]...)
	t.lines = t.lines[1:]
	return t.buf, nil
}

func (t *reusedBufferTransport) WriteFrame([]byte) error { return nil }
func (t *reusedBufferTransport) Close() error            { return nil }

func TestEventParamsDoNotAliasReadBuffer(t *testing.T) {
	lines := []string{
		`{"method":"item/completed","params":{"threadId":"th","item":{"type":"agentMessage","text":"` + strings.Repeat("long ", 200) + `"}}}`,
		`{"method":"item/agentMessage/delta","params":{"threadId":"th","turnId":"tu","delta":"one","requestId":"r1"}}`,
		`{"method":"item/agentMessage/delta","params":{"threadId":"th","turnId":"tu","delta":"two","status":{"type":"idle"}}}`,
		`{"method":"thread/closed","params":null}`,
		`{"method":"thread/closed"}`,
		`{"method":"thread/closed","params":{}}`,
		`{"method":"thread/closed","params":{"threadId":1,"delta":"kept"}}`,
		`{"method":"thread/closed","params":["x"]}`,
	}
	type event struct {
		method string
		params *EventParams
	}
	var got []event
	tr := &reusedBufferTransport{lines: lines, buf: make([]byte, 0, 4096)}
	c := NewClient(tr, WithEventHandler(func(method string, params *EventParams) {
		got = append(got, event{method, params})
	}))
	if err := c.Run(); !errors.Is(err, io.EOF) {
		t.Fatalf("Run = %v, want io.EOF", err)
	}
	if len(got) != len(lines) {
		t.Fatalf("got %d events, want %d", len(got), len(lines))
	}
	check := func(i int) {
		t.Helper()
		frame, err := oracleParseFrame([]byte(lines[i]))
		if err != nil {
			t.Fatal(err)
		}
		want := oracleEventParams(frame.Notification)
		if got[i].method != frame.Notification.Method || !reflect.DeepEqual(*got[i].params, want) {
			t.Errorf("event %d = %s %+v\nwant %s %+v", i, got[i].method, *got[i].params, frame.Notification.Method, want)
		}
	}
	for i := range got {
		check(i)
	}

	// A handler owns Raw: writing to it must not reach the decoded fields or
	// another event.
	raw := got[1].params.Raw
	copy(raw, bytes.Repeat([]byte("#"), len(raw)))
	_ = append(raw, "####"...)
	if p := got[1].params; p.ThreadID != "th" || p.Delta != "one" || string(p.RequestID) != `"r1"` {
		t.Errorf("decoded fields changed with Raw: %+v", p)
	}
	check(0)
	check(2)
}
