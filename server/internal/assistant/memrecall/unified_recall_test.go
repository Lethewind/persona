package memrecall_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
)

type fakeRecallCaller struct {
	mu     sync.Mutex
	calls  []wire.MemoryRecallParams
	handle func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error)
}

func (f *fakeRecallCaller) MemoryRecall(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, params)
	h := f.handle
	f.mu.Unlock()
	if h != nil {
		return h(ctx, provider, params)
	}
	return wire.MemoryRecallResult{Items: []wire.MemoryRecallItem{}}, nil
}

func (f *fakeRecallCaller) snapshot() []wire.MemoryRecallParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]wire.MemoryRecallParams(nil), f.calls...)
}

func TestMemoryRecallEnabledSwitch(t *testing.T) {
	if memrecall.MemoryRecallEnabled(nil) {
		t.Fatal("nil getenv must keep memory.recall off")
	}
	cases := []struct {
		raw  string
		want bool
	}{
		{"", false},
		{"0", false},
		{"false", false},
		{"off", false},
		{"no", false},
		{"1", true},
		{"true", true},
		{"ON", true},
		{" yes ", true},
	}
	for _, tc := range cases {
		got := memrecall.MemoryRecallEnabled(func(k string) string {
			if k == memrecall.EnvMemoryRecall {
				return tc.raw
			}
			return ""
		})
		if got != tc.want {
			t.Errorf("MemoryRecallEnabled(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestIsOwnerPrivateSpaceStrictDefaults(t *testing.T) {
	ownerPrivate := memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	cases := []struct {
		name string
		in   memrecall.SpaceOwnership
		want bool
	}{
		{name: "zero value defaults false", in: memrecall.SpaceOwnership{}, want: false},
		{name: "owner main personal space", in: ownerPrivate, want: true},
		{name: "owner main empty domain", in: memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main"), want: true},
		{name: "owner explicit life space", in: memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true), want: true},
		{name: "owner life space supervisor", in: memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"), want: true},
		{name: "unclassified non-main space defaults false", in: memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true), want: false},
		{name: "owner leader outside work space is true", in: memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"), want: true},
		{name: "leader in named work space is false", in: memrecall.NewSpaceOwnership("team-alpha", "work").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"), want: false},
		{name: "task worker is false", in: memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("worker"), want: false},
		{name: "work-scoped main session is false", in: ownerPrivate.WithWorkScope(true), want: false},
		{name: "named work space is false", in: memrecall.NewSpaceOwnership("team-alpha", "work").WithOwnerPersonal(true).WithSpaceKnown(true), want: false},
		{name: "named workspace alias domain is false", in: memrecall.NewSpaceOwnership("team-alpha", "workspace").WithOwnerPersonal(true).WithSpaceKnown(true), want: false},
		{name: "named space unknown domain is false", in: memrecall.NewSpaceOwnership("shared-room", "").WithOwnerPersonal(true).WithSpaceKnown(true), want: false},
		{name: "unknown space fails closed", in: memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(true).WithSpaceKnown(false).WithRole("main"), want: false},
		{name: "unknown named space fails closed", in: memrecall.NewSpaceOwnership("unregistered", "").WithOwnerPersonal(true).WithSpaceKnown(false), want: false},
		{name: "guest session is false", in: ownerPrivate.WithGuest(true), want: false},
		{name: "visitor session is false", in: ownerPrivate.WithVisitor(true), want: false},
		{name: "background session is false", in: ownerPrivate.WithBackground(true), want: false},
		{name: "supervision turn is false", in: ownerPrivate.WithSupervision(true), want: false},
		{name: "scheduled turn is false", in: ownerPrivate.WithScheduled(true), want: false},
		{name: "automated turn is false", in: ownerPrivate.WithAutomated(true), want: false},
		{name: "outward session is false", in: ownerPrivate.WithOutward(true), want: false},
		{name: "cross space is false", in: ownerPrivate.WithCrossSpace(true), want: false},
		{name: "non-owner device is false", in: memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(false).WithSpaceKnown(true).WithRole("main"), want: false},
		{name: "verified owner health space is true", in: memrecall.NewSpaceOwnership("health", "health").WithOwnerPersonal(true).WithSpaceKnown(true), want: true},
		{name: "health space tagged life is false", in: memrecall.NewSpaceOwnership("health", "life").WithOwnerPersonal(true).WithSpaceKnown(true), want: false},
		{name: "life space tagged health is false", in: memrecall.NewSpaceOwnership("life", "health").WithOwnerPersonal(true).WithSpaceKnown(true), want: false},
		{name: "work domain on empty space is false", in: memrecall.NewSpaceOwnership("", "work").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main"), want: false},
		{name: "owner explicit personal domain is true", in: memrecall.NewSpaceOwnership("hobby-notes", "personal").WithOwnerPersonal(true).WithSpaceKnown(true), want: true},
		{name: "visitor in life space is false", in: memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true).WithVisitor(true), want: false},
		{name: "outward in life space is false", in: memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true).WithOutward(true), want: false},
		{name: "background in life space is false", in: memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true).WithBackground(true), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := memrecall.IsOwnerPrivateSpace(tc.in); got != tc.want {
				t.Fatalf("IsOwnerPrivateSpace(%+v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestUnifiedRecallExplicitWorkDomainAndUnknownSpaceGuard(t *testing.T) {
	cases := []struct {
		name        string
		own         memrecall.SpaceOwnership
		projects    []string
		wantDomain  wire.MemoryBriefDomain
		wantPrivate bool
	}{
		{
			name:        "named workspace explicit work domain",
			own:         memrecall.NewSpaceOwnership("workspace-alpha", "work").WithOwnerPersonal(true).WithSpaceKnown(true),
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "named workspace empty domain still passes explicit work",
			own:         memrecall.NewSpaceOwnership("workspace-beta", "").WithOwnerPersonal(true).WithSpaceKnown(true),
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "named workspace general domain normalized to explicit work",
			own:         memrecall.NewSpaceOwnership("workspace-gamma", "general").WithOwnerPersonal(true).WithSpaceKnown(true),
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "owner direction leader without space passes general and private true",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"),
			projects:    []string{"platform-core"},
			wantDomain:  wire.MemoryBriefDomainGeneral,
			wantPrivate: true,
		},
		{
			name:        "owner direction leader without bound project passes general and private true",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"),
			wantDomain:  wire.MemoryBriefDomainGeneral,
			wantPrivate: true,
		},
		{
			name:        "leader inside named work space passes explicit work and private false",
			own:         memrecall.NewSpaceOwnership("workspace-alpha", "work").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"),
			projects:    []string{"platform-core"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "task worker passes explicit work",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("worker"),
			projects:    []string{"release-pipeline"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "project-bound session passes explicit work",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main"),
			projects:    []string{"service-mesh"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "unknown space never guesses is_owner_private_space true",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(false).WithRole("main"),
			wantDomain:  wire.MemoryBriefDomainGeneral,
			wantPrivate: false,
		},
		{
			name:        "unclassified non-main session never guesses is_owner_private_space true",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true),
			wantDomain:  wire.MemoryBriefDomainGeneral,
			wantPrivate: false,
		},
		{
			name:        "verified owner main personal space passes general and private true",
			own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main"),
			wantDomain:  wire.MemoryBriefDomainGeneral,
			wantPrivate: true,
		},
		{
			name:        "verified owner life space passes life and private true",
			own:         memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true),
			wantDomain:  wire.MemoryBriefDomainLife,
			wantPrivate: true,
		},
		{
			name:        "verified owner life space with projects stays life and private true",
			own:         memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true),
			projects:    []string{"hobby-photo", "home-garden"},
			wantDomain:  wire.MemoryBriefDomainLife,
			wantPrivate: true,
		},
		{
			name:        "verified owner named space with explicit life domain and projects stays life and private true",
			own:         memrecall.NewSpaceOwnership("family-travel", "life").WithOwnerPersonal(true).WithSpaceKnown(true),
			projects:    []string{"autumn-trip"},
			wantDomain:  wire.MemoryBriefDomainLife,
			wantPrivate: true,
		},
		{
			name:        "unset exact life slug with projects defaults to work and private false",
			own:         memrecall.NewSpaceOwnership("life", "").WithOwnerPersonal(true).WithSpaceKnown(true),
			projects:    []string{"reading-list"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "unset life-space slug defaults to work and private false",
			own:         memrecall.NewSpaceOwnership("life-space", "").WithOwnerPersonal(true).WithSpaceKnown(true),
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "verified owner personal domain with projects stays life and private true",
			own:         memrecall.NewSpaceOwnership("hobby-room", "personal").WithOwnerPersonal(true).WithSpaceKnown(true),
			projects:    []string{"music-practice"},
			wantDomain:  wire.MemoryBriefDomainLife,
			wantPrivate: true,
		},
		{
			name:        "verified owner life supervisor with projects stays life and private true",
			own:         memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"),
			projects:    []string{"weekend-plans"},
			wantDomain:  wire.MemoryBriefDomainLife,
			wantPrivate: true,
		},
		{
			name:        "unmarked named space with projects stays explicit work and private false",
			own:         memrecall.NewSpaceOwnership("team-alpha", "").WithOwnerPersonal(true).WithSpaceKnown(true),
			projects:    []string{"proj-alpha"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "task worker in life space with projects stays work and private false",
			own:         memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("worker"),
			projects:    []string{"hobby-photo"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "visitor in life space with projects stays fail closed private false",
			own:         memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true).WithVisitor(true),
			projects:    []string{"hobby-photo"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "guest in life space with projects stays fail closed private false",
			own:         memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true).WithGuest(true),
			projects:    []string{"hobby-photo"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "outward session in life space with projects stays fail closed private false",
			own:         memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true).WithOutward(true),
			projects:    []string{"hobby-photo"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "unknown life space with projects stays fail closed private false",
			own:         memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(false),
			projects:    []string{"hobby-photo"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
		{
			name:        "non-owner in life space with projects stays fail closed private false",
			own:         memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(false).WithSpaceKnown(true),
			projects:    []string{"hobby-photo"},
			wantDomain:  wire.MemoryBriefDomainWork,
			wantPrivate: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caller := &fakeRecallCaller{}
			in := memrecall.NewUnifiedRecallInput(true, wire.MemoryBriefSessionID("sess-"+tc.name), "Review deployment checklist and trade-offs", tc.own).
				WithProjects(tc.projects)
			out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
			if !out.Called() {
				t.Fatalf("expected memory.recall call")
			}
			calls := caller.snapshot()
			if len(calls) != 1 {
				t.Fatalf("calls = %d, want 1", len(calls))
			}
			if calls[0].Domain != tc.wantDomain || calls[0].IsOwnerPrivateSpace != tc.wantPrivate {
				t.Fatalf("wire params = (domain=%q, is_owner_private_space=%v), want (%q, %v)",
					calls[0].Domain, calls[0].IsOwnerPrivateSpace, tc.wantDomain, tc.wantPrivate)
			}
		})
	}

	t.Run("health and background spaces tagged life with projects fail closed with zero calls", func(t *testing.T) {
		blocked := []struct {
			name string
			own  memrecall.SpaceOwnership
		}{
			{
				name: "health space tagged life",
				own:  memrecall.NewSpaceOwnership("health", "life").WithOwnerPersonal(true).WithSpaceKnown(true),
			},
			{
				name: "life space tagged health",
				own:  memrecall.NewSpaceOwnership("life", "health").WithOwnerPersonal(true).WithSpaceKnown(true),
			},
			{
				name: "background session in life space",
				own:  memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true).WithBackground(true),
			},
		}
		for _, tc := range blocked {
			t.Run(tc.name, func(t *testing.T) {
				if memrecall.IsOwnerPrivateSpace(tc.own) {
					t.Fatalf("IsOwnerPrivateSpace(%+v) = true, want false", tc.own)
				}
				caller := &fakeRecallCaller{}
				in := memrecall.NewUnifiedRecallInput(true, wire.MemoryBriefSessionID("sess-blocked-"+tc.name), "Check personal notes", tc.own).
					WithProjects([]string{"hobby-item"})
				out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
				if out.Called() || len(caller.snapshot()) != 0 {
					t.Fatalf("blocked space called memory.recall: out=%+v calls=%d", out, len(caller.snapshot()))
				}
			})
		}
	})
}

func TestUnifiedRecallPassesThroughAllTaskTypesWithoutAllowlist(t *testing.T) {
	cases := []struct {
		name     string
		query    string
		explicit wire.MemoryRecallTaskType
		domain   string
		want     wire.MemoryRecallTaskType
	}{
		{name: "unspecified task type stays empty without keyword guessing", query: "Investigate panic and timeout regression in worker pool", explicit: "", want: ""},
		{name: "incident debug", query: "Check service status", explicit: memrecall.TaskTypeIncidentDebug, want: memrecall.TaskTypeIncidentDebug},
		{name: "solution design", query: "Draft an architecture proposal", explicit: memrecall.TaskTypeSolutionDesign, want: memrecall.TaskTypeSolutionDesign},
		{name: "build and ship", query: "Prepare release notes", explicit: memrecall.TaskTypeBuildAndShip, want: memrecall.TaskTypeBuildAndShip},
		{name: "problem discovery", query: "Profile memory allocation", explicit: memrecall.TaskTypeProblemDiscovery, want: memrecall.TaskTypeProblemDiscovery},
		{name: "cross party coord", query: "Sync with partner team", explicit: memrecall.TaskTypeCrossPartyCoord, want: memrecall.TaskTypeCrossPartyCoord},
		{name: "review and retro", query: "Summarize rollout observations", explicit: memrecall.TaskTypeReviewAndRetro, want: memrecall.TaskTypeReviewAndRetro},
		{name: "personal affair", query: "Organize itinerary", explicit: memrecall.TaskTypePersonalAffair, domain: "life", want: memrecall.TaskTypePersonalAffair},
		{name: "open deliberation", query: "Compare team workflows", explicit: memrecall.TaskTypeOpenDeliberation, want: memrecall.TaskTypeOpenDeliberation},
		{name: "custom explicit type", query: "Compare vendor options", explicit: "vendor_evaluation", want: "vendor_evaluation"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caller := &fakeRecallCaller{}
			ledger := memrecall.NewTurnRecallLedger(16)
			domain := tc.domain
			if domain == "" {
				domain = "work"
			}
			own := memrecall.NewSpaceOwnership("team-a", domain).WithOwnerPersonal(true).WithSpaceKnown(true)
			in := memrecall.NewUnifiedRecallInput(true, wire.MemoryBriefSessionID("sess-"+tc.name), tc.query, own).
				WithTaskType(tc.explicit)
			out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(), in, nil, nil)
			if !out.Called() {
				t.Fatalf("case %d: expected memory.recall call for task_type %q", i, tc.want)
			}
			calls := caller.snapshot()
			if len(calls) != 1 || calls[0].TaskType != tc.want {
				t.Fatalf("forwarded task_type = %+v, want %q", calls, tc.want)
			}
		})
	}
}

func TestUnifiedRecallTurnOpenPhaseShiftAndLegacyFallback(t *testing.T) {
	ownerPrivate := memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")

	t.Run("disabled switch makes zero calls", func(t *testing.T) {
		caller := &fakeRecallCaller{}
		in := memrecall.NewUnifiedRecallInput(false, "sess-off", "Debug failing unit test", ownerPrivate)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
		if out.Called() || !out.FallbackLegacy() || len(caller.snapshot()) != 0 {
			t.Fatalf("disabled switch called extension: out=%+v calls=%d", out, len(caller.snapshot()))
		}
	})

	t.Run("three consecutive Chinese topic turns all trigger recall with cumulative exclude_ids", func(t *testing.T) {
		turn := 0
		caller := &fakeRecallCaller{
			handle: func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				turn++
				switch turn {
				case 1:
					return wire.MemoryRecallResult{
						Items: []wire.MemoryRecallItem{
							{ID: "item-1", Text: "Verify read-only facts before editing.", Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
						},
						TotalBytes: 40,
					}, nil
				case 2:
					return wire.MemoryRecallResult{
						Items: []wire.MemoryRecallItem{
							{ID: "item-2", Text: "Keep schema additive for rolling upgrades.", Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
						},
						TotalBytes: 44,
					}, nil
				default:
					return wire.MemoryRecallResult{
						Items: []wire.MemoryRecallItem{
							{ID: "item-3", Text: "Prefer local weekend trains when booking.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainLife, Kind: wire.MemoryRecallKindWorkflowCard},
						},
						TotalBytes: 42,
					}, nil
				}
			},
		}
		ledger := memrecall.NewTurnRecallLedger(8)
		queries := []string{
			"帮我看下今天服务日志里有没有异常", // i18n-ignore: synthetic CJK test fixture
			"接下来我们讨论下新接口的兼容方案", // i18n-ignore: synthetic CJK test fixture
			"顺便帮我整理周末短途出行的清单",  // i18n-ignore: synthetic CJK test fixture
		}
		for idx, q := range queries {
			out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(),
				memrecall.NewUnifiedRecallInput(true, "sess-zh-long", q, ownerPrivate), nil, nil)
			if !out.Called() || len(out.Lines()) != 1 {
				t.Fatalf("turn %d unexpected outcome: %+v", idx+1, out)
			}
			wantTrigger := wire.MemoryRecallTriggerPhaseShift
			if idx == 0 {
				wantTrigger = wire.MemoryRecallTriggerTurnOpen
			}
			if out.Trigger() != wantTrigger {
				t.Fatalf("turn %d trigger = %q, want %q", idx+1, out.Trigger(), wantTrigger)
			}
		}

		calls := caller.snapshot()
		if len(calls) != 3 {
			t.Fatalf("calls = %d, want 3", len(calls))
		}
		for i, c := range calls {
			if c.TaskType != "" {
				t.Fatalf("call %d task_type = %q, want empty", i, c.TaskType)
			}
			if !c.IsOwnerPrivateSpace {
				t.Fatalf("call %d is_owner_private_space = false, want true", i)
			}
		}
		if calls[0].MaxBytes != memrecall.UnifiedRecallTurnOpenMaxBytes || len(calls[0].ExcludeIds) != 0 {
			t.Fatalf("turn 1 params wrong: %+v", calls[0])
		}
		if calls[1].MaxBytes != memrecall.UnifiedRecallPhaseShiftMaxBytes || len(calls[1].ExcludeIds) != 1 || calls[1].ExcludeIds[0] != "item-1" {
			t.Fatalf("turn 2 params wrong: %+v", calls[1])
		}
		if calls[2].MaxBytes != memrecall.UnifiedRecallPhaseShiftMaxBytes || len(calls[2].ExcludeIds) != 2 || calls[2].ExcludeIds[0] != "item-1" || calls[2].ExcludeIds[1] != "item-2" {
			t.Fatalf("turn 3 params wrong: %+v", calls[2])
		}
	})

	t.Run("three consecutive non-keyword English turns all trigger recall with dedup", func(t *testing.T) {
		seq := 0
		caller := &fakeRecallCaller{
			handle: func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				seq++
				id := wire.MemoryRecallItemID("en-item-" + string(rune('0'+seq)))
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: id, Text: "Synthetic note " + string(id), Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindWorkflowCard},
					},
					TotalBytes: 24,
				}, nil
			},
		}
		ledger := memrecall.NewTurnRecallLedger(8)
		for idx, q := range []string{"Let us revisit the quarterly checklist.", "Could you summarize the open threads?", "What should we prepare for tomorrow?"} {
			out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, memrecall.NewTurnDedup(),
				memrecall.NewUnifiedRecallInput(true, "sess-en-long", q, ownerPrivate), nil, nil)
			if !out.Called() || len(out.Lines()) != 1 {
				t.Fatalf("english turn %d unexpected outcome: %+v", idx+1, out)
			}
		}
		calls := caller.snapshot()
		if len(calls) != 3 {
			t.Fatalf("calls = %d, want 3", len(calls))
		}
		if len(calls[2].ExcludeIds) != 2 || calls[2].ExcludeIds[0] != "en-item-1" || calls[2].ExcludeIds[1] != "en-item-2" {
			t.Fatalf("turn 3 exclude_ids = %+v, want [en-item-1 en-item-2]", calls[2].ExcludeIds)
		}
	})

	t.Run("non-substantive queries and supervision/scheduled/background turns make zero calls", func(t *testing.T) {
		cases := []struct {
			name  string
			query string
			own   memrecall.SpaceOwnership
		}{
			{name: "empty query", query: "", own: ownerPrivate},
			{name: "whitespace query", query: "   \t\n  ", own: ownerPrivate},
			{name: "punctuation only", query: "...?!", own: ownerPrivate},
			{name: "slash command", query: "/compact", own: ownerPrivate},
			{name: "supervision turn", query: "Check stalled subagents", own: ownerPrivate.WithSupervision(true)},
			{name: "scheduled turn", query: "Run daily status summary", own: ownerPrivate.WithScheduled(true)},
			{name: "background session flag", query: "Follow up on pending task", own: ownerPrivate.WithBackground(true)},
			{name: "background role", query: "Follow up on pending task", own: memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("background")},
			{name: "automated delivery", query: "Automated notification body", own: ownerPrivate.WithAutomated(true)},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				caller := &fakeRecallCaller{}
				in := memrecall.NewUnifiedRecallInput(true, wire.MemoryBriefSessionID("sess-skip-"+tc.name), tc.query, tc.own)
				out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
				if out.Called() || len(caller.snapshot()) != 0 {
					t.Fatalf("expected zero recall calls for %s: out=%+v calls=%d", tc.name, out, len(caller.snapshot()))
				}
			})
		}
	})

	t.Run("legacy undeclared extension falls back cleanly", func(t *testing.T) {
		errUndeclared := errors.New("method_undeclared")
		caller := &fakeRecallCaller{
			handle: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{}, errUndeclared
			},
		}
		in := memrecall.NewUnifiedRecallInput(true, "sess-legacy", "Discuss roadmap trade-offs", ownerPrivate)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in,
			func(err error) bool { return errors.Is(err, errUndeclared) }, nil)
		if !out.FallbackLegacy() || len(out.Lines()) != 0 {
			t.Fatalf("legacy fallback failed: %+v", out)
		}
	})

	t.Run("timeout fails open without stalling", func(t *testing.T) {
		caller := &fakeRecallCaller{
			handle: func(ctx context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				<-ctx.Done()
				return wire.MemoryRecallResult{}, ctx.Err()
			},
		}
		start := time.Now()
		in := memrecall.NewUnifiedRecallInput(true, "sess-timeout", "Design a new protocol contract", ownerPrivate).
			WithTimeout(25 * time.Millisecond)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
		if !out.Degraded() || len(out.Lines()) != 0 {
			t.Fatalf("timeout did not fail open: %+v", out)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("timeout blocked for %s", elapsed)
		}
	})
}

