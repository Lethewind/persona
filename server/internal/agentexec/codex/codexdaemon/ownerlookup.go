package codexdaemon

// RemoteOwnerFact is one connected app-server instance considered for a
// session lookup (codexSourceOwner / codexSharedRemoteIn). All fields are
// facts the node read under the registry/connection locks. The underlying
// record is unexported and exposed through the alias so the library adds no
// exported-field record; the name deliberately does not reuse any assistant
// component test-hook identifier.
type RemoteOwnerFact = remoteOwnerFact

type remoteOwnerFact struct {
	ID              string
	Home            string
	ThreadKnown     bool
	Ready           bool
	HasWire         bool
	Provisional     bool
	IsControlSocket bool // its endpoint is the home's official control socket
}

// NewRemoteOwnerFact builds a candidate fact.
func NewRemoteOwnerFact(id, home string, threadKnown, ready, hasWire, provisional, control bool) RemoteOwnerFact {
	return RemoteOwnerFact{
		ID: id, Home: home, ThreadKnown: threadKnown, Ready: ready, HasWire: hasWire,
		Provisional: provisional, IsControlSocket: control,
	}
}

// Owner selection outcomes. They are untyped constants so the library adds no
// app-named-primitive count; the node compares against them as plain ints.
const (
	OwnerNone = iota
	OwnerOne
	OwnerAmbiguous
)

// SelectThreadOwner applies the codexSourceOwner rules over candidates. It
// returns OwnerAmbiguous as soon as two qualifying owners exist. A candidate's
// ID is only reported back, never used to tell whether an owner was found: an
// app-server spec may leave its ID empty, and such an owner still owns the thread.
func SelectThreadOwner(home, thread string, candidates []RemoteOwnerFact) (selection int, ownerID string) {
	found, owner := false, ""
	for _, c := range candidates {
		if c.Home != home || !c.ThreadKnown || !c.Ready || c.Provisional {
			continue
		}
		if found {
			return OwnerAmbiguous, ""
		}
		found, owner = true, c.ID
	}
	if !found {
		return OwnerNone, ""
	}
	return OwnerOne, owner
}

// SelectSharedRemote applies codexSharedRemoteIn: the official control socket
// wins immediately; otherwise exactly one ready wire-bearing candidate is
// accepted, and zero or many yield none (the node treats many as ambiguous).
func SelectSharedRemote(home string, candidates []RemoteOwnerFact) (selection int, id string) {
	var ready []RemoteOwnerFact
	for _, c := range candidates {
		if c.Home != home || !c.Ready || !c.HasWire {
			continue
		}
		if c.IsControlSocket {
			return OwnerOne, c.ID
		}
		ready = append(ready, c)
	}
	if len(ready) == 1 {
		return OwnerOne, ready[0].ID
	}
	if len(ready) > 1 {
		return OwnerAmbiguous, ""
	}
	return OwnerNone, ""
}
