import { describe, expect, it } from "vitest";
import {
  aggregateLauncherFleetHealth,
  evaluateDefaultLauncherHealth,
  evaluateProfileBlocked,
  evaluateTierBlocked,
  isLauncherAllBlocked,
  launcherToProviderId,
  launcherUnavailableMachines,
  normalizeLauncherName,
  providerToLauncherName,
} from "./launcher-fleet-health";
import type { LauncherHealthRecord } from "./machine-alerts";
import type { ModelProvider } from "./model-config";
import type { ModelProfile } from "./model-profiles";
import type { Machine } from "./types";

const machine = (id: string, online = true): Pick<Machine, "id" | "online"> => ({ id, online });

describe("launcher name helpers", () => {
  it("normalizes launcher names and provider IDs cleanly", () => {
    expect(normalizeLauncherName("launcher.l1")).toBe("l1");
    expect(normalizeLauncherName("native:l1")).toBe("l1");
    expect(normalizeLauncherName(" l1 ")).toBe("l1");
    expect(providerToLauncherName("launcher.l1")).toBe("l1");
    expect(providerToLauncherName("api.direct")).toBe("");
    expect(launcherToProviderId("l1")).toBe("launcher.l1");
    expect(launcherToProviderId("launcher.l1")).toBe("launcher.l1");
  });
});

describe("aggregateLauncherFleetHealth", () => {
  it("aggregates 10/10 blocked machines from machine launcher snapshots with dominant kind and cleaned error", () => {
    const now = Date.parse("2026-12-16T10:00:00Z");
    const checked = "2026-12-16T09:50:00Z";
    const machineLaunchers = Array.from({ length: 10 }, (_, idx) => ({
      machineId: `m${idx + 1}`,
      online: true,
      launchers: [
        {
          name: "l1",
          health: {
            state: "blocked",
            kind: idx < 7 ? "timeout" : "auth",
            error: idx === 0 ? "\x1b[31mdial timeout after 15s\x1b[0m" : "timeout",
            checked_at: checked,
          },
        },
        {
          name: "l2",
          health: { state: "ok", checked_at: checked },
        },
      ],
    }));

    const fleet = aggregateLauncherFleetHealth({ machineLaunchers, now });
    const l1 = fleet.get("l1")!;
    const l2 = fleet.get("l2")!;

    expect(l1).toEqual({
      launcher: "l1",
      totalMachines: 10,
      blockedMachines: 10,
      failingMachines: 0,
      healthyMachines: 0,
      dominantKind: "timeout",
      sampleError: "dial timeout after 15s",
    });
    expect(isLauncherAllBlocked(l1)).toBe(true);
    expect(l2).toEqual({
      launcher: "l2",
      totalMachines: 10,
      blockedMachines: 0,
      failingMachines: 0,
      healthyMachines: 10,
      dominantKind: "",
      sampleError: "",
    });
    expect(isLauncherAllBlocked(l2)).toBe(false);
  });

  it("ignores offline machines, stale blocked records, and treats not_logged_in as neutral", () => {
    const now = Date.parse("2026-12-16T10:00:00Z");
    const fresh = "2026-12-16T09:30:00Z";
    const stale = "2026-12-16T01:00:00Z"; // > 6h stale
    const machines = [machine("m1", true), machine("m2", true), machine("m3", false)];
    const records: LauncherHealthRecord[] = [
      { machine: "m1", launcher: "l1", state: "blocked", kind: "auth", error: "key rejected", checked_at: fresh },
      { machine: "m2", launcher: "l1", state: "blocked", kind: "timeout", error: "old timeout", checked_at: stale },
      { machine: "m3", launcher: "l1", state: "blocked", kind: "timeout", error: "offline box", checked_at: fresh },
      { machine: "m1", launcher: "l2", state: "not_logged_in", checked_at: fresh },
      { machine: "m2", launcher: "l2", state: "not_logged_in", checked_at: fresh },
      { machine: "m1", launcher: "l3", state: "failing", kind: "model_route", error: "bad route", checked_at: fresh },
      { machine: "m2", launcher: "l3", state: "repairing", kind: "cli_outdated", checked_at: fresh },
    ];

    const fleet = aggregateLauncherFleetHealth({ machines, records, now });
    expect(fleet.get("l1")).toEqual({
      launcher: "l1",
      totalMachines: 2,
      blockedMachines: 1,
      failingMachines: 0,
      healthyMachines: 1,
      dominantKind: "auth",
      sampleError: "key rejected",
    });
    expect(fleet.get("l2")).toEqual({
      launcher: "l2",
      totalMachines: 2,
      blockedMachines: 0,
      failingMachines: 0,
      healthyMachines: 0,
      dominantKind: "",
      sampleError: "",
    });
    expect(fleet.get("l3")).toEqual({
      launcher: "l3",
      totalMachines: 2,
      blockedMachines: 0,
      failingMachines: 2,
      healthyMachines: 0,
      dominantKind: "model_route",
      sampleError: "bad route",
    });
  });

  it("counts online provider machines without failure records as healthy", () => {
    const now = Date.parse("2026-12-16T10:00:00Z");
    const fresh = "2026-12-16T09:50:00Z";
    const machines = Array.from({ length: 10 }, (_, i) => machine(`m${i + 1}`, true));
    const providers: ModelProvider[] = [
      { id: "launcher.l1", name: "L1", kind: "launcher", machines: machines.map((m) => m.id) },
      { id: "launcher.l2", name: "L2", kind: "launcher", machines: ["m1", "m2", "m3", "m4"] },
    ];
    const records: LauncherHealthRecord[] = [
      { machine: "m1", launcher: "l1", state: "blocked", kind: "timeout", checked_at: fresh },
      { machine: "m2", launcher: "l1", state: "blocked", kind: "timeout", checked_at: fresh },
      { machine: "m3", launcher: "l1", state: "blocked", kind: "timeout", checked_at: fresh },
    ];

    const fleet = aggregateLauncherFleetHealth({ machines, records, providers, now });
    expect(fleet.get("l1")).toMatchObject({
      totalMachines: 10,
      blockedMachines: 3,
      healthyMachines: 7,
      dominantKind: "timeout",
    });
    expect(fleet.get("l2")).toMatchObject({
      totalMachines: 4,
      blockedMachines: 0,
      healthyMachines: 4,
    });
  });
});

