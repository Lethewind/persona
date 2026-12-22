import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "./ui-placements-client";
import {
  buildGroupedAdoptEdit,
  buildOverallAdoptOperations,
  buildUndoGroupedAdoptionEdit,
  canReplayPlacementEdits,
  planOverallLayoutAdoption,
  planRegionGroupedAdopt,
  scopePlacementEdit,
} from "./ui-placements-edits";
import { effectiveUIPlacements } from "./ui-placements-effective";
import { acceptedPlacementOrder, projectUIPlacements, scopeLayers, webUIPlacementScope } from "./ui-placements-projection";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementID,
  type UIPlacementLayout,
  type UIPlacementRecommendation,
  type UIPlacementScope,
} from "./ui-placements-wire";

// Go ↔ Web differential coverage for the uiplacements projection contract (#35380).
//
// The Go side owns the canonical semantics (server-first rule). The Go test
// `TestExportUIPlacementsDifferentialCases` (uiplacementsadapt/differential_export_test.go)
// generates 150 deterministic rapid cases plus unsupported-scope boundary cases and emits
// the canonical adapt.Project / adapt.Read wire output. This file invokes that exporter
// exactly once per worker via `go test`, then compares every Web projection entry against
// the Go oracle with strict deep equality. No new dependency is involved.

const GO_BIN = process.env.PERSONA_GO_BIN ?? "go";
// Literal relative reference on purpose. scripts/ci/paths.py statically extracts quoted
// relative refs to build the web lane's external input graph; it cannot resolve a path
// assembled from a variable such as REPO_ROOT. Naming the Go uiplacements source directory
// here makes a pure Project/Read change select this differential test in path-filtered CI.
const GO_UIPLACEMENTS_DIR = fileURLToPath(
  new URL("../../../server/internal/assistant/uiplacements", import.meta.url),
);
// .../server/internal/assistant/uiplacements -> .../server, the `go test` module root.
const SERVER_DIR = join(GO_UIPLACEMENTS_DIR, "..", "..", "..");
const DIFF_CASE_COUNT = 150;
const DIFF_SEED = 35380;
const EXPORT_TIMEOUT_MS = 300_000;

interface DiffCase {
  seed: number;
  name: string;
  scope: string;
  scope_layers: string[] | null;
  layout: UIPlacementLayout;
  recommendation: UIPlacementRecommendation;
  // Null when Go rejects the target scope.
  projection: UIPlacementBucket[] | null;
  read_effective?: UIPlacementBucket[];
  go_error?: string;
}

interface DiffEnvelope {
  version: number;
  seed: number;
  count: number;
  cases: DiffCase[];
}

function goAvailable(bin: string): boolean {
  try {
    execFileSync(bin, ["version"], { stdio: "ignore", timeout: 15_000 });
    return true;
  } catch {
    return false;
  }
}

// Builds the go test child environment. The package's TestMain
// (uiplacementsadapt/activation_db_test.go) routes through dbtest.Main, which connects to
// PERSONA_TEST_DATABASE_URL even when -run filters to the exporter. The exporter only
// computes pure projections, so drop the database URL (and its legacy alias that
// identity.Getenv also consults); with it absent dbtest.Main runs the tests directly and
// the DB-backed cases skip themselves. The export therefore needs no external database.
function exporterEnv(outFile: string): NodeJS.ProcessEnv {
  const env: NodeJS.ProcessEnv = { ...process.env };
  delete env.PERSONA_TEST_DATABASE_URL;
  delete env.JARVIS_TEST_DATABASE_URL;
  env.PERSONA_UIPLACEMENTS_DIFF_CASES = String(DIFF_CASE_COUNT);
  env.PERSONA_UIPLACEMENTS_DIFF_OUT = outFile;
  env.RAPID_SEED = String(DIFF_SEED);
  return env;
}

