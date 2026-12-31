package meetingbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/meetingwire"
	"github.com/nwverse/persona/server/internal/modules/lark/feishubot"
)

// The fake host and the bot's real client offer what joins the owner picks ask of them, so neither silently stops
// doing it (a type assertion that fails would turn a pick into an error, or the calendar into unavailable).
var (
	_ joinStoreHost        = (*joinHost)(nil)
	_ calendarGrantHost    = (*joinHost)(nil)
	_ numberJoinClient     = (*feishubot.Client)(nil)
	_ meetingMessageClient = (*feishubot.Client)(nil)
	_ calendarClient       = (*feishubot.Client)(nil)
	_ userEndpointClient   = (*feishubot.Client)(nil)
)

// joinHost is the fake host with what joins the owner picks ask of it: settings (the joins that wait), sealing (their
// passwords) and the owner's calendar grant.
type joinHost struct {
	*fakeHost
	mu          sync.Mutex
	settings    map[string][]byte
	calendarTok string // "" when the owner has not granted the calendar
	refused     []string
	calendarFor []string // whom the calendar's token was asked for
	// pairOnRefresh, when set, pairs that account as a refused calendar token is handed back (under the lock).
	pairOnRefresh string
	canAsk        bool
	grantReason   string
	grantLink     string // the open calendar authorization's page; empty when none is open
	askLink       string
	lastRedirect  string
	owner         string        // when set, the paired owner (else fakeHost's), changed under the lock
	off           bool          // Join online meetings turned off, under the lock
	down          bool          // the bot paired but not connected (no client), under the lock
	putGate       chan struct{} // when set, the next PutSetting waits for it to close (and says so on putEntered)
	putEntered    chan struct{}
	asks          int
	readFails     int // the next reads of the settings that fail, one each
}

func newJoinHost(t *testing.T, feishu *fakeFeishuServer, capPort *fakeCapturePort, runCtx context.Context) *joinHost {
	return &joinHost{
		fakeHost: &fakeHost{t: t, runCtx: runCtx, client: feishu.client(), ownerOpenID: "ou_owner", ownerChatID: "oc_owner",
			botOpenID: "ou_bot_self", enabled: true, cap: capPort, noMeetingAudio: true},
		settings: map[string][]byte{},
	}
}

func (h *joinHost) Setting(_ context.Context, key string, out any) (bool, error) {
	h.mu.Lock()
	if h.readFails > 0 {
		h.readFails--
		h.mu.Unlock()
		return false, errors.New("the settings cannot be read now")
	}
	raw, ok := h.settings[key]
	h.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (h *joinHost) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	h.mu.Lock()
	gate, entered := h.putGate, h.putEntered
	h.putGate = nil
	h.mu.Unlock()
	if gate != nil {
		close(entered)
		<-gate
	}
	h.mu.Lock()
	h.settings[key] = raw
	h.mu.Unlock()
	return nil
}

func (h *joinHost) SealSecret(plain string) (string, error) { return "sealed:" + plain, nil }
func (h *joinHost) OpenSecret(sealed string) (string, error) {
	if !strings.HasPrefix(sealed, "sealed:") {
		return "", errors.New("cipher: message authentication failed")
	}
	return strings.TrimPrefix(sealed, "sealed:"), nil
}

func (h *joinHost) BotClient() (meetingClient, string, string, string, bool) {
	client, owner, chat, bot, ok := h.fakeHost.BotClient()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down {
		return nil, "", "", "", false
	}
	if h.owner != "" {
		owner = h.owner
	}
	return client, owner, chat, bot, ok
}

func (h *joinHost) MeetingsEnabled() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.enabled && !h.off
}

func (h *joinHost) setOwner(owner string) {
	h.mu.Lock()
	h.owner = owner
	h.mu.Unlock()
}

func (h *joinHost) setOff(off bool) {
	h.mu.Lock()
	h.off = off
	h.mu.Unlock()
}

func (h *joinHost) keep(t *testing.T, kept []keptJoin) {
	t.Helper()
	if err := h.PutSetting(t.Context(), joinsKey, kept); err != nil {
		t.Fatal(err)
	}
}

func (h *joinHost) OwnerCalendarToken(_ context.Context, owner, refused string) (string, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calendarFor = append(h.calendarFor, owner)
	if refused != "" && h.pairOnRefresh != "" {
		h.owner = h.pairOnRefresh // another account paired just as the token was refused
	}
	paired := h.ownerOpenID
	if h.owner != "" {
		paired = h.owner
	}
	if owner == "" || owner != paired {
		return "", false, nil
	}
	if refused != "" {
		h.refused = append(h.refused, refused)
		if h.calendarTok == refused {
			h.calendarTok = refused + "-fresh"
		}
	}
	return h.calendarTok, h.calendarTok != "", nil
}

func (h *joinHost) CanAskOwnerCalendar(context.Context) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.canAsk
}

func (h *joinHost) CalendarGrantReason(context.Context) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.grantReason
}

func (h *joinHost) OwnerCalendarGrantLink(context.Context) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.grantLink, h.grantLink != ""
}

func (h *joinHost) AskOwnerCalendarGrant(ctx context.Context, _ func()) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asks++
	h.lastRedirect = meetingwire.CalendarGrantRedirect(ctx)
	if h.askLink == "" {
		return "", errors.New("no device flow")
	}
	return h.askLink, nil
}

func (h *joinHost) kept(t *testing.T) []keptJoin {
	t.Helper()
	var kept []keptJoin
	if _, err := h.Setting(t.Context(), joinsKey, &kept); err != nil {
		t.Fatalf("kept joins: %v", err)
	}
	return kept
}

func (h *joinHost) logText() string {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	return strings.Join(h.logs, "\n")
}

