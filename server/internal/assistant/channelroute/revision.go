package channelroute

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/channel"
)

// Revision hashes the saved routing choices. Translated labels, live status, recent conversations and
// effective routing hints can change independently of channel settings.
func Revision(v channel.View, version uint64, target *channel.Target, mode channel.ThreadMode, idleHours int, features map[string]bool) string {
	return revision(v, version, target, mode, idleHours, features, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil)
}

// RevisionWithPolicy hashes the legacy choices together with the additive orthogonal policy. When no policy was
// written it hashes the exact legacy payload, so unchanged configs keep the same revision.
func RevisionWithPolicy(v channel.View, version uint64, target *channel.Target, mode channel.ThreadMode, idleHours int, features map[string]bool, privatePolicy channel.PrivatePolicy, groupPolicy channel.GroupPolicy, overrides []channel.GroupOverride) string {
	if !PolicyActive(privatePolicy, groupPolicy, overrides) {
		return Revision(v, version, target, mode, idleHours, features)
	}
	return revision(v, version, target, mode, idleHours, features, privatePolicy, groupPolicy, SortOverrides(overrides))
}

func revision(v channel.View, version uint64, target *channel.Target, mode channel.ThreadMode, idleHours int, features map[string]bool, privatePolicy channel.PrivatePolicy, groupPolicy channel.GroupPolicy, overrides []channel.GroupOverride) string {
	if v.Source == channel.SourceBuiltin && v.Kind == channel.KindIM {
		target = v.Target
		features = make(map[string]bool, len(v.Features))
		for _, feature := range v.Features {
			features[feature.ID] = feature.On
		}
	} else if features == nil {
		features = channel.DefaultFeatures
	}
	if target != nil {
		saved := *target
		saved.Title = ""
		target = &saved
	}
	// All fields are JSON primitives and encoding/json sorts the feature map's keys. Overrides are sorted by chat id
	// before hashing so display order never changes the revision.
	var raw []byte
	if PolicyActive(privatePolicy, groupPolicy, overrides) {
		raw, _ = json.Marshal(struct {
			ID              string
			Version         uint64
			Enabled         bool
			Target          *channel.Target
			ThreadMode      channel.ThreadMode
			ThreadIdleHours int
			Features        map[string]bool
			PrivatePolicy   channel.PrivatePolicy
			GroupPolicy     channel.GroupPolicy
			GroupOverrides  []channel.GroupOverride
		}{v.ID, version, v.Enabled, target, mode, idleHours, features, privatePolicy, groupPolicy, overrides})
	} else {
		raw, _ = json.Marshal(struct {
			ID              string
			Version         uint64
			Enabled         bool
			Target          *channel.Target
			ThreadMode      channel.ThreadMode
			ThreadIdleHours int
			Features        map[string]bool
		}{v.ID, version, v.Enabled, target, mode, idleHours, features})
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
