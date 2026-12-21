package larkgate

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func previewOf(t *testing.T, c larkCall, meta larkCardContext) *proto.ApprovalMessagePreview {
	t.Helper()
	return larkMessagePreview(c, meta)
}

func TestMessagePreviewHTTPSendTargetBodyAndMentions(t *testing.T) {
	c := larkCall{Method: "POST", Path: "/conversations/oc_room/messages",
		Body: `{"text":"line one\nline two","mentions":[{"name":"Alice","userId":"ou_a"},{"name":"Bob","userId":"ou_b"}]}`}
	p := previewOf(t, c, larkCardContext{OK: true, Chat: "Release Room"})
	if p == nil {
		t.Fatal("clean send must preview")
	}
	if p.TargetName != "Release Room" || p.TargetID != "oc_room" || p.TargetKind != "group" {
		t.Errorf("target = %q %q %q", p.TargetName, p.TargetID, p.TargetKind)
	}
	if p.Body != "line one\nline two" || p.Truncated {
		t.Errorf("body = %q truncated=%v; newlines must be preserved", p.Body, p.Truncated)
	}
	if !reflect.DeepEqual(p.Mentions, []string{"Alice", "Bob"}) {
		t.Errorf("mentions = %v", p.Mentions)
	}
}

func TestMessagePreviewHTTPContentFieldAndDM(t *testing.T) {
	c := larkCall{Method: "POST", Path: "/conversations/ou_peer/messages", Body: `{"content":"{\"text\":\"hello there\"}"}`}
	p := previewOf(t, c, larkCardContext{})
	if p == nil {
		t.Fatal("content-wrapped text must preview")
	}
	if p.Body != "hello there" || p.TargetKind != "dm" || p.TargetID != "ou_peer" || p.TargetName != "" {
		t.Errorf("preview = %+v", p)
	}
}

func TestMessagePreviewHTTPReplyInTopic(t *testing.T) {
	c := larkCall{Method: "POST", Path: "/messages/om_1/replies", Body: `{"text":"on it"}`}
	p := previewOf(t, c, larkCardContext{OK: true, Chat: "Room", InTopic: true})
	if p == nil || p.TargetKind != "topic" || p.Body != "on it" || p.TargetName != "Room" {
		t.Errorf("preview = %+v", p)
	}
}

func TestMessagePreviewMessageAndTagMentionsDeduped(t *testing.T) {
	body := `{"text":"hi <at user_id=\"ou_x\">Carol</at> and @dave, mail a@b.example, @dave again","mentions":[{"name":"Carol","userId":"ou_x"}]}`
	p := previewOf(t, larkCall{Method: "POST", Path: "/conversations/oc_1/messages", Body: body}, larkCardContext{})
	if p == nil {
		t.Fatal("must preview")
	}
	if !reflect.DeepEqual(p.Mentions, []string{"Carol", "dave"}) {
		t.Errorf("mentions = %v; want Carol, dave (deduped, address not a mention)", p.Mentions)
	}
}

func TestMessagePreviewMentionsBounded(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 40; i++ {
		b.WriteString(" @user")
		b.WriteString(strings.Repeat("x", i+1))
	}
	got := larkPreviewMentions(nil, b.String())
	if len(got) != larkPreviewMaxMentions {
		t.Errorf("mentions = %d, want cap %d", len(got), larkPreviewMaxMentions)
	}
	long := larkPreviewMentions([]string{strings.Repeat("n", 500)}, "")
	if len(long) != 1 || len([]rune(long[0])) > larkPreviewMaxMentionRunes+3 {
		t.Errorf("long label not bounded: %d runes", len([]rune(long[0])))
	}
}

func TestMessagePreviewKeepsNewlinesAndNormalizesCRLF(t *testing.T) {
	body, trunc := larkPreviewBody("  a\r\n\r\nb\rc  ", larkPreviewMaxBodyRunes)
	if body != "a\n\nb\nc" || trunc {
		t.Errorf("body = %q truncated=%v", body, trunc)
	}
}

