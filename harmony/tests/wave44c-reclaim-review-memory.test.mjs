import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { parseWorkspaceInventory, parseWorkspaceRemoval, reclaimBlockerKey } from '../entry/src/main/ets/core/AgentWorktree.ts';
import { harness as trayHarness } from './support/assistant-tray-board.mjs';
import { isMeaningfulTime } from '../entry/src/main/ets/core/TimeRule.ts';
import { activityFeedRound, auditTime, compareAuditTime } from '../entry/src/main/ets/core/BackgroundActivity.ts';
import { buildConversationFeedPath, extractFeedPlansIndex, hydrateFeedItemsWithPlans, MAIN_FEED_TAIL_LIMIT } from '../entry/src/main/ets/core/FeedTailProtocol.ts';

const read = (path) => readFileSync(new URL('../entry/src/main/ets/' + path, import.meta.url), 'utf8');
const stubs = new Map([
  ['@kit.ArkTS', `export const url = {URL:{parseURL:(raw, base)=>new URL(raw, base)}};
    export const util = {generateRandomUUID:()=>crypto.randomUUID(),
      TextDecoder:{create:(encoding, options)=>({decodeToString:bytes=>new TextDecoder(encoding,options).decode(bytes)})}};`],
  ['../design/Strings', 'export const tr = key => key; export const trError = tr;'],
  ['../platform/HubTransport', 'export class HttpFailure extends Error {constructor(status, code) {super(code); this.status=status; this.code=code}}'],
  ['./HubRepository', 'export const segment=encodeURIComponent;'],
  ['./ProjectCatalog', 'export class ProjectWorktree {}']
]);
registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return {url: 'data:text/javascript,' + encodeURIComponent(stubs.get(specifier)), shortCircuit:true};
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+|@Computed\s+/g, '');
    return {source:stripTypeScriptTypes(source, {mode:'transform'}), format:'module', shortCircuit:true};
  }
});
const { ReviewCenterStore } = await import('../entry/src/main/ets/models/ReviewCenterStore.ets');
const { WorktreeActions } = await import('../entry/src/main/ets/models/WorktreeActions.ets');
const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { reconcileBoundRows } = await import('../entry/src/main/ets/models/RowBinding.ets');
const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const { REVIEW_OWNER_READ_BUDGET_BYTES } = await import('../entry/src/main/ets/core/ReviewShares.ts');

test('signed preview and confirmation select exactly one workspace on the originating machine', async () => {
  const item = {resource_id:'workspace-a', resource_kind:'managed_worktree', path:'/projects/a', task_title:'Closed task', can_reclaim:true, preview_token:'signed'};
  const report = {machine_id:'computer/a', managed_worktrees:[item]};
  const receipt = {machine_id:'computer/a', items:[{resource_id:item.resource_id, resource_kind:item.resource_kind, removed:true}]};
  const calls = [];
  const model = {repo:()=>({requestDirect:async (path, method, body) => {
    calls.push({path,method,body});
    return body.confirm ? receipt : report;
  }})};
  const [target] = (await WorktreeActions.workspaceInventory(model, report.machine_id, true)).items;
  assert.deepEqual(await WorktreeActions.confirmWorkspaceReclaim(model, report.machine_id, target), {state:'removed',blocker:''});
  assert.deepEqual(calls, [
    {path:'/api/v1/machines/computer%2Fa/storage/reclaim',method:'POST',body:{dry_run:true}},
    {path:'/api/v1/machines/computer%2Fa/storage/reclaim',method:'POST',body:{confirm:true,selections:[{resource_id:item.resource_id,preview_token:'signed'}]}}
  ]);
  for (const overrides of [{skip_reason:'retention_pending'}, {can_reclaim:'true'}, {resource_kind:'unknown_worktree'}]) {
    const [blocked] = parseWorkspaceInventory({...report, managed_worktrees:[{...item, ...overrides}]}, report.machine_id).items;
    assert.equal(blocked.eligible, false);
    assert.equal(blocked.previewToken, '');
    await assert.rejects(WorktreeActions.confirmWorkspaceReclaim(model, report.machine_id, blocked), /tree_preview_changed/);
  }
  assert.equal(calls.length, 2);
  assert.throws(() => parseWorkspaceInventory({...report, managed_worktrees:[item,item]}, report.machine_id), /tree_preview_changed/);
  assert.throws(() => parseWorkspaceRemoval(receipt, 'another-computer', item.resource_id, item.resource_kind), /result_unknown/);
  assert.throws(() => parseWorkspaceRemoval(receipt, report.machine_id, 'another-workspace', item.resource_kind), /result_unknown/);
  assert.deepEqual(parseWorkspaceRemoval({...receipt, items:[{...receipt.items[0],removed:false,skip_reason:'worktree_dirty'}]}, report.machine_id, item.resource_id, item.resource_kind), {state:'skipped',blocker:'worktree_dirty'});
});