func TestUnifiedRecallDedupsStandingAndFiltersNonPrivateItems(t *testing.T) {
	caller := &fakeRecallCaller{
		handle: func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			if p.IsOwnerPrivateSpace {
				t.Fatalf("work space must pass is_owner_private_space=false")
			}
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "standing-1", Text: "Always check status.", Status: wire.MemoryRecallItemStatusActive, Standing: true, Kind: wire.MemoryRecallKindRuleScoped},
					{ID: "dup-1", Text: "Already injected standing rule.", Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindRuleScoped},
					{ID: "life-1", Text: "Personal family note.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainLife, Kind: wire.MemoryRecallKindPersonProfile},
					{ID: "life-origin-1", Text: "Personal origin note.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainGeneral, OriginSpace: "life", Kind: wire.MemoryRecallKindEntityFact},
					{ID: "personal-dom-1", Text: "Personal domain note.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomain("personal"), Kind: wire.MemoryRecallKindPersonProfile},
					{ID: "personal-dom-ws", Text: "Personal uppercase domain note.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomain(" Personal "), Kind: wire.MemoryRecallKindPersonProfile},
					{ID: "personal-origin-1", Text: "Personal space origin note.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainGeneral, OriginSpace: "personal", Kind: wire.MemoryRecallKindEntityFact},
					{ID: "personal-origin-ws", Text: "Personal uppercase space origin.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainGeneral, OriginSpace: " PERSONAL ", Kind: wire.MemoryRecallKindEntityFact},
					{ID: "health-1", Text: "Medical note.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainHealth, Kind: wire.MemoryRecallKindEntityFact},
					{ID: "work-1", Text: "Run targeted tests on remote CI.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork, Kind: wire.MemoryRecallKindWorkflowCard},
					{ID: "oversize-1", Text: strings.Repeat("x", 300), Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork, Kind: wire.MemoryRecallKindWorkflowCard},
				},
				TotalBytes: 400,
			}, nil
		},
	}
	dedup := memrecall.NewTurnDedup()
	dedup.Add("memory-extension:dup-1", "already injected standing rule.")
	workOwn := memrecall.NewSpaceOwnership("team-ops", "work").WithOwnerPersonal(true).WithSpaceKnown(true)
	in := memrecall.NewUnifiedRecallInput(true, "sess-filter", "Coordinate build rollout in team space", workOwn).
		WithMaxBytes(128)
	out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), dedup, in, nil, nil)
	if len(out.Lines()) != 1 || out.Lines()[0] != "Run targeted tests on remote CI." {
		t.Fatalf("unexpected filtered lines: %+v", out.Lines())
	}

	t.Run("verified owner private space allows personal items while still blocking health", func(t *testing.T) {
		privCaller := &fakeRecallCaller{
			handle: func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				if !p.IsOwnerPrivateSpace {
					t.Fatalf("expected is_owner_private_space=true")
				}
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "personal-ok", Text: "Preferred flight window is morning.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomain("personal"), OriginSpace: "personal", Kind: wire.MemoryRecallKindPersonProfile},
						{ID: "health-block", Text: "Medical record.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainHealth, Kind: wire.MemoryRecallKindEntityFact},
					},
					TotalBytes: 96,
				}, nil
			},
		}
		privOwn := memrecall.NewSpaceOwnership("hobby-room", "personal").WithOwnerPersonal(true).WithSpaceKnown(true)
		privIn := memrecall.NewUnifiedRecallInput(true, "sess-priv-ok", "Plan weekend travel schedule", privOwn)
		privOut := memrecall.ExecuteUnifiedRecall(t.Context(), privCaller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), privIn, nil, nil)
		if len(privOut.Lines()) != 1 || privOut.Lines()[0] != "Preferred flight window is morning." {
			t.Fatalf("unexpected private lines: %+v", privOut.Lines())
		}
	})
}

