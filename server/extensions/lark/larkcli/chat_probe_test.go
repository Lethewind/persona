package larkcli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCheckEnvelopeAndIDValidators(t *testing.T) {
	if got := CheckEnvelope([]byte(`{"ok":true,"data":{}}`)); got != EnvelopeOK {
		t.Fatalf("ok envelope = %v, want EnvelopeOK", got)
	}
	if got := CheckEnvelope([]byte(`{"code":0,"data":{}}`)); got != EnvelopeOK {
		t.Fatalf("code=0 envelope = %v, want EnvelopeOK", got)
	}
	for _, raw := range []string{
		`{"ok":false,"code":230002,"msg":"Bot not in the chat"}`,
		`{"code":99991672,"msg":"missing scope"}`,
		`{"ok":true,"error":{"type":"permission","subtype":"forbidden"}}`,
	} {
		if got := CheckEnvelope([]byte(raw)); got != EnvelopeFailed {
			t.Fatalf("CheckEnvelope(%s) = %v, want EnvelopeFailed", raw, got)
		}
	}
	for _, raw := range []string{"", "[]", "not json", "{bad"} {
		if got := CheckEnvelope([]byte(raw)); got != EnvelopeInvalid {
			t.Fatalf("CheckEnvelope(%q) = %v, want EnvelopeInvalid", raw, got)
		}
	}

	if !ValidAppID("cli_test_app_1") || !ValidAppID("cli_a1B2-c3") {
		t.Fatal("expected valid cli_ app IDs to pass")
	}
	for _, bad := range []string{"", "cli_", "app_123", " cli_abc", "cli_abc ", "cli_a\"b", "cli_a/b", "cli_" + strings.Repeat("x", maxAppIDLen)} {
		if ValidAppID(bad) {
			t.Fatalf("ValidAppID(%q) = true, want false", bad)
		}
	}

	if !ValidChatID("oc_test_group_1") || ValidChatID("") || ValidChatID("--help") || ValidChatID("_bad") {
		t.Fatal("ValidChatID validation failed")
	}
	if !ValidMessageID("om_test_msg_1") || ValidMessageID("") || ValidMessageID("-flag") {
		t.Fatal("ValidMessageID validation failed")
	}
	if got := ExtractSentMessageID([]byte(`{"ok":true,"data":{"message":{"message_id":"om_nested_1"}}}`)); got != "om_nested_1" {
		t.Fatalf("ExtractSentMessageID(nested) = %q, want om_nested_1", got)
	}
	if got := ExtractSentMessageID([]byte(`{"ok":false,"data":{"message_id":"om_fail_1"}}`)); got != "" {
		t.Fatalf("ExtractSentMessageID(failed) = %q, want empty", got)
	}
}

func TestClassifyBotChatJSONAndParseChatBotOpenIDs(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want BotChatClass
	}{
		{"redacted_stub", `{"ok":true,"data":{"agent_count":"0","avatar":"https://example.invalid/a.png","bot_count":"0","chat_status":"normal","i18n_names":{},"name":"Team","user_count":"0"}}`, BotChatNotInChat},
		{"zero_bot_group", `{"ok":true,"data":{"chat_mode":"group","chat_type":"public","bot_count":"0","user_count":"5"}}`, BotChatNotInChat},
		{"hide_member_count_only_owner", `{"ok":true,"data":{"chat_mode":"group","chat_type":"private","hide_member_count_setting":"only_owner","bot_count":"0","user_count":"0"}}`, BotChatValid},
		{"bot_dm_zero_counts", `{"ok":true,"data":{"chat_mode":"p2p","chat_type":"private","bot_count":"0","user_count":"0"}}`, BotChatValid},
		{"joined_group", `{"ok":true,"data":{"chat_mode":"group","chat_type":"private","bot_count":"1","user_count":"4"}}`, BotChatValid},
		{"empty_data", `{"ok":true,"data":{}}`, BotChatEmpty},
		{"invalid_json", `{bad`, BotChatInvalid},
	}
	for _, tc := range cases {
		if got := ClassifyBotChatJSON([]byte(tc.raw)); got != tc.want {
			t.Errorf("%s: ClassifyBotChatJSON = %v, want %v", tc.name, got, tc.want)
		}
	}

	bots, err := ParseChatBotOpenIDs([]byte(`{"ok":true,"data":{"items":[{"bot_id":"ou_bot_1"},{"bot_id":"ou_bot_2"}]}}`))
	if err != nil || len(bots) != 2 || bots[0] != "ou_bot_1" || bots[1] != "ou_bot_2" {
		t.Fatalf("ParseChatBotOpenIDs = (%v, %v)", bots, err)
	}
	for _, bad := range []string{
		`{"ok":true,"data":{}}`,
		`{"ok":true,"data":{"items":[{"bot_id":"ou_bot_1"}],"has_more":true}}`,
		`{"ok":true,"data":{"items":[{"bot_id":"cli_not_open_id"}]}}`,
	} {
		if _, err := ParseChatBotOpenIDs([]byte(bad)); err == nil {
			t.Fatalf("ParseChatBotOpenIDs(%s) unexpectedly succeeded", bad)
		}
	}
}

