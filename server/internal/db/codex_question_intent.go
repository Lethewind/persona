package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// CodexQuestionIntent is private recovery state. The public resolution column
// is populated only when the native runtime has confirmed the actual answers.
type CodexQuestionIntent struct {
	Resolution          proto.Resolution `json:"resolution"`
	By                  string           `json:"by,omitempty"`
	At                  time.Time        `json:"at"`
	InterruptAuthorized bool             `json:"interrupt_authorized,omitempty"`
}

func (d *DB) SaveCodexQuestionIntent(ctx context.Context, ix proto.Interaction, intent *CodexQuestionIntent) error {
	if !ix.IsNativeCodexQuestion() {
		return errors.New("invalid native question")
	}
	raw, err := json.Marshal(intent)
	if err != nil {
		return err
	}
	indices, err := json.Marshal(ix.NativeQuestionIndices)
	if err != nil {
		return err
	}
	var affected int64
	err = d.fencedWrite(ctx, "interactions", func(ctx context.Context, q writerFenceQuerier) error {
		tag, err := q.Exec(ctx, `UPDATE interactions SET payload=CASE WHEN $5::jsonb='null'::jsonb THEN payload-'codex_question_intent'
        ELSE jsonb_set(payload,'{codex_question_intent}',$5::jsonb) END
        WHERE id=$1 AND machine_id=$2 AND session_id=$3 AND status='pending' AND payload->>'tool_use_id'=$6
        AND payload->'native_question_indices' = $7::jsonb
        AND CASE
            WHEN $5::jsonb='null'::jsonb THEN true
            WHEN $5::jsonb ? 'interrupt_authorized' THEN payload->'codex_question_intent' = ($5::jsonb - 'interrupt_authorized')
            ELSE NOT (payload ? 'codex_question_intent')
        END
        AND `+interactionOccurrenceTimeSQL("payload->>'created_at'")+` = `+interactionOccurrenceTimeSQL("$4::text"), ix.ID, ix.MachineID, ix.SessionID, ix.CreatedAt.Format(time.RFC3339Nano), raw, ix.ToolUseID, indices)
		if err != nil {
			return err
		}
		affected = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return err
	}
	if affected != 1 {
		return errors.New("native question submission was already taken or replaced")
	}
	return nil
}
