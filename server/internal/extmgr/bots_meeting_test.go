package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

type fakeMeetingService struct {
	mu            sync.Mutex
	invites       []larkmeetingwire.Invite
	ended         []larkmeetingwire.Ended
	onInvite      func(context.Context, larkmeetingwire.Invite)
	onEnded       func(context.Context, larkmeetingwire.Ended)
	setAttendance func(context.Context, string, string) (*botcard.CardResponse, error)
	joinByNumber  func(context.Context, larkmeetingwire.LarkMeetingJoinRequest) (larkmeetingwire.LarkMeetingJoin, error)
	joinStatus    func(context.Context, larkmeetingwire.LarkJoinRecordingID) (larkmeetingwire.LarkMeetingJoin, bool)
	upcoming      func(context.Context) (larkmeetingwire.LarkUpcomingMeetings, error)
	calendarGrant func(context.Context) (larkmeetingwire.LarkCalendarGrant, error)
	forgotOwner   int
	stoppedWaits  int
	provider      meetingwire.Provider // the bot as a meeting provider (meetings_api_test.go)
}

func (f *fakeMeetingService) ForgetOwner(context.Context) {
	f.mu.Lock()
	f.forgotOwner++
	f.mu.Unlock()
}

func (f *fakeMeetingService) StopWaits(context.Context) {
	f.mu.Lock()
	f.stoppedWaits++
	f.mu.Unlock()
}

func (f *fakeMeetingService) MeetingProvider() meetingwire.Provider { return f.provider }

func (f *fakeMeetingService) Start(context.Context) {}

func (f *fakeMeetingService) JoinByNumber(ctx context.Context, req larkmeetingwire.LarkMeetingJoinRequest) (larkmeetingwire.LarkMeetingJoin, error) {
	if f.joinByNumber != nil {
		return f.joinByNumber(ctx, req)
	}
	return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrJoinOff
}

func (f *fakeMeetingService) JoinByNumberFor(ctx context.Context, req larkmeetingwire.LarkMeetingJoinRequest, _ meetingwire.JoinOrder) (larkmeetingwire.LarkMeetingJoin, error) {
	return f.JoinByNumber(ctx, req)
}

func (f *fakeMeetingService) WaitRestored(context.Context) bool { return true }

func (f *fakeMeetingService) JoinStatus(ctx context.Context, id larkmeetingwire.LarkJoinRecordingID) (larkmeetingwire.LarkMeetingJoin, bool) {
	if f.joinStatus != nil {
		return f.joinStatus(ctx, id)
	}
	return larkmeetingwire.LarkMeetingJoin{}, false
}

func (f *fakeMeetingService) Upcoming(ctx context.Context) (larkmeetingwire.LarkUpcomingMeetings, error) {
	if f.upcoming != nil {
		return f.upcoming(ctx)
	}
	return larkmeetingwire.LarkUpcomingMeetings{}, larkmeetingwire.ErrJoinOff
}

func (f *fakeMeetingService) AskCalendarGrant(ctx context.Context) (larkmeetingwire.LarkCalendarGrant, error) {
	if f.calendarGrant != nil {
		return f.calendarGrant(ctx)
	}
	return larkmeetingwire.LarkCalendarGrant{}, larkmeetingwire.ErrJoinOff
}

func (f *fakeMeetingService) SetAttendance(ctx context.Context, recordingID, attendance string) (*botcard.CardResponse, error) {
	f.mu.Lock()
	fn := f.setAttendance
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, recordingID, attendance)
	}
	return nil, nil
}

func (f *fakeMeetingService) OnInvite(ctx context.Context, inv larkmeetingwire.Invite) {
	f.mu.Lock()
	f.invites = append(f.invites, inv)
	hook := f.onInvite
	f.mu.Unlock()
	if hook != nil {
		hook(ctx, inv)
	}
}

