package memorybridge

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

var (
	// ErrSpaceDenied is the single refusal for unknown, cross-space, guest,
	// background, non-owner and health-space requests. Callers map it to the
	// same not-found answer as a missing conversation so the check does not
	// reveal space state.
	ErrSpaceDenied = errors.New("memory bridge: space access denied")
	// ErrInvalidFork means the request has no usable current question.
	ErrInvalidFork = errors.New("memory bridge: current fork is too short")
	// ErrInvalidDecision means a conclusion lacks an authoritative identity or text.
	ErrInvalidDecision = errors.New("memory bridge: invalid discussion conclusion")
	// ErrInvalidTrigger means a caller asked for a trigger outside the delayed set.
	ErrInvalidTrigger = errors.New("memory bridge: unsupported feedback trigger")
	// ErrOwnerQuoteRequired keeps hub_verified provenance tied to an owner quote.
	ErrOwnerQuoteRequired = errors.New("memory bridge: verified owner feedback needs the owner's resolution text")
	// ErrAuditUnavailable means the durable receipt journal could not be read.
	ErrAuditUnavailable = errors.New("memory bridge: feedback receipt journal unavailable")
)

// SpaceGrant is an opaque authorization for one logical conversation in one
// track space. Only AuthorizeRead or AuthorizeSystemSpace constructs one, and
// Service rejects the zero value. Its fields never cross the package boundary.
type SpaceGrant struct {
	space          string
	domain         string
	conversationID string
	ownerPrivate   bool
	callerScene    wire.MemoryCallerScene
	valid          bool
}

// AuthorizeRead checks an interactive owner read. requestedSpace is the
// caller's optional space binding: nil when the caller leaves it out, and a
// pointer to the exact slug otherwise. space and domain come from the resolved
// logical conversation and its space profile, never from the request body.
func AuthorizeRead(requestedSpace *string, space, domain, conversationID string, known, ownerDevice, guest, background, outward bool) (SpaceGrant, error) {
	if !known || !ownerDevice || guest || background || strings.TrimSpace(conversationID) == "" {
		return SpaceGrant{}, ErrSpaceDenied
	}
	domain, ok := effectiveDomain(space, domain)
	if !ok {
		return SpaceGrant{}, ErrSpaceDenied
	}
	if requestedSpace != nil && strings.TrimSpace(*requestedSpace) != space {
		return SpaceGrant{}, ErrSpaceDenied
	}
	return SpaceGrant{
		space:          space,
		domain:         domain,
		conversationID: strings.TrimSpace(conversationID),
		ownerPrivate:   privateSpace(space, domain, guest, background, outward),
		callerScene:    callerSceneFor(space, domain, outward),
		valid:          true,
	}, nil
}

// AuthorizeSystemSpace checks a delayed platform trigger such as topic close or
// pre-compaction. There is no interactive device to authenticate, so guest and
// background conversations stay out; the caller must have resolved the
// conversation, its space profile and its outward-sharing state first.
func AuthorizeSystemSpace(space, domain, conversationID string, known, guest, background, outward bool) (SpaceGrant, error) {
	if !known || guest || background || strings.TrimSpace(conversationID) == "" {
		return SpaceGrant{}, ErrSpaceDenied
	}
	domain, ok := effectiveDomain(space, domain)
	if !ok {
		return SpaceGrant{}, ErrSpaceDenied
	}
	return SpaceGrant{
		space:          space,
		domain:         domain,
		conversationID: strings.TrimSpace(conversationID),
		ownerPrivate:   privateSpace(space, domain, guest, background, outward),
		callerScene:    callerSceneFor(space, domain, outward),
		valid:          true,
	}, nil
}

// effectiveDomain mirrors spaceprofileadapt.Context's defaults and applies the
// health double gate: the slug and the authoritative configured domain must
// both be non-health. Unknown future domains fail closed.
func effectiveDomain(space, domain string) (string, bool) {
	if blockedSpace(space) {
		return "", false
	}
	domain = strings.ToLower(strings.TrimSpace(domain))
	if domain == "" {
		switch spaceNorm := strings.ToLower(strings.TrimSpace(space)); spaceNorm {
		case "":
			domain = "general"
		case "health":
			domain = spaceNorm
		default:
			domain = "work"
		}
	}
	if blockedSpace(domain) {
		return "", false
	}
	switch domain {
	case "general", "work", "life":
		return domain, true
	default:
		return "", false
	}
}

// privateSpace limits life-domain recall to the owner's own main/life context.
// Named work spaces and outward-shared conversations never set the flag, even
// when the caller owns the device.
func privateSpace(space, domain string, guest, background, outward bool) bool {
	if guest || background || outward {
		return false
	}
	return space == "" || domain == "life"
}

func callerSceneFor(space, domain string, outward bool) wire.MemoryCallerScene {
	if outward {
		return wire.MemoryCallerSceneOutward
	}
	if space == "" {
		return wire.MemoryCallerSceneOwnerMain
	}
	if domain == "life" {
		return wire.MemoryCallerSceneOwnerPrivateSpace
	}
	return wire.MemoryCallerSceneWorkSpace
}

func blockedSpace(value string) bool {
	return strings.EqualFold(strings.TrimSpace(value), "health")
}
