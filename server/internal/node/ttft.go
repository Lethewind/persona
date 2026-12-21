package node

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

type turnTTFTTracker struct {
	inner runtimeextras.TurnTTFTTracker
}

func (t *turnTTFTTracker) purgeConn(serial int, minGen uint64) {
	if t != nil {
		t.inner.PurgeConn(serial, minGen)
	}
}
func (t *turnTTFTTracker) arm(id string, startedAt time.Time, promptID string) {
	if t != nil {
		t.inner.Arm(id, startedAt, promptID)
	}
}
func (t *turnTTFTTracker) armOwned(id string, serial int, gen uint64, startedAt time.Time, promptID string) {
	if t != nil {
		t.inner.ArmOwned(id, serial, gen, startedAt, promptID)
	}
}
func (t *turnTTFTTracker) armIfUnarmed(id string, startedAt time.Time, promptID string) {
	if t != nil {
		t.inner.ArmIfUnarmed(id, startedAt, promptID)
	}
}
func (t *turnTTFTTracker) armIfUnarmedOwned(id string, serial int, gen uint64, startedAt time.Time, promptID string) {
	if t != nil {
		t.inner.ArmIfUnarmedOwned(id, serial, gen, startedAt, promptID)
	}
}
func (t *turnTTFTTracker) firstToken(id string, now time.Time, promptID string) (int64, bool) {
	return t.firstTokenOwned(id, 0, 0, now, promptID)
}
func (t *turnTTFTTracker) firstTokenOwned(id string, serial int, gen uint64, now time.Time, promptID string) (int64, bool) {
	if t == nil {
		return 0, false
	}
	return t.inner.FirstTokenOwned(id, serial, gen, now, promptID)
}
func (t *turnTTFTTracker) clearPending(id string) {
	if t != nil {
		t.inner.ClearPending(id)
	}
}
func (t *turnTTFTTracker) disarm(id string, startedAt time.Time) {
	t.disarmOwned(id, 0, 0, startedAt)
}
func (t *turnTTFTTracker) disarmOwned(id string, serial int, gen uint64, startedAt time.Time) {
	if t != nil {
		t.inner.DisarmOwned(id, serial, gen, startedAt)
	}
}
func (t *turnTTFTTracker) has(id string) bool { return t != nil && t.inner.Has(id) }
func (t *turnTTFTTracker) annotate(id string, items []proto.Item, allowBind bool) bool {
	return t != nil && t.inner.AnnotateIf(id, items, allowBind, nil)
}
func (t *turnTTFTTracker) annotateOwnedIf(id string, serial int, gen uint64, items []proto.Item, allowBind bool, allow func() bool) bool {
	return t != nil && t.inner.AnnotateOwnedIf(id, serial, gen, items, allowBind, allow)
}
func (t *turnTTFTTracker) mayAnnotateRawOwned(id string, serial int, gen uint64, raw json.RawMessage) bool {
	return t != nil && t.inner.MayAnnotateRawOwned(id, serial, gen, raw)
}
func (t *turnTTFTTracker) annotateRaw(id string, raw json.RawMessage, field string, allowBind bool) json.RawMessage {
	return t.annotateRawOwnedChecked(id, 0, 0, raw, field, allowBind, nil)
}
func (t *turnTTFTTracker) annotateRawOwnedChecked(id string, serial int, gen uint64, raw json.RawMessage, field string, allowBind bool, allow func() bool) json.RawMessage {
	if t == nil {
		return raw
	}
	return t.inner.AnnotateRawOwnedChecked(id, serial, gen, raw, field, allowBind, allow)
}
