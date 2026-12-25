package taint

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestOwnerTaintNeedsCleanTextAndNoQueuedRelay(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	t.Run("blank_and_empty_events_preserve_active_taint", func(t *testing.T) {
		tr := New(func() time.Time { return now })
		tr.NoteExternalDataTurnListed("box", "s", true)
		tr.MarkExternalDataTurn("box", "s", "extension_external_data", now)
		tr.ClearExternalDataTurnForMessage(t.Context(), "box", "s", "empty")
		tr.ClearExternalDataTurnForHumanSend("box", "s", "blank-1", "   ", now)
		tr.ClearExternalDataTurnForUserSpoke(t.Context(), "box", "s", "blank-2", "\t\n ")
		if !tr.HasExternalDataTurn("box", "s", now) || !tr.ContentTaintFor("box", "s", now).Active() {
			t.Fatal("blank or empty owner event cleared active tool or content taint")
		}
		tr.ClearExternalDataTurnForHumanSend("box", "s", "owner-clean", "new request", now)
		if tr.HasExternalDataTurn("box", "s", now) || tr.ContentTaintFor("box", "s", now).Active() {
			t.Fatal("non-empty clean owner send did not clear prior taint when no relay remained")
		}
	})

	t.Run("queued_relay_keeps_content_taint_across_owner_send", func(t *testing.T) {
		tr := New(func() time.Time { return now })
		p := map[string]any{"session_id": "s", "once_id": "relay-1", "text": untrustedQuoteTag}
		tr.TrackTurnSource("box", p, nil, false, now)
		tr.TrackSendAnswer("box", p, []byte(`{"queued":true}`), true, false, now)
		tr.ClearExternalDataTurnForUserSpoke(t.Context(), "box", "s", "later-1", "another request")
		if !tr.HasExternalDataTurn("box", "s", now) || !tr.ContentTaintFor("box", "s", now).Active() {
			t.Fatal("queued relay lost its mark or content taint on user_spoke")
		}
		tr.ClearExternalDataTurnForHumanSend("box", "s", "later-2", "still another request", now)
		if !tr.HasExternalDataTurn("box", "s", now) || !tr.ContentTaintFor("box", "s", now).Active() {
			t.Fatal("queued relay lost its mark or content taint on human send")
		}
	})

	t.Run("retained_may_not_have_run_keeps_content_taint", func(t *testing.T) {
		tr := New(func() time.Time { return now })
		tr.NoteExternalDataTurnListed("box", "s", true)
		tr.NoteSendTurn("box", "s", "q-1", untrustedQuoteTag, false, now)
		tr.NoteExternalDataQueue("box", "s", proto.StatusWorking, 1)
		tr.ClearExternalDataTurnOnTurnEnded("box", "s")
		tr.NoteExternalDataTurnListed("box", "s", true)
		tr.NoteExternalDataQueue("box", "s", proto.StatusWorking, 1)
		tr.ClearExternalDataTurnForHumanSend("box", "s", "owner-1", "please continue", now)
		if !tr.HasExternalDataTurn("box", "s", now) || !tr.ContentTaintFor("box", "s", now).Active() {
			t.Fatal("retained mayNotHaveRun mark lost its content taint on owner send")
		}
	})

	t.Run("queued_clean_placeholder_does_not_block_owner_clear", func(t *testing.T) {
		tr := New(func() time.Time { return now })
		tr.NoteExternalDataTurnListed("box", "s", true)
		tr.MarkExternalDataTurn("box", "s", "inbox_notification", now)
		tr.ClearExternalDataTurnForUserSpoke(t.Context(), "box", "s", "owner-1", "new clean instruction")
		if tr.HasExternalDataTurn("box", "s", now) || tr.ContentTaintFor("box", "s", now).Active() {
			t.Fatal("queued clean input placeholder blocked clearing session content taint")
		}
	})

	t.Run("node_reported_turn_preserved_by_blank_event_and_cleared_by_clean_text", func(t *testing.T) {
		tr := New(func() time.Time { return now })
		tr.NoteSendTurn("box", "s", "m-node", untrustedQuoteTag, false, now)
		tr.NoteNodeTurnJSON("box", json.RawMessage(`{"session_id":"s","client_msg_id":"m-node","process":"p1","turn":1}`))
		tr.ClearExternalDataTurnForMessage(t.Context(), "box", "s", "empty")
		if !tr.HasExternalDataTurn("box", "s", now) || !tr.ContentTaintFor("box", "s", now).Active() {
			t.Fatal("empty event cleared node-reported turn taint")
		}
		tr.ClearExternalDataTurnForHumanSend("box", "s", "owner-clean", "override with my own task", now)
		if tr.HasExternalDataTurn("box", "s", now) || tr.ContentTaintFor("box", "s", now).Active() {
			t.Fatal("clean owner send did not clear node-reported turn taint")
		}
	})

	t.Run("attach_owner_clear_rejects_blank_text", func(t *testing.T) {
		for _, text := range []string{"", "   ", "\t\n"} {
			params := map[string]any{proto.ParamClearContentTaint: true}
			AttachOwnerClearParam(params, text)
			if params[proto.ParamClearContentTaint] != nil {
				t.Fatalf("AttachOwnerClearParam(%q) left clear_content_taint set: %+v", text, params)
			}
		}
		params := map[string]any{}
		AttachOwnerClearParam(params, "clean owner instruction")
		if params[proto.ParamClearContentTaint] != true {
			t.Fatalf("AttachOwnerClearParam(clean) did not set clear_content_taint=true: %+v", params)
		}
	})
}
