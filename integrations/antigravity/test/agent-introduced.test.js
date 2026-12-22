import test from "node:test";
import assert from "node:assert/strict";
import { appendFileSync, mkdirSync, mkdtempSync, rmSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { DatabaseSync } from "node:sqlite";
import { startFakeNode, until as waitUntil } from "../../runtime-sdk/testing/fake-node.js";
import { createAgyRuntime } from "../lib/runtime.js";
import { createSummaryStateStore, isAgentIntroducedHead, isScheduledHead, summaryMetaOf } from "../lib/summary-db.js";

test("the scheduler fallback only accepts a structured first explicit request", () => {
  const header = "[SCHEDULED_JOB] id=sample-4 stage=test batch=2";
  const content = "<USER_REQUEST>\n" + header + "\n</USER_REQUEST>";
  const first = { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content };
  assert.equal(isScheduledHead(first), true);
  assert.equal(isScheduledHead({ step_index: 0, type: "USER_INPUT", content }), true);
  assert.equal(isScheduledHead({ ...first, source: "" }), true);
  for (const change of [
    { step_index: 1 }, { step_index: undefined }, { source: "SYSTEM" }, { source: "UNKNOWN" },
    { source: false }, { source: 0 }, { type: "SYSTEM_MESSAGE" }, { type: "SYSTEM_MESSAGE", source: undefined },
    { content: header }, { content: "Example:\n" + content }, { content: "<USER_REQUEST>\n" + content },
    { content: content.replace(header, "Quoted:\n" + header) }, { content: content.replace(" batch=2", "") },
  ]) assert.equal(isScheduledHead({ ...first, ...change }), false);
});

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
  const scheduledId = "11111111-2222-4333-8444-555555555553";
  const renamedId = "11111111-2222-4333-8444-555555555554";
  const legacyRunId = "11111111-2222-4333-8444-555555555555";
  const request = "<USER_REQUEST>\n[LOOP_TASK] id=sample-27 stage=check run=3\nCheck the queue.\n</USER_REQUEST>";
  const first = { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: request, created_at: iso };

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
  // Only the Node has a start record for this session. The companion sees
  // one explicit launch input and no .persona-session.json.
  writeTranscript(scheduledId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "Run inventory", created_at: iso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Inventory complete.", created_at: iso },
  ]);
  writeTranscript(legacyRunId, [
    { ...first, source: undefined },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Completed.", created_at: iso },
  ]);
  writeTranscript(renamedId, [
    first,
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Queue checked.", created_at: iso },
  ]);
  writeTranscript(codingParentId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "Fix bug", created_at: iso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Fixed.", created_at: iso },
    { step_index: 2, type: "USER_INPUT", source: "USER_EXPLICIT", content: "I'll take over.", created_at: iso },
    { step_index: 3, type: "PLANNER_RESPONSE", status: "DONE", content: "OK.", created_at: iso },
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
  // An idle summary can still carry a working flag after its native worker exits.
  ins.run(subImgId, "CASCADE_RUN_STATUS_IDLE", 1, 0, 2, "", asstUri, iso, parentId, 1, "image-generator");
  ins.run(oldSubImgId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "", asstUri, oldIso, parentId, 1, "image-generator");
  ins.run(legacyAsstId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "Legacy chat", asstUri, oldIso, "", 0, "");
  ins.run(codingParentId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "Fix bug", repoUri, iso, "", 0, "");
  ins.run(codingSubId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "", repoUri, iso, codingParentId, 1, "research");
  ins.run(scheduledId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "Inventory", repoUri, iso, "", 0, "");
  ins.run(renamedId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "Queue inspection", repoUri, iso, "", 0, "");
  ins.run(legacyRunId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "Queue inspection", repoUri, iso, "", 0, "");
  db.exec("ALTER TABLE conversation_summaries ADD COLUMN preview TEXT");
  db.exec("ALTER TABLE conversation_summaries ADD COLUMN last_user_input_step_index INTEGER DEFAULT -1");
  db.prepare("UPDATE conversation_summaries SET last_user_input_step_index = 4 WHERE conversation_id = ?").run(codingSubId);
  db.prepare("UPDATE conversation_summaries SET preview = title WHERE conversation_id IN (?, ?)").run(renamedId, legacyRunId);
  db.prepare("UPDATE conversation_summaries SET preview = ? WHERE conversation_id IN (?, ?, ?)")
    .run("[CRON_JOB] id=example-42 phase=scan round=2", parentId, codingParentId, scheduledId);
  db.close();

  const node = await startFakeNode(t);
  const logsOut = [];
  const assertNoStackOverflow = () => assert.doesNotMatch(logsOut.join("\n"), /Maximum call stack size exceeded/);
  const runtime = createAgyRuntime({
    home, agyDir, socketPath: node.path, log: (line) => logsOut.push(line),
    runtime: "agy2", launcher: "agy2", prefix: "agy2-", listDays: 7,
  });
  t.after(async () => { await runtime.stop(); });
  runtime.start();
  await node.ready;
  // 8 rows expected: oldSubImgId (30d old, not pinned) is pruned; legacyAsstId (30d old, pinned as assistant) stays.
  await waitUntil("sessions published", () => {
    assertNoStackOverflow();
    return node.last("runtime.sessions")?.sessions?.length === 8;
  });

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
  assert.equal(parentRow.scheduled_run, true);
  const scheduled = liveById["agy2-" + scheduledId];
  assert.equal(scheduled.started_by_persona, undefined);
  assert.equal(scheduled.agent_introduced, undefined);
  assert.equal(scheduled.scheduled_run, true, "scheduler evidence must reach the Node before ownership is restored");
  assert.equal(scheduled.runtime_followup, undefined);
  assert.equal(liveById["agy2-" + renamedId].scheduled_run, true, "a replaced preview keeps the original scheduling header");
  const legacyRun = liveById["agy2-" + legacyRunId];
  assert.equal(legacyRun.scheduled_run, true, "an omitted input source is explicit");
  assert.equal(legacyRun.runtime_followup, undefined);
  assert.equal(legacyRun.agent_introduced, undefined);
  assert.ok(!JSON.stringify(liveById).includes("sample-27"));
  assert.equal(liveById["agy2-" + codingSubId].runtime_followup, true);
  assert.equal(liveById["agy2-" + codingParentId].runtime_followup, true, "later input overrides a stale native index");
  assert.equal(liveById["agy2-" + codingParentId].scheduled_run, undefined, "a later explicit input vetoes scheduling");
  assert.ok(!JSON.stringify(liveById).includes("example-42"));
  assert.equal(parentRow.is_subagent, undefined);
  assert.equal(parentRow.agent_introduced, undefined);

  const legacyRow = liveById["agy2-" + legacyAsstId];
  assert.ok(legacyRow, "30d-old legitimate legacy assistant conversation stays pinned");
  assert.equal(legacyRow.is_subagent, undefined);
  assert.equal(legacyRow.agent_introduced, undefined);

  // 3. Normal non-assistant coding Agent subagent emits is_subagent + parent_session_id + agent_introduced so it folds under its parent (#14817).
  const codingSubRow = liveById["agy2-" + codingSubId];
  assert.equal(codingSubRow.agent_introduced, true);
  assert.equal(codingSubRow.is_subagent, true);
  assert.equal(codingSubRow.parent_session_id, "agy2-" + codingParentId);

  // 4. listHistory (sessions.history) marks legitimate assistant conversations assistant:true,
  //    excludes built-in subagents from assistant:true, and preserves is_subagent/parent_session_id for both assistant and coding subagents.
  const hist = await node.peer.call("sessions.history", {
    since: new Date(now.getTime() - 60 * 86_400_000).toISOString(),
    until: new Date(now.getTime() + 60_000).toISOString(),
    limit: 50,
  });
  assertNoStackOverflow();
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
  assert.equal(histById["agy2-" + codingSubId]?.is_subagent, true);

  // Exercise an unchanged cached listing and an appended input with a stale native index.
  const session_id = "agy2-" + renamedId;
  const refresh = async (title) => {
    const before = node.all("runtime.sessions").length;
    await node.peer.call("session.rename", { session_id, title });
    await waitUntil("listing refreshed", () => node.all("runtime.sessions").length > before);
    return node.last("runtime.sessions").sessions.find((row) => row.session_id === session_id);
  };
  assert.equal((await refresh("Queue status")).scheduled_run, true);
  const logs = join(agyDir, "brain", renamedId, ".system_generated", "logs");
  appendFileSync(join(logs, "transcript.jsonl"), JSON.stringify({ ...first, step_index: 2, content: "One more question." }) + "\n");
  const legacyLogs = join(agyDir, "brain", legacyRunId, ".system_generated", "logs");
  appendFileSync(join(legacyLogs, "transcript.jsonl"), JSON.stringify({ ...first, source: undefined, step_index: 2, content: "Continue." }) + "\n");
  const resumed = await refresh("Queue follow-up");
  assert.equal(resumed.runtime_followup, true);
  assert.equal(resumed.scheduled_run, undefined);
  const legacyResumed = node.last("runtime.sessions").sessions.find((row) => row.session_id === "agy2-" + legacyRunId);
  assert.equal(legacyResumed.runtime_followup, true);
  assert.equal(legacyResumed.scheduled_run, undefined);
  assert.equal(histById["agy2-" + codingSubId]?.parent_session_id, "agy2-" + codingParentId);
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

const varint = (n) => {
  const out = [];
  for (; n >= 0x80; n = Math.floor(n / 128)) out.push((n % 128) | 0x80);
  return [...out, n];
};
const bytesField = (field, bytes) => [...varint(field * 8 + 2), ...varint(bytes.length), ...bytes];
const varintField = (field, value) => [...varint(field * 8), ...varint(value)];
const textBytes = (s) => [...Buffer.from(s)];

function rawSummaryBlob({ parentId, rootId, mode } = {}) {
  const metadata = [
    ...(parentId ? bytesField(5, textBytes(parentId)) : []),
    ...(rootId ? bytesField(6, textBytes(rootId)) : []),
    ...(mode === undefined ? [] : varintField(25, mode)),
  ];
  return Uint8Array.from([...bytesField(17, metadata), ...varintField(22, 4)]);
}

test("summaryMetaOf and store.lineage parse raw_summary parent/root/mode and share the read cache", () => {
  const parentId = "562521e5-2971-4398-b69a-bffa0161fee4";
  const childId = "719f3790-4d46-4486-86e1-9d688aad8ae5";
  const parsed = summaryMetaOf(rawSummaryBlob({ parentId, rootId: parentId, mode: 2 }));
  assert.deepEqual(parsed, { mode: 2, parentId, rootId: parentId });
  assert.deepEqual(summaryMetaOf(rawSummaryBlob({ rootId: "not-a-uuid", mode: 1 })), {
    mode: 1, parentId: "", rootId: "",
  });
  assert.deepEqual(summaryMetaOf(null), { mode: undefined, parentId: "", rootId: "" });

  const dir = mkdtempSync(join(tmpdir(), "agy-summary-lineage-"));
  try {
    const dbPath = join(dir, "summaries.db");
    const db = new DatabaseSync(dbPath);
    db.exec(`CREATE TABLE conversation_summaries (
      conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER,
      step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT,
      parent_conversation_id TEXT, nesting_depth INTEGER, agent_name TEXT, raw_summary BLOB
    )`);
    db.prepare("INSERT INTO conversation_summaries VALUES (?,?,?,?,?,?,?,?,?,?,?,?)")
      .run(childId, "CASCADE_RUN_STATUS_RUNNING", 0, 0, 2, "", "[]", "2026-12-13T04:29:00Z", "", 0, "image-generator",
        rawSummaryBlob({ rootId: parentId, mode: 2 }));
    db.close();

    const store = createSummaryStateStore(dbPath);
    const modified = store.states().get(childId).last_modified_time;
    assert.deepEqual(store.lineage(childId, modified), { parentId: "", rootId: parentId, printMode: true });
    assert.equal(store.printMode(childId, modified), true);
    assert.equal(store.stats.modeReads, 1, "lineage and printMode must share one cached raw_summary read");
    store.close();
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("workflow/subagent runs without parent_conversation_id or SYSTEM_MESSAGE head stay out of assistant lists while standalone agy chats stay", async (t) => {
  const home = mkdtempSync(join(tmpdir(), "agy-workflow-subagent-"));
  t.after(() => rmSync(home, { recursive: true, force: true }));
  const agyDir = join(home, "agy");
  const asstDir = join(home, ".persona", "assistant");
  const repoDir = join(home, "repo");
  mkdirSync(agyDir, { recursive: true });
  mkdirSync(asstDir, { recursive: true });
  mkdirSync(repoDir, { recursive: true });

  const now = new Date();
  const iso = now.toISOString();
  const parentId = "b4ea5df4-f2f0-4cff-8dc6-def6da08a930";
  const workflowSubRunningId = "ccef5ae1-deef-4bc5-befa-96a6db561bad";
  const interactiveRootSubId = "a7eb5f92-8bad-4490-bd20-201ad3df0b88";
  const standaloneChatId = "12345678-1111-4222-8333-444444444441";
  const customMainAgentId = "12345678-1111-4222-8333-444444444442";

  const writeTranscript = (id, steps) => {
    const logs = join(agyDir, "brain", id, ".system_generated", "logs");
    mkdirSync(logs, { recursive: true });
    const file = join(logs, "transcript.jsonl");
    writeFileSync(file, steps.map((s) => JSON.stringify(s)).join("\n") + "\n");
    utimesSync(file, now, now);
  };

  writeTranscript(parentId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "Generate keyframes", created_at: iso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Working on them.", created_at: iso },
  ]);
  writeFileSync(join(agyDir, "brain", parentId, ".persona-session.json"), JSON.stringify({
    version: 1, raw_id: parentId, runtime: "agy", launcher: "agy", prefix: "agy-",
    created_at: now.getTime() - 60_000, cwd: asstDir,
    awaiting_first_message: false, assistant: true, deferred: false, closed: false,
  }) + "\n");

  // Running non-interactive workflow subagent in assistant dir: parent_conversation_id="", nesting_depth=0,
  // USER_EXPLICIT head, agent_name="image-generator", raw_summary root_conversation_id=parentId, mode=NON_INTERACTIVE(2).
  writeTranscript(workflowSubRunningId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "<USER_REQUEST>\nGenerate 1 image", created_at: iso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "RUNNING", content: "", created_at: iso },
  ]);

  // Interactive subagent in assistant dir lacking parent_conversation_id/nesting_depth columns, only raw_summary root_conversation_id.
  writeTranscript(interactiveRootSubId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "<USER_REQUEST>\nGenerate another image", created_at: iso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Saved.", created_at: iso },
  ]);

  // Standalone user agy conversation (INTERACTIVE, rootId === selfId, no agent_name).
  writeTranscript(standaloneChatId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "Refactor parser", created_at: iso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Done.", created_at: iso },
  ]);

  // Standalone top-level `agy --agent custom-main` conversation (INTERACTIVE, rootId === selfId, non-empty agent_name).
  writeTranscript(customMainAgentId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "Audit repo", created_at: iso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Looks good.", created_at: iso },
  ]);

  const asstUri = JSON.stringify([pathToFileURL(asstDir).href]);
  const repoUri = JSON.stringify([pathToFileURL(repoDir).href]);
  const db = new DatabaseSync(join(agyDir, "conversation_summaries.db"));
  db.exec(`CREATE TABLE conversation_summaries (
    conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER,
    step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT,
    parent_conversation_id TEXT, nesting_depth INTEGER, agent_name TEXT, raw_summary BLOB
  )`);
  const ins = db.prepare("INSERT INTO conversation_summaries VALUES (?,?,?,?,?,?,?,?,?,?,?,?)");
  ins.run(parentId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "Keyframes", asstUri, iso, "", 0, "", rawSummaryBlob({ rootId: parentId, mode: 1 }));
  ins.run(workflowSubRunningId, "CASCADE_RUN_STATUS_RUNNING", 1, 0, 2, "", asstUri, iso, "", 0, "image-generator", rawSummaryBlob({ rootId: parentId, mode: 2 }));
  ins.run(interactiveRootSubId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "", asstUri, iso, "", 0, "image-generator", rawSummaryBlob({ rootId: parentId, mode: 1 }));
  ins.run(standaloneChatId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "Refactor parser", repoUri, iso, "", 0, "", rawSummaryBlob({ rootId: standaloneChatId, mode: 1 }));
  ins.run(customMainAgentId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "Audit repo", repoUri, iso, "", 0, "custom-main", rawSummaryBlob({ rootId: customMainAgentId, mode: 1 }));
  db.close();

  const node = await startFakeNode(t);
  const runtime = createAgyRuntime({
    home, agyDir, socketPath: node.path, log: () => {},
    runtime: "agy", launcher: "agy", prefix: "agy-",
  });
  t.after(async () => { await runtime.stop(); });
  runtime.start();
  await node.ready;
  // 4 rows expected: workflowSubRunningId (NON_INTERACTIVE) is filtered out even while running.
  await waitUntil("sessions published", () => (node.last("runtime.sessions")?.sessions?.length ?? 0) === 4);

  const liveById = Object.fromEntries(node.last("runtime.sessions").sessions.map((r) => [r.session_id, r]));
  assert.equal(liveById["agy-" + workflowSubRunningId], undefined, "running NON_INTERACTIVE workflow subagent must be filtered out");

  const interactiveSub = liveById["agy-" + interactiveRootSubId];
  assert.ok(interactiveSub);
  assert.equal(interactiveSub.agent_introduced, true);
  assert.equal(interactiveSub.is_subagent, true);
  assert.equal(interactiveSub.parent_session_id, "agy-" + parentId);
  assert.equal(interactiveSub.started_by_persona, undefined);

  for (const id of [standaloneChatId, customMainAgentId]) {
    const row = liveById["agy-" + id];
    assert.ok(row, `standalone agy chat ${id} must remain listed`);
    assert.equal(row.is_subagent, undefined);
    assert.equal(row.agent_introduced, undefined);
    assert.equal(row.parent_session_id, undefined);
  }

  const hist = await node.peer.call("sessions.history", {
    since: new Date(now.getTime() - 86_400_000).toISOString(),
    until: new Date(now.getTime() + 60_000).toISOString(),
    limit: 50,
  });
  const histById = Object.fromEntries(hist.rows.map((r) => [r.session_id, r]));
  assert.equal(histById["agy-" + workflowSubRunningId], undefined, "NON_INTERACTIVE workflow subagent must stay out of listHistory");
  assert.equal(histById["agy-" + interactiveRootSubId]?.assistant, undefined);
  assert.equal(histById["agy-" + interactiveRootSubId]?.is_subagent, true);
  assert.equal(histById["agy-" + interactiveRootSubId]?.parent_session_id, "agy-" + parentId);
  assert.equal(histById["agy-" + parentId]?.assistant, true);
  assert.equal(histById["agy-" + standaloneChatId]?.is_subagent, undefined);
  assert.equal(histById["agy-" + customMainAgentId]?.is_subagent, undefined);
});

