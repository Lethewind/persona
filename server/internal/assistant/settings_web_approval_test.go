package assistant

import (
	"context"
	"encoding/json"
	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebSettingApprovalHTTP(t *testing.T) {
	for _, stored := range []bool{false, true} {
		name := "memory"
		if stored {
			name = "postgres"
		}
		t.Run(name, func(t *testing.T) {
			ft := newFleetTest(t)
			if stored {
				st := todoTestDB(t)
				ft.s = New(Options{Hub: ft.f, Store: func() Store { return st }, Devices: ft.d, Logf: testLogf(t)})
			}
			preparedTestConversation(ft)
			setSettings(t, ft.s, func(v *Settings) { v.Main = "s1" })
			done := setFrom(ft.s, "s1")
			cards := ft.waitPending(1)
			if cards[0].ToolName != "persona_settings" {
				t.Fatalf("card=%+v", cards[0])
			}
			r := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+cards[0].ID+"/resolve", strings.NewReader(`{"allow":true}`))
			r = r.WithContext(context.Background())
			w := httptest.NewRecorder()
			ft.s.fleetHandler(http.NotFoundHandler()).ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("Web Allow=%d %s", w.Code, w.Body.String())
			}
			if text := resultOf(t, done, 5e9); strings.Contains(text, "not applied") {
				t.Fatalf("approved setting not applied: %s", text)
			}
			if !interjectOn(t, ft.s) {
				t.Fatal("approved setting remains off")
			}
		})
	}
}

func TestWebSettingApprovalMissingSecretIsClientError(t *testing.T) {
	ft := newFleetTest(t)
	preparedTestConversation(ft)
	applies := 0
	done := startPreparedInteraction(t, ft, proto.Interaction{ID: "ix_mail_settings", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "persona_settings", Fields: []proto.Field{{Key: "password", Label: i18n.T(i18n.ZhHans, "hub-self_settings.field_password"), Secret: true}}}, approvalops.Operation{Apply: func(_ context.Context, r proto.Resolution) (string, error) {
		applies++
		if r.Values["password"] != "synthetic-app-password" {
			t.Error("missing or wrong secret executed")
		}
		return "applied", nil
	}})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/ix_mail_settings/resolve", strings.NewReader(`{"allow":true}`))
	req.Header.Set("Accept-Language", "zh-Hans")
	ft.s.fleetHandler(http.NotFoundHandler()).ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing password: status=%d bytes=%d body=%s", w.Code, w.Body.Len(), w.Body.String())
	}
	if applies != 0 {
		t.Fatal("invalid answer executed")
	}
	if _, pending := ft.s.pendingIx("ix_mail_settings"); !pending {
		t.Fatal("validation discarded the live card")
	}
	for range 2 {
		valid := httptest.NewRecorder()
		ft.s.fleetHandler(http.NotFoundHandler()).ServeHTTP(valid, httptest.NewRequest(http.MethodPost, "/api/v1/interactions/ix_mail_settings/resolve", strings.NewReader(`{"allow":true,"values":{"password":"synthetic-app-password"}}`)))
		if valid.Code != http.StatusOK {
			t.Fatalf("corrected Allow=%d %s", valid.Code, valid.Body.String())
		}
	}
	awaitPreparedTest(t, done)
	if applies != 1 {
		t.Fatalf("corrected approval executed %d times", applies)
	}
}

// Model the narrow window before awaitPrepared observes the disconnected caller.
func TestWebSettingApprovalWithDeadCallerWithdrawsBeforeFieldValidation(t *testing.T) {
	ft := newFleetTest(t)
	preparedTestConversation(ft)
	done := startPreparedInteraction(t, ft, proto.Interaction{ID: "ix_dead_mail", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "persona_settings", Fields: []proto.Field{{Key: "password", Label: "Password", Secret: true}}}, approvalops.Operation{Apply: func(context.Context, proto.Resolution) (string, error) {
		t.Error("dead caller executed")
		return "", nil
	}})
	dead, cancel := context.WithCancel(context.Background())
	cancel()
	ft.s.fleet.mu.Lock()
	ft.s.fleet.interactions["ix_dead_mail"].prepared.Caller = dead
	ft.s.fleet.mu.Unlock()
	w := httptest.NewRecorder()
	ft.s.fleetHandler(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/interactions/ix_dead_mail/resolve", strings.NewReader(`{"allow":true}`)))
	if w.Code != http.StatusGone {
		t.Fatalf("dead caller Allow=%d %s", w.Code, w.Body.String())
	}
	if _, pending := ft.s.pendingIx("ix_dead_mail"); pending {
		t.Fatal("dead caller card remains answerable")
	}
	awaitPreparedTest(t, done)
}

func TestWebFontApprovalAndConcurrentBrowserChange(t *testing.T) {
	s, _ := navigationService(t, &memStore{})
	ctx := t.Context()
	setting, ok, err := s.lookupManagedOwnSetting(ctx, "web.fonts.sans")
	if err != nil || !ok {
		t.Fatalf("missing setting: %v", err)
	}
	if _, err := setting.set(ctx, json.RawMessage(`{"preset":"fira"}`)); err == nil {
		t.Fatal("code-only preset accepted for interface")
	}
	proposal, err := setting.set(ctx, json.RawMessage(`{"preset":"jetbrains"}`))
	if err != nil || proposal.apply == nil {
		t.Fatalf("prepare: %v", err)
	}
	if current, err := setting.get(ctx); err != nil || current != `{"preset":"default"}` {
		t.Fatalf("wrote before approval: %q, %v", current, err)
	}
	w := boardCall(s, "PUT", "/api/v1/settings/web-fonts", `{"sans":{"preset":"georgia"}}`, roleFull)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	if _, err := proposal.apply(ctx); err == nil {
		t.Fatal("stale proposal applied")
	}
	proposal, err = setting.set(ctx, json.RawMessage(`{"preset":"jetbrains"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := proposal.apply(ctx); err != nil {
		t.Fatal(err)
	}
	w = boardCall(s, "GET", "/api/v1/settings/web-fonts", "", roleFull)
	var got struct{ Sans, Mono struct{ Preset string } }
	err = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != http.StatusOK || err != nil || got.Sans.Preset != "jetbrains" || got.Mono.Preset != "default" {
		t.Fatalf("readback: %+v, %v", got, err)
	}
}
