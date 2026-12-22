package larkcli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const (
	maxChatIDLen    = 200
	maxMessageIDLen = 200
	maxAppIDLen     = 128
	maxOpenIDLen    = 128
)

// EnvelopeState classifies a top-level JSON stdout envelope returned by lark-cli.
type EnvelopeState struct{ code string }

var (
	EnvelopeOK      = EnvelopeState{"ok"}
	EnvelopeFailed  = EnvelopeState{"failed"}
	EnvelopeInvalid = EnvelopeState{"invalid"}
)

// CheckEnvelope inspects a JSON object returned by lark-cli and reports whether
// the envelope succeeded, explicitly failed (ok=false, non-zero code, or
// non-empty error), or was not a valid JSON object.
func CheckEnvelope(raw []byte) EnvelopeState {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return EnvelopeInvalid
	}
	var env struct {
		OK    *bool           `json:"ok"`
		Code  json.RawMessage `json:"code"`
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(trimmed, &env) != nil {
		return EnvelopeInvalid
	}
	code := ErrorCode(env.Code)
	if (env.OK != nil && !*env.OK) || (code != "" && code != "0") || HasJSONError(env.Error) {
		return EnvelopeFailed
	}
	return EnvelopeOK
}

// ValidChatID reports whether id is a safe, non-empty Lark chat id matching
// [A-Za-z0-9][A-Za-z0-9_-]* within maxChatIDLen bytes, rejecting flag,
// whitespace, path, or control-character injection.
func ValidChatID(id string) bool {
	if id == "" || len(id) > maxChatIDLen {
		return false
	}
	first := id[0]
	if !(first >= 'a' && first <= 'z' || first >= 'A' && first <= 'Z' || first >= '0' && first <= '9') {
		return false
	}
	for i := 1; i < len(id); i++ {
		ch := id[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

// ValidMessageID reports whether id is a safe, non-empty Lark message id
// suitable for passing to lark-cli without flag, path, or control-character
// injection.
func ValidMessageID(id string) bool {
	if id == "" || len(id) > maxMessageIDLen || id[0] == '-' {
		return false
	}
	for i := 0; i < len(id); i++ {
		ch := id[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

// ValidAppID reports whether id is a strict Lark Open Platform app_id
// ("cli_" followed by 1..124 ASCII letters, digits, underscores, or hyphens,
// with no leading or trailing whitespace).
func ValidAppID(id string) bool {
	if !strings.HasPrefix(id, "cli_") || len(id) < 5 || len(id) > maxAppIDLen || strings.TrimSpace(id) != id {
		return false
	}
	for i := 4; i < len(id); i++ {
		ch := id[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

func validOpenID(id string) bool {
	if !strings.HasPrefix(id, "ou_") || len(id) < 4 || len(id) > maxOpenIDLen || strings.TrimSpace(id) != id {
		return false
	}
	for i := 3; i < len(id); i++ {
		ch := id[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

// ExtractSentMessageID extracts a validated message_id from lark-cli's JSON
// response for +messages-send or +messages-reply (either top-level or nested
// under data or data.message). Returns "" when absent, invalid, or an error
// envelope.
func ExtractSentMessageID(raw []byte) string {
	if CheckEnvelope(raw) != EnvelopeOK {
		return ""
	}
	var res struct {
		MessageID string          `json:"message_id"`
		Message   json.RawMessage `json:"message"`
	}
	if err := DecodeData(raw, &res); err != nil {
		return ""
	}
	id := strings.TrimSpace(res.MessageID)
	if id == "" {
		trimmedMsg := bytes.TrimSpace(res.Message)
		if len(trimmedMsg) > 0 && trimmedMsg[0] == '{' {
			var nested struct {
				MessageID string `json:"message_id"`
			}
			if json.Unmarshal(trimmedMsg, &nested) == nil {
				id = strings.TrimSpace(nested.MessageID)
			}
		}
	}
	if !ValidMessageID(id) {
		return ""
	}
	return id
}

// HasChatMembersReadScope reports whether scopes includes any of the official
// user scopes accepted by `lark-cli im chat.members bots`.
func HasChatMembersReadScope(scopes []string) bool {
	for _, s := range scopes {
		switch strings.TrimSpace(s) {
		case "im:chat:readonly", "im:chat", "im:chat.group_info:readonly", "im:chat.members:read":
			return true
		}
	}
	return false
}

// HasChatMembersWriteScope reports whether scopes includes any of the official
// user scopes accepted by `lark-cli im chat.members create` (`im:chat.members:write_only`
// or `im:chat`). Strictly fail-closed on missing or read-only scopes.
func HasChatMembersWriteScope(scopes []string) bool {
	for _, s := range scopes {
		switch strings.TrimSpace(s) {
		case "im:chat.members:write_only", "im:chat":
			return true
		}
	}
	return false
}

// BotChatClass classifies an `im chats get --as bot` JSON response payload.
type BotChatClass struct{ code string }

var (
	BotChatValid     = BotChatClass{"valid"}
	BotChatNotInChat = BotChatClass{"not_in_chat"}
	BotChatEmpty     = BotChatClass{"empty"}
	BotChatInvalid   = BotChatClass{"invalid"}
)

type botChatMetaWire struct {
	Name                   string          `json:"name"`
	OwnerID                string          `json:"owner_id"`
	ChatType               string          `json:"chat_type"`
	ChatMode               string          `json:"chat_mode"`
	IsGroup                *bool           `json:"is_group"`
	P2PTargetType          string          `json:"p2p_target_type"`
	P2PTargetID            string          `json:"p2p_target_id"`
	ChatStatus             string          `json:"chat_status"`
	Avatar                 string          `json:"avatar"`
	I18nNames              json.RawMessage `json:"i18n_names"`
	BotCount               json.RawMessage `json:"bot_count"`
	UserCount              json.RawMessage `json:"user_count"`
	AgentCount             json.RawMessage `json:"agent_count"`
	AddMemberPermission    string          `json:"add_member_permission"`
	MembershipApproval     string          `json:"membership_approval"`
	ModerationPermission   string          `json:"moderation_permission"`
	EditPermission         string          `json:"edit_permission"`
	ShareCardPermission    string          `json:"share_card_permission"`
	AtAllPermission        string          `json:"at_all_permission"`
	GroupMessageType       string          `json:"group_message_type"`
	HideMemberCountSetting string          `json:"hide_member_count_setting"`
	TenantKey              string          `json:"tenant_key"`
	ChatTag                string          `json:"chat_tag"`
}

// ClassifyBotChatJSON distinguishes genuine bot-in-chat metadata from Lark's
// redacted 7-field stub (`ok: true` with empty chat_mode/chat_type/owner_id and
// zeroed member counts) and explicit zero-bot group responses. Direct/P2P chats
// (Bot DM) always stay BotChatValid so they are never falsely disabled even
// when count fields are zero or omitted.
func ClassifyBotChatJSON(raw []byte) BotChatClass {
	var meta botChatMetaWire
	if err := DecodeData(raw, &meta); err != nil {
		return BotChatInvalid
	}
	chatMode := strings.ToLower(strings.TrimSpace(meta.ChatMode))
	chatType := strings.ToLower(strings.TrimSpace(meta.ChatType))
	if chatMode == "p2p" || chatMode == "direct" ||
		chatType == "p2p" || chatType == "direct" ||
		(meta.IsGroup != nil && !*meta.IsGroup) ||
		strings.TrimSpace(meta.P2PTargetID) != "" ||
		strings.TrimSpace(meta.P2PTargetType) != "" {
		return BotChatValid
	}

	botCount, hasBotCount := parseOptionalCount(meta.BotCount)
	userCount, hasUserCount := parseOptionalCount(meta.UserCount)
	agentCount, hasAgentCount := parseOptionalCount(meta.AgentCount)

	isGroup := chatMode == "group" || chatMode == "topic" ||
		chatType == "group" || chatType == "topic" || chatType == "public" ||
		(meta.IsGroup != nil && *meta.IsGroup)
	if isGroup && hasBotCount && botCount == 0 && !strings.EqualFold(strings.TrimSpace(meta.HideMemberCountSetting), "only_owner") {
		return BotChatNotInChat
	}

	hasMemberMetadata := chatMode != "" ||
		chatType != "" ||
		meta.IsGroup != nil ||
		strings.TrimSpace(meta.OwnerID) != "" ||
		strings.TrimSpace(meta.AddMemberPermission) != "" ||
		strings.TrimSpace(meta.MembershipApproval) != "" ||
		strings.TrimSpace(meta.ModerationPermission) != "" ||
		strings.TrimSpace(meta.EditPermission) != "" ||
		strings.TrimSpace(meta.ShareCardPermission) != "" ||
		strings.TrimSpace(meta.AtAllPermission) != "" ||
		strings.TrimSpace(meta.GroupMessageType) != "" ||
		strings.TrimSpace(meta.HideMemberCountSetting) != "" ||
		strings.TrimSpace(meta.TenantKey) != "" ||
		strings.TrimSpace(meta.ChatTag) != ""
	if hasMemberMetadata {
		return BotChatValid
	}
	if hasBotCount && botCount == 0 {
		return BotChatNotInChat
	}
	if (hasBotCount && botCount > 0) || (hasUserCount && userCount > 0) {
		return BotChatValid
	}
	hasStubMarker := (hasUserCount && userCount == 0) ||
		(hasAgentCount && agentCount == 0) ||
		strings.TrimSpace(meta.ChatStatus) != "" ||
		strings.TrimSpace(meta.Name) != "" ||
		strings.TrimSpace(meta.Avatar) != "" ||
		hasNonNullJSON(meta.I18nNames)
	if hasStubMarker {
		return BotChatNotInChat
	}
	return BotChatEmpty
}

func parseOptionalCount(raw json.RawMessage) (int, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, false
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, false
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return 0, false
		}
		return n, true
	}
	var n int
	if json.Unmarshal(trimmed, &n) == nil && n >= 0 {
		return n, true
	}
	return 0, false
}

func hasNonNullJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

// ParseChatBotOpenIDs decodes `im chat.members bots` JSON output into verified
// bot open_ids, returning an error when items are omitted, has_more is true, or
// any bot_id is not a valid ou_ open_id so callers never falsely conclude a bot
// is absent from an incomplete payload.
func ParseChatBotOpenIDs(raw []byte) ([]string, error) {
	var parsed struct {
		Items *[]struct {
			BotID string `json:"bot_id"`
		} `json:"items"`
		HasMore bool `json:"has_more"`
	}
	if err := DecodeData(raw, &parsed); err != nil || parsed.Items == nil {
		return nil, errors.New("invalid chat bots JSON")
	}
	if parsed.HasMore {
		return nil, errors.New("incomplete chat bots list")
	}
	bots := make([]string, 0, len(*parsed.Items))
	for _, item := range *parsed.Items {
		id := strings.TrimSpace(item.BotID)
		if !validOpenID(id) {
			return nil, errors.New("unverified chat bot id")
		}
		bots = append(bots, id)
	}
	return bots, nil
}

// ChatInviteMeta holds the fail-closed group metadata decoded from
// `lark-cli im chats get --as user` to evaluate whether offering an explicit
// approval-card bot invite option is safe.
type ChatInviteMeta struct {
	name                string
	chatMode            string
	chatType            string
	chatStatus          string
	ownerID             string
	ownerIDType         string
	addMemberPermission string
	membershipApproval  string
	p2pTargetID         string
	p2pTargetType       string
	isGroup             *bool
	external            *bool
}

// Name returns the trimmed group display name from ChatInviteMeta.
func (m ChatInviteMeta) Name() string { return m.name }

// ChatMode returns the normalized chat_mode from ChatInviteMeta.
func (m ChatInviteMeta) ChatMode() string { return m.chatMode }

// DecodeChatInviteMeta decodes a successful `im chats get --as user` JSON
// response into ChatInviteMeta. Any malformed JSON or failed envelope returns
// an error so callers fail closed.
func DecodeChatInviteMeta(raw []byte) (ChatInviteMeta, error) {
	if CheckEnvelope(raw) != EnvelopeOK {
		return ChatInviteMeta{}, errors.New("invalid chat invite metadata JSON")
	}
	var wire struct {
		Name                string `json:"name"`
		ChatMode            string `json:"chat_mode"`
		ChatType            string `json:"chat_type"`
		ChatStatus          string `json:"chat_status"`
		OwnerID             string `json:"owner_id"`
		OwnerIDType         string `json:"owner_id_type"`
		AddMemberPermission string `json:"add_member_permission"`
		MembershipApproval  string `json:"membership_approval"`
		P2PTargetID         string `json:"p2p_target_id"`
		P2PTargetType       string `json:"p2p_target_type"`
		IsGroup             *bool  `json:"is_group"`
		External            *bool  `json:"external"`
	}
	if err := DecodeData(raw, &wire); err != nil {
		return ChatInviteMeta{}, errors.New("invalid chat invite metadata JSON")
	}
	return ChatInviteMeta{
		name:                strings.TrimSpace(wire.Name),
		chatMode:            strings.ToLower(strings.TrimSpace(wire.ChatMode)),
		chatType:            strings.ToLower(strings.TrimSpace(wire.ChatType)),
		chatStatus:          strings.ToLower(strings.TrimSpace(wire.ChatStatus)),
		ownerID:             strings.TrimSpace(wire.OwnerID),
		ownerIDType:         strings.ToLower(strings.TrimSpace(wire.OwnerIDType)),
		addMemberPermission: strings.ToLower(strings.TrimSpace(wire.AddMemberPermission)),
		membershipApproval:  strings.ToLower(strings.TrimSpace(wire.MembershipApproval)),
		p2pTargetID:         strings.TrimSpace(wire.P2PTargetID),
		p2pTargetType:       strings.TrimSpace(wire.P2PTargetType),
		isGroup:             wire.IsGroup,
		external:            wire.External,
	}, nil
}

// CanOfferBotInvite enforces the strict fail-closed precheck for surfacing the
// explicit approval-card `bot_invite` option. ALL conditions must hold:
//  1. User auth is valid (`loggedIn && !expired`) with a valid `cli_...` appID.
//  2. User token has granted scope `im:chat.members:write_only` or `im:chat`.
//  3. `chat_mode` is `"group"` or `"topic"` (never `p2p`/direct or dissolved).
//  4. `external` is explicitly `false` (same-tenant only; missing/null/true fails closed).
//  5. `membership_approval` is explicitly `"no_approval_required"` (approval_required or missing/unknown fails closed).
//  6. `add_member_permission` is `"all_members"`, OR `"only_owner"` with verified `owner_id == userOpenID` (under open_id).
func CanOfferBotInvite(meta ChatInviteMeta, loggedIn, expired bool, appID, userOpenID string, grantedScopes []string) bool {
	if !loggedIn || expired || !ValidAppID(strings.TrimSpace(appID)) {
		return false
	}
	if !HasChatMembersWriteScope(grantedScopes) {
		return false
	}
	if meta.chatMode != "group" && meta.chatMode != "topic" {
		return false
	}
	if meta.chatType == "p2p" || meta.chatType == "direct" ||
		meta.p2pTargetID != "" || meta.p2pTargetType != "" ||
		(meta.isGroup != nil && !*meta.isGroup) {
		return false
	}
	if meta.chatStatus != "" && meta.chatStatus != "normal" {
		return false
	}
	if meta.external == nil || *meta.external {
		return false
	}
	if meta.membershipApproval != "no_approval_required" {
		return false
	}
	switch meta.addMemberPermission {
	case "all_members":
		return true
	case "only_owner":
		if meta.ownerIDType != "" && meta.ownerIDType != "open_id" {
			return false
		}
		uOpen := strings.TrimSpace(userOpenID)
		return validOpenID(meta.ownerID) && validOpenID(uOpen) && meta.ownerID == uOpen
	default:
		return false
	}
}

// BuildBotInvitePayload marshals the JSON request body for adding appID via
// `lark-cli im chat.members create --member-id-type=app_id --succeed-type=2`.
func BuildBotInvitePayload(appID string) ([]byte, error) {
	id := strings.TrimSpace(appID)
	if !ValidAppID(id) {
		return nil, errors.New("invalid lark app id")
	}
	return json.Marshal(struct {
		IDList []string `json:"id_list"`
	}{
		IDList: []string{id},
	})
}

// BotInviteOutcome classifies the response of `lark-cli im chat.members create`.
type BotInviteOutcome struct{ code string }

var (
	BotInviteOK              = BotInviteOutcome{"ok"}
	BotInviteEnvelopeError   = BotInviteOutcome{"envelope_error"}
	BotInvitePendingApproval = BotInviteOutcome{"pending_approval"}
	BotInviteRejected        = BotInviteOutcome{"rejected"}
	BotInviteInvalid         = BotInviteOutcome{"invalid"}
)

// ParseBotInviteResponse validates the JSON envelope and response arrays from
// `lark-cli im chat.members create`. Any pending approval, invalid ID,
// non-existent ID, dry_run response, or malformed payload fails closed so callers
// never proceed to send or silently fall back to user identity.
func ParseBotInviteResponse(raw []byte) BotInviteOutcome {
	switch CheckEnvelope(raw) {
	case EnvelopeInvalid:
		return BotInviteInvalid
	case EnvelopeFailed:
		return BotInviteEnvelopeError
	}
	trimmed := bytes.TrimSpace(raw)
	var top struct {
		OK     *bool           `json:"ok"`
		Code   json.RawMessage `json:"code"`
		Data   json.RawMessage `json:"data"`
		DryRun bool            `json:"dry_run"`
	}
	if json.Unmarshal(trimmed, &top) != nil {
		return BotInviteInvalid
	}
	if top.DryRun {
		return BotInviteRejected
	}
	hasSuccessMarker := (top.OK != nil && *top.OK) || ErrorCode(top.Code) == "0"
	dataTrim := bytes.TrimSpace(top.Data)
	hasDataObj := len(dataTrim) > 0 && dataTrim[0] == '{'
	if !(hasSuccessMarker && hasDataObj) {
		var obj map[string]json.RawMessage
		emptyObj := json.Unmarshal(trimmed, &obj) == nil && len(obj) == 0
		if !emptyObj {
			return BotInviteInvalid
		}
	}
	var data struct {
		InvalidIDList         []string `json:"invalid_id_list"`
		NotExistedIDList      []string `json:"not_existed_id_list"`
		PendingApprovalIDList []string `json:"pending_approval_id_list"`
	}
	if err := DecodeData(trimmed, &data); err != nil {
		return BotInviteInvalid
	}
	for _, id := range data.PendingApprovalIDList {
		if strings.TrimSpace(id) != "" {
			return BotInvitePendingApproval
		}
	}
	for _, id := range data.InvalidIDList {
		if strings.TrimSpace(id) != "" {
			return BotInviteRejected
		}
	}
	for _, id := range data.NotExistedIDList {
		if strings.TrimSpace(id) != "" {
			return BotInviteRejected
		}
	}
	return BotInviteOK
}

var (
	configAppIDPattern = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)["']?app[_-]?id["']?\s*[:=]\s*["']?([A-Za-z0-9_.-]+)`)
	})
	configBrandPattern = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)["']?brand["']?\s*[:=]\s*["']?([A-Za-z0-9_-]+)`)
	})
	loginURLPattern = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`https://[^\s"'<>]+`)
	})
)

// ParseConfigInfo extracts non-secret app_id and brand fields from `lark-cli config show`.
func ParseConfigInfo(raw []byte) (appID, brand string) {
	var value any
	if json.Unmarshal(raw, &value) == nil {
		findConfigFields(value, &appID, &brand)
		if appID != "" {
			return appID, brand
		}
	}
	return firstSubmatch(raw, configAppIDPattern()), firstSubmatch(raw, configBrandPattern())
}

func findConfigFields(value any, appID, brand *string) {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			switch strings.ToLower(strings.ReplaceAll(key, "_", "")) {
			case "appid":
				if s, ok := item.(string); ok && *appID == "" {
					*appID = strings.TrimSpace(s)
				}
			case "brand":
				if s, ok := item.(string); ok && *brand == "" {
					*brand = strings.TrimSpace(s)
				}
			}
			findConfigFields(item, appID, brand)
		}
	case []any:
		for _, item := range v {
			findConfigFields(item, appID, brand)
		}
	}
}

func firstSubmatch(raw []byte, re *regexp.Regexp) string {
	match := re.FindSubmatch(raw)
	if len(match) == 2 {
		return strings.TrimRight(string(match[1]), ".,;)")
	}
	return ""
}

// HasControlChar reports whether s contains any ASCII C0/DEL control character.
func HasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// ParseLoginInfo extracts the HTTPS verification URL and user_code from one
// line of `lark-cli auth login` output.
func ParseLoginInfo(line string) (loginURL, userCode string, ok bool) {
	for _, candidate := range loginURLPattern().FindAllString(line, -1) {
		candidate = strings.TrimRight(candidate, ".,;)")
		if HasControlChar(candidate) {
			continue
		}
		u, err := url.Parse(candidate)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || strings.Contains(u.Host, "\\") || u.User != nil {
			continue
		}
		code := u.Query().Get("user_code")
		if code == "" {
			continue
		}
		return candidate, code, true
	}
	return "", "", false
}

// ShellQuote quotes s safely across POSIX shells (sh/bash/zsh), fish, and csh/tcsh.
func ShellQuote(s string) string {
	return "'" + strings.NewReplacer(`'`, `'\''`, `\`, `'\\'`, `!`, `'\!'`).Replace(s) + "'"
}

// ClassifyMessageLookupFailure interprets a failed `im +messages-mget` response
// without retaining raw command output. It strictly distinguishes missing
// messages (notFound=true), explicit OAuth missing-scope errors
// (missingScope=true), and pure forbidden/permission_denied errors so callers
// never fail open on not_found or forbidden responses.
func ClassifyMessageLookupFailure(result Result) (notFound, missingScope bool, kind FailureKind, scopes []string) {
	for _, raw := range [][]byte{result.Stdout(), result.Stderr()} {
		if len(raw) == 0 {
			continue
		}
		var env struct {
			Code  json.RawMessage `json:"code"`
			Msg   string          `json:"msg"`
			Error struct {
				Code           json.RawMessage `json:"code"`
				Type           string          `json:"type"`
				Subtype        string          `json:"subtype"`
				Message        string          `json:"message"`
				MissingScopes  []string        `json:"missing_scopes"`
				MissingScopes2 []string        `json:"missingScopes"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		errCode := ErrorCode(env.Error.Code)
		if errCode == "0" {
			errCode = ""
		}
		topCode := ErrorCode(env.Code)
		if topCode == "0" {
			topCode = ""
		}
		code := cmp.Or(errCode, topCode)
		sub := strings.ToLower(strings.TrimSpace(env.Error.Subtype))
		typ := strings.ToLower(strings.TrimSpace(env.Error.Type))
		words := strings.ToLower(env.Msg + " " + env.Error.Message + " " + env.Error.Subtype)

		if code == "230002" || ContainsAny(words, "bot not in the chat", "bot is not in the group", "bot_not_in_chat") {
			return false, false, FailureKind{kindBotNotInChat}, nil
		}
		if code == "230001" || code == "230011" ||
			sub == "not_found" || sub == "resource_not_found" || sub == "message_not_found" ||
			(code == "" && ContainsAny(words, "not found", "does not exist")) {
			return true, false, FailureKind{}, nil
		}
		sc := append(env.Error.MissingScopes, env.Error.MissingScopes2...)
		if len(sc) == 0 {
			sc = ScopesFromMessage(env.Error.Message)
		}
		if sub == "missing_scope" || code == "99991672" || code == "99991679" || code == "99991676" ||
			len(sc) > 0 || ContainsAny(words, "missing scope", "missing_scope", "missing required scope") {
			return false, true, FailureKind{kindMissingPermission}, sc
		}
		switch {
		case sub == "rate_limited" || sub == "too_many_requests" || typ == "rate_limit":
			return false, false, FailureKind{kindRateLimited}, nil
		case sub == "token_expired" || sub == "expired":
			return false, false, FailureKind{kindExpired}, nil
		case sub == "not_logged_in" || sub == "unauthorized" || typ == "authentication":
			return false, false, FailureKind{kindNotLoggedIn}, nil
		case sub == "forbidden" || sub == "permission_denied" || typ == "permission":
			return false, false, FailureKind{kindMissingPermission}, nil
		}
	}
	rawText := string(result.Stdout()) + "\n" + string(result.Stderr())
	text := strings.ToLower(rawText)
	switch {
	case ContainsAny(text, "not found", "does not exist"):
		return true, false, FailureKind{}, nil
	case ContainsAny(text, "missing scope", "missing_scope", "missing required scope"):
		return false, true, FailureKind{kindMissingPermission}, ScopesFromMessage(rawText)
	case ContainsAny(text, "rate limit", "too many requests"):
		return false, false, FailureKind{kindRateLimited}, nil
	case ContainsAny(text, "token expired", "token has expired"):
		return false, false, FailureKind{kindExpired}, nil
	case ContainsAny(text, "not logged in", "not signed in"):
		return false, false, FailureKind{kindNotLoggedIn}, nil
	case ContainsAny(text, "forbidden", "permission denied"):
		return false, false, FailureKind{kindMissingPermission}, nil
	}
	return false, false, FailureKind{kindOther}, nil
}

// DeleteFailureClass classifies a failed `im messages delete` CLI response.
type DeleteFailureClass struct{ code string }

var (
	DeleteAlreadyGone   = DeleteFailureClass{"already_gone"}
	DeleteNotRecallable = DeleteFailureClass{"not_recallable"}
	DeleteRefused       = DeleteFailureClass{"refused"}
	DeleteCLIError      = DeleteFailureClass{"cli_error"}
	DeleteUnknown       = DeleteFailureClass{"unknown"}
)

// ClassifyDeleteFailure interprets a failed `im messages delete` response
// without retaining raw command output.
func ClassifyDeleteFailure(result Result) (class DeleteFailureClass, kind FailureKind, scopes []string, detail string) {
	for _, raw := range [][]byte{result.Stdout(), result.Stderr()} {
		if len(raw) == 0 {
			continue
		}
		var env struct {
			Code  json.RawMessage `json:"code"`
			Msg   string          `json:"msg"`
			Error struct {
				Code           json.RawMessage `json:"code"`
				Type           string          `json:"type"`
				Subtype        string          `json:"subtype"`
				Message        string          `json:"message"`
				MissingScopes  []string        `json:"missing_scopes"`
				MissingScopes2 []string        `json:"missingScopes"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		errCode := ErrorCode(env.Error.Code)
		if errCode == "0" {
			errCode = ""
		}
		topCode := ErrorCode(env.Code)
		if topCode == "0" {
			topCode = ""
		}
		code := cmp.Or(errCode, topCode)
		sub := strings.ToLower(strings.TrimSpace(env.Error.Subtype))
		typ := strings.ToLower(strings.TrimSpace(env.Error.Type))
		words := strings.ToLower(env.Msg + " " + env.Error.Message + " " + env.Error.Subtype)

		if code == "230011" || code == "231003" ||
			(code == "" && ContainsAny(words, "message is recalled", "message was withdrawn", "message has been withdrawn",
				"message has been recalled", "already recalled", "already withdrawn")) {
			return DeleteAlreadyGone, FailureKind{}, nil, ""
		}
		if code == "230001" || code == "230014" || code == "230040" ||
			ContainsAny(words, "recall time", "withdrawal time", "withdraw time",
				"exceed recall", "exceeded recall", "exceed the recall", "exceeded the recall",
				"cannot recall", "cannot be recalled", "can not recall", "not recallable") {
			return DeleteNotRecallable, FailureKind{}, nil, ""
		}
		if code == "230002" || ContainsAny(words, "bot not in the chat", "bot is not in the group", "bot_not_in_chat") {
			return DeleteCLIError, FailureKind{kindBotNotInChat}, nil, ""
		}
		sc := append(env.Error.MissingScopes, env.Error.MissingScopes2...)
		if len(sc) == 0 {
			sc = ScopesFromMessage(env.Error.Message)
		}
		switch {
		case sub == "rate_limited" || sub == "too_many_requests" || typ == "rate_limit":
			return DeleteCLIError, FailureKind{kindRateLimited}, nil, ""
		case sub == "token_expired" || sub == "expired":
			return DeleteCLIError, FailureKind{kindExpired}, nil, ""
		case sub == "not_logged_in" || sub == "unauthorized" || typ == "authentication":
			return DeleteCLIError, FailureKind{kindNotLoggedIn}, nil, ""
		case sub == "missing_scope" || sub == "permission_denied" || sub == "forbidden" || typ == "permission":
			return DeleteCLIError, FailureKind{kindMissingPermission}, sc, ""
		}
		switch code {
		case "230012":
			return DeleteRefused, FailureKind{}, nil, "the sender cannot recall a message it did not send"
		case "230027":
			return DeleteRefused, FailureKind{}, nil, "missing permission to recall this message"
		case "230013":
			return DeleteRefused, FailureKind{}, nil, "the bot is not available to this user"
		case "230006":
			return DeleteRefused, FailureKind{}, nil, "bot capability is not enabled"
		case "99991672", "99991679", "99991676":
			return DeleteCLIError, FailureKind{kindMissingPermission}, sc, ""
		}
		switch {
		case typ == "validation" || typ == "invalid_request" || typ == "confirmation_required" || typ == "bad_request" || typ == "client":
			return DeleteRefused, FailureKind{}, nil, "request rejected"
		case sub == "validation" || sub == "invalid_params" || sub == "invalid_parameter" || sub == "confirmation_required":
			return DeleteRefused, FailureKind{}, nil, "request rejected"
		}
	}
	rawText := string(result.Stdout()) + "\n" + string(result.Stderr())
	text := strings.ToLower(rawText)
	switch {
	case ContainsAny(text, "recall time", "withdrawal time", "withdraw time",
		"exceed recall", "exceeded recall", "cannot be recalled", "not recallable"):
		return DeleteNotRecallable, FailureKind{}, nil, ""
	case strings.Contains(text, "missing scope") || strings.Contains(text, "missing_scope"):
		return DeleteCLIError, FailureKind{kindMissingPermission}, ScopesFromMessage(rawText), ""
	case strings.Contains(text, "rate limit") || strings.Contains(text, "too many requests"):
		return DeleteCLIError, FailureKind{kindRateLimited}, nil, ""
	case strings.Contains(text, "token expired") || strings.Contains(text, "token has expired"):
		return DeleteCLIError, FailureKind{kindExpired}, nil, ""
	case strings.Contains(text, "not logged in") || strings.Contains(text, "not signed in"):
		return DeleteCLIError, FailureKind{kindNotLoggedIn}, nil, ""
	}
	return DeleteUnknown, FailureKind{}, nil, ""
}