test('an indeterminate removal clears the preview and offers a read-only inventory refresh', async () => {
  const source = read('components/AgentRepositoryRows.ets');
  const methods = between(source, '  private ticket()', '  private retentionText()');
  const Panel = component(methods, {Wire, WorktreeActions, reclaimBlockerKey, tr: key => key, HttpFailure: Error});
  const panel = new Panel();
  const id = 'a'.repeat(64);
  const machine = 'machine-a';
  const resource = {resource_id: id, resource_kind: 'managed_worktree', path: '/work/a', can_reclaim: true};
  const calls = [];
  let previews = 0;
  const repo = {
    async requestDirect(path, method, payload) {
      calls.push([method, path, payload]);
      if (payload.confirm) return {machine_id: machine, items: [{
        resource_id: id, resource_kind: resource.resource_kind, removed: false, skip_reason: 'operation_unknown'
      }]};
      return {machine_id: machine, managed_worktrees: [{...resource, preview_token: payload.dry_run ? 'preview-' + ++previews : ''}]};
    },
    async call() { return {manager: 'owner', workspace_cleanup_retention: '24h'}; }
  };
  Object.assign(panel, {alive: true, expanded: true, sequence: 0, machine: {id: machine, key: () => machine},
    owner: {connected: true, repo: () => repo, scope: () => 'scope', connectionGeneration: () => 1,
      owns: () => true, profile: {manager: 'owner'}}, onReclaimed: () => assert.fail('unconfirmed removal')});
  await panel.load();
  await panel.prepare(panel.items[0]);
  const approved = panel.preview;
  await panel.confirm(approved);
  assert.equal(panel.error, 'w44c_reclaim_unknown');
  assert.equal(panel.receipt, '');
  assert.equal(panel.preview, undefined);
  assert.deepEqual(panel.items, []);
  await panel.confirm(approved);
  await panel.load();
  assert.deepEqual(calls.map(call => call[2]), [
    {}, {dry_run: true}, {confirm: true, selections: [{resource_id: id, preview_token: 'preview-1'}]}, {}
  ]);
  await panel.prepare(panel.items[0]);
  await panel.confirm(approved);
  await panel.confirm(panel.preview);
  assert.deepEqual(calls.map(call => call[0]), ['GET', 'POST', 'POST', 'GET', 'POST', 'POST']);
  assert.deepEqual(calls.slice(4).map(call => call[2]), [
    {dry_run: true}, {confirm: true, selections: [{resource_id: id, preview_token: 'preview-2'}]}
  ]);
  assert.match(source, /'w44c_reclaim_unknown' \? 'refresh' : 'retry'\), \(\) => \{ void this\.load\(\)/);
});

test('a slow retention read cannot hold up a signed preview or leak its settings after dismissal', async () => {
  const source = read('components/AgentRepositoryRows.ets');
  const Panel = component(between(source, '  private ticket()', '  private retentionText()'), {Wire, WorktreeActions, reclaimBlockerKey, tr:key=>key, HttpFailure:Error});
  const settings = Promise.withResolvers(), started = Promise.withResolvers();
  const machine='computer', row={resource_id:'checkout', resource_kind:'managed_worktree', path:'/project', can_reclaim:true};
  let previews=0;
  const repo={async call(){started.resolve(); return settings.promise;}, async requestDirect(_path,_method,body){
    if (body.dry_run) previews++;
    return {machine_id:machine,managed_worktrees:[{...row,preview_token:body.dry_run?'signed':''}]};
  }};
  const panel=Object.assign(new Panel(), {alive:true,expanded:true,sequence:0,retention:'',machine:{id:machine,key:()=>machine},
    owner:{connected:true,repo:()=>repo,scope:()=>'scope',connectionGeneration:()=>1,owns:()=>true,profile:{manager:'owner'}}});
  const loading=panel.load(); await started.promise; await new Promise(resolve=>setImmediate(resolve));
  try {
    assert.equal(panel.busy,false);
    await panel.prepare(panel.items[0]); assert.equal(previews,1); assert.equal(panel.preview.previewToken,'signed');
  } finally {panel.expanded=false; settings.resolve({manager:'owner',workspace_cleanup_retention:'24h'}); await loading;}
  assert.equal(panel.retention,'');
});