test("parallel invoke_subagent children are classified in the same listSessions pass from parent receipts without breaking parent background tracking", async (t) => {
  const home = mkdtempSync(join(tmpdir(), "agy-parallel-invoke-"));
  t.after(() => rmSync(home, { recursive: true, force: true }));
  const agyDir = join(home, "agy");
  const asstDir = join(home, ".persona", "assistant");
  mkdirSync(agyDir, { recursive: true });
  mkdirSync(asstDir, { recursive: true });

  const now = new Date();
  const t0 = new Date(now.getTime() - 5_000).toISOString();
  const t1 = new Date(now.getTime() - 2_000).toISOString();
  const tChild = now.toISOString();
  const parentId = "aaaaaaaa-1111-4222-8333-000000000001";
  const child1 = "bbbbbbbb-1111-4222-8333-000000000001";
  const child2 = "bbbbbbbb-1111-4222-8333-000000000002";

  const writeTranscript = (id, steps, mtime) => {
    const logs = join(agyDir, "brain", id, ".system_generated", "logs");
    mkdirSync(logs, { recursive: true });
    const file = join(logs, "transcript.jsonl");
    writeFileSync(file, steps.map((s) => JSON.stringify(s)).join("\n") + "\n");
    utimesSync(file, mtime, mtime);
  };

  writeTranscript(parentId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "Draw two scenes", created_at: t0 },
    {
      step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", created_at: t0,
      tool_calls: [
        { name: "invoke_subagent", args: { TypeName: "image-generator", Role: "Artist 1", Prompt: "Scene 1" } },
        { name: "invoke_subagent", args: { TypeName: "image-generator", Role: "Artist 2", Prompt: "Scene 2" } },
      ],
    },
    {
      step_index: 2, type: "GENERIC", status: "DONE", created_at: t1,
      content: `Created At: ${t1}\nCompleted At: ${t1}\nCreated the following subagent:\n${JSON.stringify({ conversationId: child1 })}\nThe subagent will send you a message when done.`,
    },
    {
      step_index: 3, type: "GENERIC", status: "DONE", created_at: t1,
      content: `Created At: ${t1}\nCompleted At: ${t1}\nCreated the following subagent:\n${JSON.stringify({ conversationId: child2 })}\nThe subagent will send you a message when done.`,
    },
  ], new Date(t1));
  writeFileSync(join(agyDir, "brain", parentId, ".persona-session.json"), JSON.stringify({
    version: 1, raw_id: parentId, runtime: "agy", launcher: "agy", prefix: "agy-",
    created_at: now.getTime() - 60_000, cwd: asstDir,
    awaiting_first_message: false, assistant: true, deferred: false, closed: false,
  }) + "\n");

  // Children are newer than parent and have NO parent_conversation_id, NO nesting_depth, NO agent_name,
  // NO raw_summary, NO cache metadata, and USER_EXPLICIT head.
  for (const cid of [child1, child2]) {
    writeTranscript(cid, [
      { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "Draw scene", created_at: tChild },
    ], now);
  }

  const asstUri = JSON.stringify([pathToFileURL(asstDir).href]);
  const db = new DatabaseSync(join(agyDir, "conversation_summaries.db"));
  db.exec(`CREATE TABLE conversation_summaries (
    conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER,
    step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT,
    parent_conversation_id TEXT, nesting_depth INTEGER, agent_name TEXT
  )`);
  const ins = db.prepare("INSERT INTO conversation_summaries VALUES (?,?,?,?,?,?,?,?,?,?,?)");
  ins.run(parentId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 4, "Draw scenes", asstUri, t1, "", 0, "");
  // child1 has assistant workspace, child2 has no workspace yet (falls back to home).
  ins.run(child1, "CASCADE_RUN_STATUS_RUNNING", 1, 0, 1, "", asstUri, tChild, "", 0, "");
  ins.run(child2, "CASCADE_RUN_STATUS_RUNNING", 1, 0, 1, "", "[]", tChild, "", 0, "");
  db.close();

  const node = await startFakeNode(t);
  const runtime = createAgyRuntime({
    home, agyDir, socketPath: node.path, log: () => {},
    runtime: "agy", launcher: "agy", prefix: "agy-",
  });
  t.after(async () => { await runtime.stop(); });
  runtime.start();
  await node.ready;
  await waitUntil("parent and parallel children published", () => (node.last("runtime.sessions")?.sessions?.length ?? 0) === 3);

  const liveById = Object.fromEntries(node.last("runtime.sessions").sessions.map((r) => [r.session_id, r]));
  assert.equal(liveById["agy-" + parentId].started_by_persona, true);
  assert.equal(liveById["agy-" + parentId].is_subagent, undefined);
  for (const cid of [child1, child2]) {
    const row = liveById["agy-" + cid];
    assert.ok(row, `child ${cid} row should exist`);
    assert.equal(row.agent_introduced, true, `child ${cid} must be flagged agent_introduced in same pass`);
    assert.equal(row.is_subagent, true, `child ${cid} must be flagged is_subagent in same pass`);
    assert.equal(row.parent_session_id, "agy-" + parentId, `child ${cid} must inherit parent_session_id`);
  }
});