// joinFeishu is the fake Feishu server with the routes of joins the owner picks: the in-meeting message, the owner's
// name and their calendar.
type joinFeishu struct {
	*fakeFeishuServer
	mu           sync.Mutex
	messages     []map[string]any
	messageCode  int
	authHeaders  []string
	calendar     []map[string]any
	calendarErr  int
	primaryCalls int
}

func newJoinFeishu(t *testing.T) *joinFeishu {
	j := &joinFeishu{fakeFeishuServer: newFakeFeishuServer(t)}
	j.fakeFeishuServer.extra = j.handle
	return j
}

func (j *joinFeishu) handle(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/open-apis/vc/v1/bots/message":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		j.mu.Lock()
		j.messages = append(j.messages, body)
		code := j.messageCode
		j.mu.Unlock()
		if code != 0 {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "msg": "Access denied. One of the following scopes is required"})
			return true
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"uuid": body["uuid"]}})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/open-apis/contact/v3/users/"):
		name := "Alex Doe"
		if strings.HasSuffix(r.URL.Path, "/ou_new") {
			name = "Sam Roe"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"user": map[string]any{"name": name}}})
	case strings.HasPrefix(r.URL.Path, "/open-apis/calendar/v4/"):
		j.mu.Lock()
		j.authHeaders = append(j.authHeaders, r.Header.Get("Authorization"))
		items, errCode := slices.Clone(j.calendar), j.calendarErr
		j.mu.Unlock()
		if errCode != 0 && strings.HasSuffix(r.URL.Path, "/instance_view") {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": errCode, "msg": "token refused"})
			return true
		}
		if r.URL.Path == "/open-apis/calendar/v4/calendars/primary" {
			j.mu.Lock()
			j.primaryCalls++
			j.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"calendars": []any{map[string]any{"calendar": map[string]any{"calendar_id": "cal_owner"}}}}})
			return true
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": items}})
	default:
		return false
	}
	return true
}

func (j *joinFeishu) messageCount() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.messages)
}

func (j *joinFeishu) setCalendarErr(code int) {
	j.mu.Lock()
	j.calendarErr = code
	j.mu.Unlock()
}

func (j *joinFeishu) lastJoin(t *testing.T) map[string]any {
	t.Helper()
	j.fakeFeishuServer.mu.Lock()
	defer j.fakeFeishuServer.mu.Unlock()
	if len(j.joinCalls) == 0 {
		t.Fatal("no bots/join call")
	}
	return j.joinCalls[len(j.joinCalls)-1]
}

func (j *joinFeishu) ownerTexts() []string {
	j.fakeFeishuServer.mu.Lock()
	defer j.fakeFeishuServer.mu.Unlock()
	var out []string
	for _, c := range j.sentCards {
		if c.MsgType == "text" {
			out = append(out, c.Content)
		}
	}
	return out
}

// calendarEvent is one occurrence as the calendar view answers it.
func calendarEvent(id, title string, start, end time.Time, vcType, link, organizerCalendar, organizer, visibility string) map[string]any {
	return map[string]any{
		"event_id":              id,
		"summary":               title,
		"start_time":            map[string]any{"timestamp": fmt.Sprint(start.Unix())},
		"end_time":              map[string]any{"timestamp": fmt.Sprint(end.Unix())},
		"vchat":                 map[string]any{"vc_type": vcType, "meeting_url": link},
		"organizer_calendar_id": organizerCalendar,
		"event_organizer":       map[string]any{"display_name": organizer},
		"visibility":            visibility,
		"status":                "confirmed",
	}
}

func joinService(t *testing.T, host *joinHost) *Service {
	t.Helper()
	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, time.Hour)
	svc.SetJoinRetry(20 * time.Millisecond)
	svc.Start(host.runCtx)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.Wait(ctx)
	})
	return svc
}

func TestJoinByNumberJoinsAsTheOwnerWithoutCallID(t *testing.T) {
	feishu := newJoinFeishu(t)
	capPort := newFakeCapturePort(true)
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, runCtx)
	svc := joinService(t, host)

	out, err := svc.JoinByNumber(runCtx, larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123 456 789", Password: "2468"})
	if err != nil {
		t.Fatalf("JoinByNumber: %v", err)
	}
	wantID := larkmeetingwire.LarkJoinRecordingID(RecordingID(feishu.joinMeetingID))
	if out.State != larkmeetingwire.LarkMeetingJoinStateJoined || out.RecordingID != wantID || out.Reason != "" {
		t.Fatalf("answer = %+v, want joined %s", out, wantID)
	}
	body := feishu.lastJoin(t)
	if _, has := body["call_id"]; has {
		t.Fatalf("a join the owner picked sent a call_id: %v", body)
	}
	if ident, _ := body["join_identify"].(map[string]any); ident["meeting_no"] != "123456789" || body["password"] != "2468" {
		t.Fatalf("join body = %v, want meeting_no 123456789 and the password", body)
	}
	waitUntil(t, "initial upload", func() bool { return capPort.putCount() >= 1 })
	if ids := capPort.putIDs; ids[0] != string(wantID) {
		t.Fatalf("recording put as %s, want %s", ids[0], wantID)
	}
	first, _ := capPort.lastPut()
	if first.Calendar == nil || !slices.Contains(first.Calendar.Attendees, "Alex Doe") {
		t.Fatalf("the owner who sent the bot is not among the attendees: %+v", first.Calendar)
	}

	// The bot says in the meeting chat whose assistant it is, by the owner's name.
	waitUntil(t, "the in-meeting notice", func() bool { return feishu.messageCount() == 1 })
	feishu.mu.Lock()
	msg := feishu.messages[0]
	feishu.mu.Unlock()
	if msg["meeting_id"] != feishu.joinMeetingID || msg["msg_type"] != "text" ||
		msg["content"] != i18n.T(i18n.En, "hub-meeting_join.notice", i18n.Args{"owner": "Alex Doe"}) {
		t.Fatalf("notice = %v", msg)
	}

	// Asked again for the same meeting: the same recording, no second join.
	again, err := svc.JoinByNumber(runCtx, larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "https://vc.feishu.cn/j/123456789"})
	if err != nil || again.State != larkmeetingwire.LarkMeetingJoinStateJoined || again.RecordingID != wantID {
		t.Fatalf("second join = %+v, %v; want joined %s", again, err, wantID)
	}
	if n := feishu.joinCount(); n != 1 {
		t.Fatalf("bots/join calls = %d, want 1 (deduplicated)", n)
	}
	if st, ok := svc.JoinStatus(runCtx, wantID); !ok || st.State != larkmeetingwire.LarkMeetingJoinStateJoined {
		t.Fatalf("JoinStatus = %+v, %v", st, ok)
	}
	if logs := host.logText(); strings.Contains(logs, "123456789") || !strings.Contains(logs, "…6789") {
		t.Fatalf("the logs must name the meeting by its last 4 digits only:\n%s", logs)
	}
}