test('a newer workspace kind remains visible but never enables reclaim; blocker copy never displays a wire code', () => {
  const row={resource_id:'future',resource_kind:'new_checkout',path:'/repo',can_reclaim:true,preview_token:'signed'};
  const report=parseWorkspaceInventory({machine_id:'computer',managed_worktrees:[row]},'computer');
  assert.equal(report.items.length,1); assert.equal(report.items[0].path,'/repo');
  assert.equal(report.items[0].eligible,false); assert.equal(report.items[0].previewToken,'');
  const source=read('components/AgentRepositoryRows.ets');
  const Panel=component(between(source,'  private blockerText(', '  private retentionText()'),{tr:key=>key,reclaimBlockerKey});
  for (const reason of ['operation_busy','inspection_failed','persistence_failed','vendor_future_block']) {
    assert.equal(new Panel().blockerText(reason),reclaimBlockerKey(reason));
    if (reason!=='vendor_future_block') assert.notEqual(reclaimBlockerKey(reason),'w44c_retained');
  }
});

test('the manager can confirm physical removal without confirming the cleanup record', () => {
  const row = {resource_id:'workspace-a', resource_kind:'empty_workspace', removed:true, skip_reason:'persistence_failed'};
  const parse = value => parseWorkspaceRemoval({machine_id:'computer-a', items:[value]}, 'computer-a', row.resource_id, row.resource_kind);
  assert.deepEqual(parse(row), {state:'removed_unrecorded',blocker:''});
  assert.deepEqual(parse({...row,removed:false}), {state:'skipped',blocker:'persistence_failed'});
  for (const invalid of [{...row,removed:'true'}, {...row,skip_reason:null}, {...row,skip_reason:'operation_unknown'}, {...row,skip_reason:'worktree_dirty'}, {...row,resource_id:'another'}]) {
    assert.throws(() => parse(invalid), /result_unknown/);
  }
});

test('confirmed removal names the exact signed path even when the manager cannot save the cleanup record', async () => {
  const source = read('components/AgentRepositoryRows.ets');
  const strings = JSON.parse(readFileSync(new URL('../entry/src/main/resources/base/element/wave44c_reclaim_review_memory.json', import.meta.url), 'utf8')).string;
  const tr = key => strings.find(row => row.name === key)?.value ?? key;
  const Panel = component(between(source, '  private ticket()', '  private retentionText()'), {Wire, WorktreeActions, reclaimBlockerKey, tr, HttpFailure: Error});
  const machine = 'computer-a', path = '/projects/build$$/$&/worktree';
  const target = {resource_id:'workspace-a', resource_kind:'managed_worktree', path, task_title:'Shared task', can_reclaim:true};
  for (const warning of ['', 'persistence_failed']) {
    const calls = []; let refreshed = 0, removed = false;
    const repo = {async call() { return {manager:'owner'}; }, async requestDirect(_path, method, payload) {
      calls.push([method,payload]);
      if (payload.confirm) {
        removed = true;
        return {machine_id:machine, items:[{resource_id:target.resource_id, resource_kind:target.resource_kind, removed:true, skip_reason:warning}]};
      }
      return {machine_id:machine, managed_worktrees:removed ? [] : [{...target, preview_token:payload.dry_run ? 'signed' : ''}]};
    }};
    const owner = {connected:true, repo:()=>repo, scope:()=>'scope', connectionGeneration:()=>1, owns:()=>true, profile:{manager:'owner'}};
    const panel = Object.assign(new Panel(), {alive:true, expanded:true, sequence:0, machine:{id:machine,key:()=>machine}, owner,
      onReclaimed:origin=>{ assert.equal(origin,owner); refreshed++; }});
    await panel.load(); await panel.prepare(panel.items[0]);
    const approved = panel.preview;
    await panel.confirm(approved);
    assert.equal(panel.error, '');
    assert.equal(panel.receipt, warning ? `Removed ${path}, but the cleanup record could not be saved.` : `Removal of ${path} confirmed`);
    assert.equal(refreshed, 1); assert.deepEqual(panel.items, []); assert.equal(panel.preview, undefined);
    await panel.confirm(approved);
    assert.deepEqual(calls.map(([verb]) => verb), ['GET','POST','POST','GET']);
    assert.deepEqual(calls[2][1], {confirm:true,selections:[{resource_id:'workspace-a',preview_token:'signed'}]});
    assert.equal(panel.workspaceText('w44c_confirm_reclaim', approved.path), `Reclaim the workspace at ${path}?`);
    assert.match(source, /this\.note\(this\.workspaceText\('w44c_confirm_reclaim', item\.path\)\)/);
  }
});