func (f *fakeMeetingService) OnEnded(ctx context.Context, ev larkmeetingwire.Ended) {
	f.mu.Lock()
	f.ended = append(f.ended, ev)
	hook := f.onEnded
	f.mu.Unlock()
	if hook != nil {
		hook(ctx, ev)
	}
}

func (f *fakeMeetingService) inviteCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.invites)
}

func (f *fakeMeetingService) endedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.ended)
}

func meetingInviteEvent(appID, eventID, callID, meetingID, meetingNo, topic, inviterOpenID, inviterName string) []byte {
	inviter := map[string]any{"id": map[string]any{"open_id": inviterOpenID}}
	if inviterName != "" {
		inviter["user_name"] = inviterName
	}
	b, _ := json.Marshal(map[string]any{
		"schema": "2.0",
		"header": map[string]any{
			"event_id":   eventID,
			"event_type": botcard.EventMeetingInvited,
			"app_id":     appID,
		},
		"event": map[string]any{
			"call_id": callID,
			"bot":     map[string]any{"id": map[string]any{"open_id": "ou_bot"}},
			"inviter": inviter,
			"meeting": map[string]any{"id": meetingID, "meeting_no": meetingNo, "topic": topic},
		},
	})
	return b
}

func meetingEndedEvent(appID, eventID, meetingID, meetingNo, topic string) []byte {
	b, _ := json.Marshal(map[string]any{
		"schema": "2.0",
		"header": map[string]any{
			"event_id":   eventID,
			"event_type": botcard.EventMeetingEnded,
			"app_id":     appID,
		},
		"event": map[string]any{
			"bot":     map[string]any{"id": map[string]any{"open_id": "ou_bot"}},
			"meeting": map[string]any{"id": meetingID, "meeting_no": meetingNo, "topic": topic},
		},
	})
	return b
}

func installFakeMeetingService(h *Manager) *fakeMeetingService {
	svc := &fakeMeetingService{}
	h.bots.meetingMu.Lock()
	h.bots.meeting = svc
	h.bots.meetingMu.Unlock()
	return svc
}

func TestBotMeetingFeatureOffByDefaultIgnoresInvitesAndLogsOnce(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)

	// Confirm features.meetings defaults to false.
	code, view := w.do(t, "GET", "/api/v1/bots/feishu", "")
	if code != http.StatusOK {
		t.Fatalf("GET bot: %d %v", code, view)
	}
	feats, _ := view["features"].(map[string]any)
	if feats["meetings"] != false {
		t.Fatalf("default features.meetings = %#v, want false", feats["meetings"])
	}

	svc := installFakeMeetingService(w.h)
	var logMu sync.Mutex
	var logs []string
	w.h.opts.Logf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}

	postsBefore := w.api.posts()
	for i, inviter := range []string{"ou_me", "ou_stranger"} {
		payload := meetingInviteEvent("cli_test", fmt.Sprintf("evt_off_%d", i), "call_off", "70001", "123456789", "Standup", inviter, "User")
		if _, err := w.h.botEvent(w.ctx, payload); err != nil {
			t.Fatalf("botEvent invite %d: %v", i, err)
		}
	}
	if _, err := w.h.botEvent(w.ctx, meetingEndedEvent("cli_test", "evt_off_end", "70001", "123456789", "Standup")); err != nil {
		t.Fatalf("botEvent ended: %v", err)
	}

	if svc.inviteCount() != 0 || svc.endedCount() != 0 {
		t.Fatalf("expected no service calls when meetings is off, got invites=%d ended=%d", svc.inviteCount(), svc.endedCount())
	}
	if w.api.posts() != postsBefore {
		t.Fatalf("expected no DMs when meetings is off, posts grew from %d to %d", postsBefore, w.api.posts())
	}

	countOffLogs := func() int {
		logMu.Lock()
		defer logMu.Unlock()
		n := 0
		for _, line := range logs {
			if strings.Contains(line, "features.meetings is off") {
				n++
			}
		}
		return n
	}
	if got := countOffLogs(); got != 1 {
		t.Fatalf("ignored-while-off log count = %d, want 1 (logs=%v)", got, logs)
	}

	// Turning meetings on then back off resets the log-once guard.
	if c, _ := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); c != http.StatusOK {
		t.Fatalf("enable meetings: %d", c)
	}
	if c, _ := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":false}}`); c != http.StatusOK {
		t.Fatalf("disable meetings: %d", c)
	}
	if _, err := w.h.botEvent(w.ctx, meetingInviteEvent("cli_test", "evt_off_again", "call_off2", "70002", "222333444", "Sync", "ou_me", "Owner")); err != nil {
		t.Fatalf("botEvent after reset: %v", err)
	}
	if got := countOffLogs(); got != 2 {
		t.Fatalf("ignored-while-off log count after toggle = %d, want 2", got)
	}
}

