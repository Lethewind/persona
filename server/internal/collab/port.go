package collab

import (
	"github.com/nwverse/persona/server/internal/collabport"
	"github.com/nwverse/persona/server/internal/collabwire"
)

// The stable outcome vocabulary lives in collabport so the manager root can
// errors.Is an engine failure without importing this package. These aliases keep
// every existing collab caller and the wrapped errors identical.
var (
	ErrNotFound            = collabport.ErrNotFound
	ErrDuplicateEntity     = collabport.ErrDuplicateEntity
	ErrInvalidInput        = collabport.ErrInvalidInput
	ErrInvalidPolicy       = collabport.ErrInvalidPolicy
	ErrInvalidTransition   = collabport.ErrInvalidTransition
	ErrNotGroupMember      = collabport.ErrNotGroupMember
	ErrUnauthorizedSpeaker = collabport.ErrUnauthorizedSpeaker
	ErrStaleTurnPermit     = collabport.ErrStaleTurnPermit
	ErrGuardrailTripped    = collabport.ErrGuardrailTripped
	ErrDispatchDenied      = collabport.ErrDispatchDenied
	ErrUnreachableMember   = collabport.ErrUnreachableMember
)

// The callback types are aliases (not new defined types) so *Engine satisfies
// collabport.Engine directly across the package boundary.
type EventListener = collabport.EventListener
type MessagingChangedSink = collabport.MessagingChangedSink

// portFactory adapts the concrete engine to the neutral collabport.Factory the
// extension manager consumes. It is registered by the composition root
// (internal/modules/all) and linked into the manager test binary.
type portFactory struct{}

// NewPortFactory returns the collab engine behind the collabport seam.
func NewPortFactory() collabport.EngineFactory { return portFactory{} }

func (portFactory) NewKVEngine(load collabport.KVLoader, save collabport.KVSaver, sink collabport.MessagingChangedSink) (collabport.Engine, error) {
	store, err := NewKVStore(load, save)
	if err != nil {
		return nil, err
	}
	return NewEngine(store, WithMessagingChangedSink(sink)), nil
}

func (portFactory) NewMemoryEngine(sink collabport.MessagingChangedSink) collabport.Engine {
	return NewEngine(NewMemoryStore(), WithMessagingChangedSink(sink))
}

func (portFactory) NewMessagingAdapter(engine collabport.Engine, ownerID collabwire.ParticipantID, ownerName string) collabport.MessagingAdapter {
	return NewMessagingAdapter(engine.(*Engine), WithOwnerParticipant(ownerID, ownerName))
}

func (portFactory) NewExecutor(engine collabport.Engine, transport collabport.TurnTransport, logf func(string, ...any)) collabport.Executor {
	return NewExecutor(engine.(*Engine), transport, logf)
}

var _ collabport.EngineFactory = portFactory{}
