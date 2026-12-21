package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The ledger of what was written as the user (migrations/0420_sent_as_user.sql, docs/extensions/connectors.md "Sent as the user").

// SentAsUser is one write that went out through a connector's gate (connectorwire.SentAsUser, which the knowledge-history
// module reads too).
type SentAsUser = connectorwire.SentAsUser

// How many rows one read of the ledger gives: by default, and at most.
const (
	SentAsUserDefault = 50
	SentAsUserMost    = 200
)

// RecordSentAsUser adds a row (At: now when zero) and returns its id. An empty JSON field is an empty object;
// unset voice-gate observability fields are stored as SQL NULL, and invalid non-empty enum values are rejected.
// Already-settled post-send inserts stamp settled_seq = id atomically from sent_as_user_id_seq; pre-send rows
// with let_through.outcome = "pending" keep settled_seq NULL until settlement.
func (d *DB) RecordSentAsUser(ctx context.Context, s SentAsUser) (int64, error) {
	return insertSentAsUser(ctx, d.pool.QueryRow, s)
}

// RecordSentAsUserIntent durably records a pre-send intent row idempotently by
// outbound_event_id using a transaction-scoped advisory lock (avoiding a UNIQUE
// index on sent_as_user for N-1 compatibility). If a row with the same
// outbound_event_id already exists, it returns (existingID, true, nil) without
// inserting a duplicate.
func (d *DB) RecordSentAsUserIntent(ctx context.Context, s SentAsUser) (id int64, existing bool, err error) {
	eventID := normalizeSentAsUserEventID(s)
	if eventID == "" {
		id, err = insertSentAsUser(ctx, d.pool.QueryRow, s)
		return id, false, err
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('sent_as_user_intent:' || $1, 0))`, eventID); err != nil {
		return 0, false, err
	}
	var existingID int64
	err = tx.QueryRow(ctx, `SELECT id FROM sent_as_user WHERE outbound_event_id = $1 ORDER BY id ASC LIMIT 1`, eventID).Scan(&existingID)
	if err == nil {
		return existingID, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, err
	}
	id, err = insertSentAsUser(ctx, tx.QueryRow, s)
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	return id, false, nil
}

func insertSentAsUser(ctx context.Context, queryRow func(context.Context, string, ...any) pgx.Row, s SentAsUser) (int64, error) {
	if s.At.IsZero() {
		s.At = time.Now()
	}
	originKind, err := nullableOriginKind(s.OriginKind)
	if err != nil {
		return 0, err
	}
	lang, err := nullableVoiceLang(s.Lang)
	if err != nil {
		return 0, err
	}
	voiceTier, err := nullableVoiceTier(s.VoiceTier)
	if err != nil {
		return 0, err
	}
	editReason, err := nullableEditReason(s.EditReason)
	if err != nil {
		return 0, err
	}
	lintHits, err := nullableLintHits(s.LintHits)
	if err != nil {
		return 0, err
	}
	authored, err := nullableAuthored(s.Authored)
	if err != nil {
		return 0, err
	}
	toneCard, err := nullableToneCard(s.ToneCard)
	if err != nil {
		return 0, err
	}
	toneCardVersion, err := nullableToneCardVersion(s.ToneCard, s.ToneCardVersion)
	if err != nil {
		return 0, err
	}
	nodeID := nullableSentText(string(s.NodeID), 200)
	pipelineVersion := nullableSentText(s.PipelineVersion, 64)
	normEventID := normalizeSentAsUserEventID(s)
	letThrough := syncLetThroughEventID(objectOrEmpty(s.LetThrough), normEventID)
	isPending := isSentAsUserPending(letThrough)
	var eventID any
	if normEventID != "" {
		eventID = normEventID
	}
	var id int64
	err = queryRow(ctx, `WITH seq AS (
			SELECT nextval(pg_get_serial_sequence('sent_as_user', 'id')) AS id
		)
		INSERT INTO sent_as_user (
			id, at, connector, action, target, text, summary, origin, let_through, message_ref,
			origin_kind, node_id, lang, voice_tier, pipeline_version, lint_hits, edit_reason,
			authored, tone_card, tone_card_version, settled_seq, outbound_event_id
		)
		SELECT seq.id, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19,
			CASE WHEN $20 THEN NULL ELSE seq.id END, $21
		FROM seq
		RETURNING id`,
		s.At, s.Connector, s.Action, objectOrEmpty(s.Target), s.Text, s.Summary, objectOrEmpty(s.Origin), letThrough,
		s.MessageRef, originKind, nodeID, lang, voiceTier, pipelineVersion, lintHits, editReason,
		authored, toneCard, toneCardVersion, isPending, eventID).Scan(&id)
	return id, err
}

func normalizeSentAsUserEventID(s SentAsUser) string {
	v := nullableSentText(resolveSentAsUserEventID(s), 128)
	if str, ok := v.(string); ok {
		return str
	}
	return ""
}

func syncLetThroughEventID(letThrough []byte, eventID string) []byte {
	if eventID == "" {
		return letThrough
	}
	m := map[string]any{}
	if len(letThrough) > 0 && json.Unmarshal(letThrough, &m) == nil && m != nil {
		if existing, _ := m["outbound_event_id"].(string); strings.TrimSpace(existing) == eventID {
			return letThrough
		}
		m["outbound_event_id"] = eventID
		if b, err := json.Marshal(m); err == nil {
			return b
		}
	}
	return letThrough
}

func resolveSentAsUserEventID(s SentAsUser) string {
	if norm := s.OutboundEventID.Normalize(); norm != "" {
		return string(norm)
	}
	if raw := strings.TrimSpace(cleanJSONBString(string(s.OutboundEventID))); raw != "" {
		return raw
	}
	if len(s.LetThrough) == 0 {
		return ""
	}
	var lt struct {
		EventID string `json:"outbound_event_id"`
	}
	if json.Unmarshal(s.LetThrough, &lt) != nil {
		return ""
	}
	if norm := connectorwire.OutboundEventID(lt.EventID).Normalize(); norm != "" {
		return string(norm)
	}
	return strings.TrimSpace(cleanJSONBString(lt.EventID))
}

func isSentAsUserPending(letThrough []byte) bool {
	if len(letThrough) == 0 {
		return false
	}
	var lt struct {
		Outcome string `json:"outcome"`
	}
	if json.Unmarshal(letThrough, &lt) != nil {
		return false
	}
	return strings.TrimSpace(lt.Outcome) == string(connectorwire.SendFactOutcomePending)
}

// nullableAuthored is a row's authored column (#28305): NULL when unset, an error for a value this side does not know.
// The column has no CHECK (the N-1 gap rules), so this is what holds it.
func nullableAuthored(v proto.SentAuthored) (any, error) {
	if v == "" {
		return nil, nil
	}
	if !v.Valid() {
		return nil, fmt.Errorf("sent_as_user: invalid authored %q", v)
	}
	return string(v), nil
}

// nullableToneCard is a row's tone_card column (#28305): NULL when unset, an error for an id the ledger cannot keep.
func nullableToneCard(v proto.ToneCardID) (any, error) {
	if v == "" {
		return nil, nil
	}
	if !v.Valid() {
		return nil, fmt.Errorf("sent_as_user: invalid tone_card %q", v)
	}
	return string(v), nil
}

// nullableToneCardVersion is a row's tone_card_version column (#28305): NULL when unset, an error for one the ledger
// cannot keep or one without its card (the column has no CHECK, so this is what holds it).
func nullableToneCardVersion(card proto.ToneCardID, v proto.ToneCardVersion) (any, error) {
	switch {
	case v == 0:
		return nil, nil
	case !v.Valid() || card == "":
		return nil, fmt.Errorf("sent_as_user: invalid tone_card_version %d (tone card %q)", v, card)
	}
	return int64(v), nil
}

func nullableOriginKind(v connectorwire.SentOriginKind) (any, error) {
	if v == "" {
		return nil, nil
	}
	if !v.Valid() {
		return nil, fmt.Errorf("sent_as_user: invalid origin_kind %q", v)
	}
	return string(v), nil
}

func nullableVoiceLang(v proto.VoiceLintLang) (any, error) {
	if v == "" {
		return nil, nil
	}
	if !v.Valid() {
		return nil, fmt.Errorf("sent_as_user: invalid lang %q", v)
	}
	return string(v), nil
}

func nullableVoiceTier(v connectorwire.VoiceTier) (any, error) {
	if v == "" {
		return nil, nil
	}
	if !v.Valid() {
		return nil, fmt.Errorf("sent_as_user: invalid voice_tier %q", v)
	}
	return string(v), nil
}

func nullableEditReason(v proto.VoiceLintEditReason) (any, error) {
	if v == "" {
		return nil, nil
	}
	if !v.Valid() {
		return nil, fmt.Errorf("sent_as_user: invalid edit_reason %q", v)
	}
	return string(v), nil
}

func cleanJSONBString(s string) string {
	return strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "")
}

func nullableLintHits(rep *proto.VoiceLintReport) (any, error) {
	if rep == nil {
		return nil, nil
	}
	clean := proto.VoiceLintReport{
		Lang: proto.VoiceLintLang(cleanJSONBString(string(rep.Lang))),
	}
	if len(rep.HardBlocks) > 0 {
		clean.HardBlocks = make([]proto.VoiceLintHardBlock, len(rep.HardBlocks))
		for i, hb := range rep.HardBlocks {
			clean.HardBlocks[i] = proto.VoiceLintHardBlock{
				Code:         proto.VoiceLintHardBlockCode(cleanJSONBString(string(hb.Code))),
				Msg:          cleanJSONBString(hb.Msg),
				SourceClause: cleanJSONBString(hb.SourceClause),
				OutClause:    cleanJSONBString(hb.OutClause),
			}
		}
	}
	if len(rep.SoftHints) > 0 {
		clean.SoftHints = make([]proto.VoiceLintSoftHint, len(rep.SoftHints))
		for i, sh := range rep.SoftHints {
			clean.SoftHints[i] = proto.VoiceLintSoftHint{
				Code: proto.VoiceLintSoftHintCode(cleanJSONBString(string(sh.Code))),
				Msg:  cleanJSONBString(sh.Msg),
			}
		}
	}
	if len(rep.AutoFixes) > 0 {
		clean.AutoFixes = make([]proto.VoiceAutoFixCode, len(rep.AutoFixes))
		for i, af := range rep.AutoFixes {
			clean.AutoFixes[i] = proto.VoiceAutoFixCode(cleanJSONBString(string(af)))
		}
	}
	if len(rep.Observations) > 0 {
		totals := make(map[proto.VoiceLintObservationCode]int, len(rep.Observations))
		for _, obs := range rep.Observations {
			code := proto.VoiceLintObservationCode(strings.TrimSpace(cleanJSONBString(string(obs.Code))))
			if !code.Valid() || obs.Count < 1 {
				continue
			}
			totals[code] += obs.Count
		}
		if len(totals) > 0 {
			clean.Observations = make([]proto.VoiceLintObservation, 0, len(totals))
			for code, count := range totals {
				clean.Observations = append(clean.Observations, proto.VoiceLintObservation{
					Code:  code,
					Count: count,
				})
			}
			sort.Slice(clean.Observations, func(i, j int) bool {
				return string(clean.Observations[i].Code) < string(clean.Observations[j].Code)
			})
		}
	}
	if clean.Lang == "" && len(clean.HardBlocks) == 0 && len(clean.SoftHints) == 0 && len(clean.AutoFixes) == 0 && len(clean.Observations) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(&clean)
	if err != nil {
		return nil, fmt.Errorf("sent_as_user: marshal lint_hits: %w", err)
	}
	return b, nil
}

func nullableSentText(raw string, maxBytes int) any {
	clean := strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(raw, "\x00", ""), ""))
	if clean == "" {
		return nil
	}
	if len(clean) > maxBytes {
		clean = clean[:maxBytes]
		for len(clean) > 0 && !utf8.ValidString(clean) {
			clean = clean[:len(clean)-1]
		}
	}
	if clean == "" {
		return nil
	}
	return clean
}

// SetSentAsUserOutcome completes a durable, pre-send audit attempt. A pending
// attempt after a crash deliberately says nothing about whether delivery occurred.
func (d *DB) SetSentAsUserOutcome(ctx context.Context, id int64, outcome string) error {
	return d.SetSentAsUserResult(ctx, id, outcome, "")
}

// SetSentAsUserResult completes a durable, pre-send audit attempt with its
// outcome and optional message_ref in a single update. A non-empty message_ref
// is written only while message_ref is still empty, so repeated updates never
// overwrite an already-recorded receipt and an empty ref leaves it untouched.
func (d *DB) SetSentAsUserResult(ctx context.Context, id int64, outcome, messageRef string) error {
	return d.SetSentAsUserSettlement(ctx, id, outcome, messageRef, "", nil)
}

const (
	sentAsUserActionMaxBytes = 200
	sentAsUserTargetMaxKeys  = 16
	sentAsUserTargetKeyMax   = 64
	sentAsUserTargetValMax   = 200
)

// SetSentAsUserSettlement completes a durable, pre-send audit attempt with its
// outcome, optional message_ref, optional recall action, and optional target
// metadata merged into the existing JSONB target object in one atomic update.
// Once a row leaves 'pending', outcome, settled_seq, message_ref, action, and
// target never mutate again (strictly idempotent on replay).
func (d *DB) SetSentAsUserSettlement(ctx context.Context, id int64, outcome, messageRef, action string, targetMerge map[string]string) error {
	_, _, err := d.SetSentAsUserSettlementSeq(ctx, id, outcome, messageRef, action, targetMerge)
	return err
}

// SetSentAsUserSettlementSeq atomically transitions a pending sent_as_user row to
// a terminal outcome, allocating settled_seq strictly monotonically from
// sent_as_user_id_seq at settlement time. Replays after leaving 'pending' return
// the existing settled_seq with transitioned=false without mutating the row or
// advancing the sequence. Non-terminal or unknown outcome values are rejected.
func (d *DB) SetSentAsUserSettlementSeq(ctx context.Context, id int64, outcome, messageRef, action string, targetMerge map[string]string) (settledSeq int64, transitioned bool, err error) {
	parsedOutcome := connectorwire.SendFactOutcome(strings.TrimSpace(outcome))
	if !parsedOutcome.Terminal() {
		return 0, false, fmt.Errorf("sent_as_user: non-terminal or invalid settlement outcome %q", outcome)
	}
	outcome = string(parsedOutcome)
	ref := proto.CleanMessageRef(messageRef)
	act := cleanSentAsUserRecallAction(action)
	mergeJSON := cleanSentAsUserTargetMerge(targetMerge)
	err = d.pool.QueryRow(ctx, `UPDATE sent_as_user
		SET let_through = let_through || jsonb_build_object('outcome', $2::text),
			settled_seq = CASE
				WHEN settled_seq IS NULL
				THEN nextval(pg_get_serial_sequence('sent_as_user', 'id'))
				ELSE settled_seq
			END,
			message_ref = CASE WHEN $3 <> '' AND message_ref = '' THEN $3 ELSE message_ref END,
			action = CASE WHEN $4 <> '' THEN $4 ELSE action END,
			target = CASE WHEN $5::jsonb <> '{}'::jsonb THEN $5::jsonb || target ELSE target END
		WHERE id = $1
		  AND let_through->>'outcome' = 'pending'
		RETURNING COALESCE(settled_seq, id)`, id, outcome, ref, act, mergeJSON).Scan(&settledSeq)
	if err == nil {
		return settledSeq, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, err
	}
	err = d.pool.QueryRow(ctx, `SELECT COALESCE(settled_seq, id) FROM sent_as_user WHERE id = $1`, id).Scan(&settledSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return settledSeq, false, nil
}

// ReconcilePendingSentAsUser atomically transitions a pending sent_as_user row to
// outcome_unknown (allocating settled_seq) and, in the same transaction when the
// row actually transitions, moves its associated sent_messages claim from 'sending'
// to 'unknown' (never altering an already-'delivered' claim).
func (d *DB) ReconcilePendingSentAsUser(ctx context.Context, id int64, claimKey string) (settledSeq int64, transitioned bool, err error) {
	err = d.fencedWriteTx(ctx, "sent_messages", func(ctx context.Context, tx pgx.Tx) error {
		qErr := tx.QueryRow(ctx, `UPDATE sent_as_user
			SET let_through = let_through || jsonb_build_object('outcome', $2::text),
				settled_seq = CASE
					WHEN settled_seq IS NULL
					THEN nextval(pg_get_serial_sequence('sent_as_user', 'id'))
					ELSE settled_seq
				END
			WHERE id = $1
			  AND let_through->>'outcome' = 'pending'
			RETURNING COALESCE(settled_seq, id)`, id, string(connectorwire.SendFactOutcomeOutcomeUnknown)).Scan(&settledSeq)
		if errors.Is(qErr, pgx.ErrNoRows) {
			qErr = tx.QueryRow(ctx, `SELECT COALESCE(settled_seq, id) FROM sent_as_user WHERE id = $1`, id).Scan(&settledSeq)
			if errors.Is(qErr, pgx.ErrNoRows) {
				return nil
			}
			return qErr
		}
		if qErr != nil {
			return qErr
		}
		if ck := strings.TrimSpace(claimKey); ck != "" {
			if _, err := tx.Exec(ctx, `UPDATE sent_messages SET state = $2 WHERE client_msg_id = $1 AND state = $3`, ck, SendStateUnknown, SendStateSending); err != nil {
				return err
			}
		}
		transitioned = true
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	return settledSeq, transitioned, nil
}

func isUnsafeSentAsUserBidi(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069)
}

func cleanSentAsUserRecallAction(raw string) string {
	val := strings.TrimSpace(raw)
	if val == "" || len(val) > sentAsUserActionMaxBytes {
		return ""
	}
	for i := 0; i < len(val); i++ {
		ch := val[i]
		ok := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') ||
			ch == '.' || ch == '_' || ch == ':' || ch == '-'
		if !ok {
			return ""
		}
	}
	return val
}

func isReservedSentAsUserTargetKey(key string) bool {
	switch strings.ToLower(key) {
	case "command", "chat", "identity", "connector", "chat_scope",
		"account_scope", "target_kind", "reply_to", "reply_in_thread", "thread_id":
		return true
	default:
		return false
	}
}

// MergeSentAsUserTargetAddOnly applies the exact same reserved-key filtering and
// add-only JSONB merge semantics ($merge || existing) used in Postgres settlement.
func MergeSentAsUserTargetAddOnly(existing json.RawMessage, targetMerge map[string]string) json.RawMessage {
	if len(targetMerge) == 0 {
		return existing
	}
	cleanBytes := cleanSentAsUserTargetMerge(targetMerge)
	if bytes.Equal(cleanBytes, []byte(`{}`)) {
		return existing
	}
	var merged map[string]any
	if err := json.Unmarshal(cleanBytes, &merged); err != nil || len(merged) == 0 {
		return existing
	}
	orig := map[string]any{}
	if len(existing) > 0 {
		_ = json.Unmarshal(existing, &orig)
	}
	for k, v := range orig {
		merged[k] = v
	}
	b, err := json.Marshal(merged)
	if err != nil {
		return existing
	}
	return b
}

func cleanSentAsUserToken(raw string, maxBytes int) string {
	val := strings.TrimSpace(raw)
	if val == "" || len(val) > maxBytes || !utf8.ValidString(val) {
		return ""
	}
	for _, r := range val {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 || isUnsafeSentAsUserBidi(r) {
			return ""
		}
	}
	return val
}

func cleanSentAsUserTargetMerge(in map[string]string) []byte {
	if len(in) == 0 {
		return []byte(`{}`)
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	clean := make(map[string]string, min(len(keys), sentAsUserTargetMaxKeys))
	for _, k := range keys {
		if len(clean) >= sentAsUserTargetMaxKeys {
			break
		}
		ck := cleanSentAsUserToken(k, sentAsUserTargetKeyMax)
		if ck == "" || isReservedSentAsUserTargetKey(ck) {
			continue
		}
		cv := cleanSentAsUserToken(in[k], sentAsUserTargetValMax)
		if cv == "" {
			continue
		}
		clean[ck] = cv
	}
	if len(clean) == 0 {
		return []byte(`{}`)
	}
	b, err := json.Marshal(clean)
	if err != nil {
		return []byte(`{}`)
	}
	return b
}

func objectOrEmpty(raw json.RawMessage) []byte {
	if len(raw) == 0 {
		return []byte(`{}`)
	}
	return raw
}

// sentAsUserColumns are a row's columns in the order scanSentAsUser reads them.
const sentAsUserColumns = `id, at, connector, action, target, text, summary, origin, let_through, message_ref, recalled_at, origin_kind, node_id, lang, voice_tier, pipeline_version, lint_hits, edit_reason, authored, tone_card, tone_card_version, settled_seq, outbound_event_id`

func scanSentAsUser(r pgx.Row) (SentAsUser, error) {
	var s SentAsUser
	var target, origin, through, lintHits []byte
	var originKind, nodeID, lang, voiceTier, pipelineVersion, editReason, authored, toneCard, eventID *string
	var toneCardVersion, settledSeq *int64
	err := r.Scan(
		&s.ID, &s.At, &s.Connector, &s.Action, &target, &s.Text, &s.Summary, &origin, &through, &s.MessageRef, &s.RecalledAt,
		&originKind, &nodeID, &lang, &voiceTier, &pipelineVersion, &lintHits, &editReason, &authored, &toneCard, &toneCardVersion,
		&settledSeq, &eventID,
	)
	if err != nil {
		return s, err
	}
	s.Target, s.Origin, s.LetThrough = target, origin, through
	if originKind != nil {
		s.OriginKind = connectorwire.SentOriginKind(*originKind)
	}
	if nodeID != nil {
		s.NodeID = wireids.MachineID(*nodeID)
	}
	if lang != nil {
		s.Lang = proto.VoiceLintLang(*lang)
	}
	if voiceTier != nil {
		s.VoiceTier = connectorwire.VoiceTier(*voiceTier)
	}
	if pipelineVersion != nil {
		s.PipelineVersion = *pipelineVersion
	}
	if trimmed := bytes.TrimSpace(lintHits); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		var rep proto.VoiceLintReport
		if json.Unmarshal(trimmed, &rep) == nil &&
			(rep.Lang != "" || len(rep.HardBlocks) > 0 || len(rep.SoftHints) > 0 || len(rep.AutoFixes) > 0 || len(rep.Observations) > 0) {
			s.LintHits = &rep
		}
	}
	if editReason != nil {
		s.EditReason = proto.VoiceLintEditReason(*editReason)
	}
	if authored != nil {
		s.Authored = proto.SentAuthored(*authored)
	}
	if toneCard != nil {
		s.ToneCard = proto.ToneCardID(*toneCard)
	}
	if toneCardVersion != nil {
		s.ToneCardVersion = proto.ToneCardVersion(*toneCardVersion)
	}
	if settledSeq != nil {
		s.SettledSeq = *settledSeq
	}
	if eventID != nil {
		s.OutboundEventID = connectorwire.OutboundEventID(*eventID)
	}
	return s, nil
}

// SentAsUsers are the ledger's rows newest first (by id): those before the id before (0: from the newest), at most
// limit (SentAsUserDefault when below 1, at most SentAsUserMost), of connector when it is set. next is the id to ask
// for the page after this one (before = next), 0 when this is the last.
func (d *DB) SentAsUsers(ctx context.Context, before int64, limit int, connector string) (rows []SentAsUser, next int64, err error) {
	if limit < 1 {
		limit = SentAsUserDefault
	}
	limit = min(limit, SentAsUserMost)
	res, err := d.pool.Query(ctx, `SELECT `+sentAsUserColumns+`
		FROM sent_as_user WHERE ($1::bigint = 0 OR id < $1::bigint) AND ($2 = '' OR connector = $2) ORDER BY id DESC LIMIT $3`,
		before, connector, limit+1)
	if err != nil {
		return nil, 0, err
	}
	rows, err = pgx.CollectRows(res, func(r pgx.CollectableRow) (SentAsUser, error) { return scanSentAsUser(r) })
	if err != nil {
		return nil, 0, err
	}
	if len(rows) > limit {
		rows = rows[:limit]
		next = rows[limit-1].ID
	}
	return rows, next, nil
}

const sentAsUsersForArchiveSQL = `SELECT ` + sentAsUserColumns + ` FROM sent_as_user
	WHERE connector = $1 AND at >= $2 AND at < $3 ORDER BY at, id`

// SentAsUsersForInteractions returns ledger rows whose approved card interaction is one of ids, newest first. The
// 24-hour caller window uses sent_as_user_at; the JSON interaction id then filters the candidate rows exactly.
func (d *DB) SentAsUsersForInteractions(ctx context.Context, ids []string, since time.Time) ([]SentAsUser, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	res, err := d.pool.Query(ctx, `SELECT `+sentAsUserColumns+`
		FROM sent_as_user
		WHERE at >= $1
		  AND let_through->>'interaction_id' = ANY($2)
		ORDER BY id DESC`, since, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(res, func(r pgx.CollectableRow) (SentAsUser, error) { return scanSentAsUser(r) })
}

// SentAsUsersForArchive reads one connector's ledger in [since, until), oldest first.
// Archive matching needs every candidate, including recalled messages still present in the archive;
// the settings page's pagination limit does not apply here.
func (d *DB) SentAsUsersForArchive(ctx context.Context, connector string, since, until time.Time) ([]SentAsUser, error) {
	rows, err := d.pool.Query(ctx, sentAsUsersForArchiveSQL, connector, since, until)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SentAsUser, error) { return scanSentAsUser(r) })
}

// HasSentAsUserMessage checks the exact source receipt, including recalled
// messages. Text or an approximately matching timestamp is insufficient.
func (d *DB) HasSentAsUserMessage(ctx context.Context, messageRef string, since time.Time) (bool, error) {
	var found bool
	err := d.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM sent_as_user WHERE at >= $2 AND message_ref = $1
	)`, messageRef, since).Scan(&found)
	return found, err
}

