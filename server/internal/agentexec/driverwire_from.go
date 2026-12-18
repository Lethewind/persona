package agentexec

import (
	"github.com/nwverse/persona/server/internal/proto"
)

// DriverDescriptorFromWire projects the additive runtime hello / driver.* wire
// DTO back onto the typed contract. It is the inverse of DriverDescriptor.ToWire
// for the fields both sides own; the node's identity arbitration (ticket vs
// ext namespace) is applied by the caller after this conversion. Unknown
// closed-enum tokens were already collapsed by proto's UnmarshalJSON; direct
// callers may additionally pass them through the Parse* helpers.
func DriverDescriptorFromWire(w *proto.DriverDescriptorWire) DriverDescriptor {
	if w == nil {
		return DriverDescriptor{}
	}
	d := DriverDescriptor{
		Version: w.Version,
		Identity: Identity{
			Family:    Family(w.Family),
			Protocol:  Protocol(w.Protocol),
			ExtID:     ExtensionID(w.ExtID),
			RuntimeID: RuntimeID(w.RuntimeID),
		},
		Presentation: Presentation{
			DisplayName: w.DisplayName,
			Aliases:     slicesClone(w.Aliases),
			SearchTerms: slicesClone(w.SearchTerms),
		},
		Vocabulary: Vocabulary{
			PermissionModes:             fromWireSlice(w.PermissionModes, func(m proto.DriverPermissionMode) PermissionMode { return PermissionMode(m) }),
			RefusesStartPermissionModes: w.RefusesStartPermissionModes,
			ChatPermissionModes:         fromWireSlice(w.ChatPermissionModes, func(m proto.DriverPermissionMode) PermissionMode { return PermissionMode(m) }),
			InboxPermissionModes:        fromWireSlice(w.InboxPermissionModes, func(m proto.DriverPermissionMode) PermissionMode { return PermissionMode(m) }),
			EffortLevels:                fromWireSlice(w.EffortLevels, func(e proto.DriverEffortLevel) EffortLevel { return EffortLevel(e) }),
			DefaultEffort:               EffortLevel(w.DefaultEffort),
			AllowAutoEffort:             w.AllowAutoEffort,
		},
		Uses:              Uses{},
		Dispatch:          DispatchCapabilities{},
		Runtime:           RuntimeProfile{},
		Behaviors:         SessionBehaviors{},
		Takeover:          TakeoverCapability{},
		OriginAttestation: OriginPolicy{},
		GuestIsolation:    w.GuestIsolation,
	}
	if w.Icon != nil {
		d.Presentation.Icon = IconRef{Kind: IconKind(w.Icon.Kind), Key: w.Icon.Key, Path: w.Icon.Path}
	}
	if w.Brand != nil {
		d.Presentation.Brand = Brand{Accent: w.Brand.Accent, Glyph: w.Brand.Glyph}
	}
	if w.ModeMapping != nil {
		d.Vocabulary.ModeMapping = ModeMapping{
			Permission: fromWireMap(w.ModeMapping.Permission, func(k proto.DriverPermissionMode) PermissionMode { return PermissionMode(k) }),
			Effort:     fromWireMap(w.ModeMapping.Effort, func(k proto.DriverEffortLevel) EffortLevel { return EffortLevel(k) }),
		}
	}
	if w.Uses != nil {
		u := w.Uses
		d.Uses = Uses{
			InteractiveSession: u.InteractiveSession,
			HostedAssistant:    u.HostedAssistant,
			ModelInvocation:    u.ModelInvocation,
			ModelDiscovery:     u.ModelDiscovery,
			HealthProbe:        u.HealthProbe,
			TerminalPane:       u.TerminalPane,
			ResumeSession:      u.ResumeSession,
		}
	}
	if w.Dispatch != nil {
		dp := w.Dispatch
		d.Dispatch = DispatchCapabilities{
			NativeInbox:           dp.NativeInbox,
			NativeReview:          dp.NativeReview,
			Companion:             dp.Companion,
			Headless:              dp.Headless,
			NeedsAssistantBackend: dp.NeedsAssistantBackend,
			ChatModes:             dp.ChatModes,
		}
	}
	if w.Runtime != nil {
		rt := w.Runtime
		d.Runtime = RuntimeProfile{
			WireProtocols:       slicesClone(rt.WireProtocols),
			EffortVia:           rt.EffortVia,
			LiveSwitch:          slicesClone(rt.LiveSwitch),
			ResumeAcrossChannel: rt.ResumeAcrossChannel,
			ModelFamilies:       slicesClone(rt.ModelFamilies),
			Managed:             rt.Managed,
		}
	}
	if w.Behaviors != nil {
		b := w.Behaviors
		d.Behaviors = SessionBehaviors{
			FirstMessageDirectStart: b.FirstMessageDirectStart,
			Rewind:                  b.Rewind,
			Fork:                    b.Fork,
			RunHere:                 b.RunHere,
			TerminalClaim:           b.TerminalClaim,
			TranscriptKinds:         fromWireSlice(b.TranscriptKinds, func(k proto.DriverTranscriptKind) TranscriptKind { return TranscriptKind(k) }),
			History:                 b.History,
			Checkpoint:              b.Checkpoint,
			Assistant:               b.Assistant,
			ModelRun:                b.ModelRun,
			ModelCatalog:            b.ModelCatalog,
			UsageReader:             b.UsageReader,
			HookInstall:             b.HookInstall,
		}
	}
	if w.Takeover != nil {
		d.Takeover = TakeoverCapability{Supported: w.Takeover.Supported, Kind: TakeoverKind(w.Takeover.Kind)}
	}
	if w.OriginAttestation != nil {
		d.OriginAttestation = OriginPolicy{InboxPolicy: w.OriginAttestation.InboxPolicy, Attestation: OriginAttestationKind(w.OriginAttestation.Attestation)}
	}
	if w.Package != nil {
		d.Package = &PackageRef{Kind: PackageKind(w.Package.Kind), Name: w.Package.Name, Version: w.Package.Version, Path: w.Package.Path}
	}
	return d
}

func fromWireSlice[E any, D any](in []E, conv func(E) D) []D {
	if len(in) == 0 {
		return nil
	}
	out := make([]D, len(in))
	for i, v := range in {
		out[i] = conv(v)
	}
	return out
}

func fromWireMap[K comparable, V comparable](in map[K]string, conv func(K) V) map[V]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[V]string, len(in))
	for k, v := range in {
		out[conv(k)] = v
	}
	return out
}