func TestJoinByNumberRefusesWhatItCannotJoin(t *testing.T) {
	feishu := newJoinFeishu(t)
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := joinService(t, host)

	for _, bad := range []string{"", "12345", "1234567890", "abc123456", "https://example.com/j/123456789", "https://vc.feishu.cn/j/12345"} {
		if _, err := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: bad}); !errors.Is(err, larkmeetingwire.ErrBadMeetingNo) {
			t.Errorf("JoinByNumber(%q) err = %v, want ErrBadMeetingNo", bad, err)
		}
	}
	if _, err := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789", Password: strings.Repeat("9", 65)}); !errors.Is(err, larkmeetingwire.ErrBadPassword) {
		t.Errorf("a 65-character password: err = %v, want ErrBadPassword", err)
	}
	host.enabled = false
	if _, err := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"}); !errors.Is(err, larkmeetingwire.ErrJoinOff) {
		t.Fatalf("meetings off: err = %v, want ErrJoinOff", err)
	}
	host.enabled, host.member = true, true
	if _, err := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"}); !errors.Is(err, larkmeetingwire.ErrJoinOff) {
		t.Fatalf("member hub: err = %v, want ErrJoinOff", err)
	}
	if feishu.joinCount() != 0 {
		t.Fatalf("bots/join called %d times for refused requests", feishu.joinCount())
	}
}

func TestJoinByNumberReasonsByCode(t *testing.T) {
	// The hub decides what a client offers beside the words (S7): Try again only when retryable, the password field
	// and Enable meeting permissions only by action.
	cases := []struct {
		code      int
		reason    larkmeetingwire.LarkMeetingJoinReason
		retryable bool
		action    larkmeetingwire.LarkMeetingJoinAction
	}{
		{121003, larkmeetingwire.LarkMeetingJoinReasonNoPermission, true, larkmeetingwire.LarkMeetingJoinActionEnablePermissions},
		{121004, larkmeetingwire.LarkMeetingJoinReasonMeetingUnavailable, false, larkmeetingwire.LarkMeetingJoinActionNone},
		{121005, larkmeetingwire.LarkMeetingJoinReasonMeetingNotFound, false, larkmeetingwire.LarkMeetingJoinActionNone},
		{121006, larkmeetingwire.LarkMeetingJoinReasonMeetingFull, true, larkmeetingwire.LarkMeetingJoinActionNone},
		{121007, larkmeetingwire.LarkMeetingJoinReasonBotBusy, true, larkmeetingwire.LarkMeetingJoinActionNone},
		{121008, larkmeetingwire.LarkMeetingJoinReasonMeetingLocked, true, larkmeetingwire.LarkMeetingJoinActionNone},
		{121009, larkmeetingwire.LarkMeetingJoinReasonPasswordRequired, true, larkmeetingwire.LarkMeetingJoinActionPassword},
		{121010, larkmeetingwire.LarkMeetingJoinReasonPasswordWrong, true, larkmeetingwire.LarkMeetingJoinActionPassword},
		{121011, larkmeetingwire.LarkMeetingJoinReasonPasswordAttempts, false, larkmeetingwire.LarkMeetingJoinActionNone},
		{121012, larkmeetingwire.LarkMeetingJoinReasonRateLimited, true, larkmeetingwire.LarkMeetingJoinActionNone},
		{121013, larkmeetingwire.LarkMeetingJoinReasonNotAllowed, false, larkmeetingwire.LarkMeetingJoinActionNone},
		{121015, larkmeetingwire.LarkMeetingJoinReasonSecurityBlocked, false, larkmeetingwire.LarkMeetingJoinActionNone},
		{121016, larkmeetingwire.LarkMeetingJoinReasonAgentsNotAllowed, true, larkmeetingwire.LarkMeetingJoinActionNone},
		{121027, larkmeetingwire.LarkMeetingJoinReasonAiSummaryOff, true, larkmeetingwire.LarkMeetingJoinActionNone},
		{121001, larkmeetingwire.LarkMeetingJoinReasonJoinFailed, true, larkmeetingwire.LarkMeetingJoinActionNone},
		{121002, larkmeetingwire.LarkMeetingJoinReasonJoinFailed, true, larkmeetingwire.LarkMeetingJoinActionNone},
	}
	for _, c := range cases {
		t.Run(fmt.Sprint(c.code), func(t *testing.T) {
			feishu := newJoinFeishu(t)
			feishu.joinErrCode, feishu.joinErrMsg = c.code, "refused"
			capPort := newFakeCapturePort(true)
			host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
			svc := joinService(t, host)
			ctx := i18n.With(t.Context(), i18n.ZhHans)
			out, err := svc.JoinByNumber(ctx, larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"})
			if err != nil {
				t.Fatalf("JoinByNumber: %v", err)
			}
			if out.State != larkmeetingwire.LarkMeetingJoinStateFailed || out.Reason != c.reason || out.RecordingID != "" ||
				out.Retryable != c.retryable || out.Action != c.action {
				t.Fatalf("answer = %+v, want failed %s, retryable %v, action %q", out, c.reason, c.retryable, c.action)
			}
			if out.Message != reasonMessage(i18n.ZhHans, c.reason, false) || strings.HasPrefix(out.Message, "hub-meeting_join.") {
				t.Fatalf("message = %q, want the reason in the request's language", out.Message)
			}
			// bots/join is asked once: 121005 is a wrong number here, not the invite race.
			if n := feishu.joinCount(); n != 1 {
				t.Fatalf("bots/join calls = %d, want 1", n)
			}
			if capPort.putCount() != 0 || len(host.kept(t)) != 0 {
				t.Fatalf("a failed join wrote a recording or a wait")
			}
		})
	}
}

func TestInviteKeepsRetrying121005WhileThePickDoesNot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		feishu := &joinFeishu{fakeFeishuServer: newFakeFeishuInProcess(t)}
		feishu.extra = feishu.handle
		feishu.joinErrFn = func(call int) int {
			if call < 4 {
				return 121005
			}
			return 0
		}
		capPort := newFakeCapturePort(true)
		host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
		svc := joinService(t, host)

		// The invite path: 121005 right after an invite is the race between the invite and the join, retried.
		svc.OnInvite(t.Context(), larkmeetingwire.Invite{MeetingNo: "555666777", CallID: "call_1", InviterOpenID: "ou_owner"})
		waitUntil(t, "the invite's join", func() bool { return capPort.putCount() >= 1 })
		if n := feishu.joinCount(); n != 4 {
			t.Fatalf("invite bots/join calls = %d, want 4 (three 121005 retried)", n)
		}
		if feishu.messageCount() != 0 {
			t.Fatal("an invite from inside the meeting needs no notice")
		}
	})
}

