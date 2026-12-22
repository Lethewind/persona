package outboundvoice

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/voicelint"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ClassifyOriginKind maps an audited outbound write's approval kind, scenario, and session role
// to the closed SentOriginKind observability enum.
func ClassifyOriginKind(kind, scenario string, isInbox, isMain, isLeader bool) connectorwire.SentOriginKind {
	if kind == "user_direct" {
		return connectorwire.SentOriginDesktop
	}
	if isInbox || scenario == "inbox_reply" {
		return connectorwire.SentOriginInboxAgent
	}
	if isMain {
		return connectorwire.SentOriginMain
	}
	if isLeader {
		return connectorwire.SentOriginLeader
	}
	return connectorwire.SentOriginAPI
}

// IsBotSenderKey reports whether a SenderKey (for example "larkcli:bot",
// "larkcli:bot_invite", or "extim:bot:acct1") explicitly identifies a bot
// sender option.
func IsBotSenderKey(key string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(key))
	if trimmed == "" {
		return false
	}
	if trimmed == string(connectorwire.OutboundIdentityBot) || trimmed == "bot_invite" {
		return true
	}
	parts := strings.Split(trimmed, ":")
	return len(parts) >= 2 && (parts[1] == string(connectorwire.OutboundIdentityBot) || parts[1] == "bot_invite")
}

// IsBotIdentitySend reports whether row was sent as an im_bot identity rather than as the owner (im_user),
// inspecting target identity/chat_scope, selected_sender, and larkcli's bot-default semantics fail-closed.
func IsBotIdentitySend(row connectorwire.SentAsUser) bool {
	var target struct {
		Identity       string `json:"identity"`
		SenderIdentity string `json:"sender_identity"`
		ChatScope      string `json:"chat_scope"`
		TargetKind     string `json:"target_kind"`
	}
	if len(row.Target) > 0 {
		_ = json.Unmarshal(row.Target, &target)
	}
	id := strings.ToLower(strings.TrimSpace(target.Identity))
	senderID := strings.ToLower(strings.TrimSpace(target.SenderIdentity))
	scope := strings.ToLower(strings.TrimSpace(target.ChatScope))
	kind := strings.ToLower(strings.TrimSpace(target.TargetKind))
	if id == string(connectorwire.OutboundIdentityBot) ||
		senderID == string(connectorwire.OutboundIdentityBot) ||
		scope == string(connectorwire.OutboundChatScopeBotDM) ||
		kind == string(connectorwire.TargetKindBotP2P) {
		return true
	}
	var through struct {
		SelectedSender string `json:"selected_sender"`
	}
	if len(row.LetThrough) > 0 {
		_ = json.Unmarshal(row.LetThrough, &through)
	}
	if IsBotSenderKey(through.SelectedSender) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(row.Connector), "larkcli") &&
		id != string(connectorwire.OutboundIdentityUser) &&
		senderID != string(connectorwire.OutboundIdentityUser) {
		return true
	}
	return false
}

// IsBotIdentity reports whether an outbound write uses bot identity from either explicit identity or row metadata.
func IsBotIdentity(identity string, row *connectorwire.SentAsUser) bool {
	if strings.EqualFold(strings.TrimSpace(identity), string(connectorwire.OutboundIdentityBot)) {
		return true
	}
	return row != nil && IsBotIdentitySend(*row)
}

// CloneLintReport returns a deep copy of rep when it contains at least one finding, applied auto-fix, or observation, else nil.
func CloneLintReport(rep *proto.VoiceLintReport) *proto.VoiceLintReport {
	if rep == nil || (len(rep.HardBlocks) == 0 && len(rep.SoftHints) == 0 && len(rep.AutoFixes) == 0 && len(rep.Observations) == 0) {
		return nil
	}
	out := &proto.VoiceLintReport{Lang: rep.Lang}
	if len(rep.HardBlocks) > 0 {
		out.HardBlocks = append([]proto.VoiceLintHardBlock(nil), rep.HardBlocks...)
	}
	if len(rep.SoftHints) > 0 {
		out.SoftHints = append([]proto.VoiceLintSoftHint(nil), rep.SoftHints...)
	}
	if len(rep.AutoFixes) > 0 {
		out.AutoFixes = append([]proto.VoiceAutoFixCode(nil), rep.AutoFixes...)
	}
	if len(rep.Observations) > 0 {
		out.Observations = append([]proto.VoiceLintObservation(nil), rep.Observations...)
	}
	return out
}

