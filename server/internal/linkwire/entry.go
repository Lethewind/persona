package linkwire

// Entry is a mesh member hub (an "entry hub") that can carry a computer's Persona Link to the hub when the computer
// cannot reach the hub directly (docs/operations/link.md "Entry hubs"). Persona Link opens an HTTP CONNECT through it
// to the hub's own TLS, which the member never terminates. The hub names its online public members in a computer's
// pairing link (via, via_fp) and in its endpoints updates.
type Entry struct {
	URL string `json:"url"` // https://host[:port]: the member's public TLS address
	// FP pins the member's TLS key (the base64url SHA-256 of its SubjectPublicKeyInfo); empty means the member is
	// checked against the system's CAs and its host name.
	FP string `json:"fp,omitempty"`
	// FPNext is the member's staged next TLS key pin during smooth rotation; omitted unless rotating.
	FPNext string `json:"fp_next,omitempty"`
}

// MaxEntries is how many entry hubs a hub names and a computer keeps.
const MaxEntries = 4

// TLSRotationState is the hub's dual-key SPKI TLS rotation lifecycle state.
type TLSRotationState string

const (
	TLSRotationIdle     TLSRotationState = "idle"
	TLSRotationPrepared TLSRotationState = "prepared"
)

// Valid reports whether s is a defined TLS rotation state.
func (s TLSRotationState) Valid() bool {
	return s == TLSRotationIdle || s == TLSRotationPrepared
}

// TLSRotationAction is one stage of the hub's SPKI TLS rotation workflow.
type TLSRotationAction string

const (
	TLSRotationPrepare TLSRotationAction = "prepare"
	TLSRotationCommit  TLSRotationAction = "commit"
	TLSRotationAbort   TLSRotationAction = "abort"
)

// Valid reports whether a is a defined TLS rotation action.
func (a TLSRotationAction) Valid() bool {
	return a == TLSRotationPrepare || a == TLSRotationCommit || a == TLSRotationAbort
}