func TestJoinByNumberWordsForTheOrganizer(t *testing.T) {
	generic := larkmeetingwire.LarkMeetingJoinReasonJoinFailed
	for _, reason := range []larkmeetingwire.LarkMeetingJoinReason{
		larkmeetingwire.LarkMeetingJoinReasonAgentsNotAllowed, larkmeetingwire.LarkMeetingJoinReasonAiSummaryOff,
	} {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			others, organizers := reasonMessage(lang, reason, false), reasonMessage(lang, reason, true)
			if others == organizers {
				t.Errorf("%s in %s: the organizer gets no words of their own", reason, lang)
			}
			for _, got := range []string{others, organizers} {
				if strings.HasPrefix(got, "hub-meeting_join.") || got == reasonMessage(lang, generic, false) {
					t.Errorf("%s in %s = %q, want words that say why", reason, lang, got)
				}
			}
		}
	}
	if got := reasonMessage(i18n.En, "something_new", false); got != reasonMessage(i18n.En, larkmeetingwire.LarkMeetingJoinReasonJoinFailed, false) {
		t.Fatalf("an unknown reason = %q, want the generic words", got)
	}
}

func TestWaitingJoinJoinsWhenTheMeetingStarts(t *testing.T) {
	feishu := newJoinFeishu(t)
	var mu sync.Mutex
	started := false
	feishu.joinErrFn = func(int) int {
		mu.Lock()
		defer mu.Unlock()
		if !started {
			return 121014
		}
		return 0
	}
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := joinService(t, host)

	out, err := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"})
	if err != nil {
		t.Fatalf("JoinByNumber: %v", err)
	}
	if out.State != larkmeetingwire.LarkMeetingJoinStateWaiting || out.Reason != larkmeetingwire.LarkMeetingJoinReasonNotStarted ||
		out.RecordingID == "" || out.Message == "" {
		t.Fatalf("answer = %+v, want waiting with a recording id", out)
	}
	if d := out.GiveUpAt.Sub(time.Now()); d < typedNumberWait-time.Minute || d > typedNumberWait {
		t.Fatalf("a typed number is waited for %v, want 2h", d)
	}
	kept := host.kept(t)
	if len(kept) != 1 || kept[0].Recording != out.RecordingID || kept[0].MeetingNo != "123456789" {
		t.Fatalf("kept = %+v, want the waiting join", kept)
	}
	// Asked again while waiting: the same wait, no new recording id.
	again, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123-456-789"})
	if again.RecordingID != out.RecordingID || again.State != larkmeetingwire.LarkMeetingJoinStateWaiting {
		t.Fatalf("second ask = %+v, want the same wait %s", again, out.RecordingID)
	}
	waitUntil(t, "a few tries", func() bool { return feishu.joinCount() >= 3 })
	if capPort.putCount() != 0 {
		t.Fatal("a recording was written before the meeting started")
	}

	mu.Lock()
	started = true
	mu.Unlock()
	waitUntil(t, "the join once the meeting started", func() bool {
		st, _ := svc.JoinStatus(t.Context(), out.RecordingID)
		return st.State == larkmeetingwire.LarkMeetingJoinStateJoined
	})
	st, _ := svc.JoinStatus(t.Context(), out.RecordingID)
	if st.RecordingID != out.RecordingID {
		t.Fatalf("joined as %s, want the waiting join's own id %s", st.RecordingID, out.RecordingID)
	}
	waitUntil(t, "the recording", func() bool { return capPort.putCount() >= 1 })
	if capPort.putIDs[0] != string(out.RecordingID) {
		t.Fatalf("the recording is %s, want the waiting join's id %s", capPort.putIDs[0], out.RecordingID)
	}
	if kept := host.kept(t); len(kept) != 0 {
		t.Fatalf("still kept after joining: %+v", kept)
	}
	waitUntil(t, "the in-meeting notice", func() bool { return feishu.messageCount() == 1 })
}