func TestUnverifiedOrIsolatedLifeSpaceWithoutProjectsFailsClosed(t *testing.T) {
	spaces := []struct {
		name   string
		space  string
		domain string
	}{
		{name: "life/life", space: "life", domain: "life"},
		{name: "life/empty", space: "life", domain: ""},
		{name: "personal/empty", space: "personal", domain: ""},
		{name: "named/personal", space: "hobby-room", domain: "personal"},
	}
	modifiers := []struct {
		name string
		wrap func(memrecall.SpaceOwnership) memrecall.SpaceOwnership
	}{
		{name: "visitor", wrap: func(o memrecall.SpaceOwnership) memrecall.SpaceOwnership {
			return o.WithOwnerPersonal(true).WithSpaceKnown(true).WithVisitor(true)
		}},
		{name: "guest", wrap: func(o memrecall.SpaceOwnership) memrecall.SpaceOwnership {
			return o.WithOwnerPersonal(true).WithSpaceKnown(true).WithGuest(true)
		}},
		{name: "outward", wrap: func(o memrecall.SpaceOwnership) memrecall.SpaceOwnership {
			return o.WithOwnerPersonal(true).WithSpaceKnown(true).WithOutward(true)
		}},
		{name: "crossSpace", wrap: func(o memrecall.SpaceOwnership) memrecall.SpaceOwnership {
			return o.WithOwnerPersonal(true).WithSpaceKnown(true).WithCrossSpace(true)
		}},
		{name: "unknownSpace", wrap: func(o memrecall.SpaceOwnership) memrecall.SpaceOwnership {
			return o.WithOwnerPersonal(true).WithSpaceKnown(false)
		}},
		{name: "nonOwner", wrap: func(o memrecall.SpaceOwnership) memrecall.SpaceOwnership {
			return o.WithOwnerPersonal(false).WithSpaceKnown(true)
		}},
		{name: "visitorLeader", wrap: func(o memrecall.SpaceOwnership) memrecall.SpaceOwnership {
			return o.WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader").WithVisitor(true)
		}},
	}
	for _, sp := range spaces {
		for _, mod := range modifiers {
			name := sp.name + "/" + mod.name
			t.Run(name, func(t *testing.T) {
				own := mod.wrap(memrecall.NewSpaceOwnership(sp.space, sp.domain))
				if dom, ok := memrecall.ResolveRecallDomainFor(own); ok || dom != "" {
					t.Fatalf("ResolveRecallDomainFor(%s) = (%q, %v), want (\"\", false)", name, dom, ok)
				}
				caller := &fakeRecallCaller{}
				in := memrecall.NewUnifiedRecallInput(true, wire.MemoryBriefSessionID("sess-block-"+name), "Check family itinerary", own)
				out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
				if out.Called() || len(caller.snapshot()) != 0 {
					t.Fatalf("%s must fail closed with zero recall calls: out=%+v calls=%d", name, out, len(caller.snapshot()))
				}
			})
		}
	}
}