// MergeObservations returns a deep copy of rep merged with anonymous entity-presentation observations.
// Empty obs leaves rep unchanged (preserving nil -> SQL NULL in sent_as_user.lint_hits) and never mutates caller slices.
func MergeObservations(rep *proto.VoiceLintReport, lang proto.VoiceLintLang, obs []proto.VoiceLintObservation) *proto.VoiceLintReport {
	out := CloneLintReport(rep)
	if len(obs) == 0 {
		return out
	}
	byCode := make(map[proto.VoiceLintObservationCode]int, len(obs))
	if out != nil {
		for _, existing := range out.Observations {
			if existing.Code.Valid() && existing.Count > 0 {
				byCode[existing.Code] = max(byCode[existing.Code], existing.Count)
			}
		}
	}
	added := false
	for _, item := range obs {
		if !item.Code.Valid() || item.Count <= 0 {
			continue
		}
		if item.Count > byCode[item.Code] {
			byCode[item.Code] = item.Count
		}
		added = true
	}
	if !added {
		return out
	}
	if out == nil {
		out = &proto.VoiceLintReport{Lang: lang}
	}
	if !out.Lang.Valid() && lang.Valid() {
		out.Lang = lang
	}
	merged := make([]proto.VoiceLintObservation, 0, len(byCode))
	for code, count := range byCode {
		merged = append(merged, proto.VoiceLintObservation{Code: code, Count: count})
	}
	slices.SortFunc(merged, func(a, b proto.VoiceLintObservation) int {
		return cmp.Compare(string(a.Code), string(b.Code))
	})
	out.Observations = merged
	return out
}

// AttachObservations scans text for anonymous entity-presentation observations and returns a deep copy of rep
// with Observations attached. Clean text leaves rep unchanged (preserving nil -> SQL NULL in sent_as_user.lint_hits).
func AttachObservations(rep *proto.VoiceLintReport, text string, opts ...voicelint.EntityOption) *proto.VoiceLintReport {
	obs := voicelint.ScanEntityIDs(text, opts...)
	var lang proto.VoiceLintLang
	if strings.TrimSpace(text) != "" {
		lang = voicelint.DetectLanguage(text)
	}
	return MergeObservations(rep, lang, obs)
}

// EntityOptionsForConnector builds voicelint entity scan options for a connector, combining connector audience
// defaults with optional connector-manifest handle prefixes and platform autolink prefixes.
func EntityOptionsForConnector(connector string, handlePrefixes, autolinks []string) []voicelint.EntityOption {
	opts := entityOptionsForConnector(connector)
	if len(handlePrefixes) > 0 {
		opts = append(opts, voicelint.WithHandlePrefixes(handlePrefixes))
	}
	if len(autolinks) > 0 {
		opts = append(opts, voicelint.WithAutolinks(autolinks))
	}
	return opts
}

// AttachObservationsWithMeta scans text with connector audience defaults plus optional connector-manifest
// handle prefixes and autolink prefixes, preserving nil on clean text.
func AttachObservationsWithMeta(rep *proto.VoiceLintReport, text, connector string, handlePrefixes, autolinks []string) *proto.VoiceLintReport {
	return AttachObservations(rep, text, EntityOptionsForConnector(connector, handlePrefixes, autolinks)...)
}

// StampSentVoiceMeta populates the 7 expand-only voice-gate observability fields on row.
// General provenance (origin_kind, node_id, lang) is recorded on all writes, while user-voice pipeline fields
// (voice_tier, pipeline_version, lint_hits, edit_reason) are strictly isolated from im_bot writes.
func StampSentVoiceMeta(
	row *connectorwire.SentAsUser,
	identity string,
	originKind connectorwire.SentOriginKind,
	nodeID string,
	voiceTier connectorwire.VoiceTier,
	lintHits *proto.VoiceLintReport,
	editReason proto.VoiceLintEditReason,
) {
	StampSentVoiceMetaWithMeta(row, identity, originKind, nodeID, voiceTier, lintHits, editReason, nil, nil)
}

// StampSentVoiceMetaWithMeta is StampSentVoiceMeta with optional connector-declared handle prefixes
// and autolink prefixes applied to deterministic entity-observation scans. For bot-identity sends,
// user-voice columns remain cleared while anonymous observation counts and checker status are
// recorded in row.LetThrough alongside outbound_event_id.
func StampSentVoiceMetaWithMeta(
	row *connectorwire.SentAsUser,
	identity string,
	originKind connectorwire.SentOriginKind,
	nodeID string,
	voiceTier connectorwire.VoiceTier,
	lintHits *proto.VoiceLintReport,
	editReason proto.VoiceLintEditReason,
	handlePrefixes, autolinks []string,
) {
	if row == nil {
		return
	}
	if originKind.Valid() {
		row.OriginKind = originKind
	}
	if trimmed := strings.TrimSpace(strings.ReplaceAll(nodeID, "\x00", "")); trimmed != "" {
		row.NodeID = wireids.MachineID(trimmed)
	}
	if strings.TrimSpace(row.Text) != "" {
		row.Lang = voicelint.DetectLanguage(row.Text)
	} else if lintHits != nil && lintHits.Lang.Valid() {
		row.Lang = lintHits.Lang
	}
	if IsBotIdentity(identity, row) {
		row.VoiceTier = ""
		row.PipelineVersion = ""
		row.LintHits = nil
		row.EditReason = ""
		status, includeObs, obs := scanBotObservations(row.Connector, row.Text, handlePrefixes, autolinks)
		stampLetThroughChecker(row, status, includeObs, obs)
		return
	}
	if voiceTier.Valid() {
		row.VoiceTier = voiceTier
	}
	row.PipelineVersion = connectorwire.SentVoicePipelineVersion
	if row.Authored == proto.SentAuthoredOwner || LedgerAuthored(*row) == proto.SentAuthoredOwner {
		row.LintHits = CloneLintReport(lintHits)
		stampLetThroughChecker(row, CheckerStatusSkippedOwnerAuthored, false, nil)
	} else {
		row.LintHits = AttachObservationsWithMeta(lintHits, row.Text, row.Connector, handlePrefixes, autolinks)
		if strings.TrimSpace(row.Text) == "" && row.LintHits == nil {
			stampLetThroughChecker(row, CheckerStatusSkippedEmpty, false, nil)
		} else {
			var obs []proto.VoiceLintObservation
			if row.LintHits != nil {
				obs = row.LintHits.Observations
			}
			stampLetThroughChecker(row, CheckerStatusChecked, true, obs)
		}
	}
	if editReason.Valid() {
		row.EditReason = editReason
	}
}