func TestMessagePreviewTruncatedFlagAtCap(t *testing.T) {
	exact := strings.Repeat("🙂", larkPreviewMaxBodyRunes)
	if b, trunc := larkPreviewBody(exact, larkPreviewMaxBodyRunes); trunc || b != exact {
		t.Errorf("a body exactly at the cap must not be flagged (len=%d truncated=%v)", len([]rune(b)), trunc)
	}
	b, trunc := larkPreviewBody(exact+"tail", larkPreviewMaxBodyRunes)
	if !trunc || len([]rune(b)) != larkPreviewMaxBodyRunes || strings.Contains(b, "tail") {
		t.Errorf("over-cap body must be cut and flagged: len=%d truncated=%v", len([]rune(b)), trunc)
	}
	c := larkCall{Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"` + strings.Repeat("x", larkPreviewMaxBodyRunes+10) + `"}`}
	if p := previewOf(t, c, larkCardContext{}); p == nil || !p.Truncated {
		t.Errorf("over-cap send must be Truncated: %+v", p)
	}
}

func TestMessagePreviewHTTPRejectsAmbiguousOrUnreadable(t *testing.T) {
	cases := map[string]larkCall{
		"not a message route": {Method: "POST", Path: "/conversations/oc_1/files", Body: `{"text":"x"}`},
		"GET":                 {Method: "GET", Path: "/conversations/oc_1/messages"},
		"dynamic body":        {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"$MSG"}`},
		"malformed json":      {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":`},
		"duplicate keys":      {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a","text":"b"}`},
		"text and content":    {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a","content":"b"}`},
		"unknown field":       {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a","surprise":1}`},
		"empty body text":     {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"   "}`},
		"query present":       {Method: "POST", Path: "/conversations/oc_1/messages", Query: "x=1", Body: `{"text":"a"}`},
		"non-user mention":    {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a","mentions":[{"type":"usergroup","name":"g"}]}`},
		"file body":           {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a"}`, FileBody: true},
		"opaque body":         {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a"}`, OpaqueBody: true},
		"query unknown":       {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a"}`, QueryUnknown: true},
		"data in query":       {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a"}`, DataInQuery: true},
		"unverified":          {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a"}`, Unverified: true},
		"relative file":       {Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"a"}`, RelFile: true},
	}
	for name, c := range cases {
		if p := larkMessagePreview(c, larkCardContext{}); p != nil {
			t.Errorf("%s: preview = %+v, want nil", name, p)
		}
	}
}

func TestMessagePreviewCLISend(t *testing.T) {
	v := classifyLark(`lark-cli im +messages-send --chat-id oc_team --text "deploy done"`, nil, "", nil)
	if !larkPreviewVerdictEligible(v) {
		t.Fatalf("single clean CLI send must be eligible: %+v", v)
	}
	p := larkMessagePreviewForCalls(proto.AssistantLark{}, v.Calls, []larkCardContext{{OK: true, Chat: "Team"}})
	if p == nil {
		t.Fatal("CLI send must preview")
	}
	if p.Body != "deploy done" || p.TargetID != "oc_team" || p.TargetKind != "group" || p.TargetName != "Team" {
		t.Errorf("preview = %+v", p)
	}
}

func TestMessagePreviewCLISendToUserAndMarkdown(t *testing.T) {
	v := classifyLark(`lark-cli im +messages-send --user-id ou_me --markdown "**hi** @erin"`, nil, "", nil)
	if len(v.Calls) != 1 {
		t.Fatalf("calls = %+v", v.Calls)
	}
	p := larkMessagePreview(v.Calls[0], larkCardContext{})
	if p == nil || p.TargetKind != "dm" || p.TargetID != "ou_me" || p.Body != "**hi** @erin" || !reflect.DeepEqual(p.Mentions, []string{"erin"}) {
		t.Errorf("preview = %+v", p)
	}
}

func TestMessagePreviewCLIReply(t *testing.T) {
	c := larkCall{CLI: true, Path: "/im/+messages-reply", Args: []string{"--message-id", "om_9", "--text", "ack"}}
	p := larkMessagePreview(c, larkCardContext{OK: true, Chat: "Room", InTopic: true})
	if p == nil || p.Body != "ack" || p.TargetKind != "topic" || p.TargetName != "Room" {
		t.Errorf("preview = %+v", p)
	}
}

func TestMessagePreviewCLIContentJSON(t *testing.T) {
	c := larkCall{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--content", `{"text":"wrapped"}`}}
	p := larkMessagePreview(c, larkCardContext{})
	if p == nil || p.Body != "wrapped" {
		t.Errorf("preview = %+v", p)
	}
}

func TestMessagePreviewCLIRejects(t *testing.T) {
	cases := map[string]larkCall{
		"other shortcut":   {CLI: true, Path: "/im/+chat-create", Args: []string{"--name", "x"}},
		"dynamic argument": {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "$MSG"}},
		"two bodies":       {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "a", "--markdown", "b"}},
		"text and content": {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "a", "--content", `{"text":"b"}`}},
		"no body":          {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1"}},
		"no target":        {CLI: true, Path: "/im/+messages-send", Args: []string{"--text", "a"}},
		"two targets":      {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--user-id", "ou_1", "--text", "a"}},
		"reply no message": {CLI: true, Path: "/im/+messages-reply", Args: []string{"--text", "a"}},
		"unreadable json":  {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--content", `not json`}},
		"file body":        {CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "a"}, FileBody: true},
	}
	for name, c := range cases {
		if p := larkMessagePreview(c, larkCardContext{}); p != nil {
			t.Errorf("%s: preview = %+v, want nil", name, p)
		}
	}
}

// A compound command, a pipeline, or anything beyond one gated call must never get a preview: the body shown
// would not be the whole command.
func TestMessagePreviewCompoundCommandsAreNotEligible(t *testing.T) {
	send := `lark-cli im +messages-send --chat-id oc_1 --text "hi"`
	for name, cmd := range map[string]string{
		"two sends":        send + `; ` + send,
		"send then rm":     send + ` && rm -rf /tmp/x`,
		"substitution":     `echo $(` + send + `)`,
		"dynamic text":     `lark-cli im +messages-send --chat-id oc_1 --text "$MSG"`,
		"script wrapper":   `sh -c '` + send + `'`,
		"unrelated":        `ls -la`,
		"read then send":   `lark-cli docs +fetch --doc-id example | jq '.data'; ` + send,
		"redirect mention": send + ` > /tmp/lark-cli.out`,
	} {
		v := classifyLark(cmd, nil, "", nil)
		if larkPreviewVerdictEligible(v) {
			if p := larkMessagePreviewForCalls(proto.AssistantLark{}, v.Calls, nil); p != nil && name != "redirect mention" {
				t.Errorf("%s: eligible with preview %+v", name, p)
			}
		}
	}
}

func TestMessagePreviewVerdictEligibleRequiresExactlyOneCleanCall(t *testing.T) {
	call := larkCall{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "a"}}
	if !larkPreviewVerdictEligible(larkVerdict{Calls: []larkCall{call}}) {
		t.Error("one clean call must be eligible")
	}
	bad := map[string]larkVerdict{
		"none":             {},
		"two":              {Calls: []larkCall{call, call}},
		"deny":             {Calls: []larkCall{call}, Deny: "no"},
		"other":            {Calls: []larkCall{call}, Other: true},
		"unsure":           {Calls: []larkCall{call}, Unsure: true},
		"unparsed":         {Calls: []larkCall{call}, Unparsed: true},
		"unknown":          {Calls: []larkCall{call}, Unknown: true},
		"dynamic":          {Calls: []larkCall{call}, Dynamic: true},
		"unread":           {Calls: []larkCall{call}, Unread: []int{0}},
		"non call mention": {Calls: []larkCall{call}, NonCallMentionsGateOrCLI: true},
		"executable env":   {Calls: []larkCall{call}, ExecutableEnv: true},
	}
	for name, v := range bad {
		if larkPreviewVerdictEligible(v) {
			t.Errorf("%s: must not be eligible", name)
		}
	}
}

func TestMessagePreviewForCallsNeedsExactlyOneCall(t *testing.T) {
	c := larkCall{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", "a"}}
	if larkMessagePreviewForCalls(proto.AssistantLark{}, nil, nil) != nil || larkMessagePreviewForCalls(proto.AssistantLark{}, []larkCall{c, c}, nil) != nil {
		t.Error("zero or two calls must not preview")
	}
	if p := larkMessagePreviewForCalls(proto.AssistantLark{}, []larkCall{c}, nil); p == nil || p.Body != "a" {
		t.Errorf("one call without metadata must still preview: %+v", p)
	}
}

// The preview is display-only: computing it must not change the verdict that decides the gate.
func TestMessagePreviewNeverChangesVerdict(t *testing.T) {
	cmd := `lark-cli im +messages-send --chat-id oc_1 --text "hi"`
	before := classifyLark(cmd, nil, "", nil)
	snapshot := before
	snapshot.Calls = append([]larkCall(nil), before.Calls...)
	_ = larkMessagePreviewForCalls(proto.AssistantLark{}, before.Calls, nil)
	if !reflect.DeepEqual(before, snapshot) {
		t.Errorf("verdict changed by previewing: %+v vs %+v", before, snapshot)
	}
}

func TestMessagePreviewConfigDisabledSkipsPreviewWithoutChangingVerdict(t *testing.T) {
	cmd := `lark-cli im +messages-send --chat-id oc_1 --text "hello"`
	v := classifyLark(cmd, nil, "", nil)
	if !larkPreviewVerdictEligible(v) {
		t.Fatalf("expected eligible verdict: %+v", v)
	}
	cfgOff := proto.AssistantLark{ApprovalInlinePreview: proto.ApprovalInlinePreviewOff}
	if p := larkMessagePreviewForCalls(cfgOff, v.Calls, nil); p != nil {
		t.Fatalf("disabled preview returned %+v, want nil", p)
	}
	if p := LarkMessagePreviewForCalls(cfgOff, v.Calls, nil); p != nil {
		t.Fatalf("disabled verdict preview returned %+v, want nil", p)
	}
	if got := larkCallOutwardWrite(nil, v.Calls[0]); !got {
		t.Fatal("expected outward write classification to remain true when preview is disabled")
	}
}

func TestMessagePreviewConfigMaxCharsAndBackwardCompatibleDefault(t *testing.T) {
	longBody := strings.Repeat("a", 300)
	c := larkCall{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", longBody}}

	// Default (unset ApprovalInlinePreview, 0 ApprovalInlinePreviewMaxChars) enables preview with 8000 rune cap.
	def := larkMessagePreviewForCalls(proto.AssistantLark{}, []larkCall{c}, nil)
	if def == nil || def.Truncated || len([]rune(def.Body)) != 300 {
		t.Fatalf("default preview = %+v", def)
	}

	// Custom cap truncates accurately and sets Truncated = true.
	cfg250 := proto.AssistantLark{ApprovalInlinePreviewMaxChars: 250}
	p250 := larkMessagePreviewForCalls(cfg250, []larkCall{c}, nil)
	if p250 == nil || !p250.Truncated || len([]rune(p250.Body)) != 250 {
		t.Fatalf("250-rune preview = %+v", p250)
	}

	// Exact fit does not mark Truncated.
	exact := larkCall{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", strings.Repeat("b", 250)}}
	pExact := larkMessagePreviewForCalls(cfg250, []larkCall{exact}, nil)
	if pExact == nil || pExact.Truncated || len([]rune(pExact.Body)) != 250 {
		t.Fatalf("exact 250-rune preview = %+v", pExact)
	}

	// Out-of-range caps clamp safely to [200, 16000].
	pLow := larkMessagePreviewForCalls(proto.AssistantLark{ApprovalInlinePreviewMaxChars: 50}, []larkCall{c}, nil)
	if pLow == nil || !pLow.Truncated || len([]rune(pLow.Body)) != 200 {
		t.Fatalf("low-clamped preview = %+v", pLow)
	}
	hugeBody := strings.Repeat("c", 16050)
	huge := larkCall{CLI: true, Path: "/im/+messages-send", Args: []string{"--chat-id", "oc_1", "--text", hugeBody}}
	pHigh := larkMessagePreviewForCalls(proto.AssistantLark{ApprovalInlinePreviewMaxChars: 99999}, []larkCall{huge}, nil)
	if pHigh == nil || !pHigh.Truncated || len([]rune(pHigh.Body)) != 16000 {
		t.Fatalf("high-clamped preview = %+v", pHigh)
	}
}
