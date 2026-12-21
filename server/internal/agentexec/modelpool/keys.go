package modelpool

import (
	"crypto/sha256"
	"slices"
)

// ProcKey is the process a warm worker is: the launcher it runs and, for a managed launcher, a SHA-256 fingerprint
// of the channel connection it was started with (provider, base URL, key, headers, proxy, environment). It keys the
// pool. Secrets enter it only through the hash, so its string form never carries a key. A native sign-in has the zero
// channel; its sign-in stamps are in WarmKey.
type ProcKey struct {
	launcherKey string
	channel     [32]byte
}

// NewProcKey builds a process key.
func NewProcKey(launcherKey string, channel [32]byte) ProcKey {
	return ProcKey{launcherKey: launcherKey, channel: channel}
}

// LauncherKey is the launcher identity the key was built for.
func (k ProcKey) LauncherKey() string { return k.launcherKey }

// Channel is the fingerprint of the managed channel connection (zero for native sign-in).
func (k ProcKey) Channel() [32]byte { return k.channel }

// WarmKey is everything a warm worker was started with. A worker is reused only for an equal key; a request whose
// process key matches but whose sign-in, settings, or data root changed replaces that worker.
type WarmKey struct {
	proc         ProcKey
	provider     string // "gemini" or "" (agy's own sign-in); also hashed into proc.channel
	settingsHash [32]byte
	signInStamp  string // canonical sign-in identity across token file and macOS keychain
	realDataRoot string
}

// NewWarmKey builds a warm key.
func NewWarmKey(proc ProcKey, provider string, settingsHash [32]byte, signInStamp, realDataRoot string) WarmKey {
	return WarmKey{
		proc:         proc,
		provider:     provider,
		settingsHash: settingsHash,
		signInStamp:  signInStamp,
		realDataRoot: realDataRoot,
	}
}

// Proc is the process key.
func (k WarmKey) Proc() ProcKey { return k.proc }

// Provider is the managed provider ("gemini") or "" for the launcher's own sign-in.
func (k WarmKey) Provider() string { return k.provider }

// SettingsHash fingerprints the isolated settings.json.
func (k WarmKey) SettingsHash() [32]byte { return k.settingsHash }

// SignInStamp is the canonical sign-in identity.
func (k WarmKey) SignInStamp() string { return k.signInStamp }

// RealDataRoot is the launcher's effective data root.
func (k WarmKey) RealDataRoot() string { return k.realDataRoot }

// Launch is how a worker for a key is started: its isolated settings.json, source home (for macOS keychains), and,
// for a managed launcher, the channel environment its process gets (nil for a native launcher).
type Launch struct {
	settingsJSON []byte
	managedEnv   []string
	sourceHome   string
	profileID    string
	profileBin   string
}

// NewLaunch builds a start description.
func NewLaunch(settingsJSON []byte, managedEnv []string, sourceHome, profileID, profileBin string) Launch {
	return Launch{
		settingsJSON: settingsJSON,
		managedEnv:   managedEnv,
		sourceHome:   sourceHome,
		profileID:    profileID,
		profileBin:   profileBin,
	}
}

// SettingsJSON is the isolated settings.json bytes.
func (l Launch) SettingsJSON() []byte { return l.settingsJSON }

// ManagedEnv is the channel environment for a managed launcher (nil for native sign-in).
func (l Launch) ManagedEnv() []string { return l.managedEnv }

// SourceHome is the source home used for macOS keychain sign-in lookup.
func (l Launch) SourceHome() string { return l.sourceHome }

// ProfileID is the agy profile id, when launched through a profile.
func (l Launch) ProfileID() string { return l.profileID }

// ProfileBin is the profile-scoped binary, when set.
func (l Launch) ProfileBin() string { return l.profileBin }

// ChannelFingerprint is the SHA-256 of a managed launcher's channel: the provider, its environment for agy (base
// URL, key, proxy, its own environment; sorted) and its headers. Values enter only the hash.
func ChannelFingerprint(provider string, env []string, headers string) [32]byte {
	h := sha256.New()
	write := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	write("provider=" + provider)
	sorted := slices.Clone(env)
	slices.Sort(sorted)
	for _, kv := range sorted {
		write(kv)
	}
	write("headers=" + headers)
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}