func TestBotMeetingOwnerInviteRoutedNonBlockingAndDeduped(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); code != http.StatusOK {
		t.Fatalf("enable meetings: %d %v", code, out)
	}

	svc := installFakeMeetingService(w.h)
	inviteEntered := make(chan larkmeetingwire.Invite, 2)
	inviteRelease := make(chan struct{})
	svc.onInvite = func(_ context.Context, inv larkmeetingwire.Invite) {
		inviteEntered <- inv
		<-inviteRelease
	}
	endedEntered := make(chan larkmeetingwire.Ended, 2)
	endedRelease := make(chan struct{})
	svc.onEnded = func(_ context.Context, ev larkmeetingwire.Ended) {
		endedEntered <- ev
		<-endedRelease
	}

	// Deliver owner invite: botEvent must return immediately even while OnInvite is blocked.
	invitePayload := meetingInviteEvent("cli_test", "evt_inv_1", "call_xyz", "7000111", "123456789", "Design Review", "ou_me", "Owner")
	if _, err := w.h.botEvent(w.ctx, invitePayload); err != nil {
		t.Fatalf("botEvent invite: %v", err)
	}
	var gotInvite larkmeetingwire.Invite
	select {
	case gotInvite = <-inviteEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for MeetingService.OnInvite")
	}
	close(inviteRelease)

	if gotInvite.EventID != "evt_inv_1" || gotInvite.CallID != "call_xyz" ||
		gotInvite.MeetingID != "7000111" || gotInvite.MeetingNo != "123456789" ||
		gotInvite.Topic != "Design Review" || gotInvite.InviterOpenID != "ou_me" {
		t.Fatalf("unexpected invite: %+v", gotInvite)
	}

	// Duplicate event_id must be ignored.
	if _, err := w.h.botEvent(w.ctx, invitePayload); err != nil {
		t.Fatalf("duplicate invite: %v", err)
	}
	if svc.inviteCount() != 1 {
		t.Fatalf("inviteCount = %d after duplicate event_id, want 1", svc.inviteCount())
	}

	// Deliver meeting_ended event: also non-blocking and deduped by event_id.
	endedPayload := meetingEndedEvent("cli_test", "evt_end_1", "7000111", "123456789", "Design Review")
	if _, err := w.h.botEvent(w.ctx, endedPayload); err != nil {
		t.Fatalf("botEvent ended: %v", err)
	}
	var gotEnded larkmeetingwire.Ended
	select {
	case gotEnded = <-endedEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for MeetingService.OnEnded")
	}
	close(endedRelease)

	if gotEnded.EventID != "evt_end_1" || gotEnded.MeetingID != "7000111" || gotEnded.MeetingNo != "123456789" {
		t.Fatalf("unexpected ended event: %+v", gotEnded)
	}
	if _, err := w.h.botEvent(w.ctx, endedPayload); err != nil {
		t.Fatalf("duplicate ended: %v", err)
	}
	if svc.endedCount() != 1 {
		t.Fatalf("endedCount = %d after duplicate event_id, want 1", svc.endedCount())
	}
}