test('confirmed reclaim receipts do not invent a server-side reclaim time', () => {
  const source = read('components/AgentRepositoryRows.ets');
  assert.doesNotMatch(source, /phoneWhenText|Date\.now\(\).*w44c_reclaimed|\{when\}/);
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const strings = readFileSync(new URL('../entry/src/main/resources/' + locale + '/element/wave44c_reclaim_review_memory.json', import.meta.url), 'utf8');
    assert.match(strings, /"name": "w44c_reclaimed"/);
    assert.doesNotMatch(strings, /"name": "w44c_reclaimed"[^\n]*\{when\}/);
  }
});

function reviewClient(get) {
  let generation = 1;
  const writes = [];
  const repo = {
    transport:{requestBytes:get},
    async call(path, method='GET') {
      assert.equal(path, '/api/v1/review-shares');
      assert.equal(method, 'GET');
      return {reviews:[]};
    },
    async requestDirect(path) { writes.push(path); return {}; }
  };
  const model = {profile:{id:'hub',manager:'manager'}, demo:false, connected:true, repo:()=>repo,
    scope:()=>'hub/manager', connectionGeneration:()=>generation, pairingRevision:()=>0, owns:g=>g===generation,
    observeEvents:()=>()=>{}, retire:()=>{generation++}};
  return {model,writes};
}
const bytes = (value) => ({data:new TextEncoder().encode(JSON.stringify(value)).buffer});
test('openShare reads a 4 MiB Markdown snapshot and preserves its comments and events through the binary GET', async () => {
  const markdown = 'a'.repeat(4 * 1024 * 1024 - 4) + '🌿';
  const response = bytes({review:{id:'abc',markdown}, comments:[{id:'c',body:'é'}], events:[{id:'e',event_kind:'status_change'}]});
  assert.ok(response.data.byteLength > Wire.maxBytes);
  const client = reviewClient(async (path, method, _body, _type, _opId, _uploadLimit, responseLimit) => {
    assert.equal(path,'/api/v1/review-shares/abc'); assert.equal(method,'GET');
    assert.equal(responseLimit, REVIEW_OWNER_READ_BUDGET_BYTES);
    return response;
  });
  const store = new ReviewCenterStore();
  const bundle = await store.openShare('abc',client.model);
  assert.equal(bundle?.review.markdown, markdown);
  assert.equal(bundle.comments[0].body, 'é');
  assert.equal(bundle.events[0].id, 'e');
});
test('openShare refuses oversized, malformed and wrong-share snapshots without marking them seen', async () => {
  for (const [response, expected] of [
    [{data:new ArrayBuffer(REVIEW_OWNER_READ_BUDGET_BYTES + 1)}, 'response_too_large'],
    [{data:new Uint8Array([0xff]).buffer}, 'review_share_error_generic'],
    [bytes({review:{id:'other',markdown:'Other document',unread_comment_count:2}}), 'review_share_error_generic'],
    [bytes({review:{id:'abc',unread_comment_count:2}}), 'review_share_error_generic']
  ]) {
    const client = reviewClient(async () => response), store = new ReviewCenterStore();
    assert.equal(await store.openShare('abc', client.model), undefined);
    assert.equal(store.detailError, expected); assert.deepEqual(client.writes, []);
  }
});
test('leaving the Hub while a review is downloading discards the body and its seen mutation', async () => {
  const pending = Promise.withResolvers(), client = reviewClient(() => pending.promise), store = new ReviewCenterStore();
  const run = store.openShare('abc', client.model);
  client.model.retire();
  pending.resolve(bytes({review:{id:'abc',markdown:'Prior owner document',unread_comment_count:1}}));
  assert.equal(await run, undefined); assert.equal(store.detail, undefined); assert.deepEqual(client.writes, []);
});
function between(source, start, end) {
  const a = source.indexOf(start), b = source.indexOf(end, a+start.length);
  assert.ok(a >= 0 && b > a, 'Production method ' + start);
  return source.slice(a,b);
}
function component(methods, bindings = {}) {
  const plain = methods.replace(/^\s*@Monitor\([^\n]+\)\s*$/gm, '');
  const definition = stripTypeScriptTypes('class TestComponent {\n' + plain + '\n}', {mode:'transform'});
  return new Function(...Object.keys(bindings), 'return ' + definition)(...Object.values(bindings));
}

