package proto

import "slices"

// Equal reports whether two hardware video channel descriptors are the same: both absent, or the same version,
// codecs in the same order, permission, asked, x264 and installed helper. A helper that appears or goes, or changes
// what it can encode or which build it is, is a change the hub announces to the apps.
func (v *ScreenVideo) Equal(other *ScreenVideo) bool {
	if v == nil || other == nil {
		return v == other
	}
	return v.Version == other.Version && v.Permission == other.Permission && v.Asked == other.Asked &&
		v.X264 == other.X264 && slices.Equal(v.Codecs, other.Codecs) && v.helperEqual(other)
}

// helperEqual reports whether both descriptors carry the same helper identity: neither has one, or the same version,
// sha256 and owner. Without it a helper-only change compares equal and the apps keep a stale identity.
func (v *ScreenVideo) helperEqual(other *ScreenVideo) bool {
	if v.Helper == nil || other.Helper == nil {
		return v.Helper == other.Helper
	}
	return v.Helper.Version == other.Helper.Version && v.Helper.SHA256 == other.Helper.SHA256 &&
		v.Helper.Managed == other.Helper.Managed
}
