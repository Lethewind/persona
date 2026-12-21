package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/loadadmit"
	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type (
	machineFact  = placementrank.MachineFact
	machineFacts = placementrank.MachineFacts
)

func known(v any) machineFact           { return placementrank.KnownFact(v) }
func unknown(reason string) machineFact { return placementrank.UnknownFact(reason) }

func (s *Service) silentNode(d Device, sample *proto.MetricSample, now time.Time) (bool, time.Duration) {
	if !d.Reachable || sample == nil {
		return false, 0
	}
	var connectedAt time.Time
	if s.devs != nil {
		connectedAt = s.devs.ConnectedAt(d.ID)
	}
	return placementrank.SilentNode(d, sample, connectedAt, now)
}

func (s *Service) isHubMachine(ctx context.Context, d Device, m *proto.Machine) bool {
	if d.Kind == "local" || (m != nil && m.Kind == "local") {
		return true
	}
	return placementrank.IsHubMachine(d, m, s.settings(ctx).MachineID, s.canonical)
}

func machinePlatformOS(m *proto.Machine) string   { return placementrank.PlatformOS(m) }
func machinePlatformArch(m *proto.Machine) string { return placementrank.PlatformArch(m) }

type machineResourceSnapshot = placementrank.ResourceSnapshot

func (s *Service) machineNowTime() time.Time {
	if s.machineNow != nil {
		return s.machineNow()
	}
	return time.Now()
}

func (s *Service) collectMachineSnapshots(ctx context.Context, excludeSpaceSessions bool) ([]machineResourceSnapshot, bool, int, error) {
	var listed struct {
		Devices  []Device `json:"devices"`
		Complete bool     `json:"complete"`
		Others   []string `json:"others"`
	}
	if err := s.call(ctx, DeviceAll, DeviceDevicesList, map[string]any{}, &listed); err != nil {
		return nil, false, 0, fmt.Errorf("machine list unavailable: %w", err)
	}
	if s.devs == nil {
		return nil, false, 0, fmt.Errorf("machine resource manager unavailable")
	}
	admCfg := s.admissionSettings(ctx)
	snaps := make([]machineResourceSnapshot, 0, len(listed.Devices))
	for _, d := range listed.Devices {
		m, sample, outdated := s.devs.MachineResources(d.ID)
		now := s.machineNowTime()
		row := placementrank.NewMachineFacts(d.ID, d.Name, s.secretFill().Fact(d))
		sum := assistantwire.MachineResourceSummary{
			ID:    wireids.MachineID(d.ID),
			Name:  d.Name,
			State: assistantwire.MachineResourceStatePending,
			IsHub: s.isHubMachine(ctx, d, m),
		}
		if stale, silent := s.silentNode(d, sample, now); stale {
			row.SetState("unresponsive", known(map[string]any{"category": "no_recent_report", "last_report_age_seconds": int64(silent.Seconds()),
				"detail": fmt.Sprintf("the link is up but the node has reported nothing for %s", silent.Round(time.Second))}))
		} else if d.Reachable {
			row.SetState("online", unknown("not_applicable"))
		} else if m == nil {
			row.SetState("pending", unknown("manager_snapshot_unavailable"))
		} else if m.Error != "" {
			row.SetState("offline", known(map[string]string{"category": placementrank.ConnectionReason(m.Error), "detail": m.Error}))
		} else if !d.Online {
			row.SetState("offline", unknown("no_connection_error_reported"))
		}
		sum.State = assistantwire.MachineResourceState(row.State())
		sum.Online = row.State() == "online"
		if m != nil {
			if osName := machinePlatformOS(m); osName != "" {
				sum.OS = &osName
			}
			if arch := machinePlatformArch(m); arch != "" {
				sum.Arch = &arch
			}
			if m.System != nil {
				os := m.System.Name
				if os == "" {
					os = m.System.OS
				}
				if os == "" {
					os = m.OS
				}
				if os != "" {
					row.SetOS(known(os))
				}
				if m.System.Cores > 0 {
					cores := m.System.Cores
					row.SetCores(known(cores))
					sum.Cores = &cores
				}
			} else if m.OS != "" {
				row.SetOS(known(m.OS))
			}
			if d.Reachable && outdated != nil {
				row.SetNodeOutdated(known(*outdated))
			} else if d.Reachable {
				row.SetNodeOutdated(unknown("target_version_not_confirmed"))
			}
		}
		if sample != nil {
			placementrank.RecordResourceSample(&row, &sum, d, sample, s.devs.ConnectedAt(d.ID), now)
		}
		if d.Reachable {
			if shown, ok := s.devs.Shown(d.ID); ok && !shown.Listed {
				row.SetWorkingAgents(unknown("sessions_not_listed"))
			} else if list, err := s.sessions(ctx, d.ID); err != nil {
				row.SetWorkingAgents(unknown("sessions_unavailable"))
			} else {
				count := 0
				for _, c := range list {
					if !c.HiddenByDirectory() && !c.Assistant && !c.Archived && c.State == proto.StateWorking {
						if excludeSpaceSessions && (runSpace(c) != "" || identity.InSpace(c.Cwd)) {
							continue
						}
						count++
					}
				}
				row.SetWorkingAgents(known(count))
				sum.WorkingAgents = &count
			}
		}
		recs := s.models().HealthRecords(ctx, "", d.ID)
		loaded := s.models().HealthLoaded()
		if loaded {
			failed := make([]models.LauncherHealth, 0)
			names := make([]string, 0)
			for _, r := range recs {
				if r.Failing() {
					failed = append(failed, r)
					if name := strings.TrimSpace(r.Launcher); name != "" && !slices.Contains(names, name) {
						names = append(names, name)
					}
				}
			}
			slices.Sort(names)
			row.SetFailingLaunchers(known(failed))
			sum.FailingLaunchers = names
		}
		snaps = append(snaps, placementrank.NewResourceSnapshot(row, sum, d, m).
			WithDedicatedCapabilities(admissionline.DedicatedCapabilitiesFor(admCfg, d.ID, s.canonical)).
			WithCapabilityManifest(placementrank.CachedManifest(s.devs, d.ID)))
	}
	return snaps, listed.Complete, len(listed.Others), nil
}