describe("evaluateDefaultLauncherHealth and K1 forward compatibility", () => {
  const providers: ModelProvider[] = [
    { id: "launcher.l1", name: "L1", kind: "launcher" },
    { id: "launcher.l2", name: "L2", kind: "launcher" },
    { id: "launcher.l3", name: "L3", kind: "launcher" },
    { id: "launcher.l4", name: "Hidden L4", kind: "launcher", hidden: true },
  ];

  it("picks the available launcher with the most healthy online machines locally", () => {
    const now = Date.parse("2026-12-16T10:00:00Z");
    const fresh = "2026-12-16T09:55:00Z";
    const machines = [machine("m1"), machine("m2"), machine("m3")];
    const records: LauncherHealthRecord[] = [
      { machine: "m1", launcher: "l1", state: "blocked", kind: "timeout", checked_at: fresh },
      { machine: "m2", launcher: "l1", state: "blocked", kind: "timeout", checked_at: fresh },
      { machine: "m3", launcher: "l1", state: "blocked", kind: "timeout", checked_at: fresh },
      { machine: "m1", launcher: "l2", state: "ok", checked_at: fresh },
      { machine: "m2", launcher: "l2", state: "blocked", kind: "auth", checked_at: fresh },
      { machine: "m1", launcher: "l3", state: "ok", checked_at: fresh },
      { machine: "m2", launcher: "l3", state: "ok", checked_at: fresh },
      { machine: "m3", launcher: "l3", state: "ok", checked_at: fresh },
      { machine: "m1", launcher: "l4", state: "ok", checked_at: fresh },
      { machine: "m2", launcher: "l4", state: "ok", checked_at: fresh },
      { machine: "m3", launcher: "l4", state: "ok", checked_at: fresh },
    ];

    const fleet = aggregateLauncherFleetHealth({ machines, records, providers, now });
    const report = evaluateDefaultLauncherHealth({ currentLauncher: "l1", fleet, providers });
    expect(report).not.toBeNull();
    expect(report!.state).toBe("all_blocked");
    expect(report!.recommendedFallback).toBe("l3");
    expect(report!.recommendedFallbackSummary?.healthyMachines).toBe(3);
  });

  it("prioritizes backend K1 recommended_fallback over local ranking and supports K1-only blocked summary", () => {
    const now = Date.parse("2026-12-16T10:00:00Z");
    const fresh = "2026-12-16T09:55:00Z";
    const machines = [machine("m1"), machine("m2"), machine("m3")];
    const records: LauncherHealthRecord[] = [
      { machine: "m1", launcher: "l1", state: "blocked", kind: "timeout", checked_at: fresh },
      { machine: "m2", launcher: "l1", state: "blocked", kind: "timeout", checked_at: fresh },
      { machine: "m3", launcher: "l1", state: "blocked", kind: "timeout", checked_at: fresh },
      { machine: "m1", launcher: "l2", state: "ok", checked_at: fresh },
      { machine: "m1", launcher: "l3", state: "ok", checked_at: fresh },
      { machine: "m2", launcher: "l3", state: "ok", checked_at: fresh },
      { machine: "m3", launcher: "l3", state: "ok", checked_at: fresh },
    ];
    const k1 = {
      default_agent_launcher_healthy: false,
      blocked_launchers: ["l1"],
      recommended_fallback: "launcher.l2",
    };

    const fleet = aggregateLauncherFleetHealth({ machines, records, providers, k1, now });
    const report = evaluateDefaultLauncherHealth({ currentLauncher: "l1", fleet, providers, k1 });
    expect(report?.state).toBe("all_blocked");
    expect(report?.recommendedFallback).toBe("l2");

    // K1-only summary with no local records still reports all_blocked and adopts recommended_fallback.
    const k1Only = {
      default_agent_launcher_healthy: false,
      blocked_launchers: [{ launcher: "l1", blocked_machines: 10, total_machines: 10, kind: "timeout", error: "upstream timeout" }],
      recommended_fallback: "l3",
    };
    const fleetOnlyK1 = aggregateLauncherFleetHealth({ machines: [], records: [], providers, k1: k1Only, now });
    const reportOnlyK1 = evaluateDefaultLauncherHealth({ currentLauncher: "l1", fleet: fleetOnlyK1, providers, k1: k1Only });
    expect(reportOnlyK1?.state).toBe("all_blocked");
    expect(reportOnlyK1?.summary).toMatchObject({
      totalMachines: 10,
      blockedMachines: 10,
      dominantKind: "timeout",
      sampleError: "upstream timeout",
    });
    expect(reportOnlyK1?.recommendedFallback).toBe("l3");
  });

  it("coordinates K1 failing counts when blocked_machines is omitted", () => {
    const machines = Array.from({ length: 10 }, (_, i) => machine(`m${i + 1}`));
    const fleet = aggregateLauncherFleetHealth({
      machines,
      k1: {
        blocked_launchers: [{ launcher: "l1", total_machines: 10, failing_machines: 10, healthy_machines: 0 }],
      },
    });

    const summary = fleet.get("l1");
    expect(summary).toMatchObject({ totalMachines: 10, blockedMachines: 0, failingMachines: 10 });
    expect(launcherUnavailableMachines(summary)).toBe(10);

    const explicit = aggregateLauncherFleetHealth({
      machines,
      k1: {
        blocked_launchers: [{ launcher: "l1", total_machines: 10, blocked_machines: 4, failing_machines: 3, healthy_machines: 3 }],
      },
    }).get("l1");
    expect(explicit).toMatchObject({ blockedMachines: 4, failingMachines: 3 });
    expect(launcherUnavailableMachines(explicit)).toBe(7);
  });

  it.each([
    { total: 10, failing: 3, healthy: 3, blocked: 4 },
    { total: 10, failing: 0, healthy: 4, blocked: 6 },
    { total: 5, failing: 2, healthy: 3, blocked: 0 },
  ])("excludes healthy machines from the derived blocked remainder", ({ total, failing, healthy, blocked }) => {
    const fleet = aggregateLauncherFleetHealth({
      k1: {
        blocked_launchers: [{
          launcher: "l1",
          total_machines: total,
          failing_machines: failing,
          healthy_machines: healthy,
        }],
      },
    });
    const summary = fleet.get("l1")!;

    expect(summary).toMatchObject({
      totalMachines: total,
      blockedMachines: blocked,
      failingMachines: failing,
      healthyMachines: healthy,
    });
    expect(summary.healthyMachines + summary.blockedMachines + summary.failingMachines).toBeLessThanOrEqual(total);
    expect(launcherUnavailableMachines(summary)).toBe(blocked + failing);
    expect(isLauncherAllBlocked(summary)).toBe(false);
    expect(evaluateDefaultLauncherHealth({ currentLauncher: "l1", fleet })?.state).toBe("partial_blocked");
  });

  it("preserves the blocked remainder when healthy_machines is omitted", () => {
    const fleet = aggregateLauncherFleetHealth({
      k1: {
        blocked_launchers: [{ launcher: "l1", total_machines: 10, failing_machines: 3 }],
      },
    });
    const summary = fleet.get("l1")!;

    expect(summary).toMatchObject({ blockedMachines: 7, failingMachines: 3, healthyMachines: 0 });
    expect(launcherUnavailableMachines(summary)).toBe(10);
    expect(isLauncherAllBlocked(summary)).toBe(true);
  });

  it.each([
    { total: 10, failing: 12, healthy: 3, wantFailing: 7, wantHealthy: 3, wantBlocked: 0, state: "partial_blocked" },
    { total: 10, failing: 8, healthy: 5, wantFailing: 5, wantHealthy: 5, wantBlocked: 0, state: "partial_blocked" },
    { total: 10, failing: 4, healthy: 12, wantFailing: 0, wantHealthy: 10, wantBlocked: 0, state: "healthy" },
  ])("keeps contradictory derived counts bounded by the total", ({ total, failing, healthy, wantFailing, wantHealthy, wantBlocked, state }) => {
    const fleet = aggregateLauncherFleetHealth({
      k1: {
        blocked_launchers: [{
          launcher: "l1",
          total_machines: total,
          failing_machines: failing,
          healthy_machines: healthy,
        }],
      },
    });
    const summary = fleet.get("l1")!;

    expect(summary).toMatchObject({
      totalMachines: total,
      blockedMachines: wantBlocked,
      failingMachines: wantFailing,
      healthyMachines: wantHealthy,
    });
    expect(summary.healthyMachines + summary.blockedMachines + summary.failingMachines).toBeLessThanOrEqual(total);
    expect(launcherUnavailableMachines(summary)).toBeLessThan(total);
    expect(evaluateDefaultLauncherHealth({ currentLauncher: "l1", fleet })?.state).toBe(state);
  });

  it.each([
    { total: 10, failing: -2, healthy: -3, wantTotal: 10, wantFailing: 0, wantHealthy: 0, wantBlocked: 10 },
    { total: 10, failing: NaN, healthy: NaN, wantTotal: 10, wantFailing: 0, wantHealthy: 0, wantBlocked: 10 },
    { total: 10, failing: Infinity, healthy: 3, wantTotal: 10, wantFailing: 0, wantHealthy: 3, wantBlocked: 7 },
    { total: 10.9, failing: 2.9, healthy: 3.9, wantTotal: 10, wantFailing: 2, wantHealthy: 3, wantBlocked: 5 },
    { total: 0, failing: 4, healthy: 2, wantTotal: 0, wantFailing: 0, wantHealthy: 0, wantBlocked: 0 },
  ])("normalizes invalid and fractional K1 counts safely", ({ total, failing, healthy, wantTotal, wantFailing, wantHealthy, wantBlocked }) => {
    const summary = aggregateLauncherFleetHealth({
      k1: {
        blocked_launchers: [{
          launcher: "l1",
          total_machines: total,
          failing_machines: failing,
          healthy_machines: healthy,
        }],
      },
    }).get("l1")!;

    expect(summary).toMatchObject({
      totalMachines: wantTotal,
      blockedMachines: wantBlocked,
      failingMachines: wantFailing,
      healthyMachines: wantHealthy,
    });
    for (const count of [summary.totalMachines, summary.blockedMachines, summary.failingMachines, summary.healthyMachines]) {
      expect(Number.isSafeInteger(count)).toBe(true);
      expect(count).toBeGreaterThanOrEqual(0);
    }
    expect(summary.healthyMachines + summary.blockedMachines + summary.failingMachines).toBeLessThanOrEqual(summary.totalMachines);
  });

  it("keeps K1-only launchers independent and preserves verified local health", () => {
    const now = Date.parse("2026-12-16T10:00:00Z");
    const fleet = aggregateLauncherFleetHealth({
      machines: [machine("m1")],
      records: [{ machine: "m1", launcher: "l2", state: "ok", checked_at: "2026-12-16T09:55:00Z" }],
      k1: {
        blocked_launchers: [
          { launcher: "l1", total_machines: 10, failing_machines: 3, healthy_machines: 3 },
          { launcher: "l2", total_machines: 10, failing_machines: 10, healthy_machines: 0 },
          { launcher: "l3", total_machines: 4, failing_machines: 1, healthy_machines: 1 },
        ],
      },
      now,
    });

    expect(fleet.get("l1")).toMatchObject({ totalMachines: 10, blockedMachines: 4, failingMachines: 3, healthyMachines: 3 });
    expect(fleet.get("l2")).toMatchObject({ totalMachines: 1, blockedMachines: 0, failingMachines: 0, healthyMachines: 1 });
    expect(fleet.get("l3")).toMatchObject({ totalMachines: 4, blockedMachines: 2, failingMachines: 1, healthyMachines: 1 });
    expect(evaluateDefaultLauncherHealth({ currentLauncher: "l1", fleet })?.state).toBe("partial_blocked");
    expect(evaluateDefaultLauncherHealth({ currentLauncher: "l2", fleet })?.state).toBe("healthy");
    expect(evaluateDefaultLauncherHealth({ currentLauncher: "l3", fleet })?.state).toBe("partial_blocked");
  });

  it("trusts K1 healthy counts over inferred provider health", () => {
    const machines = [machine("m1"), machine("m2")];
    const providers: ModelProvider[] = [
      { id: "launcher.l1", name: "L1", kind: "launcher", machines: ["m1", "m2"] },
    ];
    const k1 = {
      default_agent_launcher_healthy: false,
      blocked_launchers: [{ launcher: "l1", total_machines: 2, failing_machines: 1, healthy_machines: 1 }],
    };
    const fleet = aggregateLauncherFleetHealth({ machines, providers, k1 });
    const report = evaluateDefaultLauncherHealth({ currentLauncher: "l1", fleet, providers, k1 });

    expect(report?.summary).toMatchObject({
      totalMachines: 2,
      blockedMachines: 0,
      failingMachines: 1,
      healthyMachines: 1,
      inferredOnly: false,
    });
    expect(report?.state).toBe("partial_blocked");
    expect(launcherUnavailableMachines(report?.summary ?? undefined)).toBeLessThan(2);
  });

  it("rejects unknown or disabled K1 recommendations and unknown local candidates", () => {
    const now = Date.parse("2026-12-16T10:00:00Z");
    const fresh = "2026-12-16T09:55:00Z";
    const machines = [machine("m1"), machine("m2"), machine("m3")];
    const records: LauncherHealthRecord[] = [
      { machine: "m1", launcher: "l1", state: "blocked", kind: "timeout", checked_at: fresh },
      { machine: "m1", launcher: "l2", state: "ok", checked_at: fresh },
      { machine: "m1", launcher: "l3", state: "ok", checked_at: fresh },
      { machine: "m2", launcher: "l3", state: "ok", checked_at: fresh },
      ...machines.map((m) => ({ machine: m.id, launcher: "ghost", state: "ok", checked_at: fresh })),
      ...machines.map((m) => ({ machine: m.id, launcher: "l4", state: "ok", checked_at: fresh })),
    ];
    const fleet = aggregateLauncherFleetHealth({ machines, records, providers, now });

    for (const recommendedFallback of ["ghost", "l4"]) {
      const k1 = { default_agent_launcher_healthy: false, recommended_fallback: recommendedFallback };
      const report = evaluateDefaultLauncherHealth({ currentLauncher: "l1", fleet, providers, k1 });
      expect(report?.recommendedFallback).toBe("l3");
    }
  });

  it("reports partial_blocked when only some machines are blocked and healthy when none are blocked", () => {
    const now = Date.parse("2026-12-16T10:00:00Z");
    const fresh = "2026-12-16T09:55:00Z";
    const machines = [machine("m1"), machine("m2"), machine("m3")];
    const partial = aggregateLauncherFleetHealth({
      machines,
      records: [
        { machine: "m1", launcher: "l1", state: "blocked", kind: "auth", checked_at: fresh },
        { machine: "m2", launcher: "l1", state: "ok", checked_at: fresh },
        { machine: "m3", launcher: "l1", state: "ok", checked_at: fresh },
      ],
      now,
    });
    expect(evaluateDefaultLauncherHealth({ currentLauncher: "l1", fleet: partial, providers })?.state).toBe("partial_blocked");

    const healthy = aggregateLauncherFleetHealth({
      machines,
      records: [
        { machine: "m1", launcher: "l1", state: "ok", checked_at: fresh },
        { machine: "m2", launcher: "l1", state: "ok", checked_at: fresh },
        { machine: "m3", launcher: "l1", state: "ok", checked_at: fresh },
      ],
      now,
    });
    expect(evaluateDefaultLauncherHealth({ currentLauncher: "l1", fleet: healthy, providers })?.state).toBe("healthy");
  });

  it("treats fresh failing and repairing records as unavailable for reports, badges, and fallbacks", () => {
    const now = Date.parse("2026-12-16T10:00:00Z");
    const fresh = "2026-12-16T09:55:00Z";
    const machines = [machine("m1"), machine("m2")];
    const records: LauncherHealthRecord[] = [
      { machine: "m1", launcher: "l1", state: "failing", kind: "usage_limit", checked_at: fresh },
      { machine: "m2", launcher: "l1", state: "repairing", kind: "auth", checked_at: fresh },
      { machine: "m1", launcher: "l2", state: "ok", checked_at: fresh },
      { machine: "m2", launcher: "l2", state: "ok", checked_at: fresh },
      { machine: "m1", launcher: "l3", state: "failing", kind: "usage_limit", checked_at: fresh },
      { machine: "m2", launcher: "l3", state: "failing", kind: "usage_limit", checked_at: fresh },
      { machine: "m1", launcher: "l4", state: "failing", kind: "usage_limit", checked_at: fresh },
      { machine: "m2", launcher: "l4", state: "ok", checked_at: fresh },
    ];
    const fleet = aggregateLauncherFleetHealth({ machines, records, now });
    const report = evaluateDefaultLauncherHealth({
      currentLauncher: "l1",
      fleet,
      providers,
      k1: { recommended_fallback: "l3" },
    });

    expect(isLauncherAllBlocked(fleet.get("l1"))).toBe(true);
    expect(isLauncherAllBlocked(fleet.get("l3"))).toBe(true);
    expect(report?.state).toBe("all_blocked");
    expect(report?.recommendedFallback).toBe("l2");
    expect(evaluateDefaultLauncherHealth({ currentLauncher: "l4", fleet, providers })?.state).toBe("partial_blocked");
    expect(evaluateTierBlocked([{ launcher: "l1" }], undefined, fleet)).toBe(true);
    expect(evaluateTierBlocked([{ launcher: "l1" }, { launcher: "l2" }], undefined, fleet)).toBe(false);

    const profile: ModelProfile = {
      id: "p1",
      name: "P1",
      changes: [],
      purposes: { "agent.new": { provider: "launcher.l1" } },
    };
    expect(evaluateProfileBlocked(profile, fleet)).toBe("all_blocked");
  });
});