func TestWaitingJoinWaitsAgainAfterARestart(t *testing.T) {
	feishu := newJoinFeishu(t)
	var mu sync.Mutex
	started := false
	feishu.joinErrFn = func(int) int {
		mu.Lock()
		defer mu.Unlock()
		if !started {
			return 121014
		}
		return 0
	}
	capPort := newFakeCapturePort(true)
	firstRun, stopFirst := context.WithCancel(t.Context())
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, firstRun)
	first := NewService(host)
	first.SetJoinRetry(time.Hour) // the first hub never tries again before it stops
	first.Start(firstRun)
	out, err := first.JoinByNumber(firstRun, larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789", Password: "2468"})
	if err != nil || out.State != larkmeetingwire.LarkMeetingJoinStateWaiting {
		t.Fatalf("JoinByNumber = %+v, %v; want waiting", out, err)
	}
	kept := host.kept(t)
	if len(kept) != 1 || kept[0].PasswordEnc != "sealed:2468" {
		t.Fatalf("kept = %+v, want the join with its password sealed", kept)
	}
	stopFirst()
	if err := first.Wait(t.Context()); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if len(host.kept(t)) != 1 {
		t.Fatal("stopping the hub dropped the waiting join")
	}

	// The hub restarts: the kept join waits again and joins once the meeting starts, with its password.
	mu.Lock()
	started = true
	mu.Unlock()
	host.runCtx = t.Context()
	second := joinService(t, host)
	waitUntil(t, "the join after the restart", func() bool {
		st, _ := second.JoinStatus(t.Context(), out.RecordingID)
		return st.State == larkmeetingwire.LarkMeetingJoinStateJoined
	})
	if body := feishu.lastJoin(t); body["password"] != "2468" {
		t.Fatalf("the join after the restart lost its password: %v", body)
	}
	waitUntil(t, "the recording", func() bool { return capPort.putCount() >= 1 })
	if capPort.putIDs[0] != string(out.RecordingID) {
		t.Fatalf("recording %s, want %s", capPort.putIDs[0], out.RecordingID)
	}
}

func TestWaitingJoinCancelledByStoppingItsRecording(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.joinErrCode, feishu.joinErrMsg = 121014, "meeting not started"
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := joinService(t, host)
	out, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"})
	if out.State != larkmeetingwire.LarkMeetingJoinStateWaiting {
		t.Fatalf("answer = %+v, want waiting", out)
	}
	capPort.mu.Lock()
	stopper := capPort.waitStopper
	capPort.mu.Unlock()
	if stopper == nil {
		t.Fatal("the service registered no wait stopper on the capture port")
	}
	if stopper(t.Context(), "some-other-recording") {
		t.Fatal("the stopper claimed a recording that is not a waiting join")
	}
	if !stopper(t.Context(), string(out.RecordingID)) {
		t.Fatal("stopping the waiting join's recording did not end the wait")
	}
	st, ok := svc.JoinStatus(t.Context(), out.RecordingID)
	if !ok || st.State != larkmeetingwire.LarkMeetingJoinStateCancelled {
		t.Fatalf("status = %+v, %v; want cancelled", st, ok)
	}
	tries := feishu.joinCount()
	// The wait's loop has ended (no session runs here, so Wait returns once it has): no try can follow the cancel.
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	if err := svc.Wait(waitCtx); err != nil {
		t.Fatalf("the waiting join's loop did not end: %v", err)
	}
	if feishu.joinCount() != tries || len(host.kept(t)) != 0 || capPort.putCount() != 0 {
		t.Fatalf("tries %d → %d, kept %d, puts %d after the cancel", tries, feishu.joinCount(), len(host.kept(t)), capPort.putCount())
	}
	if len(feishu.ownerTexts()) != 0 {
		t.Fatal("a cancel the owner made sent them a message")
	}
}

func TestWaitingJoinRefusedLaterTellsTheOwner(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.joinErrFn = func(call int) int {
		if call < 3 {
			return 121014
		}
		return 121007 // the bot went into another meeting meanwhile
	}
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := joinService(t, host)
	out, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"})
	waitUntil(t, "the refusal", func() bool {
		st, _ := svc.JoinStatus(t.Context(), out.RecordingID)
		return st.State == larkmeetingwire.LarkMeetingJoinStateFailed
	})
	st, _ := svc.JoinStatus(t.Context(), out.RecordingID)
	if st.Reason != larkmeetingwire.LarkMeetingJoinReasonBotBusy || st.Message == "" {
		t.Fatalf("status = %+v, want failed bot_busy with words", st)
	}
	waitUntil(t, "the owner told", func() bool { return len(feishu.ownerTexts()) == 1 })
	text := feishu.ownerTexts()[0]
	if !strings.Contains(text, "6789") || strings.Contains(text, "123456789") ||
		!strings.Contains(text, strings.SplitN(reasonMessage(i18n.En, larkmeetingwire.LarkMeetingJoinReasonBotBusy, false), ",", 2)[0]) {
		t.Fatalf("the owner's message = %s", text)
	}
}