func TestScopeHelpers(t *testing.T) {
	for _, scope := range []string{"im:chat:readonly", "im:chat", "im:chat.group_info:readonly", "im:chat.members:read"} {
		if !HasChatMembersReadScope([]string{scope}) {
			t.Fatalf("HasChatMembersReadScope(%q) = false, want true", scope)
		}
	}
	if HasChatMembersReadScope([]string{"im:chat:read", "im:chat.members:write_only"}) {
		t.Fatal("HasChatMembersReadScope accepted non-read scope")
	}
	for _, scope := range []string{"im:chat.members:write_only", "im:chat"} {
		if !HasChatMembersWriteScope([]string{scope}) {
			t.Fatalf("HasChatMembersWriteScope(%q) = false, want true", scope)
		}
	}
	for _, bad := range []string{"im:chat:read", "im:chat:readonly", "im:chat.members:read", "im:message:send_as_user", ""} {
		if HasChatMembersWriteScope([]string{bad}) {
			t.Fatalf("HasChatMembersWriteScope(%q) = true, want false", bad)
		}
	}
}

func TestCanOfferBotInviteFailClosedPrecheck(t *testing.T) {
	const (
		appID   = "cli_test_app_1"
		ownerID = "ou_test_owner_1"
		otherID = "ou_test_other_2"
	)
	writeScopes := []string{"im:chat:read", "im:chat.members:write_only"}
	broadScopes := []string{"im:chat"}
	readOnlyScopes := []string{"im:chat:read", "im:chat:readonly", "im:chat.members:read"}

	decode := func(t *testing.T, raw string) ChatInviteMeta {
		t.Helper()
		meta, err := DecodeChatInviteMeta([]byte(raw))
		if err != nil {
			t.Fatalf("DecodeChatInviteMeta(%s) err = %v", raw, err)
		}
		return meta
	}

	// Eligible: group + topic, external=false, no_approval_required, all_members or verified owner_id.
	eligible := []struct {
		name   string
		raw    string
		openID string
		scopes []string
	}{
		{
			name:   "group_all_members_write_only",
			raw:    `{"ok":true,"data":{"name":"Eng Group","chat_mode":"group","chat_type":"private","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members","chat_status":"normal"}}`,
			openID: otherID,
			scopes: writeScopes,
		},
		{
			name:   "topic_all_members_broad_im_chat",
			raw:    `{"ok":true,"data":{"name":"Topic Forum","chat_mode":"topic","chat_type":"private","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}`,
			openID: otherID,
			scopes: broadScopes,
		},
		{
			name:   "group_only_owner_matches_open_id",
			raw:    `{"ok":true,"data":{"name":"Owner Group","chat_mode":"group","chat_type":"private","external":false,"membership_approval":"no_approval_required","add_member_permission":"only_owner","owner_id":"ou_test_owner_1","owner_id_type":"open_id"}}`,
			openID: ownerID,
			scopes: writeScopes,
		},
		{
			name:   "group_only_owner_matches_implicit_open_id_type",
			raw:    `{"ok":true,"data":{"name":"Owner Group","chat_mode":"group","chat_type":"private","external":false,"membership_approval":"no_approval_required","add_member_permission":"only_owner","owner_id":"ou_test_owner_1"}}`,
			openID: ownerID,
			scopes: writeScopes,
		},
	}
	for _, tc := range eligible {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			meta := decode(t, tc.raw)
			if !CanOfferBotInvite(meta, true, false, appID, tc.openID, tc.scopes) {
				t.Fatalf("expected CanOfferBotInvite=true for %s", tc.name)
			}
		})
	}

	// Denied (strictly fail-closed on every single condition).
	denied := []struct {
		name     string
		raw      string
		loggedIn bool
		expired  bool
		appID    string
		openID   string
		scopes   []string
	}{
		{
			name:     "p2p_chat_mode",
			raw:      `{"ok":true,"data":{"chat_mode":"p2p","chat_type":"p2p","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}`,
			loggedIn: true, appID: appID, openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "missing_chat_mode",
			raw:      `{"ok":true,"data":{"external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}`,
			loggedIn: true, appID: appID, openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "external_true",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":true,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}`,
			loggedIn: true, appID: appID, openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "external_missing_fail_closed",
			raw:      `{"ok":true,"data":{"chat_mode":"group","membership_approval":"no_approval_required","add_member_permission":"all_members"}}`,
			loggedIn: true, appID: appID, openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "external_null_fail_closed",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":null,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}`,
			loggedIn: true, appID: appID, openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "membership_approval_required",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":false,"membership_approval":"approval_required","add_member_permission":"all_members"}}`,
			loggedIn: true, appID: appID, openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "membership_approval_missing_fail_closed",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":false,"add_member_permission":"all_members"}}`,
			loggedIn: true, appID: appID, openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "only_owner_non_owner_user",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":false,"membership_approval":"no_approval_required","add_member_permission":"only_owner","owner_id":"ou_test_owner_1"}}`,
			loggedIn: true, appID: appID, openID: otherID, scopes: writeScopes,
		},
		{
			name:     "only_owner_missing_user_open_id",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":false,"membership_approval":"no_approval_required","add_member_permission":"only_owner","owner_id":"ou_test_owner_1"}}`,
			loggedIn: true, appID: appID, openID: "", scopes: writeScopes,
		},
		{
			name:     "only_owner_non_open_id_owner_type",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":false,"membership_approval":"no_approval_required","add_member_permission":"only_owner","owner_id":"ou_test_owner_1","owner_id_type":"user_id"}}`,
			loggedIn: true, appID: appID, openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "unknown_add_member_permission",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":false,"membership_approval":"no_approval_required","add_member_permission":"admins_only"}}`,
			loggedIn: true, appID: appID, openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "missing_add_member_permission",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":false,"membership_approval":"no_approval_required"}}`,
			loggedIn: true, appID: appID, openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "dissolved_group",
			raw:      `{"ok":true,"data":{"chat_mode":"group","chat_status":"dissolved","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}`,
			loggedIn: true, appID: appID, openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "not_logged_in",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}`,
			loggedIn: false, appID: appID, openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "expired_token",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}`,
			loggedIn: true, expired: true, appID: appID, openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "missing_app_id",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}`,
			loggedIn: true, appID: "", openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "invalid_app_id_format",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}`,
			loggedIn: true, appID: "not_a_cli_app", openID: ownerID, scopes: writeScopes,
		},
		{
			name:     "missing_write_scope",
			raw:      `{"ok":true,"data":{"chat_mode":"group","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}`,
			loggedIn: true, appID: appID, openID: ownerID, scopes: readOnlyScopes,
		},
	}
	for _, tc := range denied {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			meta := decode(t, tc.raw)
			if CanOfferBotInvite(meta, tc.loggedIn, tc.expired, tc.appID, tc.openID, tc.scopes) {
				t.Fatalf("expected CanOfferBotInvite=false for %s", tc.name)
			}
		})
	}
}