func TestBotMeetingNonOwnerInviteDeclinedAndOwnerNotified(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); code != http.StatusOK {
		t.Fatalf("enable meetings: %d %v", code, out)
	}

	svc := installFakeMeetingService(w.h)
	postsBefore := w.api.posts()

	// Stranger invite with explicit display name and topic.
	payload := meetingInviteEvent("cli_test", "evt_stranger_1", "call_no", "7000888", "987654321", "Budget Review", "ou_stranger", "Mallory")
	if _, err := w.h.botEvent(w.ctx, payload); err != nil {
		t.Fatalf("botEvent stranger invite: %v", err)
	}

	dm := w.api.find(t, "POST /open-apis/im/v1/messages", "oc_p2p", "Mallory", "Budget Review")
	if !strings.Contains(dm, "declined") && !strings.Contains(dm, "拒绝") && !strings.Contains(dm, "拒否") {
		t.Fatalf("DM did not indicate decline: %s", dm)
	}
	if svc.inviteCount() != 0 {
		t.Fatalf("non-owner invite must never call MeetingService.OnInvite; got %d", svc.inviteCount())
	}

	// Duplicate event_id does not send another DM.
	postsAfterFirst := w.api.posts()
	if postsAfterFirst != postsBefore+1 {
		t.Fatalf("posts = %d, want %d", postsAfterFirst, postsBefore+1)
	}
	if _, err := w.h.botEvent(w.ctx, payload); err != nil {
		t.Fatalf("duplicate stranger invite: %v", err)
	}
	if w.api.posts() != postsAfterFirst {
		t.Fatalf("duplicate event sent extra DM: posts=%d, want %d", w.api.posts(), postsAfterFirst)
	}

	// Non-owner without inline user_name resolves name via contact API.
	payloadNoName := meetingInviteEvent("cli_test", "evt_stranger_2", "call_no2", "7000889", "987654322", "", "ou_other", "")
	if _, err := w.h.botEvent(w.ctx, payloadNoName); err != nil {
		t.Fatalf("botEvent stranger without name: %v", err)
	}
	w.api.find(t, "GET /open-apis/contact/v3/users/ou_other")
	w.api.find(t, "POST /open-apis/im/v1/messages", "oc_p2p", "示例用户")
	if svc.inviteCount() != 0 {
		t.Fatalf("non-owner invite must never call MeetingService.OnInvite; got %d", svc.inviteCount())
	}
}

func TestBotMeetingEventValidationRejectsWrongAppAndStaleClient(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); code != http.StatusOK {
		t.Fatalf("enable meetings: %d %v", code, out)
	}
	svc := installFakeMeetingService(w.h)

	// Wrong app_id in envelope header.
	wrongApp := meetingInviteEvent("cli_other", "evt_wrong_app", "call_1", "70001", "111", "Topic", "ou_me", "Owner")
	if _, err := w.h.botEvent(w.ctx, wrongApp); err != nil {
		t.Fatalf("wrong app invite: %v", err)
	}

	// Stale client pointer (not matching current h.bots.api).
	staleClient := botport.New("cli_test", "s3cret", w.api.srv.URL)
	validPayload := meetingInviteEvent("cli_test", "evt_stale_client", "call_2", "70002", "222", "Topic", "ou_me", "Owner")
	if _, err := w.h.botEventFrom(w.ctx, validPayload, staleClient); err != nil {
		t.Fatalf("stale client invite: %v", err)
	}

	if svc.inviteCount() != 0 {
		t.Fatalf("expected 0 accepted invites for wrong app / stale client, got %d", svc.inviteCount())
	}
}