// Runs the Go batch exporter once and reads its temp JSON channel. The stdout marker is
// not used because the OUT file keeps the captured `go test` output small.
function exportEnvelope(bin: string): DiffEnvelope {
  const dir = mkdtempSync(join(tmpdir(), "uipl-diff-"));
  const outFile = join(dir, "cases.json");
  try {
    try {
      execFileSync(
        bin,
        [
          "test",
          "-count=1",
          "-run",
          "^TestExportUIPlacementsDifferentialCases$",
          "./internal/assistant/uiplacements/uiplacementsadapt",
        ],
        {
          cwd: SERVER_DIR,
          env: exporterEnv(outFile),
          timeout: EXPORT_TIMEOUT_MS,
          maxBuffer: 128 * 1024 * 1024,
        },
      );
    } catch (error) {
      const failure = error as NodeJS.ErrnoException & { stderr?: Buffer | string };
      const detail = typeof failure.stderr === "string" ? failure.stderr : failure.stderr?.toString("utf8");
      throw new Error(
        `Go uiplacements differential exporter failed via ${bin} (cwd ${SERVER_DIR}):\n${detail ?? failure.message}`,
      );
    }
    return JSON.parse(readFileSync(outFile, "utf8")) as DiffEnvelope;
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

const GO_PRESENT = goAvailable(GO_BIN);
const ENVELOPE: DiffEnvelope | null = GO_PRESENT ? exportEnvelope(GO_BIN) : null;

// JSON round-trip drops `undefined` optional keys (e.g. Web's empty `entries`) so the
// comparison is against the exact wire shape Go emits with omitempty.
function canonical(value: unknown): unknown {
  return JSON.parse(JSON.stringify(value)) as unknown;
}

// Rebuilds the per-region, chain-ordered layers exactly as projectUIPlacements groups
// them, so acceptedPlacementOrder can be checked against the Go permutation oracle.
function regionLayersForCheck(layout: UIPlacementLayout, scope: UIPlacementScope, regionId: string): UIPlacementBucket[] {
  const chain = scopeLayers(scope);
  const pick = (sheet: UIPlacementBucket[]) =>
    sheet
      .filter((bucket) => bucket.region_id === regionId && chain.includes(bucket.scope))
      .sort((a, b) => chain.indexOf(a.scope) - chain.indexOf(b.scope));
  return [...pick(layout.baseline), ...pick(layout.overrides)];
}

function checkCase(c: DiffCase): void {
  const scope = c.scope as UIPlacementScope;

  // The Web inheritance chain must match the Go Scope.layers mirror the exporter used.
  expect([...scopeLayers(scope)], `scopeLayers(${c.scope}) seed=${c.seed}`).toEqual(c.scope_layers ?? []);

  const webProjection = projectUIPlacements(c.layout, c.recommendation, scope);

  if (c.projection === null) {
    // Unsupported scope boundary. Go's Scope.layers returns no layer and Project fails
    // with bad("scope") (values.go Scope.layers; view.go Project guard). The Web client
    // maps the same unrecognized scope to an empty chain and an empty sheet
    // (ui-placements-projection.ts scopeLayers/projectUIPlacements). Both converge on "no
    // placements"; the Go error is recorded for the report.
    expect(c.go_error, `seed=${c.seed} boundary scope ${c.scope} should carry a Go error`).toBeTruthy();
    expect(canonical(webProjection), `boundary projection seed=${c.seed} scope=${c.scope}`).toEqual([]);
    const snap: PublicPlacements = { layout: c.layout, recommendation: c.recommendation };
    for (const regionId of new Set(c.recommendation.baseline.map((b) => b.region_id))) {
      expect(planRegionGroupedAdopt(snap, regionId, scope).changes).toEqual([]);
    }
    return;
  }

  // Strict cross-end equality: bucket order, entry set/order, visibility/slot/variant and
  // the limit/variant/indent style leaves all come from the canonical Go wire output.
  expect(canonical(webProjection), `projectUIPlacements seed=${c.seed} scope=${c.scope}`).toEqual(canonical(c.projection));

  // Bucket (region) order is part of the contract.
  expect(webProjection.map((bucket) => bucket.region_id), `region order seed=${c.seed}`).toEqual(
    c.projection.map((bucket) => bucket.region_id),
  );

  // Direct acceptedPlacementOrder check: the survivor subsequence of the Web permutation
  // must equal the Go-projected entry order for every region.
  for (const bucket of c.projection) {
    const layers = regionLayersForCheck(c.layout, scope, bucket.region_id);
    if (layers.length === 0) continue;
    const ids: UIPlacementID[] = [];
    const seen = new Set<string>();
    for (const layer of layers) {
      for (const entry of layer.entries ?? []) {
        if (!seen.has(entry.id)) {
          seen.add(entry.id);
          ids.push(entry.id);
        }
      }
    }
    const ordered = acceptedPlacementOrder(ids, layers);
    const projectedIds = (bucket.entries ?? []).map((entry) => entry.id);
    const projectedSet = new Set(projectedIds);
    const survivorOrder = ordered.filter((id) => projectedSet.has(id));
    expect(survivorOrder, `acceptedPlacementOrder seed=${c.seed} region=${bucket.region_id}`).toEqual(projectedIds);
  }

  // effectiveUIPlacements with no server aggregate must fall back to the local projection
  // and therefore match Go exactly.
  const withoutAggregate: PublicPlacements = { layout: c.layout, recommendation: c.recommendation };
  expect(canonical(effectiveUIPlacements(withoutAggregate, scope)), `effective fallback seed=${c.seed}`).toEqual(
    canonical(c.projection),
  );

  // With the real Go adapt.Read aggregate, the scope sheet is selected verbatim. The
  // exporter guarantees the target scope is named in the layout, so Read materializes it
  // and that sheet is the same canonical projection (the crossdiff regions are never
  // composer-arranged).
  const aggregate = c.read_effective ?? [];
  const aggregateSheet = aggregate.filter((bucket) => bucket.scope === c.scope);
  expect(aggregateSheet.length, `read_effective must materialize ${c.scope} seed=${c.seed}`).toBeGreaterThan(0);
  const withAggregate: PublicPlacements = {
    layout: c.layout,
    recommendation: c.recommendation,
    effective: aggregate,
  };
  const selected = effectiveUIPlacements(withAggregate, scope);
  expect(canonical(selected), `effective aggregate selection seed=${c.seed}`).toEqual(canonical(aggregateSheet));
  expect(canonical(selected), `effective aggregate vs Project seed=${c.seed}`).toEqual(canonical(c.projection));

  // Slice 2B grouped adoption planner & protected undo invariants across the Go corpus (#35732).
  const recRegions = new Set(c.recommendation.baseline.map((bucket) => bucket.region_id));
  for (const regionId of recRegions) {
    const plan = planRegionGroupedAdopt(withoutAggregate, regionId, scope);
    expect(plan.revision, `plan.revision seed=${c.seed}`).toBe(c.layout.revision);
    expect(plan.recommendationDigest, `plan.digest seed=${c.seed}`).toBe(c.recommendation.digest);
    expect(plan.safeCount + plan.overrideCount, `plan counts seed=${c.seed}`).toBe(plan.changes.length);
    for (const change of plan.changes) {
      expect(change.defaultSelected, `defaultSelected protects override seed=${c.seed}`).toBe(!change.overwritesUserOverride);
      for (const conf of change.confirmations) {
        const isEntryLeaf = conf.leaf === "binding" || conf.leaf === "visibility" || conf.leaf === "order"
          || conf.leaf === "slot" || conf.leaf === "entry_variant";
        expect(Boolean(conf.target.id), `target.id leaf=${conf.leaf} seed=${c.seed}`).toBe(isEntryLeaf);
      }
    }
    const defaultKeys = new Set(plan.changes.filter((change) => change.defaultSelected).map((change) => change.key));
    const adoptEdit = buildGroupedAdoptEdit(plan, defaultKeys);
    if (plan.safeCount === 0) {
      expect(adoptEdit, `empty default adoption seed=${c.seed}`).toBeUndefined();
    } else {
      expect(adoptEdit, `non-empty default adoption seed=${c.seed}`).toBeDefined();
      const scopedOp = scopePlacementEdit(adoptEdit!, scope);
      expect(canReplayPlacementEdits(withoutAggregate, withoutAggregate, [scopedOp])).toBe(false);
    }
  }
  // Multi-region overall adoption planner & override-clear invariants across the Go corpus (#38412).
  const overallPlan = planOverallLayoutAdoption(withoutAggregate, scope);
  expect(overallPlan.revision, `overall.revision seed=${c.seed}`).toBe(c.layout.revision);
  expect(overallPlan.recommendationDigest, `overall.digest seed=${c.seed}`).toBe(c.recommendation.digest);
  expect(overallPlan.safeCount + overallPlan.overrideCount, `overall counts seed=${c.seed}`).toBe(overallPlan.totalChanges);
  const allOverallKeys = new Set(overallPlan.regions.flatMap((g) => g.changes.map((ch) => ch.key)));
  const allOverallBatch = buildOverallAdoptOperations(overallPlan, allOverallKeys);
  if (overallPlan.totalChanges === 0) {
    expect(allOverallBatch.operations, `empty overall batch seed=${c.seed}`).toEqual([]);
  } else {
    expect(allOverallBatch.operations[0]?.op, `overall first op seed=${c.seed}`).toBe("adopt_recommendation");
    for (const op of allOverallBatch.operations.slice(1)) {
      expect(op.op, `overall trailing op seed=${c.seed}`).toBe("clear_override");
      if (op.op === "clear_override") {
        expect(op.leaf, `clear_override never binding seed=${c.seed}`).not.toBe("binding");
        const isEntryLeaf = op.leaf === "visibility" || op.leaf === "order" || op.leaf === "slot" || op.leaf === "entry_variant";
        expect(Boolean(op.target.id), `clear_override target.id leaf=${op.leaf} seed=${c.seed}`).toBe(isEntryLeaf);
      }
    }
    const scopedBatch = allOverallBatch.operations.map((op) => scopePlacementEdit(op, scope));
    expect(canReplayPlacementEdits(withoutAggregate, withoutAggregate, scopedBatch)).toBe(false);
  }
  expect(buildUndoGroupedAdoptionEdit(withoutAggregate)).toBeUndefined();
  const withUndo: PublicPlacements = {
    ...withoutAggregate,
    protected_undo: { revision: c.layout.revision, scopes: [scope] },
  };
  const undoEdit = buildUndoGroupedAdoptionEdit(withUndo);
  expect(undoEdit).toEqual({ op: "undo_grouped_adoption", revision: c.layout.revision });
  expect(canReplayPlacementEdits(withUndo, withUndo, [scopePlacementEdit(undoEdit!, scope)])).toBe(false);
}

// Pure-Web characterization of the one deliberate selection boundary in
// effectiveUIPlacements (ui-placements-effective.ts). These run without Go.
function boundarySnapshot(effective: UIPlacementBucket[] | undefined): PublicPlacements {
  const region = uIPlacementRegionID("crossdiff/meta");
  const entryId = uIPlacementID("crossdiff/meta.status");
  const layout: UIPlacementLayout = {
    owner: { kind: "hub_public", hub_scope: "example-hub", manager_id: uIPlacementManagerID("layout-manager") },
    revision: uIPlacementRevision("boundary-rev"),
    baseline: [
      {
        scope: uIPlacementScope("global"),
        region_id: region,
        entries: [{ id: entryId, visibility: "pinned", binding: { hosts: ["web"] } }],
      },
    ],
    overrides: [],
  };
  const recommendation: UIPlacementRecommendation = {
    digest: "boundary-digest",
    baseline: [
      { scope: uIPlacementScope("global"), region_id: region, entries: [{ id: entryId, binding: { hosts: ["web"] } }] },
    ],
  };
  return { layout, recommendation, effective };
}

describe("effectiveUIPlacements scope selection boundary (characterized, not a bug)", () => {
  it("treats an empty web:* aggregate sheet as authoritative and does not fall back", () => {
    const scope = webUIPlacementScope("compact");
    const snapshot = boundarySnapshot([]);
    // The local projection would inherit the global entry, proving the branch matters.
    expect(projectUIPlacements(snapshot.layout, snapshot.recommendation, scope)).toHaveLength(1);
    // ui-placements-effective.ts:9 returns the empty sheet for every web:* scope. The
    // server only reaches this state for a scope Read did not materialize; production's
    // presentation recommendation always names web:compact/web:regular
    // (recommendation_chat.go presentationRecommendation), so the authoritative sheet is
    // normally non-empty.
    expect(effectiveUIPlacements(snapshot, scope)).toEqual([]);
  });

  it("falls back to the local projection for a non-web client scope with an empty sheet", () => {
    const scope = uIPlacementScope("ios:compact");
    const snapshot = boundarySnapshot([]);
    // ui-placements-effective.ts:11: a colon scope that is not web:* and has no sheet falls
    // through to projectUIPlacements (used by the layout workbench previewing other clients).
    expect(effectiveUIPlacements(snapshot, scope)).toEqual(projectUIPlacements(snapshot.layout, snapshot.recommendation, scope));
  });

  it("returns an empty sheet for a colon-less base scope even when the aggregate omits it", () => {
    const scope = uIPlacementScope("global");
    const snapshot = boundarySnapshot([]);
    // ui-placements-effective.ts:9 `!scope.includes(":")` clause.
    expect(effectiveUIPlacements(snapshot, scope)).toEqual([]);
  });

  it("returns the aggregate sheet verbatim when the server materialized the scope", () => {
    const scope = webUIPlacementScope("regular");
    const sheet: UIPlacementBucket[] = [
      { scope, region_id: uIPlacementRegionID("crossdiff/meta"), entries: [] },
    ];
    const snapshot = boundarySnapshot(sheet);
    const selected = effectiveUIPlacements(snapshot, scope);
    // filter() allocates a new array but preserves the authoritative bucket references.
    expect(selected).toEqual(sheet);
    expect(selected[0]).toBe(sheet[0]);
  });

  it("maps the Web form factor to the web:<factor> client scope", () => {
    expect(webUIPlacementScope("compact")).toBe("web:compact");
    expect(webUIPlacementScope("regular")).toBe("web:regular");
    expect([...scopeLayers(webUIPlacementScope("compact"))]).toEqual(["global", "compact", "web:compact"]);
  });
});

describe.skipIf(!ENVELOPE)("Go ↔ Web uiplacements projection differential (#35380)", () => {
  const cases = ENVELOPE?.cases ?? [];

  it("exports the deterministic batch from Go", () => {
    expect(ENVELOPE, "Go envelope should be loaded").not.toBeNull();
    expect(ENVELOPE?.version).toBe(1);
    expect(ENVELOPE?.seed).toBe(DIFF_SEED);
    expect(cases.length).toBe(DIFF_CASE_COUNT + 6);
    expect(cases.filter((c) => c.projection !== null)).toHaveLength(DIFF_CASE_COUNT);
  });

  it.each(cases)("matches Go projection for seed $seed / $scope ($name)", (c) => {
    try {
      checkCase(c);
    } catch (error) {
      // The Go corpus is one fixed ordered list: indices 0..149 are the valid cases
      // (seed base+i, scopes cycle) and 150..155 are the six boundary scopes. CASE=<index>
      // selects exactly this case, and RAPID_SEED is the corpus BASE seed (ENVELOPE.seed),
      // not c.seed. The env -u keeps the replay independent of an ambient test database URL.
      const caseIndex = cases.findIndex((entry) => entry.seed === c.seed);
      const baseSeed = ENVELOPE?.seed ?? DIFF_SEED;
      const repro = JSON.stringify({ index: caseIndex, seed: c.seed, scope: c.scope, name: c.name, case: c });
      const reproduce =
        `cd server && env -u PERSONA_TEST_DATABASE_URL -u JARVIS_TEST_DATABASE_URL ` +
        `PERSONA_UIPLACEMENTS_DIFF_CASE=${caseIndex} RAPID_SEED=${baseSeed} ` +
        `go test -count=1 -v -run '^TestExportUIPlacementsDifferentialCases$' ` +
        `./internal/assistant/uiplacements/uiplacementsadapt`;
      throw new Error(
        `[uiplacements-diff] mismatch index=${caseIndex} seed=${c.seed} scope=${c.scope} name=${c.name}\n` +
          `Reproduce this exact case:\n${reproduce}\n` +
          `REPRO_CASE=${repro}\n` +
          (error instanceof Error ? error.message : String(error)),
      );
    }
  });
});
