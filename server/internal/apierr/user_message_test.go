package apierr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type machineNotingWriter struct {
	http.ResponseWriter
	notedStatus int
	notedBody   map[string]any
}

func (n *machineNotingWriter) NoteError(status int, body map[string]any) {
	n.notedStatus = status
	n.notedBody = body
}

func (n *machineNotingWriter) Unwrap() http.ResponseWriter { return n.ResponseWriter }

func TestCallUserMessageCovers5xxAndModeRefusals(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		namedKey   string
		hereKey    string
	}{
		{"offline", ErrOffline, http.StatusServiceUnavailable, "apierr-apierr.computer_offline", "apierr-apierr.computer_offline_here"},
		{"reconnecting", ErrReconnecting, http.StatusServiceUnavailable, "apierr-apierr.computer_reconnecting", "apierr-apierr.computer_reconnecting_here"},
		{"suspended", rpc.ErrSuspended, http.StatusServiceUnavailable, "apierr-apierr.computer_reconnecting", "apierr-apierr.computer_reconnecting_here"},
		{"unreachable", fmt.Errorf("rpc: %w", rpc.ErrClosed), http.StatusBadGateway, "apierr-apierr.computer_unreachable", "apierr-apierr.computer_unreachable_here"},
		{"timeout", fmt.Errorf("rpc: %w", context.DeadlineExceeded), http.StatusBadGateway, "apierr-apierr.computer_timeout", "apierr-apierr.computer_timeout_here"},
		{"internal", errors.New("unexpected crash"), http.StatusBadGateway, "apierr-apierr.computer_failed", "apierr-apierr.computer_failed_here"},
		{"delivery_unknown", &rpc.Error{Code: "delivery_unknown", Message: "uncertain", Data: json.RawMessage(`{"delivered":"unknown"}`)}, http.StatusBadGateway, "apierr-apierr.computer_delivery_unknown", "apierr-apierr.computer_delivery_unknown_here"},
		{"terminal_not_ready", &rpc.Error{Code: proto.CodeTerminalNotReady, Message: "not ready", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}, http.StatusServiceUnavailable, "apierr-apierr.computer_terminal_not_ready", "apierr-apierr.computer_terminal_not_ready_here"},
		{"updating", nodeUpdating, http.StatusServiceUnavailable, "apierr-apierr.computer_updating", "apierr-apierr.computer_updating_here"},
	}

	for _, tc := range cases {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			t.Run(tc.name+"/"+string(lang)+"/named", func(t *testing.T) {
				rec := httptest.NewRecorder()
				w := WithMachine(langWriter{rec, lang}, "Studio")
				body := call(t, w, rec, tc.err)
				if rec.Code != tc.wantStatus {
					t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
				}
				want := i18n.T(lang, tc.namedKey, i18n.Args{"machine": "Studio"})
				if body["user_message"] != want {
					t.Fatalf("user_message = %q, want %q", body["user_message"], want)
				}
				if body["machine_name"] != "Studio" {
					t.Fatalf("machine_name = %v, want Studio", body["machine_name"])
				}
				if !strings.Contains(want, "Studio") {
					t.Fatalf("user_message %q should name Studio", want)
				}
			})

			t.Run(tc.name+"/"+string(lang)+"/here", func(t *testing.T) {
				rec := httptest.NewRecorder()
				body := call(t, langWriter{rec, lang}, rec, tc.err)
				want := i18n.T(lang, tc.hereKey)
				if body["user_message"] != want {
					t.Fatalf("user_message = %q, want %q", body["user_message"], want)
				}
				if body["machine_name"] != nil {
					t.Fatalf("machine_name = %v, want nil", body["machine_name"])
				}
			})
		}
	}

	// Computer-named mode refusals (409) carry machine_name and user_message while preserving error for older clients.
	for code, namedKey := range modesMachineUserKeys {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			t.Run(code+"/"+string(lang), func(t *testing.T) {
				rec := httptest.NewRecorder()
				w := WithMachine(langWriter{rec, lang}, "Linux Box")
				body := call(t, w, rec, &rpc.Error{Code: code, Message: "node message", Data: json.RawMessage(`{"delivered":"none"}`)})
				if rec.Code != http.StatusConflict {
					t.Fatalf("status = %d, want 409", rec.Code)
				}
				wantErr := i18n.T(lang, rpcFailureKeys[code])
				if body["error"] != wantErr {
					t.Fatalf("error = %q, want %q", body["error"], wantErr)
				}
				wantUM := i18n.T(lang, namedKey, i18n.Args{"machine": "Linux Box"})
				if body["user_message"] != wantUM || body["machine_name"] != "Linux Box" {
					t.Fatalf("body = %v, want user_message=%q machine_name=Linux Box", body, wantUM)
				}
			})
		}
	}
}