// PruneSentAsUser deletes every row written before before and says how many there were.
func (d *DB) PruneSentAsUser(ctx context.Context, before time.Time) (int64, error) {
	tag, err := d.pool.Exec(ctx, `DELETE FROM sent_as_user WHERE at < $1`, before)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// SentAsUserByID is the row with the id id; ok is false when there is none.
func (d *DB) SentAsUserByID(ctx context.Context, id int64) (row SentAsUser, ok bool, err error) {
	row, err = scanSentAsUser(d.pool.QueryRow(ctx, `SELECT `+sentAsUserColumns+` FROM sent_as_user WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return SentAsUser{}, false, nil
	}
	return row, err == nil, err
}

// MarkSentAsUserRecalled sets recalled_at of the row with the id id to at and says whether it did: not when the row is
// gone, or was marked before (the first time stays, whoever asks again).
func (d *DB) MarkSentAsUserRecalled(ctx context.Context, id int64, at time.Time) (bool, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE sent_as_user SET recalled_at = $2 WHERE id = $1 AND recalled_at IS NULL`, id, at)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// PendingSentAsUsers returns rows currently in let_through.outcome = 'pending',
// oldest first, using the partial sent_as_user_pending_id index.
func (d *DB) PendingSentAsUsers(ctx context.Context, limit int) ([]SentAsUser, error) {
	return d.PendingSentAsUsersAfter(ctx, 0, limit)
}

// PendingSentAsUsersAfter returns pending sent_as_user rows with id > afterID,
// oldest first, using the partial sent_as_user_pending_id index.
func (d *DB) PendingSentAsUsersAfter(ctx context.Context, afterID int64, limit int) ([]SentAsUser, error) {
	if limit <= 0 {
		limit = 500
	}
	if limit > 2000 {
		limit = 2000
	}
	rows, err := d.pool.Query(ctx, `SELECT `+sentAsUserColumns+`
		FROM sent_as_user
		WHERE let_through->>'outcome' = 'pending'
		  AND id > $1
		ORDER BY id ASC
		LIMIT $2`, afterID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SentAsUser, error) { return scanSentAsUser(r) })
}

// CurrentSentAsUserSeq returns the authoritative monotonic sequence watermark across
// all committed non-pending sent_as_user rows (COALESCE(settled_seq, id)), or 0 when
// none exist. Both branches are backed by partial indexes (sent_as_user_settled_seq
// and sent_as_user_legacy_settled_id).
//
// MVCC concurrency boundary for PR 6 consumers: Postgres nextval() allocates
// settled_seq monotonically across concurrent transactions, but an MVCC snapshot
// only observes already-committed rows. A concurrent settlement whose sequence S
// was allocated before this query may commit slightly afterward with S <= watermark.
// Callers snapshotting draft.seq MUST pair watermark comparisons with authoritative
// target-scoped QuerySendFacts / TargetWatermark re-checks at confirmation time.
func (d *DB) CurrentSentAsUserSeq(ctx context.Context) (int64, error) {
	var seq int64
	err := d.pool.QueryRow(ctx, `SELECT GREATEST(
		COALESCE((SELECT MAX(settled_seq) FROM sent_as_user WHERE settled_seq IS NOT NULL), 0),
		COALESCE((SELECT MAX(id) FROM sent_as_user WHERE settled_seq IS NULL AND COALESCE(let_through->>'outcome', '') <> 'pending'), 0)
	)`).Scan(&seq)
	return seq, err
}

// SendFactTargetFilter matches one scoped connector target (and optional thread) in QuerySendFacts.
// When AllowDefaultAccount is true (set only for explicitly aliased cross-connector peer targets
// when AccountScope is a non-default account), rows on that single-account peer connector with
// empty or 'default' account_scope also match (while rows with any other explicit account never do).
type SendFactTargetFilter struct {
	Connector           string
	Target              string
	Thread              string
	AccountScope        string
	AllowDefaultAccount bool
}

// SendFactQuery parameterizes authoritative Postgres reads over sent_as_user.
type SendFactQuery struct {
	Targets         []SendFactTargetFilter
	AccountScope    string
	TargetKind      connectorwire.TargetKind
	Since           time.Time
	Until           time.Time
	AfterSettledSeq int64
	AfterRowID      int64
	DeliveredOnly   bool
	IncludePending  bool
	ExcludeRecalled bool
	NewestFirst     bool
	Limit           int
}

const sendFactRowAccountExpr = `COALESCE(NULLIF(target->>'account_scope', ''), NULLIF(target->>'account_id', ''), NULLIF(target->>'account', ''), '')`

func buildSendFactWhere(filter SendFactQuery) (string, []any, error) {
	var clauses []string
	var args []any
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if filter.DeliveredOnly {
		clauses = append(clauses, `COALESCE(let_through->>'outcome', '') IN ('', 'sent', 'already_delivered')`)
	} else if !filter.IncludePending {
		clauses = append(clauses, `COALESCE(let_through->>'outcome', '') <> 'pending'`)
	}
	if filter.ExcludeRecalled {
		clauses = append(clauses, `recalled_at IS NULL`)
	}
	if !filter.Since.IsZero() {
		clauses = append(clauses, `at >= `+addArg(filter.Since))
	}
	if !filter.Until.IsZero() {
		clauses = append(clauses, `at < `+addArg(filter.Until))
	}
	if filter.AfterSettledSeq > 0 || filter.AfterRowID > 0 {
		afterSeq := max(filter.AfterSettledSeq, 0)
		seqArg := addArg(afterSeq)
		clauses = append(clauses, `COALESCE(let_through->>'outcome', '') <> 'pending'`)
		if filter.AfterRowID > 0 {
			idArg := addArg(filter.AfterRowID)
			clauses = append(clauses, `((settled_seq IS NOT NULL AND settled_seq >= `+seqArg+` AND (settled_seq > `+seqArg+` OR id > `+idArg+`)) OR (settled_seq IS NULL AND id >= `+seqArg+` AND (id > `+seqArg+` OR id > `+idArg+`)))`)
		} else {
			clauses = append(clauses, `((settled_seq IS NOT NULL AND settled_seq > `+seqArg+`) OR (settled_seq IS NULL AND id > `+seqArg+`))`)
		}
	}
	if filter.TargetKind.Valid() {
		switch filter.TargetKind {
		case connectorwire.TargetKindGroup:
			clauses = append(clauses, `(target->>'target_kind' = 'group' OR (COALESCE(target->>'target_kind', '') = '' AND target->>'chat_scope' = 'group'))`)
		case connectorwire.TargetKindUserP2P:
			clauses = append(clauses, `(target->>'target_kind' = 'user_p2p' OR (COALESCE(target->>'target_kind', '') = '' AND target->>'chat_scope' = 'owner_dm'))`)
		case connectorwire.TargetKindBotP2P:
			clauses = append(clauses, `(target->>'target_kind' = 'bot_p2p' OR (COALESCE(target->>'target_kind', '') = '' AND target->>'chat_scope' = 'bot_dm'))`)
		}
	}
	acct := strings.TrimSpace(filter.AccountScope)
	if len(filter.Targets) > 0 {
		var targetOrs []string
		for _, t := range filter.Targets {
			c := strings.TrimSpace(t.Connector)
			tgt := strings.TrimSpace(t.Target)
			if c == "" || tgt == "" {
				return "", nil, ErrInvalidTargetAlias
			}
			var parts []string
			parts = append(parts, `connector = `+addArg(c))
			p := addArg(tgt)
			parts = append(parts, `(target->>'chat' = `+p+
				` OR target->>'resolved_target' = `+p+
				` OR target->>'conversation' = `+p+
				` OR target->>'ref' = `+p+
				` OR target->>'thread' = `+p+`)`)
			if th := strings.TrimSpace(t.Thread); th != "" {
				tp := addArg(th)
				parts = append(parts, `(target->>'thread_id' = `+tp+
					` OR (target->>'reply_in_thread' IN ('true', '1') AND target->>'reply_to' = `+tp+`))`)
			}
			targetAcct := strings.TrimSpace(t.AccountScope)
			if targetAcct == "" {
				targetAcct = acct
			}
			if targetAcct != "" {
				if t.AllowDefaultAccount {
					if targetAcct == "default" {
						parts = append(parts, sendFactRowAccountExpr+` IN ('', 'default')`)
					} else {
						parts = append(parts, `(`+sendFactRowAccountExpr+` = `+addArg(targetAcct)+` OR `+sendFactRowAccountExpr+` IN ('', 'default'))`)
					}
				} else {
					parts = append(parts, sendFactRowAccountExpr+` = `+addArg(targetAcct))
				}
			}
			targetOrs = append(targetOrs, `(`+strings.Join(parts, ` AND `)+`)`)
		}
		clauses = append(clauses, `(`+strings.Join(targetOrs, ` OR `)+`)`)
	} else if acct != "" {
		clauses = append(clauses, sendFactRowAccountExpr+` = `+addArg(acct))
	}
	if len(clauses) == 0 {
		return "TRUE", args, nil
	}
	return strings.Join(clauses, ` AND `), args, nil
}

// QuerySendFacts executes an authoritative Postgres query over sent_as_user ordered by
// monotonic COALESCE(settled_seq, id) ascending. When NewestFirst is true, Postgres selects
// the newest Limit rows (ORDER BY DESC) and this method reverses them back to ascending order.
func (d *DB) QuerySendFacts(ctx context.Context, filter SendFactQuery) ([]SentAsUser, error) {
	where, args, err := buildSendFactWhere(filter)
	if err != nil {
		return nil, err
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = SentAsUserMost
	}
	if limit > 1000 {
		limit = 1000
	}
	args = append(args, limit)
	order := `ORDER BY COALESCE(settled_seq, id) ASC, id ASC`
	if filter.NewestFirst {
		order = `ORDER BY COALESCE(settled_seq, id) DESC, id DESC`
	}
	sqlQuery := fmt.Sprintf(`SELECT %s FROM sent_as_user WHERE %s %s LIMIT $%d`,
		sentAsUserColumns, where, order, len(args))
	rows, err := d.pool.Query(ctx, sqlQuery, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (SentAsUser, error) { return scanSentAsUser(r) })
	if err != nil {
		return nil, err
	}
	if filter.NewestFirst && len(out) > 1 {
		slices.Reverse(out)
	}
	return out, nil
}

// SentAsUserWatermark returns the authoritative max(COALESCE(settled_seq, id)) across
// committed delivered sends matching filter (0 when none exist). See CurrentSentAsUserSeq
// for the MVCC concurrent-commit visibility boundary.
func (d *DB) SentAsUserWatermark(ctx context.Context, filter SendFactQuery) (int64, error) {
	filter.DeliveredOnly = true
	filter.IncludePending = false
	where, args, err := buildSendFactWhere(filter)
	if err != nil {
		return 0, err
	}
	var seq int64
	err = d.pool.QueryRow(ctx, `SELECT COALESCE(MAX(COALESCE(settled_seq, id)), 0) FROM sent_as_user WHERE `+where, args...).Scan(&seq)
	return seq, err
}