// A meeting that starts with AI Summary off ends the wait with that reason, and the owner reads it in the bot's chat.
func TestWaitingJoinTellsTheOwnerAISummaryIsOff(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.joinErrFn = func(call int) int {
		if call == 1 {
			return 121014
		}
		return 121027
	}
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	svc := joinService(t, host)
	out, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"})
	waitUntil(t, "the owner told", func() bool { return len(feishu.ownerTexts()) == 1 })
	st, _ := svc.JoinStatus(t.Context(), out.RecordingID)
	if st.State != larkmeetingwire.LarkMeetingJoinStateFailed || st.Reason != larkmeetingwire.LarkMeetingJoinReasonAiSummaryOff || !st.Retryable {
		t.Fatalf("status = %+v, want failed ai_summary_off, retryable", st)
	}
	if text := feishu.ownerTexts()[0]; !strings.Contains(text, "turn on AI Summary") {
		t.Fatalf("the owner's message = %s, want what to ask the host for", text)
	}
}

func TestWaitingJoinGivesUpWhenTheEventEnds(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.joinErrCode, feishu.joinErrMsg = 121014, "meeting not started"
	now := time.Now().UTC()
	feishu.calendar = []map[string]any{
		calendarEvent("ev_soon", "Standup", now.Add(-time.Minute), now.Add(10*time.Second), "vc", "https://vc.feishu.cn/j/123456789", "cal_owner", "Alex Doe", "default"),
	}
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	host.calendarTok = "u-owner"
	svc := joinService(t, host)
	out, err := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789", EventID: "ev_soon"})
	if err != nil || out.State != larkmeetingwire.LarkMeetingJoinStateWaiting {
		t.Fatalf("JoinByNumber = %+v, %v; want waiting", out, err)
	}
	if !out.GiveUpAt.Equal(now.Add(10 * time.Second).Truncate(time.Second)) {
		t.Fatalf("give_up_at = %v, want the event's end %v", out.GiveUpAt, now.Add(10*time.Second).Truncate(time.Second))
	}
	waitUntil(t, "a try while waiting", func() bool { return feishu.joinCount() >= 2 })
	svc.SetClock(func() time.Time { return time.Now().Add(time.Minute) }) // the event is over
	waitUntil(t, "giving up", func() bool {
		st, _ := svc.JoinStatus(t.Context(), out.RecordingID)
		return st.State == larkmeetingwire.LarkMeetingJoinStateFailed
	})
	st, _ := svc.JoinStatus(t.Context(), out.RecordingID)
	if st.Reason != larkmeetingwire.LarkMeetingJoinReasonNotStartedTimeout {
		t.Fatalf("status = %+v, want not_started_timeout", st)
	}
	waitUntil(t, "the owner told", func() bool { return len(feishu.ownerTexts()) == 1 })
	if !strings.Contains(feishu.ownerTexts()[0], "Standup") {
		t.Fatalf("the owner's message names the event: %s", feishu.ownerTexts()[0])
	}
	if strings.Contains(host.logText(), "Standup") {
		t.Fatalf("the logs carry the event's title:\n%s", host.logText())
	}
}

func TestNoticeSkippedQuietlyWithoutItsPermission(t *testing.T) {
	feishu := newJoinFeishu(t)
	feishu.messageCode = 99991672
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := joinService(t, host)
	out, err := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"})
	if err != nil || out.State != larkmeetingwire.LarkMeetingJoinStateJoined {
		t.Fatalf("JoinByNumber = %+v, %v; the join must not depend on the notice", out, err)
	}
	waitUntil(t, "the refused notice", func() bool { return feishu.messageCount() == 1 })
	waitUntil(t, "the notice given up", func() bool {
		svc.joins.mu.Lock()
		defer svc.joins.mu.Unlock()
		return !svc.joins.noticeOff.IsZero()
	})
	if strings.Contains(host.logText(), "notice") {
		t.Fatalf("a refused notice is skipped quietly:\n%s", host.logText())
	}
	// Another meeting within the hour: no second try.
	svc.announce(t.Context(), feishu.client(), "7000111222333", "Alex Doe", nil)
	if n := feishu.messageCount(); n != 1 {
		t.Fatalf("notice tried %d times, want once within the hour", n)
	}
}

