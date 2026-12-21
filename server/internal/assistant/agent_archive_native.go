package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/nativearchive"
	"github.com/nwverse/persona/server/internal/proto"
)

// Native archive bridge for the assistant root package (#7891, #88, internal/assistant/nativearchive).
type agentNativeBook = nativearchive.Book

const (
	deviceSessionArchive     = nativearchive.SessionArchive
	deviceSessionUnarchive   = nativearchive.SessionUnarchive
	nativeArchiveDone        = nativearchive.Done
	nativeArchivePending     = nativearchive.Pending
	nativeArchiveUnsupported = nativearchive.Unsupported
)

func (svc *Service) nativeArchives() *nativearchive.Component {
	return nativearchive.New(nativearchiveHost{svc}, &svc.agentNative)
}

func (svc *Service) nativeArchiveWanted(s proto.Session, archived bool) {
	svc.nativeArchives().Wanted(s, archived)
}

func (svc *Service) nativeArchiveAsked(key string) bool { return svc.nativeArchives().Asked(key) }

func (svc *Service) nativeArchiveAwaited(ctx context.Context, machine, session string) *proto.NativeArchive {
	return svc.nativeArchives().Awaited(ctx, machine, session)
}

func (svc *Service) nativeArchiveView(machine, session string) *proto.NativeArchive {
	return svc.nativeArchives().View(machine, session)
}

func (svc *Service) nativeArchivesListed(machine string) { svc.nativeArchives().Listed(machine) }

type nativearchiveHost struct{ s *Service }

var _ nativearchive.Host = nativearchiveHost{}

func (h nativearchiveHost) Store() Store { return h.s.archiveStore() }

func (h nativearchiveHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

func (h nativearchiveHost) NodeCall(ctx context.Context, machine, method string, params, out any) error {
	return h.s.nodeCall(ctx, machine, method, params, out)
}

// PhysicalSession reads the physical node's cached list (physicalDevices), without the logical devices' overlay.
func (h nativearchiveHost) PhysicalSession(machine, session string) (proto.Session, bool) {
	if d := h.s.logicalHistory().PhysicalDevices(); d != nil {
		return d.Session(machine, session)
	}
	return proto.Session{}, false
}

func (h nativearchiveHost) RecordSessionSeenAt(ctx context.Context, machine, session string, at time.Time) {
	recordSessionSeenAt(h.s, ctx, machine, session, at)
}

// PersonaArchives returns Persona's archive snapshot, loading from the store on a cold start; nil when unavailable.
func (h nativearchiveHost) PersonaArchives() nativearchive.PersonaArchives {
	if m := h.s.agentArchives.snapshot.Load(); m != nil {
		return loadedArchiveSnapshot{m: m, pub: &h.s.agentArchives.snapshot}
	}
	if h.s.archiveStore() == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentArchiveTimeout)
	defer cancel()
	if err := h.s.agentArchives.lock(ctx); err != nil {
		return nil
	}
	err := h.s.loadAgentArchivesLocked(ctx)
	h.s.agentArchives.unlock()
	if err != nil {
		return nil
	}
	m := h.s.agentArchives.snapshot.Load()
	if m == nil {
		return nil
	}
	return loadedArchiveSnapshot{m: m, pub: &h.s.agentArchives.snapshot}
}

// loadedArchiveSnapshot is one loaded snapshot of Persona's archive records as the native archive reads them. A nil m
// (no snapshot published yet) has no record.
type loadedArchiveSnapshot struct {
	m   *map[string]agentArchive
	pub *archiveread.Publication
}

func (r loadedArchiveSnapshot) Lookup(key string) (s proto.Session, archived, personaOnly, ok bool) {
	if r.m == nil {
		return proto.Session{}, false, false, false
	}
	defer r.pub.Read()()
	p, ok := (*r.m)[key]
	return p.Session, p.Archived, p.PersonaOnly() || (p.Archived && idleclose.RequiresRetirementToken(p.Session, p.Source)), ok
}