func TestBotMeetingChannelFeatureSwitch(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)

	ch := w.h.feishuChannelFromBotView(w.ctx, w.h.botView(w.ctx))
	found := false
	for _, f := range ch.Features {
		if f.ID == "meetings" {
			found = true
			if f.On {
				t.Fatal("channel feature meetings should default to off")
			}
			if f.Title == "" || f.Description == "" {
				t.Fatalf("channel feature meetings missing i18n text: %+v", f)
			}
		}
	}
	if !found {
		t.Fatal("channel features missing meetings")
	}

	if err := w.h.configureFeishu(w.ctx, nil, map[string]bool{"meetings": true}); err != nil {
		t.Fatalf("configureFeishu meetings=true: %v", err)
	}
	if !w.h.botFeatures().Meetings {
		t.Fatal("expected Meetings=true after configureFeishu")
	}
}

type meetingConfigPlatform struct {
	mu          sync.Mutex
	configCode  int
	publishCode int
	versionID   string
	configHits  int
	publishHits int
	lastConfig  map[string]any
}

func newMeetingConfigureWorld(t *testing.T, domain string) (*botWorld, *meetingConfigPlatform) {
	t.Helper()
	needsLarkModule(t)
	h := newTestManager(t)
	st := newBotStore()
	h.store = st
	a := withAssistant(h)

	plat := &meetingConfigPlatform{versionID: "oav_meet_1"}
	wsAsked := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Ahead of ignoreProbe, which would answer it 404 and leave the long connection retrying: no answer until
		// the client gives up, so it sends once.
		if r.URL.Path == "/callback/ws/endpoint" {
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case wsAsked <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		if ignoreProbe(w, r) {
			return
		}
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			fmt.Fprint(w, `{"code":0,"tenant_access_token":"tok","expire":7200}`)
		case r.URL.Path == "/open-apis/bot/v3/info":
			fmt.Fprint(w, `{"code":0,"bot":{"app_name":"Persona","open_id":"ou_bot"}}`)
		case strings.HasSuffix(r.URL.Path, "/config") && r.Method == http.MethodPatch:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			plat.mu.Lock()
			plat.configHits++
			plat.lastConfig = body
			code := plat.configCode
			plat.mu.Unlock()
			fmt.Fprintf(w, `{"code":%d,"msg":"raw-platform-config-detail"}`, code)
		case strings.HasSuffix(r.URL.Path, "/publish") && r.Method == http.MethodPost:
			plat.mu.Lock()
			plat.publishHits++
			code := plat.publishCode
			ver := plat.versionID
			plat.mu.Unlock()
			if code == 0 {
				fmt.Fprintf(w, `{"code":0,"data":{"version_id":%q}}`, ver)
			} else {
				fmt.Fprintf(w, `{"code":%d,"msg":"raw-platform-publish-detail"}`, code)
			}
		case strings.HasPrefix(r.URL.Path, "/open-apis/contact/v3/users/"):
			fmt.Fprint(w, `{"code":0,"data":{"user":{"name":"Owner"}}}`)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages"):
			fmt.Fprint(w, `{"code":0,"data":{"message_id":"om_1","chat_id":"oc_p2p"}}`)
		default:
			t.Errorf("unexpected platform request: %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)

	target, _ := url.Parse(srv.URL)
	original := http.DefaultTransport
	http.DefaultTransport = configureTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "open.feishu.cn" && r.URL.Host != strings.TrimPrefix(botcard.DomainLark, "https://") && r.URL.Host != "private.example" {
			return nil, fmt.Errorf("unexpected outbound host: %s", r.URL.Host)
		}
		clone := r.Clone(r.Context())
		u := *r.URL
		clone.URL = &u
		clone.URL.Scheme, clone.URL.Host = target.Scheme, target.Host
		return original.RoundTrip(clone)
	})
	t.Cleanup(func() { http.DefaultTransport = original })

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.startBots(ctx)
	mux := http.NewServeMux()
	h.botRoutes(mux)
	w := &botWorld{h: h, st: st, a: a, mux: mux, ctx: ctx}

	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu",
		fmt.Sprintf(`{"enabled":true,"app_id":"cli_example","app_secret":"fake-secret","domain":%q}`, domain)); code != http.StatusOK {
		t.Fatalf("enable bot: %d %v", code, out)
	}
	// Enabling starts two goroutines that send through http.DefaultTransport, which cleanup restores:
	// return only once the long connection is held at the fake platform and BotInfo has finished.
	select {
	case <-wsAsked:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the bot's long connection")
	}
	eventually(t, 5*time.Second, "the bot's own info", func() bool {
		h.bots.mu.Lock()
		defer h.bots.mu.Unlock()
		return h.bots.info.OpenID != ""
	})
	return w, plat
}