// nodeUpdating is a read refused while Persona updates the computer, as the manager answers it (devices deploy_reads.go).
var nodeUpdating = &rpc.Error{Code: proto.CodeNodeUpdating, Message: "the computer is being updated", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}

// A read refused while the computer updates (#35788) is a temporary 503 the apps read again later, worded in the
// request's language, never a 502 or a 409 as an unknown coded refusal would be.
func TestCallSaysTheComputerIsUpdating(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		rec := httptest.NewRecorder()
		body := call(t, WithMachine(langWriter{rec, lang}, "Studio"), rec, nodeUpdating)
		if rec.Code != http.StatusServiceUnavailable || body["code"] != proto.CodeNodeUpdating ||
			body["retryable"] != true || body["delivered"] != "none" {
			t.Fatalf("%s: status %d body %v, want 503 node_updating retryable, delivered none", lang, rec.Code, body)
		}
		if want := i18n.T(lang, "rpc-errors.updating"); body["error"] != want {
			t.Fatalf("%s: error = %q, want %q", lang, body["error"], want)
		}
		if body["detail"] != nodeUpdating.Message {
			t.Fatalf("%s: detail = %v, want the manager's words", lang, body["detail"])
		}
		replayed := map[string]any{}
		if err := json.Unmarshal(LocalizeErrorJSON(i18n.En, rec.Body.Bytes()), &replayed); err != nil {
			t.Fatal(err)
		}
		if replayed["error"] != i18n.T(i18n.En, "rpc-errors.updating") ||
			replayed["user_message"] != i18n.T(i18n.En, "apierr-apierr.computer_updating", i18n.Args{"machine": "Studio"}) {
			t.Fatalf("%s: re-localized into en: %v", lang, replayed)
		}
	}
}

func TestLocalizeErrorJSONReLocalizesUserMessage(t *testing.T) {
	rec := httptest.NewRecorder()
	Call(WithMachine(langWriter{rec, i18n.ZhHans}, "Studio"), errors.New("boom"))
	raw := rec.Body.Bytes()

	enRaw := LocalizeErrorJSON(i18n.En, raw)
	var enBody map[string]any
	if err := json.Unmarshal(enRaw, &enBody); err != nil {
		t.Fatal(err)
	}
	wantEN := i18n.T(i18n.En, "apierr-apierr.computer_failed", i18n.Args{"machine": "Studio"})
	if enBody["user_message"] != wantEN || enBody["machine_name"] != "Studio" {
		t.Fatalf("enBody = %v, want user_message=%q", enBody, wantEN)
	}

	jaRaw := LocalizeErrorJSON(i18n.Ja, enRaw)
	var jaBody map[string]any
	if err := json.Unmarshal(jaRaw, &jaBody); err != nil {
		t.Fatal(err)
	}
	wantJA := i18n.T(i18n.Ja, "apierr-apierr.computer_failed", i18n.Args{"machine": "Studio"})
	if jaBody["user_message"] != wantJA || jaBody["machine_name"] != "Studio" {
		t.Fatalf("jaBody = %v, want user_message=%q", jaBody, wantJA)
	}
}

func TestWithMachinePreservesLangAndNoteError(t *testing.T) {
	rec := httptest.NewRecorder()
	noter := &machineNotingWriter{ResponseWriter: langWriter{rec, i18n.En}}
	w := WithMachine(noter, "Laptop")

	Call(w, ErrOffline)
	if noter.notedStatus != http.StatusServiceUnavailable {
		t.Fatalf("notedStatus = %d, want 503", noter.notedStatus)
	}
	want := i18n.T(i18n.En, "apierr-apierr.computer_offline", i18n.Args{"machine": "Laptop"})
	if noter.notedBody["user_message"] != want || noter.notedBody["machine_name"] != "Laptop" {
		t.Fatalf("notedBody = %v, want user_message=%q", noter.notedBody, want)
	}

	// Unrelated 409 refusals that do not emit user_message must not get machine_name added.
	refusalRec := httptest.NewRecorder()
	refusalBody := call(t, WithMachine(langWriter{refusalRec, i18n.En}, "Laptop"), refusalRec, &rpc.Error{Code: "rewind_busy", Message: "busy", Data: json.RawMessage(`{"delivered":"none","retryable":false}`)})
	if refusalRec.Code != http.StatusConflict {
		t.Fatalf("rewind_busy status = %d, want 409", refusalRec.Code)
	}
	if _, hasMachine := refusalBody["machine_name"]; hasMachine {
		t.Fatalf("rewind_busy unexpectedly added machine_name: %v", refusalBody)
	}
	if _, hasUM := refusalBody["user_message"]; hasUM {
		t.Fatalf("rewind_busy unexpectedly added user_message: %v", refusalBody)
	}
}

