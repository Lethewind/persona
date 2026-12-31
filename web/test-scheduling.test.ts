import { expect, it } from "vitest";
import module from "node:module";
import {
  WeightedShardSequencer,
  crossPassShardBiases,
  selectWeightedShard,
  testCompileCacheEnv,
  testFileWeight,
  testWorkerLimit,
  testWorkers,
} from "./test-scheduling";

it("bounds file workers without leaving a small machine serial", () => {
  expect(testWorkers(1)).toBe(1);
  expect(testWorkers(2)).toBe(1);
  expect(testWorkers(4)).toBe(3);
  expect(testWorkers(9)).toBe(8);
  expect(testWorkers(64)).toBe(8);
  expect(testWorkers(128)).toBe(8);
});

it("keeps an explicit caller or project worker limit", () => {
  expect(testWorkers(64, 2)).toBe(2);
  expect(testWorkers(64, "50%")).toBe("50%");
  expect(testWorkerLimit(undefined, {}).config?.call({}, { test: { maxWorkers: 2 } }, {} as never)).toBeUndefined();
  expect(testWorkerLimit(undefined, {}).config?.call({}, { test: { maxWorkers: "50%" } }, {} as never)).toBeUndefined();
});

it("sets a default through Vite's config hook without replacing other test options", () => {
  expect(testWorkerLimit(64, {}).config?.call({}, { test: { isolate: true } }, {} as never)).toEqual({ test: { maxWorkers: 8 } });
  expect(testWorkerLimit(64, { PERSONA_WEB_TEST_SHARD: "7/12" }).config?.call({}, { test: { isolate: true } }, {} as never)).toEqual({
    test: { maxWorkers: 8, sequence: { sequencer: WeightedShardSequencer } },
  });
  // Respect an explicit caller sequencer even when sharded.
  expect(
    testWorkerLimit(64, { PERSONA_WEB_TEST_SHARD: "7/12" }).config?.call(
      {},
      { test: { maxWorkers: 2, sequence: { sequencer: WeightedShardSequencer } } },
      {} as never,
    ),
  ).toBeUndefined();
});

it("partitions test files disjointly with LPT weighting and spreads the heaviest files", async () => {
  const files = [
    "src/views/settings-v2/InterfaceLayoutPage.test.tsx",
    "src/views/chat/ChatView.send-outcome.test.tsx",
    "src/views/settings-v2/AutomationPermissionsPages.test.tsx",
    "src/views/SidebarTagGroups.test.tsx",
    "src/lib/a.test.ts",
    "src/lib/b.test.ts",
    "src/lib/c.test.ts",
    "src/lib/d.test.ts",
    "src/views/e.test.tsx",
    "src/views/f.test.tsx",
  ];
  const items = files.map((key) => ({ key, weight: testFileWeight(key, 4096) }));
  const shards = [1, 2, 3, 4].map((index) => selectWeightedShard(items, index, 4).map((x) => x.key));
  const union = shards.flat();
  expect(union.length).toBe(files.length);
  expect(new Set(union)).toEqual(new Set(files));
  // The two heaviest files never land in the same shard.
  const ilpShard = shards.findIndex((s) => s.includes("src/views/settings-v2/InterfaceLayoutPage.test.tsx"));
  const sendShard = shards.findIndex((s) => s.includes("src/views/chat/ChatView.send-outcome.test.tsx"));
  expect(ilpShard).not.toBe(sendShard);
  // WeightedShardSequencer.shard and .sort preserve determinism, stagger core-only buckets, and run heaviest files first.
  const specs = files.map((f) => ({ moduleId: `/repo/web/${f}` }));
  const fullShards = [1, 2, 3, 4].map((index) =>
    selectWeightedShard(items, index, 4, { reverseBuckets: false, firstShardBias: 10_000 }).map((x) => x.key),
  );
  const coreShards = [1, 2, 3, 4].map((index) =>
    selectWeightedShard(items, index, 4, { reverseBuckets: true, firstShardBias: 10_000 }).map((x) => x.key),
  );
  expect(new Set(fullShards.flat())).toEqual(new Set(files));
  expect(new Set(coreShards.flat())).toEqual(new Set(files));
  const fullIlp = fullShards.findIndex((s) => s.includes("src/views/settings-v2/InterfaceLayoutPage.test.tsx"));
  const coreIlp = coreShards.findIndex((s) => s.includes("src/views/settings-v2/InterfaceLayoutPage.test.tsx"));
  expect(fullIlp).not.toBe(coreIlp);
  const seq = new WeightedShardSequencer({ config: { root: "/repo/web", shard: { index: 1, count: 2 } } });
  const sharded = await seq.shard(specs);
  const sorted = await seq.sort(sharded);
  expect(sorted.length).toBe(sharded.length);
  expect(sorted.length).toBeGreaterThan(0);
  const sortedWeights = sorted.map((s) => testFileWeight(s.moduleId.replace("/repo/web/", ""), 4096));
  expect(sortedWeights).toEqual([...sortedWeights].sort((a, b) => b - a));
  // Cross-pass biases activate for large matrices (N >= 6) and stay empty for small ones.
  expect(crossPassShardBiases(4, false)).toEqual({});
  expect(Object.keys(crossPassShardBiases(20, false)).map(Number).sort((a, b) => a - b)).toEqual([19, 20]);
  expect(Object.keys(crossPassShardBiases(20, true)).map(Number).sort((a, b) => a - b)).toEqual([2, 3]);
});

it("keeps the test workers' compile cache under node_modules/.cache unless the caller chose one", () => {
  expect(testCompileCacheEnv({}).NODE_COMPILE_CACHE).toMatch(/[\\/]node_modules[\\/]\.cache[\\/]node-compile-cache$/);
  expect(testCompileCacheEnv({ NODE_COMPILE_CACHE: "/elsewhere" })).toEqual({ NODE_COMPILE_CACHE: "/elsewhere" });
});

it("runs this test file's worker with the compile cache on", () => {
  if (process.env.NODE_DISABLE_COMPILE_CACHE) return;
  expect(module.getCompileCacheDir?.()).toBeTruthy();
});