func TestUnifiedRecallSuppressLegacyMatrix(t *testing.T) {
	ownerPrivate := memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	errUnsupported := errors.New("method_undeclared")
	errTransport := errors.New("synthetic transport failure")

	t.Run("normal with items suppresses legacy", func(t *testing.T) {
		caller := &fakeRecallCaller{
			handle: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "it-1", Text: "Verify canary metrics before rollout.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
					},
					TotalBytes: 40,
				}, nil
			},
		}
		in := memrecall.NewUnifiedRecallInput(true, "sess-norm-items", "Check rollout plan", ownerPrivate)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
		if !out.Called() || out.FallbackLegacy() || !out.SuppressLegacy() || len(out.Lines()) != 1 {
			t.Fatalf("normal with items outcome = %+v, want called=true fallback=false suppress=true lines=1", out)
		}
	})

	t.Run("normal with 0 items suppresses legacy", func(t *testing.T) {
		caller := &fakeRecallCaller{
			handle: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{Items: []wire.MemoryRecallItem{}, TotalBytes: 0}, nil
			},
		}
		in := memrecall.NewUnifiedRecallInput(true, "sess-norm-zero", "Check rollout plan", ownerPrivate)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
		if !out.Called() || out.FallbackLegacy() || !out.SuppressLegacy() || len(out.Lines()) != 0 {
			t.Fatalf("normal with 0 items outcome = %+v, want called=true fallback=false suppress=true lines=0", out)
		}
	})

	t.Run("normal with all items deduped still suppresses legacy", func(t *testing.T) {
		caller := &fakeRecallCaller{
			handle: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "dup-1", Text: "Already delivered standing rule.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
					},
					TotalBytes: 32,
				}, nil
			},
		}
		dedup := memrecall.NewTurnDedup()
		dedup.Add("memory-extension:dup-1", "already delivered standing rule.")
		in := memrecall.NewUnifiedRecallInput(true, "sess-norm-dedup", "Check rollout plan", ownerPrivate)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), dedup, in, nil, nil)
		if !out.Called() || out.FallbackLegacy() || !out.SuppressLegacy() || len(out.Lines()) != 0 {
			t.Fatalf("deduped normal outcome = %+v, want called=true fallback=false suppress=true lines=0", out)
		}
	})

	t.Run("timeout falls back to legacy", func(t *testing.T) {
		caller := &fakeRecallCaller{
			handle: func(ctx context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				<-ctx.Done()
				return wire.MemoryRecallResult{}, ctx.Err()
			},
		}
		in := memrecall.NewUnifiedRecallInput(true, "sess-timeout-fb", "Check rollout plan", ownerPrivate).WithTimeout(20 * time.Millisecond)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
		if !out.Called() || !out.FallbackLegacy() || !out.Degraded() || out.SuppressLegacy() || len(out.Lines()) != 0 {
			t.Fatalf("timeout outcome = %+v, want called=true fallback=true degraded=true suppress=false", out)
		}
	})

	t.Run("error falls back to legacy", func(t *testing.T) {
		caller := &fakeRecallCaller{
			handle: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{}, errTransport
			},
		}
		in := memrecall.NewUnifiedRecallInput(true, "sess-err-fb", "Check rollout plan", ownerPrivate)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in,
			func(err error) bool { return errors.Is(err, errUnsupported) }, nil)
		if !out.Called() || !out.FallbackLegacy() || !out.Degraded() || out.SuppressLegacy() || len(out.Lines()) != 0 {
			t.Fatalf("error outcome = %+v, want called=true fallback=true degraded=true suppress=false", out)
		}
	})

	t.Run("unsupported falls back to legacy", func(t *testing.T) {
		caller := &fakeRecallCaller{
			handle: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{}, errUnsupported
			},
		}
		in := memrecall.NewUnifiedRecallInput(true, "sess-unsup-fb", "Check rollout plan", ownerPrivate)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in,
			func(err error) bool { return errors.Is(err, errUnsupported) }, nil)
		if !out.Called() || !out.FallbackLegacy() || out.Degraded() || out.SuppressLegacy() || len(out.Lines()) != 0 {
			t.Fatalf("unsupported outcome = %+v, want called=true fallback=true degraded=false suppress=false", out)
		}
	})

	t.Run("switch off and nil caller fall back to legacy", func(t *testing.T) {
		caller := &fakeRecallCaller{}
		off := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(),
			memrecall.NewUnifiedRecallInput(false, "sess-off", "Check rollout plan", ownerPrivate), nil, nil)
		if off.Called() || !off.FallbackLegacy() || off.SuppressLegacy() {
			t.Fatalf("switch off outcome = %+v, want called=false fallback=true suppress=false", off)
		}
		nilOut := memrecall.ExecuteUnifiedRecall(t.Context(), nil, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(),
			memrecall.NewUnifiedRecallInput(true, "sess-nil", "Check rollout plan", ownerPrivate), nil, nil)
		if nilOut.Called() || !nilOut.FallbackLegacy() || nilOut.SuppressLegacy() {
			t.Fatalf("nil caller outcome = %+v, want called=false fallback=true suppress=false", nilOut)
		}
	})

	t.Run("skipped non-recallable turns do not suppress legacy", func(t *testing.T) {
		mismatchOwn := memrecall.NewSpaceOwnership("health", "life").WithOwnerPersonal(true).WithSpaceKnown(true)
		caller := &fakeRecallCaller{}
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(),
			memrecall.NewUnifiedRecallInput(true, "sess-mismatch", "Check clinic schedule", mismatchOwn), nil, nil)
		if out.Called() || out.SuppressLegacy() || len(caller.snapshot()) != 0 {
			t.Fatalf("mismatch skip outcome = %+v, want called=false suppress=false calls=0", out)
		}
	})
}

