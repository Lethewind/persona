import test from "node:test";
import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, rmSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { DatabaseSync } from "node:sqlite";
import { startFakeNode, until as waitUntil } from "../../runtime-sdk/testing/fake-node.js";
import { createAgyRuntime } from "../lib/runtime.js";
import { createSummaryStateStore, isAgentIntroducedHead } from "../lib/summary-db.js";

test("isAgentIntroducedHead and summary-db hierarchy columns with legacy fallback", () => {
  assert.equal(isAgentIntroducedHead([{ type: "USER_INPUT", source: "USER_EXPLICIT", content: "hi" }]), false);
  assert.equal(isAgentIntroducedHead([{ type: "USER_INPUT", source: "SYSTEM", content: "wake" }]), false);
  assert.equal(isAgentIntroducedHead([{ type: "SYSTEM_MESSAGE", content: "[Message] sender=11111111-2222-3333-4444-555555555555" }]), true);
  assert.equal(isAgentIntroducedHead([{ type: "USER_INPUT", source: "SUBAGENT", content: "task" }]), true);
  const dir = mkdtempSync(join(tmpdir(), "agy-summary-agent-intro-"));
  try {
    const modern = join(dir, "m.db"), legacy = join(dir, "l.db");
    const db = new DatabaseSync(modern);
    db.exec("CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT, parent_conversation_id TEXT, nesting_depth INTEGER, agent_name TEXT)");
    const ins = db.prepare("INSERT INTO conversation_summaries VALUES (?,?,?,?,?,?,?,?,?,?,?)");
    ins.run("c1", "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "W", "[]", "2026-12-01T00:00:00Z", "p1", 1, "w1");
    ins.run("r1", "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "M", "[]", "2026-12-01T00:00:00Z", "", 0, "");
    db.close();
    const s = createSummaryStateStore(modern), st = s.states();
    assert.deepEqual([st.get("c1").parent_conversation_id, st.get("c1").nesting_depth, st.get("r1").nesting_depth], ["p1", 1, 0]);
    s.close();
    const ldb = new DatabaseSync(legacy);
    ldb.exec("CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)");
    ldb.prepare("INSERT INTO conversation_summaries VALUES (?,?,?,?,?,?,?,?)").run("o1", "CASCADE_RUN_STATUS_IDLE", 0, 0, 1, "Old", "[]", "2026-12-01T00:00:00Z");
    ldb.close();
    const ls = createSummaryStateStore(legacy);
    assert.deepEqual([ls.get("o1").title, ls.get("o1").parent_conversation_id], ["Old", undefined]);
    ls.close();
  } finally { rmSync(dir, { recursive: true, force: true }); }
});

test("agy built-in subagents in assistant dir emit is_subagent+parent_session_id, stay out of assistant lists/history, and preserve coding agents", async (t) => {
  const home = mkdtempSync(join(tmpdir(), "agy-asst-subagent-"));
  t.after(() => rmSync(home, { recursive: true, force: true }));
  const agyDir = join(home, "agy");
  const asstDir = join(home, ".persona", "assistant");
  const repoDir = join(home, "repo");
  mkdirSync(agyDir, { recursive: true });
  mkdirSync(asstDir, { recursive: true });
  mkdirSync(repoDir, { recursive: true });

  const now = new Date();
  const iso = now.toISOString();
  const old = new Date(now.getTime() - 30 * 86_400_000);
  const oldIso = old.toISOString();
  const parentId = "562521e5-2971-4398-b69a-bffa0161fee4";
  const subImgId = "719f3790-4d46-4486-86e1-9d688aad8ae5";
  const oldSubImgId = "8cfdc9b0-46ef-41ce-b6d3-4510bb997f8e";
  const legacyAsstId = "febbe963-0000-4000-8000-000000000001";
  const codingParentId = "11111111-2222-4333-8444-555555555551";
  const codingSubId = "11111111-2222-4333-8444-555555555552";

  const writeTranscript = (id, steps, mtime = now) => {
    const logs = join(agyDir, "brain", id, ".system_generated", "logs");
    mkdirSync(logs, { recursive: true });
    const file = join(logs, "transcript.jsonl");
    writeFileSync(file, steps.map((s) => JSON.stringify(s)).join("\n") + "\n");
    utimesSync(file, mtime, mtime);
  };

  writeTranscript(parentId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "Make a guide", created_at: iso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Done.", created_at: iso },
  ]);
  writeFileSync(join(agyDir, "brain", parentId, ".persona-session.json"), JSON.stringify({
    version: 1, raw_id: parentId, runtime: "agy2", launcher: "agy2", prefix: "agy2-",
    created_at: now.getTime() - 60_000, cwd: asstDir,
    awaiting_first_message: false, assistant: true, deferred: false, closed: false,
  }) + "\n");

  // Built-in image-generator subagent spawned inside assistant dir: no .persona-session.json,
  // SYSTEM_MESSAGE head, parent_conversation_id + nesting_depth=1, empty title.
  writeTranscript(subImgId, [
    { step_index: 0, source: "SYSTEM", type: "SYSTEM_MESSAGE", content: `[Message] sender=${parentId} generate image`, created_at: iso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Image saved.", created_at: iso },
  ]);

  // 30-day-old built-in subagent in assistant dir: must NOT be pinned by assistants set past listDays.
  writeTranscript(oldSubImgId, [
    { step_index: 0, source: "SYSTEM", type: "SYSTEM_MESSAGE", content: `[Message] sender=${parentId} old image`, created_at: oldIso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Old image.", created_at: oldIso },
  ], old);

  // 30-day-old legacy unpersisted assistant conversation (no .persona-session.json, nesting_depth=0,
  // USER_INPUT head): MUST remain pinned by assistants set even past listDays.
  writeTranscript(legacyAsstId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "Hello assistant", created_at: oldIso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Hi!", created_at: oldIso },
  ], old);

  // Normal non-assistant coding Agent and its subagent (#19545 contract).
  writeTranscript(codingParentId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "Fix bug", created_at: iso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Fixed.", created_at: iso },
  ]);
  writeTranscript(codingSubId, [
    { step_index: 0, source: "SYSTEM", type: "SYSTEM_MESSAGE", content: `[Message] sender=${codingParentId} research`, created_at: iso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Findings.", created_at: iso },
  ]);

  const asstUri = JSON.stringify([pathToFileURL(asstDir).href]);
  const repoUri = JSON.stringify([pathToFileURL(repoDir).href]);
  const db = new DatabaseSync(join(agyDir, "conversation_summaries.db"));
  db.exec(`CREATE TABLE conversation_summaries (
    conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER,
    step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT,
    parent_conversation_id TEXT, nesting_depth INTEGER, agent_name TEXT
  )`);
  const ins = db.prepare("INSERT INTO conversation_summaries VALUES (?,?,?,?,?,?,?,?,?,?,?)");
  ins.run(parentId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "Guide", asstUri, iso, "", 0, "");
  ins.run(subImgId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "", asstUri, iso, parentId, 1, "image-generator");
  ins.run(oldSubImgId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "", asstUri, oldIso, parentId, 1, "image-generator");
  ins.run(legacyAsstId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "Legacy chat", asstUri, oldIso, "", 0, "");
  ins.run(codingParentId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "Fix bug", repoUri, iso, "", 0, "");
  ins.run(codingSubId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "", repoUri, iso, codingParentId, 1, "research");
  db.close();

  const node = await startFakeNode(t);
  const runtime = createAgyRuntime({
    home, agyDir, socketPath: node.path, log: () => {},
    runtime: "agy2", launcher: "agy2", prefix: "agy2-", listDays: 7,
  });
  t.after(async () => { await runtime.stop(); });
  runtime.start();
  await node.ready;
  // 5 rows expected: oldSubImgId (30d old, not pinned) is pruned; legacyAsstId (30d old, pinned as assistant) stays.
  await waitUntil("sessions published", () => (node.last("runtime.sessions")?.sessions?.length ?? 0) === 5);

  const liveById = Object.fromEntries(node.last("runtime.sessions").sessions.map((r) => [r.session_id, r]));

  // 1. Assistant-dir built-in subagent carries is_subagent + parent_session_id + agent_introduced,
  //    has no started_by_persona, and old subagents are NOT pinned in rt.recent as assistants.
  const imgRow = liveById["agy2-" + subImgId];
  assert.equal(imgRow.agent_introduced, true);
  assert.equal(imgRow.is_subagent, true);
  assert.equal(imgRow.parent_session_id, "agy2-" + parentId);
  assert.equal(imgRow.started_by_persona, undefined);
  assert.equal(liveById["agy2-" + oldSubImgId], undefined, "30d-old built-in subagent must not be pinned as an assistant");

  // 2. Legitimate assistant conversations remain pinned, non-subagent, and non-agent-introduced.
  const parentRow = liveById["agy2-" + parentId];
  assert.equal(parentRow.started_by_persona, true);
  assert.equal(parentRow.is_subagent, undefined);
  assert.equal(parentRow.agent_introduced, undefined);

  const legacyRow = liveById["agy2-" + legacyAsstId];
  assert.ok(legacyRow, "30d-old legitimate legacy assistant conversation stays pinned");
  assert.equal(legacyRow.is_subagent, undefined);
  assert.equal(legacyRow.agent_introduced, undefined);

  // 3. Normal non-assistant coding Agent subagent preserves #19545 contract: agent_introduced=true without forcing is_subagent.
  const codingSubRow = liveById["agy2-" + codingSubId];
  assert.equal(codingSubRow.agent_introduced, true);
  assert.equal(codingSubRow.is_subagent, undefined);
  assert.equal(codingSubRow.parent_session_id, undefined);

  // 4. listHistory (sessions.history) marks legitimate assistant conversations assistant:true,
  //    but excludes both built-in subagents from assistant:true and preserves is_subagent/parent_session_id.
  const hist = await node.peer.call("sessions.history", {
    since: new Date(now.getTime() - 60 * 86_400_000).toISOString(),
    until: new Date(now.getTime() + 60_000).toISOString(),
    limit: 50,
  });
  const histById = Object.fromEntries(hist.rows.map((r) => [r.session_id, r]));
  assert.equal(histById["agy2-" + parentId]?.assistant, true);
  assert.equal(histById["agy2-" + legacyAsstId]?.assistant, true);
  for (const sid of [subImgId, oldSubImgId]) {
    assert.equal(histById["agy2-" + sid]?.assistant, undefined);
    assert.equal(histById["agy2-" + sid]?.is_subagent, true);
    assert.equal(histById["agy2-" + sid]?.parent_session_id, "agy2-" + parentId);
    assert.equal(histById["agy2-" + sid]?.agent_introduced, true);
  }
  assert.equal(histById["agy2-" + codingSubId]?.assistant, undefined);
  assert.equal(histById["agy2-" + codingSubId]?.agent_introduced, true);
  assert.equal(histById["agy2-" + codingSubId]?.is_subagent, undefined);
});

test("agy legacy summary DB without hierarchy columns still flags assistant-dir SYSTEM_MESSAGE subagent via subHead", async (t) => {
  const home = mkdtempSync(join(tmpdir(), "agy-asst-subhead-"));
  t.after(() => rmSync(home, { recursive: true, force: true }));
  const agyDir = join(home, "agy");
  const asstDir = join(home, ".persona", "assistant");
  mkdirSync(agyDir, { recursive: true });
  mkdirSync(asstDir, { recursive: true });

  const now = new Date();
  const iso = now.toISOString();
  const subId = "aa423e73-3d87-4aeb-9f43-b5d5e9887e0c";
  const logs = join(agyDir, "brain", subId, ".system_generated", "logs");
  mkdirSync(logs, { recursive: true });
  const file = join(logs, "transcript.jsonl");
  writeFileSync(file, [
    JSON.stringify({ step_index: 0, source: "SYSTEM", type: "SYSTEM_MESSAGE", content: "[Message] sender=562521e5-2971-4398-b69a-bffa0161fee4", created_at: iso }),
    JSON.stringify({ step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "ok", created_at: iso }),
  ].join("\n") + "\n");
  utimesSync(file, now, now);

  // Legacy schema without parent_conversation_id / nesting_depth columns.
  const db = new DatabaseSync(join(agyDir, "conversation_summaries.db"));
  db.exec(`CREATE TABLE conversation_summaries (
    conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER,
    step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT
  )`);
  db.prepare("INSERT INTO conversation_summaries VALUES (?,?,?,?,?,?,?,?)")
    .run(subId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "", JSON.stringify([pathToFileURL(asstDir).href]), iso);
  db.close();

  const node = await startFakeNode(t);
  const runtime = createAgyRuntime({
    home, agyDir, socketPath: node.path, log: () => {},
    runtime: "agy", launcher: "agy", prefix: "agy-",
  });
  t.after(async () => { await runtime.stop(); });
  runtime.start();
  await node.ready;
  await waitUntil("subhead session published", () => (node.last("runtime.sessions")?.sessions?.length ?? 0) === 1);

  const row = node.last("runtime.sessions").sessions[0];
  assert.equal(row.session_id, "agy-" + subId);
  assert.equal(row.agent_introduced, true);
  assert.equal(row.is_subagent, true);
  assert.equal(row.parent_session_id, undefined);
});