func TestBotMeetingConfigureEndpoint(t *testing.T) {
	wantApplyURL := "https://open.feishu.cn/app/cli_example/auth?q=" + strings.Join(larkmeetingwire.MeetingScopes, ",")

	t.Run("unpaired bot returns 409 conflict", func(t *testing.T) {
		w, _ := newMeetingConfigureWorld(t, "feishu")
		code, _ := w.do(t, "POST", "/api/v1/bots/feishu/meetings/configure", "")
		if code != http.StatusConflict {
			t.Fatalf("status = %d, want 409 Conflict when bot is unpaired", code)
		}
	})

	t.Run("paired bot success patches config and publishes", func(t *testing.T) {
		w, plat := newMeetingConfigureWorld(t, "feishu")
		w.pair(t)

		code, out := w.do(t, "POST", "/api/v1/bots/feishu/meetings/configure", "")
		if code != http.StatusOK {
			t.Fatalf("status = %d, body = %v", code, out)
		}
		if out["ok"] != true || out["configured"] != true || out["published"] != true || out["version_id"] != "oav_meet_1" {
			t.Fatalf("unexpected result: %v", out)
		}
		if out["apply_url"] != wantApplyURL || out["console_url"] != "https://open.feishu.cn/app/cli_example" {
			t.Fatalf("unexpected links: %v", out)
		}
		plat.mu.Lock()
		hitsC, hitsP := plat.configHits, plat.publishHits
		plat.mu.Unlock()
		if hitsC != 1 || hitsP != 1 {
			t.Fatalf("configHits=%d publishHits=%d, want 1 and 1", hitsC, hitsP)
		}
	})

	t.Run("missing application:application:patch returns reason and apply link", func(t *testing.T) {
		w, plat := newMeetingConfigureWorld(t, "feishu")
		w.pair(t)
		plat.mu.Lock()
		plat.configCode = 99991672
		plat.mu.Unlock()

		code, out := w.do(t, "POST", "/api/v1/bots/feishu/meetings/configure", "")
		if code != http.StatusOK {
			t.Fatalf("status = %d, body = %v", code, out)
		}
		if out["ok"] != false || out["configured"] != false || out["published"] != false || out["issue"] != string(larkmeetingwire.IssuePatchScope) {
			t.Fatalf("unexpected result: %v", out)
		}
		reason, _ := out["reason"].(string)
		if reason == "" || strings.Contains(reason, "raw-platform") {
			t.Fatalf("bad reason: %q", reason)
		}
		if out["apply_url"] != wantApplyURL {
			t.Fatalf("apply_url = %v, want %q", out["apply_url"], wantApplyURL)
		}

		// Verify all three locales clarify that manual console setup (permissions + events + published version) needs no further action.
		rep := botcard.ConfigureReport{Issue: botcard.IssuePatchScope}
		enReason := meetingConfigureReason(i18n.En, rep)
		for _, want := range []string{"application:application:patch", "already added", "two meeting events", "published", "ignore", "apply link"} {
			if !strings.Contains(enReason, want) {
				t.Errorf("en patch_scope reason %q missing %q", enReason, want)
			}
		}
		zhReason := meetingConfigureReason(i18n.ZhHans, rep)
		for _, want := range []string{"application:application:patch", "手动添加", "两个会议事件", "发布了版本", "忽略", "申请链接"} { // i18n-ignore: verifying localized zh-Hans hub-bots copy
			if !strings.Contains(zhReason, want) {
				t.Errorf("zh-Hans patch_scope reason %q missing %q", zhReason, want)
			}
		}
		jaReason := meetingConfigureReason(i18n.Ja, rep)
		for _, want := range []string{"application:application:patch", "会議権限", "2つの会議イベント", "公開済み", "無視", "申請リンク"} { // i18n-ignore: verifying localized ja hub-bots copy
			if !strings.Contains(jaReason, want) {
				t.Errorf("ja patch_scope reason %q missing %q", jaReason, want)
			}
		}
	})

	t.Run("tenant admin review (210302) returns reason and apply link", func(t *testing.T) {
		w, plat := newMeetingConfigureWorld(t, "feishu")
		w.pair(t)
		plat.mu.Lock()
		plat.publishCode = 210302
		plat.mu.Unlock()

		code, out := w.do(t, "POST", "/api/v1/bots/feishu/meetings/configure", "")
		if code != http.StatusOK {
			t.Fatalf("status = %d, body = %v", code, out)
		}
		if out["ok"] != false || out["configured"] != true || out["published"] != true || out["issue"] != string(larkmeetingwire.IssueUnderReview) {
			t.Fatalf("unexpected result: %v", out)
		}
		reason, _ := out["reason"].(string)
		if reason == "" || strings.Contains(reason, "raw-platform") {
			t.Fatalf("bad reason: %q", reason)
		}
		if out["apply_url"] != wantApplyURL {
			t.Fatalf("apply_url = %v, want %q", out["apply_url"], wantApplyURL)
		}

		// Verify all three locales clarify that manual console setup (permissions + events + published version) needs no further action.
		rep := botcard.ConfigureReport{Issue: botcard.IssuePatchScope}
		enReason := meetingConfigureReason(i18n.En, rep)
		for _, want := range []string{"application:application:patch", "already added", "two meeting events", "published", "ignore", "apply link"} {
			if !strings.Contains(enReason, want) {
				t.Errorf("en patch_scope reason %q missing %q", enReason, want)
			}
		}
		zhReason := meetingConfigureReason(i18n.ZhHans, rep)
		for _, want := range []string{"application:application:patch", "手动添加", "两个会议事件", "发布了版本", "忽略", "申请链接"} { // i18n-ignore: verifying localized zh-Hans hub-bots copy
			if !strings.Contains(zhReason, want) {
				t.Errorf("zh-Hans patch_scope reason %q missing %q", zhReason, want)
			}
		}
		jaReason := meetingConfigureReason(i18n.Ja, rep)
		for _, want := range []string{"application:application:patch", "会議権限", "2つの会議イベント", "公開済み", "無視", "申請リンク"} { // i18n-ignore: verifying localized ja hub-bots copy
			if !strings.Contains(jaReason, want) {
				t.Errorf("ja patch_scope reason %q missing %q", jaReason, want)
			}
		}
	})

	t.Run("private deployment returns skipped with reason", func(t *testing.T) {
		w, _ := newMeetingConfigureWorld(t, "https://private.example")
		w.pair(t)

		code, out := w.do(t, "POST", "/api/v1/bots/feishu/meetings/configure", "")
		if code != http.StatusOK {
			t.Fatalf("status = %d, body = %v", code, out)
		}
		if out["ok"] != false || out["skipped"] != true {
			t.Fatalf("unexpected result: %v", out)
		}
		if reason, _ := out["reason"].(string); reason == "" {
			t.Fatalf("expected non-empty reason: %v", out)
		}
	})
}