func TestUpcomingListsTheOwnersFeishuMeetings(t *testing.T) {
	feishu := newJoinFeishu(t)
	now := time.Now().UTC().Truncate(time.Second)
	feishu.calendar = []map[string]any{
		calendarEvent("ev_later", "Planning", now.Add(3*time.Hour), now.Add(4*time.Hour), "vc", "https://vc.feishu.cn/j/222333444", "cal_owner", "Me", "private"),
		calendarEvent("ev_now", "Weekly sync", now.Add(-10*time.Minute), now.Add(50*time.Minute), "vc", "https://vc.feishu.cn/j/111222333", "cal_alex", "Alex Doe", "default"),
		calendarEvent("ev_over", "Earlier", now.Add(-2*time.Hour), now.Add(-time.Hour), "vc", "https://vc.feishu.cn/j/333444555", "cal_owner", "Me", "default"),
		calendarEvent("ev_far", "Tomorrow", now.Add(13*time.Hour), now.Add(14*time.Hour), "vc", "https://vc.feishu.cn/j/444555666", "cal_owner", "Me", "default"),
		calendarEvent("ev_zoom", "Elsewhere", now.Add(time.Hour), now.Add(2*time.Hour), "third_party", "https://example.com/meet/1", "cal_owner", "Me", "default"),
		calendarEvent("ev_room", "In person", now.Add(time.Hour), now.Add(2*time.Hour), "no_meeting", "", "cal_owner", "Me", "default"),
	}
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := joinService(t, host)

	// No grant yet: say so, and whether it can be asked for.
	got, err := svc.Upcoming(t.Context())
	if err != nil || got.Calendar != larkmeetingwire.LarkCalendarAccessUnavailable || len(got.Events) != 0 {
		t.Fatalf("no grant, not offered: %+v, %v", got, err)
	}
	host.canAsk = true
	if got, _ = svc.Upcoming(t.Context()); got.Calendar != larkmeetingwire.LarkCalendarAccessNeedsGrant || got.Events == nil ||
		got.GrantPending || got.GrantLink != "" {
		t.Fatalf("no grant: %+v, want needs_grant with an empty list", got)
	}
	// F1: one the owner was asked for and has not finished comes with its page, read only: reading the meetings
	// again (a reload, another tab) never asks for another authorization.
	host.mu.Lock()
	host.grantLink = "https://accounts.example.com/device?code=ABCD"
	host.mu.Unlock()
	for range 3 {
		if got, _ = svc.Upcoming(t.Context()); !got.GrantPending || got.GrantLink != "https://accounts.example.com/device?code=ABCD" {
			t.Fatalf("open grant: %+v, want grant_pending with its page", got)
		}
	}
	if host.asks != 0 {
		t.Fatalf("reading the meetings asked for %d authorizations", host.asks)
	}
	host.mu.Lock()
	host.grantLink = ""
	host.mu.Unlock()
	host.mu.Lock()
	host.calendarTok = "u-owner"
	host.mu.Unlock()
	got, err = svc.Upcoming(t.Context())
	if err != nil || got.Calendar != larkmeetingwire.LarkCalendarAccessReady {
		t.Fatalf("Upcoming = %+v, %v", got, err)
	}
	want := []larkmeetingwire.LarkUpcomingMeeting{
		{EventID: "ev_now", Title: "Weekly sync", Start: now.Add(-10 * time.Minute), End: now.Add(50 * time.Minute), MeetingNo: "111222333",
			OrganizerName: "Alex Doe", InProgress: true},
		{EventID: "ev_later", Title: "Planning", Start: now.Add(3 * time.Hour), End: now.Add(4 * time.Hour), MeetingNo: "222333444",
			IsOrganizer: true, Private: true},
	}
	if fmt.Sprint(got.Events) != fmt.Sprint(want) {
		t.Fatalf("events =\n%+v\nwant\n%+v", got.Events, want)
	}
	feishu.mu.Lock()
	headers := slices.Clone(feishu.authHeaders)
	feishu.mu.Unlock()
	for _, h := range headers {
		if h != "Bearer u-owner" {
			t.Fatalf("the calendar was asked with %q, want the owner's user token", h)
		}
	}

	// A refused user token is refreshed by the grant once and the calendar asked again.
	feishu.setCalendarErr(99991677)
	if _, err := svc.Upcoming(t.Context()); err == nil {
		t.Fatal("a refused token twice is an error")
	}
	host.mu.Lock()
	refused := slices.Clone(host.refused)
	host.mu.Unlock()
	if len(refused) != 1 || refused[0] != "u-owner" {
		t.Fatalf("refused tokens handed back = %v, want the one Feishu refused", refused)
	}

	// The calendar's scope missing after all: needs_grant again.
	feishu.setCalendarErr(99991679)
	if got, err := svc.Upcoming(t.Context()); err != nil || got.Calendar != larkmeetingwire.LarkCalendarAccessNeedsGrant {
		t.Fatalf("scope missing: %+v, %v; want needs_grant", got, err)
	}
	if strings.Contains(host.logText(), "Weekly sync") || strings.Contains(host.logText(), "vc.feishu.cn") {
		t.Fatalf("the logs carry a title or a link:\n%s", host.logText())
	}
}

// A calendar token Feishu refused is refreshed only for the owner the read began for: when another account paired just
// then, nobody's token comes back and the calendar is not read again.
func TestARefusedCalendarTokenIsRefreshedOnlyForTheOwnerTheReadWasFor(t *testing.T) {
	feishu := newJoinFeishu(t)
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	host.calendarTok = "u-owner"
	host.pairOnRefresh = "ou_bob"
	svc := joinService(t, host)
	feishu.setCalendarErr(99991677)
	if _, err := svc.Upcoming(t.Context()); err == nil {
		t.Fatal("a refused token with no fresh one is an error")
	}
	host.mu.Lock()
	asked, refused := slices.Clone(host.calendarFor), slices.Clone(host.refused)
	host.mu.Unlock()
	if !slices.Equal(asked, []string{"ou_owner", "ou_owner"}) {
		t.Fatalf("the calendar's token was asked for %v, want the owner the read began for, both times", asked)
	}
	if len(refused) != 0 {
		t.Fatalf("a token was refreshed for the account paired since: %v", refused)
	}
	feishu.mu.Lock()
	headers := slices.Clone(feishu.authHeaders)
	feishu.mu.Unlock()
	if len(headers) == 0 {
		t.Fatal("the calendar was never asked")
	}
	for _, h := range headers {
		if h != "Bearer u-owner" {
			t.Fatalf("the calendar was asked with %q, want only the first owner's token", h)
		}
	}
}

func TestUpcomingKeepsTheFiveNearest(t *testing.T) {
	feishu := newJoinFeishu(t)
	now := time.Now().UTC().Truncate(time.Second)
	for i := range 7 {
		feishu.calendar = append(feishu.calendar, calendarEvent(fmt.Sprint("ev_", i), fmt.Sprint("Meeting ", i),
			now.Add(time.Duration(7-i)*time.Hour), now.Add(time.Duration(7-i)*time.Hour+30*time.Minute), "vc",
			fmt.Sprintf("https://vc.feishu.cn/j/10000000%d", i), "cal_owner", "Me", "default"))
	}
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	host.calendarTok = "u-owner"
	svc := joinService(t, host)
	got, err := svc.Upcoming(t.Context())
	if err != nil || len(got.Events) != upcomingMax {
		t.Fatalf("Upcoming = %d events, %v; want %d", len(got.Events), err, upcomingMax)
	}
	for i := 1; i < len(got.Events); i++ {
		if got.Events[i].Start.Before(got.Events[i-1].Start) {
			t.Fatalf("events out of order: %+v", got.Events)
		}
	}
	if got.Events[0].EventID != "ev_6" {
		t.Fatalf("first = %s, want the nearest", got.Events[0].EventID)
	}
}