func (s *Service) machineHeadroom(machineID string) *assistantwire.MachinePlacementHeadroom {
	facts, managed, why := s.machineFacts(machineID)
	if !managed || why != nil {
		return nil
	}
	h, _ := s.evaluateMachineHeadroom(machineID, facts, nil, false)
	return h
}

func (s *Service) evaluateMachineHeadroom(id string, facts loadadmit.ResourceFacts, summaryWorking *int, excludeSpaces bool) (*assistantwire.MachinePlacementHeadroom, *placementrank.CandidateScore) {
	s.admission.mu.Lock()
	claims := s.admission.machineClaims[id]
	s.admission.mu.Unlock()
	fleetWorking, hasFleetWorking := 0, false
	if !excludeSpaces {
		fleetWorking, hasFleetWorking = s.workingSessions(id)
	}
	workingPtr := placementrank.ResolveWorkingCount(summaryWorking, fleetWorking, hasFleetWorking, facts.ClaudeProcs(), excludeSpaces)
	return placementrank.BuildHeadroomAndScore(id, facts.Available(), facts.MemTotal(), facts.DiskFree(), facts.DiskTotal(), facts.DiskMount(), workingPtr, claims, facts.Cores(), facts.Load1())
}

func (s *Service) machinePlacementReviewer(ctx context.Context, workload ...string) placementrank.ResourceReviewFunc {
	cfg, now := s.admissionSettings(ctx), s.placementNow()
	return func(id string, working *int, excludeSpaces bool) placementrank.ResourceReview {
		facts, managed, why := s.machineFacts(id)
		if !managed {
			return placementrank.NewResourceReview(nil, nil, []placementrank.Hit{placementrank.NewHit("no_resources", nil)})
		}
		if why != nil {
			return placementrank.NewResourceReview(nil, nil, []placementrank.Hit{placementrank.NewHit(why.Key, why.Args)})
		}
		h, score := s.evaluateMachineHeadroom(id, facts, working, excludeSpaces)
		var exclusions []placementrank.Hit
		if verdict, ok := s.currentPlacementMachineVerdict(id, now); ok && verdict.Level == placementMachineVerdictBlocked {
			exclusions = append(exclusions, placementrank.NewHit("machine_blocked_by_scheduler", nil))
		}
		lim := s.limitsForAt(ctx, now, id, "", "", cfg)
		if len(workload) > 0 {
			lim.Workload = workload[0]
		}
		if !lim.MinMemoryExplicit {
			lim.RaiseMinMemory(recommendMinMemoryBytes)
		}
		pl := newPlacement("auto", "report")
		s.machineViolationWith(pl, id, lim, h.InFlightClaims)
		score = placementrank.ApplyFreeSlots(h, score, s.dynamicSlots(id, facts, lim, h.InFlightClaims).Total())
		for _, hit := range pl.candidate(id).Hits {
			exclusions = append(exclusions, placementrank.NewHit(hit.Key, hit.Args))
		}
		if len(exclusions) > 0 {
			score = nil
		}
		return placementrank.NewResourceReview(h, score, exclusions)
	}
}