func TestLarkMeetingHostCaptureAndPreferences(t *testing.T) {
	h := newTestManager(t)
	st := newBotStore()
	h.store = st
	host := larkMeetingHost{h: h}

	if host.Capture() != nil {
		t.Fatal("expected nil Capture when Options.RecordingCapture is unset")
	}
	tr, att := host.MeetingPreferences(t.Context())
	if tr != "" || att != "" {
		t.Fatalf("unset preferences = (%q, %q), want empty", tr, att)
	}

	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"meeting_transcription_default": "device",
		"meeting_attendance_default":    "participant",
	}); err != nil {
		t.Fatalf("PutSetting assistant: %v", err)
	}
	tr, att = host.MeetingPreferences(t.Context())
	if tr != "device" || att != "participant" {
		t.Fatalf("stored preferences = (%q, %q), want (device, participant)", tr, att)
	}
}

func TestLarkMeetingHostWebBaseAndDecorateOwnerCard(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)
	w.h.cfg.PublicURL = "https://hub.example.test/"

	host := larkMeetingHost{h: w.h}
	if got := host.WebBase(); got != "https://hub.example.test" {
		t.Fatalf("WebBase = %q, want https://hub.example.test", got)
	}
	if host.UserLocation() == nil {
		t.Fatal("UserLocation returned nil")
	}

	// DecorateOwnerCard leaves non-hub links untouched and does not panic without a hub view-link RPC.
	rawCard := botcard.BuildMeetingCard(i18n.En, larkmeetingwire.MeetingCard{
		State:       larkmeetingwire.MeetingCardFinal,
		RecordingID: "11111111-1111-4111-8111-111111111111",
		WebBase:     host.WebBase(),
		Title:       "Sync",
	}).JSON()
	if got := host.DecorateOwnerCard(w.ctx, rawCard); !strings.Contains(got, "https://hub.example.test/kb/recordings/11111111-1111-4111-8111-111111111111") {
		t.Fatalf("DecorateOwnerCard altered URL unexpectedly:\n%s", got)
	}
}