func entityOptionsForConnector(connector string) []voicelint.EntityOption {
	switch strings.ToLower(strings.TrimSpace(connector)) {
	case "github":
		return []voicelint.EntityOption{
			voicelint.WithEntityAudience("code_review"),
			voicelint.WithAutolinks([]string{"#"}),
		}
	case "mail":
		return []voicelint.EntityOption{voicelint.WithEntityAudience("email")}
	default:
		return []voicelint.EntityOption{voicelint.WithEntityAudience("im")}
	}
}

// ParseNodeSentMeta extracts session_id and card interaction_id from raw proto.MethodLarkSent params
// so the assistant RPC handler can attach manager-attested provenance before calling extmgr.RecordNodeSent.
func ParseNodeSentMeta(raw json.RawMessage) (sessionID, interactionID string, isCard bool) {
	if len(raw) == 0 {
		return "", "", false
	}
	var p struct {
		SessionID  string `json:"session_id"`
		LetThrough struct {
			Kind          string `json:"kind"`
			InteractionID string `json:"interaction_id"`
		} `json:"let_through"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return "", "", false
	}
	sessionID = strings.TrimSpace(strings.ReplaceAll(p.SessionID, "\x00", ""))
	if p.LetThrough.Kind == proto.LarkThroughCard {
		interactionID = strings.TrimSpace(strings.ReplaceAll(p.LetThrough.InteractionID, "\x00", ""))
		isCard = interactionID != ""
	}
	return sessionID, interactionID, isCard
}

// SelfCheckBotRuleCandidate returns (chat, scenario, true) when row is a
// manually approved plain larkcli bot group send eligible for self_check
// standing-rule recommendation. Owner-identity (send-as-user) sends, replies,
// recalled rows, and membership-mutating bot_invite sends are always excluded.
func SelfCheckBotRuleCandidate(row connectorwire.SentAsUser, since, until time.Time) (chat, scenario string, ok bool) {
	if row.At.Before(since) || !row.At.Before(until) || row.RecalledAt != nil ||
		row.Connector != "larkcli" || row.Action != "message_send" {
		return "", "", false
	}
	var target struct {
		Chat          string `json:"chat"`
		Identity      string `json:"identity"`
		ReplyTo       string `json:"reply_to"`
		ReplyInThread string `json:"reply_in_thread"`
	}
	if json.Unmarshal(row.Target, &target) != nil || target.Identity != "bot" || !ValidMessageChat(target.Chat) ||
		strings.TrimSpace(target.ReplyTo) != "" ||
		(strings.TrimSpace(target.ReplyInThread) != "" && strings.TrimSpace(target.ReplyInThread) != "false") {
		return "", "", false
	}
	var through struct {
		Kind           string `json:"kind"`
		Scenario       string `json:"scenario"`
		Outcome        string `json:"outcome"`
		SelectedSender string `json:"selected_sender"`
	}
	if json.Unmarshal(row.LetThrough, &through) != nil ||
		through.Kind != "card" ||
		(through.Outcome != "sent" && through.Outcome != "already_delivered") ||
		(through.Scenario != "assistant_message" && through.Scenario != "inbox_reply") ||
		proto.IsBotInviteSenderKey(proto.SenderKey(through.SelectedSender)) {
		return "", "", false
	}
	return target.Chat, through.Scenario, true
}

// AttestedEditReason returns the manager-attested edit reason from a card resolution only when
// the card was approved with non-empty edited text that actually differs from editableText
// after normalizing CRLF and CR line endings to LF.
func AttestedEditReason(editableText string, res *proto.Resolution) proto.VoiceLintEditReason {
	if res == nil || res.Allow == nil || !*res.Allow || !res.EditReason.Valid() || res.EditedText == "" {
		return ""
	}
	if normalizeLineEndings(res.EditedText) == normalizeLineEndings(editableText) {
		return ""
	}
	return res.EditReason
}
