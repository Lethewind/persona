package wireids

// MachineID: A computer that runs a node, as the hub names it.
type MachineID string

// String returns the ID as it is on the wire.
func (v MachineID) String() string { return string(v) }

// SessionID: an Agent session, as its machine names it. Opaque: never parsed.
type SessionID string

// String returns the ID as it is on the wire.
func (v SessionID) String() string { return string(v) }

// DeviceID: A paired device: a phone, watch, Mac, web browser.
type DeviceID string

// String returns the ID as it is on the wire.
func (v DeviceID) String() string { return string(v) }