func TestBuildAndParseBotInvitePayloadAndResponse(t *testing.T) {
	payload, err := BuildBotInvitePayload("cli_test_app_1")
	if err != nil {
		t.Fatalf("BuildBotInvitePayload err = %v", err)
	}
	var decoded struct {
		IDList []string `json:"id_list"`
	}
	if err := json.Unmarshal(payload, &decoded); err != nil || len(decoded.IDList) != 1 || decoded.IDList[0] != "cli_test_app_1" {
		t.Fatalf("payload = %s, decoded = %+v, err=%v", string(payload), decoded, err)
	}
	if _, err := BuildBotInvitePayload(`cli_bad"inject`); err == nil {
		t.Fatal("expected invalid app id with quote to fail")
	}

	cases := []struct {
		name string
		raw  string
		want BotInviteOutcome
	}{
		{"ok_empty_lists", `{"ok":true,"data":{"invalid_id_list":[],"not_existed_id_list":[],"pending_approval_id_list":[]}}`, BotInviteOK},
		{"ok_empty_data_idempotent", `{"ok":true,"data":{}}`, BotInviteOK},
		{"code_zero_ok", `{"code":0,"data":{}}`, BotInviteOK},
		{"empty_object_ok", `{}`, BotInviteOK},
		{"pending_approval", `{"ok":true,"data":{"pending_approval_id_list":["cli_test_app_1"]}}`, BotInvitePendingApproval},
		{"invalid_id_list", `{"ok":true,"data":{"invalid_id_list":["cli_test_app_1"]}}`, BotInviteRejected},
		{"not_existed_id_list", `{"ok":true,"data":{"not_existed_id_list":["cli_test_app_1"]}}`, BotInviteRejected},
		{"dry_run_rejected", `{"ok":true,"dry_run":true,"data":{}}`, BotInviteRejected},
		{"envelope_error", `{"ok":false,"code":99991672,"msg":"missing scope"}`, BotInviteEnvelopeError},
		{"ok_missing_data_invalid", `{"ok":true}`, BotInviteInvalid},
		{"ok_null_data_invalid", `{"ok":true,"data":null}`, BotInviteInvalid},
		{"code_zero_null_data_invalid", `{"code":0,"data":null}`, BotInviteInvalid},
		{"missing_ok_code_with_data_invalid", `{"status":"error","data":{}}`, BotInviteInvalid},
		{"unknown_object_invalid", `{"unexpected":true}`, BotInviteInvalid},
		{"invalid_json", `not json`, BotInviteInvalid},
	}
	for _, tc := range cases {
		if got := ParseBotInviteResponse([]byte(tc.raw)); got != tc.want {
			t.Errorf("%s: ParseBotInviteResponse = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestConfigLoginShellAndFailureClassifiers(t *testing.T) {
	appID, brand := ParseConfigInfo([]byte(`{"profile":{"app_id":"cli_cfg_1","brand":"feishu"}}`))
	if appID != "cli_cfg_1" || brand != "feishu" {
		t.Fatalf("ParseConfigInfo = (%q, %q)", appID, brand)
	}
	u, code, ok := ParseLoginInfo("Visit https://open.example.invalid/device?user_code=ABCD-1234.")
	if !ok || u != "https://open.example.invalid/device?user_code=ABCD-1234" || code != "ABCD-1234" {
		t.Fatalf("ParseLoginInfo = (%q, %q, %v)", u, code, ok)
	}
	if !HasControlChar("bad\x00path") || HasControlChar("clean-path") {
		t.Fatal("HasControlChar mismatch")
	}
	if got := ShellQuote("a'b"); got != `'a'\''b'` {
		t.Fatalf("ShellQuote = %q", got)
	}
	if notFound, _, _, _ := ClassifyMessageLookupFailure(Captured([]byte(`{"code":230001,"msg":"not found"}`), nil)); !notFound {
		t.Fatal("expected ClassifyMessageLookupFailure notFound=true for 230001")
	}
	if _, missing, kind, scopes := ClassifyMessageLookupFailure(Captured([]byte(`{"code":99991672,"error":{"subtype":"missing_scope","missing_scopes":["im:message:readonly"]}}`), nil)); !missing || kind.String() != "missing_permission" || len(scopes) != 1 {
		t.Fatalf("ClassifyMessageLookupFailure missing scope = (%v, %v, %v)", missing, kind, scopes)
	}
	if cls, _, _, _ := ClassifyDeleteFailure(Captured([]byte(`{"code":230011,"msg":"already recalled"}`), nil)); cls != DeleteAlreadyGone {
		t.Fatalf("ClassifyDeleteFailure 230011 = %v, want DeleteAlreadyGone", cls)
	}
	if cls, _, _, _ := ClassifyDeleteFailure(Captured([]byte(`{"code":230014,"msg":"exceed recall time"}`), nil)); cls != DeleteNotRecallable {
		t.Fatalf("ClassifyDeleteFailure 230014 = %v, want DeleteNotRecallable", cls)
	}
	if cls, _, _, detail := ClassifyDeleteFailure(Captured([]byte(`{"code":230012,"msg":"not sender"}`), nil)); cls != DeleteRefused || detail == "" {
		t.Fatalf("ClassifyDeleteFailure 230012 = (%v, %q)", cls, detail)
	}
}
