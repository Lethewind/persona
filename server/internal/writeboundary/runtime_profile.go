package writeboundary

// RuntimeProfile is the write-boundary authority the Node injects into a runtime RPC. Fields are
// private so the domain rule treats this as a value built only through NewRuntimeProfile; the wire
// mapping lives in ApplyRuntimeProfile.
type RuntimeProfile struct {
	active     bool
	generation int64
	sandbox    []string
}

// NewRuntimeProfile builds the profile. An unverified policy (seed record, unfetched or invalidated
// snapshot) carries no generation, so a cold-restart companion cannot mistake a stale seed for
// fresh verified authority.
func NewRuntimeProfile(active, verified bool, generation int64, sandbox []string) RuntimeProfile {
	if !verified {
		generation = 0
	}
	return RuntimeProfile{active: active, generation: generation, sandbox: sandbox}
}

// Sandboxed reports whether the profile carries an active OS write sandbox prefix.
func (p RuntimeProfile) Sandboxed() bool { return p.active && len(p.sandbox) > 0 }

// ApplyRuntimeProfile merges the profile into one runtime RPC params map. The generation is sent
// only to runtimes advertising the write-profiles capability; the sandbox is sent whenever
// present because the active path already proved the older write-boundary capability.
func ApplyRuntimeProfile(params map[string]any, p RuntimeProfile, profilesSupported bool) {
	params["assistant_write_boundary"] = p.active
	if len(p.sandbox) > 0 {
		params["assistant_sandbox"] = p.sandbox
	}
	if profilesSupported && p.generation > 0 {
		params["assistant_write_generation"] = p.generation
	}
}