func TestTransportAndReconnectingErrorsNeverBecomeInternal(t *testing.T) {
	reconnectingCases := []struct {
		name string
		err  error
	}{
		{"ErrReconnecting", ErrReconnecting},
		{"rpc.ErrSuspended", rpc.ErrSuspended},
		{"uncoded suspended rpc.Error", &rpc.Error{Message: rpc.ErrSuspended.Error()}},
		{"uncoded reconnecting rpc.Error", &rpc.Error{Message: ErrReconnecting.Error()}},
		{"coded node_reconnecting", &rpc.Error{Code: "node_reconnecting", Message: "reconnecting", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}},
	}
	for _, tc := range reconnectingCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			body := call(t, WithMachine(langWriter{rec, i18n.ZhHans}, "Studio"), rec, tc.err)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", rec.Code)
			}
			if body["code"] != "node_reconnecting" || body["delivered"] != "none" || body["retryable"] != true {
				t.Fatalf("body = %v, want code=node_reconnecting delivered=none retryable=true", body)
			}
			wantErr := i18n.T(i18n.ZhHans, "rpc-errors.reconnecting")
			if body["error"] != wantErr {
				t.Fatalf("error = %q, want %q", body["error"], wantErr)
			}
			wantUM := i18n.T(i18n.ZhHans, "apierr-apierr.computer_reconnecting", i18n.Args{"machine": "Studio"})
			if body["user_message"] != wantUM {
				t.Fatalf("user_message = %q, want %q", body["user_message"], wantUM)
			}
			enRaw := LocalizeErrorJSON(i18n.En, rec.Body.Bytes())
			var enBody map[string]any
			if err := json.Unmarshal(enRaw, &enBody); err != nil {
				t.Fatal(err)
			}
			if enBody["error"] != i18n.T(i18n.En, "rpc-errors.reconnecting") ||
				enBody["user_message"] != i18n.T(i18n.En, "apierr-apierr.computer_reconnecting", i18n.Args{"machine": "Studio"}) {
				t.Fatalf("re-localized enBody = %v", enBody)
			}
		})
	}

	unreachableCases := []struct {
		name string
		err  error
	}{
		{"net.ErrClosed", net.ErrClosed},
		{"io.ErrClosedPipe", io.ErrClosedPipe},
		{"syscall.EPIPE", syscall.EPIPE},
		{"syscall.ECONNRESET", syscall.ECONNRESET},
		{"uncoded ErrClosed rpc.Error", &rpc.Error{Message: rpc.ErrClosed.Error()}},
		{"uncoded EOF rpc.Error", &rpc.Error{Message: io.EOF.Error()}},
		{"uncoded net.ErrClosed rpc.Error", &rpc.Error{Message: net.ErrClosed.Error()}},
	}
	for _, tc := range unreachableCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			body := call(t, WithMachine(langWriter{rec, i18n.En}, "Studio"), rec, tc.err)
			if rec.Code != http.StatusBadGateway || body["code"] != "node_unreachable" {
				t.Fatalf("status=%d body=%v, want 502 node_unreachable", rec.Code, body)
			}
			wantUM := i18n.T(i18n.En, "apierr-apierr.computer_unreachable", i18n.Args{"machine": "Studio"})
			if body["user_message"] != wantUM {
				t.Fatalf("user_message = %q, want %q", body["user_message"], wantUM)
			}
		})
	}
}

// A start the node refused because the data folder's path leaves its runner no socket names (node/assistant_runner.go
// runnerPathsFit) reads in the reader's language and names the folder, with nothing delivered.
func TestDataDirTooLongReadsInTheReadersLanguage(t *testing.T) {
	const folder = "/Volumes/External Drive/persona data/.persona"
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			rec := httptest.NewRecorder()
			body := call(t, langWriter{rec, lang}, rec, &rpc.Error{Code: "data_dir_too_long", Message: "node message",
				Data: json.RawMessage(`{"delivered":"none","folder":"` + folder + `"}`)})
			want := i18n.T(lang, "rpc-errors.data_dir_too_long", i18n.Args{"folder": folder})
			if body["error"] != want || !strings.Contains(want, folder) || body["delivered"] != "none" || body["code"] != "data_dir_too_long" {
				t.Fatalf("body = %v, want error %q", body, want)
			}
		})
	}
}