func TestBotCardActionMeetingAttendance(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)

	var gotRec, gotTo string
	svc := &fakeMeetingService{
		setAttendance: func(_ context.Context, recID, att string) (*botcard.CardResponse, error) {
			gotRec, gotTo = recID, att
			card := botcard.BuildMeetingCard(i18n.En, larkmeetingwire.MeetingCard{
				State:       larkmeetingwire.MeetingCardRecording,
				RecordingID: "rec-1",
				Title:       "Sync",
				CanSpeak:    true,
				Attendance:  larkmeetingwire.MeetingCardAttendanceParticipant,
			})
			return &botcard.CardResponse{
				Toast: &botcard.Toast{Type: "success", Content: "Switched"},
				Card:  card.Raw(),
			}, nil
		},
	}
	w.h.bots.meeting = svc

	api, set := w.h.botAPI()
	ownerAction := &botcard.CardAction{}
	ownerAction.Operator.OpenID = set.Owner.OpenID
	ownerAction.Context.ChatID = set.Owner.ChatID
	ownerAction.Action.Value = map[string]any{"a": "meeting_attendance", "rec": "rec-1", "to": "participant"}

	out := w.h.botCardAction(w.ctx, api, api.AppID(), ownerAction, json.RawMessage(`{}`))
	if gotRec != "rec-1" || gotTo != "participant" {
		t.Fatalf("SetAttendance called with (%q, %q), want (rec-1, participant)", gotRec, gotTo)
	}
	rawOut, _ := json.Marshal(out)
	if !strings.Contains(string(rawOut), `"Switched"`) || !strings.Contains(string(rawOut), `"to":"listener"`) {
		t.Fatalf("unexpected card action response: %s", rawOut)
	}

	// Non-owner press must be rejected without calling SetAttendance.
	gotRec, gotTo = "", ""
	guestAction := &botcard.CardAction{}
	guestAction.Operator.OpenID = "ou_stranger"
	guestAction.Context.ChatID = set.Owner.ChatID
	guestAction.Action.Value = map[string]any{"a": "meeting_attendance", "rec": "rec-1", "to": "listener"}
	_ = w.h.botCardAction(w.ctx, api, api.AppID(), guestAction, json.RawMessage(`{}`))
	if gotRec != "" || gotTo != "" {
		t.Fatalf("non-owner press reached SetAttendance: (%q, %q)", gotRec, gotTo)
	}
}