describe("profile and preset candidate health", () => {
  it("flags presets and profiles whose candidate launchers are all blocked", () => {
    const now = Date.parse("2026-12-16T10:00:00Z");
    const fresh = "2026-12-16T09:55:00Z";
    const fleet = aggregateLauncherFleetHealth({
      machines: [machine("m1"), machine("m2")],
      records: [
        { machine: "m1", launcher: "l1", state: "blocked", kind: "timeout", checked_at: fresh },
        { machine: "m2", launcher: "l1", state: "blocked", kind: "timeout", checked_at: fresh },
        { machine: "m1", launcher: "l2", state: "ok", checked_at: fresh },
        { machine: "m2", launcher: "l2", state: "ok", checked_at: fresh },
      ],
      now,
    });

    expect(evaluateTierBlocked([{ launcher: "l1" }], undefined, fleet)).toBe(true);
    expect(evaluateTierBlocked([{ launcher: "l1" }, { launcher: "l2" }], undefined, fleet)).toBe(false);

    const allBlockedProfile: ModelProfile = {
      id: "p1",
      name: "P1",
      changes: [],
      tiers: { dev: { launcher: "l1", candidates: [{ launcher: "l1" }] } },
    };
    const mixedProfile: ModelProfile = {
      id: "p2",
      name: "P2",
      changes: [],
      tiers: {
        dev: { launcher: "l1" },
        fast: { launcher: "l2" },
      },
    };
    const healthyProfile: ModelProfile = {
      id: "p3",
      name: "P3",
      changes: [],
      tiers: { dev: { launcher: "l1", candidates: [{ launcher: "l1" }, { launcher: "l2" }] } },
    };
    const purposeBlockedProfile: ModelProfile = {
      id: "p4",
      name: "P4",
      changes: [],
      purposes: { "agent.new": { provider: "launcher.l1" } },
    };

    expect(evaluateProfileBlocked(allBlockedProfile, fleet)).toBe("all_blocked");
    expect(evaluateProfileBlocked(mixedProfile, fleet)).toBe("some_blocked");
    expect(evaluateProfileBlocked(healthyProfile, fleet)).toBe("ok");
    expect(evaluateProfileBlocked(purposeBlockedProfile, fleet)).toBe("all_blocked");
  });
});