func (s *Service) machinePlacementRecommendations(ctx context.Context, snaps []machineResourceSnapshot, excludeSpaces bool) []assistantwire.MachinePlacementRecommendation {
	inputs := placementrank.ApplyGeneralDedicatedIsolation(snaps, placementrank.BuildRecommendationInputs(snaps, excludeSpaces, s.machinePlacementReviewer(ctx)))
	return placementrank.BuildScopedRecommendations(inputs, s.lang(ctx), excludeSpaces)
}

func (s *Service) dispatchPlacementRecommendations(ctx context.Context, snaps []machineResourceSnapshot, excludeSpaces bool, req assistantwire.PlacementRecommendRequest) assistantwire.PlacementRecommendResponse {
	task := PlanTask{Launcher: req.Launcher, Tier: req.Tier, Host: req.Host, Pool: req.Pool, Cwd: req.Cwd}
	if req.WorkspaceMode != "" {
		task.Workspace = &TaskWorkspace{Mode: req.WorkspaceMode}
	}
	probe := &placement{ID: "placement-recommend"}
	hooks := placementrank.NewDispatchHooks(s.canonical,
		func(ctx context.Context, machine string) (string, error) {
			return s.fallbackTaskLauncher(ctx, task, machine)
		},
		s.models().LauncherOn,
		func(ctx context.Context, machine, launcher string) (string, bool) {
			health, bad := s.models().LauncherUnusableNow(ctx, machine, launcher)
			return health.Kind, bad
		},
		assistantWorkspace,
		func(ctx context.Context, machine, dir string) string {
			return s.taskDirectoryStatus(context.WithValue(ctx, placementKey{}, probe), machine, dir)
		}).WithManifestObserve(func(machineID string, hits []placementrank.Hit) {
		s.logf("placement manifest_would_exclude machine=%s reasons=%s", machineID, placementrank.FormatHits(hits))
	})
	if req.CheckCwd {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, placementrank.DispatchCwdProbeTimeout)
		defer cancel()
	}
	return placementrank.BuildDispatchRecommendations(ctx, snaps, req, s.lang(ctx), excludeSpaces, s.machinePlacementReviewer(ctx, req.Workload), hooks)
}

// MachineResources is machineresources.Host's single read port for ordinary, dispatch and task-only projections.
func (s *Service) MachineResources(ctx context.Context, query assistantwire.MachineResourcesQuery) (assistantwire.MachineResourcesResult, error) {
	snaps, complete, excluded, err := s.collectMachineSnapshots(ctx, query.ExcludeSpaces)
	if err != nil {
		return assistantwire.MachineResourcesResult{}, err
	}
	if query.Capabilities {
		return assistantwire.MachineResourcesResult{Capabilities: placementrank.BuildMachineCapabilitiesResponse(snaps, s.devs, s.machineNowTime())}, nil
	}
	if query.Recommendation != nil {
		response := s.dispatchPlacementRecommendations(ctx, snaps, query.ExcludeSpaces, *query.Recommendation)
		return assistantwire.MachineResourcesResult{Recommendation: response}, nil
	}
	machines := make([]assistantwire.MachineResourceSummary, 0, len(snaps))
	for _, snap := range snaps {
		machines = append(machines, snap.Summary())
	}
	resources := assistantwire.MachineResourcesResponse{Complete: complete, ExcludedCount: excluded, Machines: machines}
	if query.ForDispatch {
		dispatch := s.dispatchPlacementRecommendations(ctx, snaps, query.ExcludeSpaces, assistantwire.PlacementRecommendRequest{})
		return assistantwire.MachineResourcesResult{DispatchResources: assistantwire.DispatchMachineResourcesResponse{
			Complete: complete, ExcludedCount: excluded, Machines: machines, Recommendations: dispatch.Recommendations,
			AutoMachineID: dispatch.AutoMachineID, HubFallback: dispatch.HubFallback,
		}}, nil
	}
	resources.Recommendations = s.machinePlacementRecommendations(ctx, snaps, query.ExcludeSpaces)
	return assistantwire.MachineResourcesResult{Resources: resources}, nil
}

func (s *Service) toolMachinesList(ctx context.Context) (string, error) {
	snaps, complete, excluded, err := s.collectMachineSnapshots(ctx, false)
	if err != nil {
		return "", err
	}
	rows := make([]machineFacts, 0, len(snaps))
	for _, snap := range snaps {
		rows = append(rows, snap.Facts())
	}
	recs := s.machinePlacementRecommendations(ctx, snaps, false)
	out, err := json.Marshal(map[string]any{"machines": rows, "recommendations": recs, "complete": complete, "excluded_count": excluded})
	return string(out), err
}