func TestUnsetLifeSlugWorkSpaceSameSpaceRecallNoSelfFiltering(t *testing.T) {
	for _, slug := range []string{"life", "life-space"} {
		t.Run("slug="+slug, func(t *testing.T) {
			caller := &fakeRecallCaller{
				handle: func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
					if p.Space != slug || p.Domain != wire.MemoryBriefDomainWork || p.CallerScene != wire.MemoryCallerSceneWorkSpace || p.IsOwnerPrivateSpace {
						t.Fatalf("unexpected recall params: %+v", p)
					}
					return wire.MemoryRecallResult{
						Items: []wire.MemoryRecallItem{
							{ID: "own-work", Text: "Project checklist for this space.", Domain: wire.MemoryBriefDomainWork, OriginSpace: slug, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindEntityFact},
							{ID: "own-life", Text: "Personal life note.", Domain: wire.MemoryBriefDomainLife, OriginSpace: slug, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindEntityFact},
							{ID: "other-space", Text: "Other space personal note.", Domain: wire.MemoryBriefDomainWork, OriginSpace: "family-hub", Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindEntityFact},
							{ID: "own-health", Text: "Clinic checkup note.", Domain: wire.MemoryBriefDomainHealth, OriginSpace: slug, Status: wire.MemoryRecallItemStatusActive, Kind: wire.MemoryRecallKindEntityFact},
						},
					}, nil
				},
			}
			own := memrecall.NewSpaceOwnership(slug, "").WithOwnerPersonal(true).WithSpaceKnown(true)
			out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(),
				memrecall.NewUnifiedRecallInput(true, wire.MemoryBriefSessionID("sess-"+slug), "Review project checklist", own), nil, nil)
			if !slices.Equal(out.ItemIDs(), []wire.MemoryRecallItemID{"own-work"}) {
				t.Fatalf("ItemIDs = %v, want [own-work]", out.ItemIDs())
			}
		})
	}
}