test("cold-start rescan without parent conversation still classifies disk-persisted subagents in listSessions and listHistory", async (t) => {
  const home = mkdtempSync(join(tmpdir(), "agy-cold-orphan-subagent-"));
  t.after(() => rmSync(home, { recursive: true, force: true }));
  const agyDir = join(home, "agy");
  const asstDir = join(home, ".persona", "assistant");
  mkdirSync(agyDir, { recursive: true });
  mkdirSync(asstDir, { recursive: true });

  const now = new Date();
  const iso = now.toISOString();
  const missingParentId = "cccccccc-1111-4222-8333-000000000001";
  const subAgentNameOnlyId = "dddddddd-1111-4222-8333-000000000001";
  const subHeadOnlyId = "dddddddd-1111-4222-8333-000000000002";

  const writeTranscript = (id, steps) => {
    const logs = join(agyDir, "brain", id, ".system_generated", "logs");
    mkdirSync(logs, { recursive: true });
    const file = join(logs, "transcript.jsonl");
    writeFileSync(file, steps.map((s) => JSON.stringify(s)).join("\n") + "\n");
    utimesSync(file, now, now);
  };

  // Parent is NOT on disk at all (simulates cold restart before parent is opened/discovered).
  writeTranscript(subAgentNameOnlyId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "Generate image", created_at: iso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Done.", created_at: iso },
  ]);
  writeTranscript(subHeadOnlyId, [
    { step_index: 0, source: "SYSTEM", type: "SYSTEM_MESSAGE", content: `[Message] sender=${missingParentId} do work`, created_at: iso },
    { step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", content: "Done.", created_at: iso },
  ]);

  const asstUri = JSON.stringify([pathToFileURL(asstDir).href]);
  // Legacy schema without raw_summary or parent_conversation_id / nesting_depth columns, only agent_name.
  const db = new DatabaseSync(join(agyDir, "conversation_summaries.db"));
  db.exec(`CREATE TABLE conversation_summaries (
    conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER,
    step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT, agent_name TEXT
  )`);
  const ins = db.prepare("INSERT INTO conversation_summaries VALUES (?,?,?,?,?,?,?,?,?)");
  ins.run(subAgentNameOnlyId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "", asstUri, iso, "image-generator");
  ins.run(subHeadOnlyId, "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "", asstUri, iso, "");
  db.close();

  const node = await startFakeNode(t);
  const runtime = createAgyRuntime({
    home, agyDir, socketPath: node.path, log: () => {},
    runtime: "agy", launcher: "agy", prefix: "agy-",
  });
  t.after(async () => { await runtime.stop(); });
  runtime.start();
  await node.ready;
  await waitUntil("cold subagents published", () => (node.last("runtime.sessions")?.sessions?.length ?? 0) === 2);

  const liveById = Object.fromEntries(node.last("runtime.sessions").sessions.map((r) => [r.session_id, r]));
  for (const cid of [subAgentNameOnlyId, subHeadOnlyId]) {
    assert.equal(liveById["agy-" + cid]?.is_subagent, true);
    assert.equal(liveById["agy-" + cid]?.agent_introduced, true);
  }

  const hist = await node.peer.call("sessions.history", {
    since: new Date(now.getTime() - 86_400_000).toISOString(),
    until: new Date(now.getTime() + 60_000).toISOString(),
    limit: 50,
  });
  const histById = Object.fromEntries(hist.rows.map((r) => [r.session_id, r]));
  for (const cid of [subAgentNameOnlyId, subHeadOnlyId]) {
    assert.equal(histById["agy-" + cid]?.assistant, undefined, `cold listHistory must not mark ${cid} as assistant`);
    assert.equal(histById["agy-" + cid]?.is_subagent, true, `cold listHistory must mark ${cid} as is_subagent`);
    assert.equal(histById["agy-" + cid]?.agent_introduced, true);
  }
});

test("running coding invoke_subagent children emit is_subagent and parent_session_id in same pass (#14817)", async (t) => {
  const home = mkdtempSync(join(tmpdir(), "agy-coding-subagent-running-"));
  t.after(() => rmSync(home, { recursive: true, force: true }));
  const agyDir = join(home, "agy");
  const repoDir = join(home, "repo");
  mkdirSync(agyDir, { recursive: true });
  mkdirSync(repoDir, { recursive: true });

  const now = new Date();
  const t0 = new Date(now.getTime() - 5_000).toISOString();
  const t1 = new Date(now.getTime() - 2_000).toISOString();
  const tChild = now.toISOString();
  const parentId = "eeeeeeee-1111-4222-8333-000000000001";
  const childRunningId = "eeeeeeee-1111-4222-8333-000000000002";

  const writeTranscript = (id, steps, mtime) => {
    const logs = join(agyDir, "brain", id, ".system_generated", "logs");
    mkdirSync(logs, { recursive: true });
    const file = join(logs, "transcript.jsonl");
    writeFileSync(file, steps.map((s) => JSON.stringify(s)).join("\n") + "\n");
    utimesSync(file, mtime, mtime);
  };

  writeTranscript(parentId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "Audit perf", created_at: t0 },
    {
      step_index: 1, type: "PLANNER_RESPONSE", status: "DONE", created_at: t0,
      tool_calls: [{ name: "invoke_subagent", args: { TypeName: "research", Role: "Perf Auditor", Prompt: "Scan" } }],
    },
    {
      step_index: 2, type: "GENERIC", status: "DONE", created_at: t1,
      content: `Created At: ${t1}\nCompleted At: ${t1}\nCreated the following subagent:\n${JSON.stringify({ conversationId: childRunningId })}\n`,
    },
  ], new Date(t1));

  writeTranscript(childRunningId, [
    { step_index: 0, type: "USER_INPUT", source: "USER_EXPLICIT", content: "Scan", created_at: tChild },
  ], now);

  const repoUri = JSON.stringify([pathToFileURL(repoDir).href]);
  const db = new DatabaseSync(join(agyDir, "conversation_summaries.db"));
  db.exec(`CREATE TABLE conversation_summaries (
    conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER,
    step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT,
    parent_conversation_id TEXT, nesting_depth INTEGER, agent_name TEXT
  )`);
  const ins = db.prepare("INSERT INTO conversation_summaries VALUES (?,?,?,?,?,?,?,?,?,?,?)");
  ins.run(parentId, "CASCADE_RUN_STATUS_RUNNING", 1, 0, 3, "Audit perf", repoUri, t1, "", 0, "");
  ins.run(childRunningId, "CASCADE_RUN_STATUS_RUNNING", 1, 0, 1, "", repoUri, tChild, "", 0, "");
  db.close();

  const node = await startFakeNode(t);
  const runtime = createAgyRuntime({
    home, agyDir, socketPath: node.path, log: () => {},
    runtime: "agy", launcher: "agy", prefix: "agy-",
  });
  t.after(async () => { await runtime.stop(); });
  runtime.start();
  await node.ready;
  await waitUntil("coding parent and running child published", () => (node.last("runtime.sessions")?.sessions?.length ?? 0) === 2);

  const liveById = Object.fromEntries(node.last("runtime.sessions").sessions.map((r) => [r.session_id, r]));
  assert.equal(liveById["agy-" + parentId]?.is_subagent, undefined);
  const childRow = liveById["agy-" + childRunningId];
  assert.ok(childRow);
  assert.equal(childRow.status, "working");
  assert.equal(childRow.agent_introduced, true);
  assert.equal(childRow.is_subagent, true);
  assert.equal(childRow.parent_session_id, "agy-" + parentId);
});