test('dismissing, hiding or replacing the detail sheet drops a late unread snapshot while its parent keeps observing', async () => {
  const source = read('components/ReviewCenterPage.ets');
  const Page = component(between(source, '  aboutToAppear()', '  private copyPlainText('));
  for (const exit of ['back', 'unmount', 'hidden', 'replacement']) {
    const pending = Promise.withResolvers(), store = new ReviewCenterStore();
    let reads = 0, detached = false;
    const {model, writes} = reviewClient(() => ++reads === 1 ? pending.promise : bytes({review: {id: 'abc', title: 'Current', markdown: 'Current document'}}));
    model.observeEvents = () => () => { detached = true; };
    const releaseParent = store.attach(model);
    const page = Object.assign(new Page(), {store, model, initialSnapshotId: ''});
    page.aboutToAppear();
    const opening = page.openSnapshot('abc');
    assert.equal(reads, 1);
    if (exit === 'back') page.backToList();
    if (exit === 'hidden') page.setPageVisible(false);
    let replacement;
    if (exit === 'replacement') {
      replacement = Object.assign(new Page(), {store, model, initialSnapshotId: ''});
      replacement.aboutToAppear();
      await replacement.openSnapshot('abc');
    }
    if (exit === 'unmount' || replacement) page.aboutToDisappear();
    pending.resolve(bytes({review:{id:'abc', title:'Stale', markdown:'Stale document', unread_comment_count:2}}));
    await opening;
    assert.equal(store.detail?.review.title, replacement ? 'Current' : undefined, exit);
    assert.equal(store.selectedId, replacement ? 'abc' : '', exit);
    assert.deepEqual(writes, [], exit);
    assert.equal(detached, false, exit);
    if (exit === 'hidden') {
      page.setPageVisible(true);
      await new Promise(resolve => setImmediate(resolve));
      assert.equal(store.detail?.review.title, 'Current');
    }
    page.aboutToDisappear();
    replacement?.aboutToDisappear();
    releaseParent();
    assert.equal(detached, true);
  }
});
test('the owner lesson list preserves the manager order and never claims to know a leader’s delivered context', async () => {
  const source = read('components/MemoryDreamingCard.ets');
  const project = {id:'project/a',key:()=>'owner:project/a'};
  const rows = [
    {id:'one',kind:'fact',text:'ΟΣ'}, {id:'two',kind:'fact',text:'Ος'}, {id:'three',kind:'fact',text:'A third fact'},
    {id:'large',kind:'trap',text:'界'.repeat(550)}, {id:'old',kind:'fact',text:'Older',stale:true}
  ];
  const reads=[]; let enabled=true, reply={lessons:rows};
  const owner={connected:true,scope:()=>'scope',connectionGeneration:()=>7,owns:r=>r===7,
    repo:()=>({async call(path,method,body,op,admit){assert.ok(admit()); reads.push([path,method]); return {enabled,...reply};}})};
  const model={...owner,viewFor:async target=>{assert.equal(target,project);return owner;},directoryOwners:()=>[owner]};
  const methods=between(source,'  private async load()', '\n  build() {');
  const Page=component(methods,{Wire,HttpFailure:Error});
  const page=Object.assign(new Page(),{alive:true,seq:0,model,project});
  for (const value of [true,false]) {
    enabled=value; await page.load();
    assert.equal(page.state,'ready'); assert.equal(page.lessonsEnabled,value);
    assert.deepEqual(page.lessons,rows,'the client must not discard, deduplicate, or reorder lessons to fit a guessed dispatch budget');
  }
  assert.deepEqual(reads,Array(2).fill(['/api/v1/kb/projects/project%2Fa/lessons','GET']));
  assert.equal(/leaderLessonIds|this\.leaderIds|w44c_leader_candidate/.test(source),false,'the owner list cannot identify entries in a leader snapshot');
  assert.match(source,/tr\(this\.lessonsEnabled \? 'w44c_leader_context_note' : 'w44c_lessons_off'\)/);
  assert.match(source,/Wire\.bool\(lesson, 'stale'\)/);
  assert.match(read('components/KnowledgeWorkspacePage.ets'), /ProjectMemoryCard\(\{ model: this\.model, project: this\.row/);
  for (const bad of [{lessons:null},{lessons:[{}]}]) {
    reply=bad; await page.load(); assert.equal(page.state,'failed','a malformed list is not an empty project');
  }
  const pending=Promise.withResolvers(),entered=Promise.withResolvers();
  owner.repo=()=>({async call(){entered.resolve();return pending.promise;}});
  const retired=page.load(); await entered.promise;
  model.directoryOwners=()=>[]; pending.resolve({enabled:true,lessons:[{id:'foreign',text:'Other account'}]});
  await retired; assert.equal(page.state,'failed'); assert.deepEqual(page.lessons,rows);
});
test('mixed background records use the last activity of each round and put zero dates last', () => {
  const source = read('components/PhoneBackgroundActivity.ets');
  const method = between(source, 'get records()', '  private auditWhen');
  const Projection = component(method, {Wire, isMeaningfulTime, activityFeedRound, auditTime, compareAuditTime});
  const page = new Projection();
  const date = '2025-06-16T12:00:00Z', start=Date.parse(date);
  page.rounds=[{key:'round',value:{id:'r',start:auditTime(date),until:auditTime(start+10000),items:[{ts:start/1000+8}]}}];
  page.eventRows=[{key:'old',value:{id:'old',kind:'message',at:'0001-01-01T00:00:00Z'}},
    {key:'new',value:{id:'feed-a',kind:'notice',at:new Date(start+9000).toISOString()}},
    {key:'custom',value:{id:'feed-z',kind:'vendor_event',at:new Date(start+9000).toISOString()}},
    {key:'report',value:{id:'feed-r',kind:'report',at:new Date(start+4000).toISOString()}},
    {key:'mid',value:{id:'feed-m',kind:'plan',at:new Date(start+2000).toISOString()}}];
  assert.deepEqual(page.records.map(item=>item.key), ['custom','new','round','report','mid','old']);
});

test('a transcript round and feed events in the same millisecond follow their actual wire instants', () => {
  const source = read('components/PhoneBackgroundActivity.ets');
  const Page = component(between(source, 'get records()', '  private auditWhen'), {
    Wire, isMeaningfulTime, activityFeedRound, auditTime, compareAuditTime
  });
  const stamp = nanos => '2025-06-16T12:00:00.123' + nanos + 'Z';
  const event = (key, nanos) => ({key, value: {id: key, kind: 'notice', at: stamp(nanos)}});
  const page = Object.assign(new Page(), {
    rounds: [{key: 'round', value: {id: 'r', start: auditTime(stamp('000000')), items: [
      {ts: stamp('000007')}, {ts: stamp('000002')}, {ts: '0001-01-01T00:00:00Z'}
    ]}}], eventRows: [event('older', '000006'), event('newer', '000008')]
  });
  assert.deepEqual(page.records.map(record => record.key), ['newer', 'round', 'older']);
});

test('paged audit records keep the Hub nanosecond order and reverse ID ties only at the same instant', async () => {
  const source = read('components/PhoneBackgroundActivity.ets');
  const Page = component(between(source, '  private async readFeed(', '  private async older(') +
    between(source, 'get records()', '  private auditWhen'), {
    Wire, conversationFeedPath: buildConversationFeedPath, extractFeedPlansIndex, hydrateFeedItemsWithPlans,
    reconcileBoundRows, isMeaningfulTime, activityFeedRound, auditTime, compareAuditTime, MAIN_FEED_TAIL_LIMIT
  });
  const event = (id, at) => ({id, at, kind: 'notice'});
  const first = event('z', '2025-06-16T12:00:00.12345678Z');
  const tieA = event('a', '2025-06-16T12:00:00.123456781Z');
  const tieB = event('b', '2025-06-16T13:00:00.123456781+01:00');
  const last = event('0', '2025-06-16T12:00:00.12345679Z');
  const pages = [{items: [tieA, tieB, last], older_cursor: 'next', pending_items: [], watermark: last.at},
    {items: [first, tieA], older_cursor: ''}];
  const calls = [];
  const page = Object.assign(new Page(), {feed: [], eventRows: [], rounds: [], row: {id: 'conv', manager: 'owner'},
    manager: 'owner', feedTail: true, feedCursors: new Set(), current: () => true,
    model: {connected: true, currentPlanAuthoritySeq: () => 0, recordFeedPlans: () => {}, repo: () => ({call: async path => { calls.push(path); return pages.shift(); }})}});
  await page.readFeed(1, '');
  assert.equal(page.cursor, 'next');
  await page.readFeed(1, page.cursor);
  assert.deepEqual(calls, [buildConversationFeedPath('conv','owner','','',{tail:MAIN_FEED_TAIL_LIMIT,plansRef:true}),
    buildConversationFeedPath('conv','owner','','',{olderCursor:'next',plansRef:true})]);
  assert.deepEqual(page.feed.map(item => item.id), ['z', 'a', 'b', '0']);
  assert.deepEqual(page.records.map(record => record.event.value.id), ['0', 'b', 'a', 'z']);
});

test('unrecognized audit kinds keep their label and a read-only summary of display fields', () => {
  const source = read('components/PhoneBackgroundActivity.ets');
  const helpers = between(source, 'function auditTitle(', '@ComponentV2');
  const { auditTitle, auditSummary } = new Function('Wire', 'tr',
    stripTypeScriptTypes(helpers) + '\nreturn {auditTitle, auditSummary}')(Wire, key => key);
  const custom = {kind:'vendor_event', body:{label:'Published page', title:'Release', summary:'Release',
    message:'Ready', status:'Approved', state:'Hidden fourth line', internal_id:'not displayed'}};
  assert.equal(auditTitle(custom), 'Published page');
  assert.equal(auditSummary(custom), 'Release · Ready · Approved');
  assert.equal(auditTitle({kind:'receipt'}), 'receipt');
  assert.equal(auditTitle({kind:'plan'}), 'w44c_audit_plan');
  assert.equal(auditTitle({}), 'activity_record');
  assert.equal(auditSummary({kind:'future',body:{title:{value:'internal'}, internal_id:'ignore'}}), '');
  const card = between(source, '@Builder auditRecord(', '  private transcriptLabel(');
  assert.match(card, /Text\(auditTitle\(item\)\)/);
  assert.match(card, /if \(\['task', 'routed', 'answered'\]\.includes\(Wire\.text\(item, 'kind'\)\)\) \{\s*this\.disclosure/);
});

test('background activity reads plan references and the edited text actually sent from a manager feed page', async () => {
  const source = read('components/PhoneBackgroundActivity.ets');
  const Page = component(between(source, '  private async readFeed(', '  private async older('), {
    Wire, conversationFeedPath: buildConversationFeedPath, extractFeedPlansIndex, hydrateFeedItemsWithPlans, reconcileBoundRows,
    auditTime, compareAuditTime, MAIN_FEED_TAIL_LIMIT
  });
  const summary = new Function('Wire', 'tr', 'return ' +
    stripTypeScriptTypes(between(source, 'function auditSummary(', '@ComponentV2')))(Wire, key => key);
  const conversation = 'conv-1';
  const embedded = {conversation, tasks: [{title: 'First'}, {title: 'Second'}]};
  const response = {items: [
    {id:'a',kind:'plan',ref:'p1',conversation,body:{plan:embedded}},
    {id:'b',kind:'plan',ref:'p2',conversation,body:{}},
    {id:'c',kind:'plan',ref:'other',conversation,body:{}},
    {id:'d',kind:'message',body:{draft:'Original draft',sent:'Edited before sending',sent_at:'2026-12-01T10:00:00Z'}},
    {id:'e',kind:'message',body:{draft:'Still a draft'}},
    {id:'f',kind:'message',body:{draft:'Obsolete draft',text:'Incoming message',sent_at:'2026-12-01T09:00:00Z'}}
  ], plans:{p2:{conversation,tasks:[{title:'Indexed'}]}, other:{conversation:'another',tasks:[{title:'Foreign'}]}},
    older_cursor:'', pending_items:[], watermark:'2026-12-01T10:00:01Z'};
  const page = Object.assign(new Page(), {feed:[],eventRows:[],latestTranscriptItems:[],latestTranscriptMore:false,row:{id:conversation,manager:'owner'},scope:'scope',
    manager:'owner', feedTail:true, feedCursors:new Set(), current:() => true, model:{connected:true,currentPlanAuthoritySeq:() => 0,recordFeedPlans:() => {},mainBackgroundToNotificationsFor:() => false,repo:() => ({call:async path => {
      assert.equal(path, buildConversationFeedPath(conversation, 'owner', '', '', {tail:MAIN_FEED_TAIL_LIMIT,plansRef:true}));
      return response;
    }})}});
  await page.readFeed(1,'');
  assert.deepEqual(page.eventRows.map(row => summary(row.value)), [
    'First · Second', 'Indexed', '', 'Edited before sending', 'Still a draft', 'assistant_feed_message_sent'
  ]);
});
test('a delayed revoke requires the same mounted owner and selected snapshot', () => {
  const source = read('components/ReviewCenterPage.ets');
  const ctor = new Function('tr','DialogAlignment','Colors','toastCenter','return ' +
    stripTypeScriptTypes('class Page {'+between(source,'  private confirmRevoke(', '  private async runDigest(')+'}'))(
      key=>key, {Center:1}, {danger:1}, {error(){}});
  for (const change of ['unmount','switch','retire','replaced-page','confirm','dialog-failed']) {
    const page = new ctor(), {model} = reviewClient(()=>{}), writes=[];
    let dialog;
    const lease = () => {};
    const store = new ReviewCenterStore(); store.configure(model);
    store.selectedId = 'a'; store.detail = {review:{id:'a'}}; store.revokeShare = id => writes.push(id);
    Object.assign(page,{alive:true,model,store,releaseStore:lease,
      getUIContext:()=>({showAlertDialog:d=>{if(change==='dialog-failed')throw Error('closed'); dialog=d;}})});
    page.store.ownsDetailPage = (candidate) => candidate === lease;
    page.confirmRevoke('a');
    if(change==='unmount')page.alive=false;
    if(change==='switch')page.store.selectedId='b';
    if(change==='retire')model.retire();
    if(change==='replaced-page')page.store.ownsDetailPage = () => false;
    dialog?.secondaryButton.action();
    assert.deepEqual(writes,change==='confirm'?['a']:[]);
  }
});
test('a pending free-text receipt yields to the refreshed blocked round and resends its recorded option', async () => {
  const { host, tray, buttons, renderTray } = trayHarness();
  const row = new ResourceRow('conv-1', 'Main', 'conversation');
  row.manager = 'owner';
  row.group = 'hub';
  const askedAt = '2026-12-01T09:00:00Z';
  const askId = 'todo:decision@' + askedAt;
  const todo = {id: 'task-1', manager: 'owner', origin: row.id, ask:{id: askId, outcome: 'decide', asked_at: askedAt}};
  const chosen = 'Use my edited reply';
  const posts = [];
  const repo = {async call(path, method = 'GET', body = {}) {
    if (method === 'GET') return {todos:[{...todo, ask:{...todo.ask, delivery:'blocked', chosen}}]};
    posts.push([path, body]);
    return {delivered: posts.length === 1 ? 'pending' : 'sent'};
  }};
  const {model} = reviewClient();
  Object.assign(model, {mainId:row.id,selected:row,conversations:[],sessions:[],profile:{id:row.group,manager:row.manager},
    canApprove:()=>true,operationBlocked:()=>false,repo:()=>repo,target:()=>row.id});
  const feed = new AssistantFeedModel();
  const entry = { kind: 'todo', bucket: 'needs', id: todo.id, title: 'Decision', key: () => 'todo:' + todo.id, data: todo };
  Object.assign(host, { feed, model, trayBucket: entry.bucket, expandedEntry: entry.key(), trayRows: [entry] });
  await feed.open(model, row, false);
  try {
    assert.equal(await feed.sendTodoDecisionWords(todo.id, askedAt, askId, row.id, chosen), true);
    const resendId = 'tray.decision.blocked_resend.' + todo.id;
    renderTray();
    assert.equal(tray.decisionReceipt(todo), 'pending');
    assert.equal(buttons.has(resendId), false);
    const refreshed = feed.todos[0];
    host.trayRows = [{ ...entry, data: refreshed }];
    renderTray();
    assert.equal(tray.decisionReceipt(refreshed), '');
    assert.equal(host.blockedChoiceFor(refreshed), chosen);
    const resend = buttons.get(resendId);
    assert.equal(resend.enabled, true);
    let result;
    const submit = host.resendBlockedDecision.bind(host);
    host.resendBlockedDecision = data => {
      assert.equal(data, refreshed);
      result = submit(data);
    };
    resend.onClick();
    assert.equal(await result, true);
    assert.deepEqual(posts, [
      ['/api/v1/tasks/task-1/asks/' + encodeURIComponent(askId) + '/answer?manager=owner', {text:chosen}],
      ['/api/v1/tasks/task-1/accept?manager=owner', {asked_at:askedAt,option:chosen}]
    ]);
  } finally { feed.close(); }
});

test('primary interaction selectors stay unique and expanded audit events have distinct native IDs', () => {
  const form=read('components/InteractionDecisionForm.ets');
  const ids=[...form.matchAll(/\.id\('([^']+)'\)/g)].map(match=>match[1]);
  assert.equal(new Set(ids).size, ids.length);
  assert.match(between(form,'@Builder dockPanel()', 'private inlineSpace()'), /\.id\('interaction\.body'\)/);
  assert.equal(read('components/ConversationWork.ets').split(".id('chat.provider.retry')").length,2);
  const activity = read('components/PhoneBackgroundActivity.ets');
  const expanded = between(activity, '@Builder answered(', '@Builder feedRow(');
  const idsForEvent = [...expanded.matchAll(/\.id\('([^']+)\.' \+ Wire\.text\(item, 'id'\)\)/g)].map(match => match[1]);
  assert.deepEqual(idsForEvent, ['answered-line','answered-detail','activity.routed.task','exchange.text','exchange.routed']);
  assert.doesNotMatch(expanded, /\.id\('[^']+'\)/);
});
