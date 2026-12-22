package hubapi

type Machine struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // local | ssh | tailcat | link
	Online   bool   `json:"online"`
	Error    string `json:"error,omitempty"`
	Hostname string `json:"hostname,omitempty"`
	// Transport is how the hub reaches it now: local | ssh | tailcat | link (empty while offline); Tailcat: it can be
	// reached over tailcat (an address is set); TailcatPath, over tailcat: direct (NAT traversal worked) | relay.
	Transport string `json:"transport,omitempty"`
}