func TestAskCalendarGrant(t *testing.T) {
	feishu := newJoinFeishu(t)
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	svc := joinService(t, host)
	if _, err := svc.AskCalendarGrant(t.Context()); !errors.Is(err, larkmeetingwire.ErrCalendarGrantUnavailable) {
		t.Fatalf("not offered: err = %v", err)
	}
	host.canAsk, host.askLink = true, "https://accounts.example.com/device?code=ABCD"
	got, err := svc.AskCalendarGrant(t.Context())
	if err != nil || got.Link != host.askLink || host.asks != 1 {
		t.Fatalf("AskCalendarGrant = %+v, %v (asks %d)", got, err, host.asks)
	}
	host.enabled = false
	if _, err := svc.AskCalendarGrant(t.Context()); !errors.Is(err, larkmeetingwire.ErrJoinOff) {
		t.Fatalf("meetings off: err = %v", err)
	}
}

// The owner cancels while a try is on its way and Feishu lets the bot in after all: it leaves again at once.
func TestWaitingJoinCancelledDuringATryLeaves(t *testing.T) {
	feishu := newJoinFeishu(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var tries sync.Mutex
	n := 0
	feishu.fakeFeishuServer.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/open-apis/vc/v1/bots/join" {
			return feishu.handle(w, r)
		}
		tries.Lock()
		n++
		call := n
		tries.Unlock()
		if call == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 121014, "msg": "meeting not started"})
			return true
		}
		if call == 2 {
			close(started)
			<-release
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting_id": feishu.joinMeetingID}})
		return true
	}
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := joinService(t, host)
	out, _ := svc.JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "123456789"})
	if out.State != larkmeetingwire.LarkMeetingJoinStateWaiting {
		t.Fatalf("answer = %+v, want waiting", out)
	}
	<-started
	capPort.mu.Lock()
	stopper := capPort.waitStopper
	capPort.mu.Unlock()
	if !stopper(t.Context(), string(out.RecordingID)) {
		t.Fatal("the wait was not stopped")
	}
	close(release)
	waitUntil(t, "the bot to leave the meeting it got into after the cancel", func() bool { return feishu.leaveCount() >= 1 })
	if st, _ := svc.JoinStatus(t.Context(), out.RecordingID); st.State != larkmeetingwire.LarkMeetingJoinStateCancelled {
		t.Fatalf("status = %+v, want cancelled", st)
	}
}

// When browser grant is offered (e.g. token-source mode), Upcoming returns needs_grant instead of unavailable,
// logs one line per state transition with the reason, and AskCalendarGrant carries redirect_uri across baseContext.
func TestUpcomingCalendarGrantNeedsGrantAndLogsStateTransition(t *testing.T) {
	feishu := newJoinFeishu(t)
	capPort := newFakeCapturePort(true)
	host := newJoinHost(t, feishu.fakeFeishuServer, capPort, t.Context())
	svc := joinService(t, host)

	host.mu.Lock()
	host.canAsk = false
	host.grantReason = "device flow not offered (tokens from an extension)"
	host.mu.Unlock()

	got, err := svc.Upcoming(t.Context())
	if err != nil || got.Calendar != larkmeetingwire.LarkCalendarAccessUnavailable {
		t.Fatalf("unavailable: %+v, %v", got, err)
	}
	wantUnavail := "meetingbot: calendar unavailable: no grant, device flow not offered (tokens from an extension)"
	if count := strings.Count(host.logText(), wantUnavail); count != 1 {
		t.Fatalf("unavailable log count = %d, want 1; logs:\n%s", count, host.logText())
	}
	// Repeat poll in same state does not spam another line.
	if _, err := svc.Upcoming(t.Context()); err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(host.logText(), wantUnavail); count != 1 {
		t.Fatalf("repeat unavailable log count = %d, want 1; logs:\n%s", count, host.logText())
	}

	// Browser grant becomes offered -> Upcoming returns needs_grant and logs the transition once.
	host.mu.Lock()
	host.canAsk = true
	host.askLink = "https://accounts.feishu.cn/open-apis/authen/v1/authorize?state=abc"
	host.mu.Unlock()

	got, err = svc.Upcoming(t.Context())
	if err != nil || got.Calendar != larkmeetingwire.LarkCalendarAccessNeedsGrant {
		t.Fatalf("browser grant offered: %+v, %v; want needs_grant", got, err)
	}
	wantNeeds := "meetingbot: calendar needs_grant: no grant"
	if count := strings.Count(host.logText(), wantNeeds); count != 1 {
		t.Fatalf("needs_grant log count = %d, want 1; logs:\n%s", count, host.logText())
	}

	// AskCalendarGrant carries redirect_uri across baseContext (runCtx) into AskOwnerCalendarGrant.
	grantCtx := meetingwire.WithCalendarGrantRedirect(t.Context(), "https://web.example.com/persona/lark-oauth")
	grant, err := svc.AskCalendarGrant(grantCtx)
	if err != nil || grant.Link != host.askLink {
		t.Fatalf("AskCalendarGrant = %+v, %v", grant, err)
	}
	host.mu.Lock()
	gotRedirect := host.lastRedirect
	host.mu.Unlock()
	if gotRedirect != "https://web.example.com/persona/lark-oauth" {
		t.Fatalf("AskOwnerCalendarGrant redirect = %q, want https://web.example.com/persona/lark-oauth", gotRedirect)
	}
}
