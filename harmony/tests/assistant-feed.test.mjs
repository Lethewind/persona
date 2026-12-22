import test from 'node:test';
import assert from 'node:assert/strict';
import {registerHooks, stripTypeScriptTypes} from 'node:module';
import {readFileSync} from 'node:fs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && ['../core/OutboundSenders', '../core/ChatDiagnostics', '../core/TransportPolicy', '../core/SurfaceStream', '../core/DecisionEvidenceState', '../core/ViewExpr', '../core/FeedTailProtocol', '../core/ExecutionPermission'].includes(specifier)) {
      return {url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true};
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return {url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true};
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return {format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true};
    }
    return next(url, context);
  }
});

const {AssistantFeedModel} = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const {ResourceRow} = await import('../entry/src/main/ets/models/Wire.ets');

const conversationId = 'conversation-1';
const managerId = 'work';
const timestamp = '2026-11-11T10:00:00.000Z';

function conversation(id = conversationId, manager = managerId) {
  const row = new ResourceRow(id, 'Conversation', 'conversation');
  row.manager = manager;
  return row;
}

function feedItem(id, kind, options = {}) {
  return {
    id,
    kind,
    ref: options.ref || '',
    conversation: options.conversation || conversationId,
    manager: options.manager || managerId,
    at: options.at || timestamp,
    body: options.body || {}
  };
}

function fixture(handler, options = {}) {
  const selected = options.row || conversation();
  const state = {
    epoch: 7,
    manager: options.manager || managerId,
    canApprove: true,
    selected,
    blocked: new Set(),
    repository: undefined, handlers: []
  };
  const repository = {
    owner: state.manager,
    calls: [],
    async call(path, method = 'GET', body = {}, op = '', admit) {
      const call = {path, method, body, op, admit, repository: this};
      this.calls.push(call);
      return handler(call, state, admit);
    }
  };
  state.repository = repository;
  const model = {
    profile: {manager: state.manager},
    sessions: options.sessions || [],
    machines: [],
    scope() { return 'hub:' + state.manager; },
    connectionGeneration() { return state.epoch; },
    owns(generation, scope) { return generation === state.epoch && scope === this.scope(); },
    target(row = state.selected) { return JSON.stringify([this.scope(), row.kind, row.machine, row.id]); },
    repo() { return state.repository; },
    canApprove() { return state.canApprove; },
    operationBlocked(path) { return state.blocked.has(path); },
    machineName(id) { return id; },
    observeEvents(handler) { state.handlers.push(handler); return () => { state.handlers = state.handlers.filter(value => value !== handler); }; }
  };
  return {model, repository, state, row: selected};
}

function plan(id = 'plan-1', options = {}) {
  return {
    id,
    conversation: conversationId,
    state: options.state || 'open',
    created_at: timestamp,
    updated_at: timestamp,
    tasks: options.tasks || [{title: 'Read source', prompt: 'Inspect files', machine: 'machine-1', cwd: '/repo', permission: 'plan'}]
  };
}

function feedPage(items = [], plans = {}, extra = {}) {
  return {items, plans, task_cards: [], views: {}, view_actions: {}, view_blocks: [], next_cursor: '', ...extra};
}

function receipt(id, todoId, state, resolution = '') {
  return feedItem(id, 'receipt', {ref: todoId, body: {state, ...(resolution ? {resolution} : {})}});
}

function receiptTodo(options = {}) {
  return {
    id: options.id || 'todo-receipt', manager: managerId, origin: options.origin || conversationId,
    plan_id: options.plan_id === undefined ? 'plan-receipt' : options.plan_id,
    title: 'Receipt task', done_at: options.done_at === undefined ? '' : options.done_at,
    start_error: options.start_error === undefined ? '' : options.start_error,
    agents: options.agents || []
  };
}

function listedSession(options = {}) {
  const row = new ResourceRow(options.session || 'session-receipt', 'Receipt Agent', 'session');
  row.manager = managerId;
  row.machine = options.machine || 'machine-receipt';
  row.session = options.session || 'session-receipt';
  row.state = options.state || 'idle';
  row.raw = JSON.stringify({
    id: row.id, manager: row.manager, machine_id: row.machine, session_id: row.session,
    state: row.state, turn_error: options.turn_error || 'rate_limited',
    ...(options.turn_error_kind ? {turn_error_kind: options.turn_error_kind} : {}),
    ...(options.turn_error_resumes !== undefined ? {turn_error_resumes: options.turn_error_resumes} : {}),
    ...(options.turn_error_resets_at ? {turn_error_resets_at: options.turn_error_resets_at} : {}),
    ...(options.work ? {work: options.work} : {})
  });
  return row;
}

async function opened(handler, options = {}) {
  const f = fixture(handler, options);
  const feed = new AssistantFeedModel();
  await feed.open(f.model, f.row);
  return {...f, feed};
}

test('the feed and plan start retain the conversation owner and captured repository', async () => {
  let completeStart, signalStart;
  const startReached = new Promise((resolve) => { signalStart = resolve; });
  const repoA = fixture((call) => {
    if (call.path.includes('/feed')) return feedPage([feedItem('feed-plan', 'plan', {ref: 'plan-1'})], {'plan-1': plan()});
    if (call.path.startsWith('/api/v1/task-plans/plan-1?')) return {plan: plan()};
    if (call.path.includes('/start?manager=work')) return new Promise((resolve) => { completeStart = resolve; signalStart(); });
    return {};
  });
  const repoB = fixture(async () => ({}));
  const state = repoA.state;
  state.repository = repoA.repository;
  const feed = new AssistantFeedModel();
  await feed.open(repoA.model, repoA.row);
  assert.match(repoA.repository.calls[0].path, /feed\?paginate=1&manager=work$/);
  const started = feed.startPlan('plan-1');
  await startReached;
  const startCall = repoA.repository.calls.find((call) => call.path.endsWith('/task-plans/plan-1/start?manager=work'));
  assert.ok(startCall);
  assert.equal(startCall.repository.owner, 'work');

  state.epoch++;
  state.selected = conversation('other-conversation');
  state.repository = repoB.repository;
  completeStart({plan: {...plan(), state: 'started', tasks: [{...plan().tasks[0], todo_id: 'todo-1'}]}});
  assert.equal(await started, false);
  assert.equal(feed.planState('plan-1'), 'open', 'a reply for the old target is ignored');
  assert.equal(repoB.repository.calls.length, 0, 'a replacement repository is never used for the old write');
});

test('feed items and todos from another manager or conversation never enter the scoped projection', async () => {
  const {feed} = await opened(async (call) => {
    if (call.path.includes('/feed')) return feedPage([
      feedItem('wrong-manager', 'task', {ref: 'todo-1', manager: 'personal'}),
      feedItem('owner-task', 'task', {ref: 'todo-2'}),
      feedItem('wrong-conversation', 'plan', {ref: 'plan-foreign', conversation: 'other-conversation'})
    ], {'plan-foreign': {...plan('plan-foreign'), conversation: 'other-conversation'}});
    if (call.path.startsWith('/api/v1/todos')) return {todos: [
      {id: 'todo-1', manager: 'personal', origin: conversationId, title: 'Foreign manager'},
      {id: 'todo-2', manager: managerId, origin: 'other-conversation', title: 'Foreign conversation'}
    ]};
    return {};
  });

  assert.deepEqual(feed.items.map((item) => item.id), ['owner-task']);
  assert.deepEqual(Object.keys(feed.plans), []);
  assert.deepEqual(feed.todos, []);
  assert.equal(feed.openTodo('todo-1'), undefined);
  assert.equal(feed.openTodo('todo-2'), undefined);
});

test('an unknown message send stays pending through refresh and cannot send again', async () => {
  const message = feedItem('draft-card', 'message', {ref: 'inbox-item', body: {
    todo_id: 'todo-1', source: 'mail', sender: 'sender@example.test', chat: 'Subject', text: 'Question', draft: 'Approved reply'
  }});
  let replyCalls = 0;
  const {feed} = await opened(async (call) => {
    if (call.path.includes('/feed')) return feedPage([message]);
    if (call.path.includes('/inbox/inbox-item/reply')) {
      replyCalls++;
      const error = new Error('result_unknown');
      error.status = 502;
      error.resultUnknown = true;
      throw error;
    }
    return {};
  });

  assert.equal(feed.messageCanSend(feed.items[0]), true);
  assert.equal(await feed.sendMessage('draft-card', 'Approved reply'), false);
  assert.equal(feed.messageState(feed.items[0]), 'pending');
  await feed.refresh();
  assert.equal(feed.messageState(feed.items[0]), 'pending');
  assert.equal(feed.messageCanSend(feed.items[0]), false);
  assert.equal(await feed.sendMessage('draft-card', 'Approved reply'), false);
  assert.equal(replyCalls, 1, 'verification never causes an automatic resend');
});

function mainPlanFixture(options={}) {
  const manager=options.manager || 'work', group=options.group || 'one-hub';
  const offered={...plan('shared'),conversation:'ordinary',space:'design'};
  let response=feedPage([],{shared:offered},options.legacy?{}:{pending_plan_ids:['shared']});
  let read=async()=>({plan:offered});const writes=[];
  const f=fixture(async call=>{
    if(call.path.includes('/feed?')) return response;
    if(call.path.startsWith('/api/v1/todos')) return {todos:[]};
    if(call.method==='GET' && call.path==='/api/v1/task-plans/shared?manager='+manager)return read();
    if(call.method==='POST') {
      assert.equal(call.admit(),true);writes.push([call.path,call.body,call.repository.owner]);
      const state=call.path.endsWith('/start?manager='+manager)?'started':'dismissed';
      response=feedPage([],{},options.legacy?{}:{pending_plan_ids:[]});
      return {plan:{...offered,state}};
    }
    return {};
  },{manager,row:conversation(options.conversation||'main',manager)});
  f.model.profile.id=group;f.model.mainId='main'; f.model.mainMachineId=options.mainMachine||'';
  const feed=new AssistantFeedModel();
  return {...f,feed,offered,writes,load:()=>feed.open(f.model,f.row),setPage:value=>{response=value},setRead:fn=>{read=fn}};
}

test('Main starts or dismisses the original pending plan exactly once on the captured manager; merely opening performs only reads',async()=>{
  for(const action of ['start','dismiss']) {
    const v=mainPlanFixture();await v.load();assert.deepEqual(v.feed.items,[]);assert.equal(v.feed.planState('shared'),'open');assert.equal(v.writes.length,0);
    assert.equal(await v.feed.refreshPlan('shared'),true);assert.equal(v.feed.planCanStart('shared'),true);assert.equal(v.writes.length,0);
    const version=JSON.stringify(v.feed.plans.shared);
    assert.equal(await (action==='start'?v.feed.startPlan('shared',false,undefined,version):v.feed.dismissPlan('shared',version)),true);
    assert.deepEqual(v.writes,[['/api/v1/task-plans/shared/'+action+'?manager=work',action==='start'?{remember:false}:{},'work']]);
    assert.equal(v.feed.planCanStart('shared'),false);
  }
});

test('an empty authoritative pending index withdraws an open plan even when its old feed body remains or a detail GET returns late',async()=>{
  const v=mainPlanFixture();await v.load();let signal,release;
  const waiting=new Promise(ok=>{signal=ok});v.setRead(()=>new Promise(ok=>{release=ok;signal()}));
  const opening=v.feed.refreshPlan('shared');await waiting;
  v.setPage(feedPage([],{shared:v.offered},{pending_plan_ids:[]}));await v.feed.refresh();
  release({plan:v.offered});assert.equal(await opening,false);assert.equal(v.feed.planState('shared'),'unknown');assert.equal(v.feed.planCanDismiss('shared'),false);
  assert.equal(v.writes.length,0);
});

test('manager, Hub, displayed source, role, Health, changed plans and a missing detail constrain a plan write from Main',async()=>{
  for(const bad of [{manager:'other'},{group:'other-hub'},{conversation:'different-origin'},{space:'health'},
                    {state:'started'},{tasks:[{title:'Changed task'}]},404]) {
    const v=mainPlanFixture();await v.load();
    v.setRead(async()=>{if(bad===404)throw Object.assign(new Error('gone'),{status:404});return {plan:{...v.offered,...bad}}});
    assert.equal(await v.feed.startPlan('shared',false,undefined,JSON.stringify(v.offered)),false);
    assert.deepEqual(v.writes,[]);
  }
  const v=mainPlanFixture();await v.load();v.state.canApprove=false;assert.equal(await v.feed.dismissPlan('shared'),false);assert.deepEqual(v.writes,[]);
  const ordinary=mainPlanFixture({conversation:'other'});await ordinary.load();assert.equal(ordinary.feed.planState('shared'),'unknown');
  const wrongMachine=mainPlanFixture({mainMachine:'another'});await wrongMachine.load();assert.equal(wrongMachine.feed.planState('shared'),'unknown');
  const second=mainPlanFixture({manager:'other',group:'two'});await second.load();await second.feed.refreshPlan('shared');
  assert.equal(await second.feed.dismissPlan('shared'),true);assert.equal(second.writes[0][2],'other');assert.deepEqual(v.writes,[]);
});

test('retiring Main or switching owners during the mutation journal refuses the actual foreign-conversation post',async()=>{
  for(const action of ['start','dismiss']) {
    const v=mainPlanFixture();await v.load();await v.feed.refreshPlan('shared');
    const real=v.repository.call.bind(v.repository);let denied=0;
    v.repository.call=async(path,method,...rest)=>{
      if(method==='POST'){
        v.model.mainId='replacement';const admit=rest[2];assert.equal(admit(),false);
        denied++;throw Object.assign(new Error('updated'),{status:409});
      }
      return real(path,method,...rest);
    };
    const version=JSON.stringify(v.offered);
    const ok=action==='start'?await v.feed.startPlan('shared',false,undefined,version):await v.feed.dismissPlan('shared',version);
    assert.equal(ok,false);assert.equal(denied,1);assert.deepEqual(v.writes,[]);
  }
});

test('the definitive plan event updates the same scoped live row and a stale detail read cannot reopen it',async()=>{
  const v=mainPlanFixture();await v.load();let release,opened;
  const begun=new Promise(ok=>{opened=ok});v.setRead(()=>new Promise(ok=>{release=ok;opened()}));
  const reading=v.feed.refreshPlan('shared');await begun;
  v.setPage(feedPage([],{},{pending_plan_ids:[]}));
  v.state.handlers[0](JSON.stringify({type:'task_plan',manager:'foreign',plan:{...v.offered,state:'dismissed'}}));
  assert.equal(v.feed.planState('shared'),'open');
  v.state.handlers[0](JSON.stringify({type:'task_plan',manager:'work',plan:{...v.offered,state:'dismissed'}}));
  release({plan:v.offered});await reading;await v.feed.refresh();
  assert.notEqual(v.feed.planState('shared'),'open');assert.deepEqual(v.writes,[]);
});

test('the scoped legacy feed can offer an open ordinary plan without a pending index, but a fresh scoped health or foreign offer is excluded',async()=>{
  const v=mainPlanFixture({legacy:true});await v.load();assert.equal(v.feed.planState('shared'),'open');
  for(const extra of [{space:'health'},{manager:'other'},{group:'different'}]) {
    const fresh=mainPlanFixture({legacy:true});fresh.setPage(feedPage([],{shared:{...fresh.offered,...extra}}));await fresh.load();
    assert.equal(fresh.feed.planState('shared'),'unknown');assert.deepEqual(fresh.writes,[]);
  }
});

test('an unknown plan start is reconciled and blocked from a second start', async () => {
  const openPlan = plan('plan-unknown');
  let startCalls = 0;
  const {feed} = await opened(async (call, state) => {
    if (call.path.includes('/feed')) return feedPage([feedItem('feed-plan', 'plan', {ref: openPlan.id})], {[openPlan.id]: openPlan});
    if (call.path === '/api/v1/task-plans/plan-unknown/start?manager=work') {
      startCalls++;
      state.blocked.add(call.path);
      const error = new Error('result_unknown');
      error.status = 502;
      error.resultUnknown = true;
      throw error;
    }
    if (call.path.startsWith('/api/v1/task-plans/plan-unknown?')) { assert.equal(new URL(call.path,'http://fixture').searchParams.get('manager'),managerId);return {plan: openPlan}; }
    return {};
  });

  assert.equal(await feed.startPlan(openPlan.id), false);
  assert.equal(feed.planState(openPlan.id), 'open', 'the unknown response is not presented as success');
  assert.equal(feed.error, 'result_unknown');
  assert.equal(feed.planCanStart(openPlan.id), false);
  assert.equal(await feed.startPlan(openPlan.id), false);
  assert.equal(startCalls, 1, 'an unknown start is never submitted again automatically');
});

test('an already started plan has no Start action', async () => {
  const startedPlan = plan('plan-started', {state: 'started', tasks: [{
    title: 'Read source', prompt: 'Inspect files', machine: 'machine-1', cwd: '/repo', permission: 'plan', todo_id: 'todo-1'
  }]});
  const {feed} = await opened(async (call) => {
    if (call.path.includes('/feed')) return feedPage([feedItem('feed-plan', 'plan', {ref: startedPlan.id})], {[startedPlan.id]: startedPlan});
    if (call.path.startsWith('/api/v1/todos')) return {todos: [{id: 'todo-1', manager: managerId, origin: conversationId, title: 'Read source'}]};
    return {};
  });

  assert.equal(feed.planState(startedPlan.id), 'started');
  assert.equal(feed.planCanStart(startedPlan.id), false);
  assert.equal(feed.planCanDismiss(startedPlan.id), false);
});

test('editing a read-only task keeps plan permission and explicit Start sends no escalation', async () => {
  const readonlyPlan = plan('plan-readonly', {tasks: [{
    title: 'Read source', prompt: 'Inspect files', machine: 'machine-1', cwd: '/repo', permission: 'plan', readonly: true
  }]});
  let startBody, state = 'open';
  const {feed} = await opened(async (call) => {
    if (call.path.includes('/feed')) return feedPage([feedItem('feed-plan', 'plan', {ref: readonlyPlan.id})], {
      [readonlyPlan.id]: {...readonlyPlan, state}
    });
    if (call.path.startsWith('/api/v1/task-plans/plan-readonly?')) return {plan: {...readonlyPlan, state}};
    if (call.path.endsWith('/task-plans/plan-readonly/start?manager=work')) {
      startBody = call.body;
      state = 'started';
      return {plan: {...readonlyPlan, state}};
    }
    return {};
  });

  assert.equal(feed.beginEditPlan(readonlyPlan.id), false, 'a feed snapshot alone cannot authorize editing');
  assert.equal(await feed.refreshPlan(readonlyPlan.id), true);
  assert.equal(feed.beginEditPlan(readonlyPlan.id), true);
  feed.updateEditTask(0, 'permission', 'bypassPermissions');
  assert.equal(feed.editTasks[0].permission, 'plan');
  assert.equal(await feed.startEditedPlan(), true);
  assert.ok(Array.isArray(startBody.tasks));
  assert.equal(Object.hasOwn(startBody.tasks[0], 'permission'), false);
  assert.equal(feed.planState(readonlyPlan.id), 'started');
});

test('writable plan edits can submit only the server-required permission mode', async () => {
  const writablePlan = plan('plan-writable', {tasks: [{
    title: 'Change source', prompt: 'Update implementation', machine: 'machine-1', cwd: '/repo', permission: 'default', readonly: false
  }]});
  let startBody, state = 'open';
  const {feed} = await opened(async (call) => {
    if (call.path.includes('/feed')) return feedPage([feedItem('feed-plan', 'plan', {ref: writablePlan.id})], {
      [writablePlan.id]: {...writablePlan, state}
    });
    if (call.path.startsWith('/api/v1/task-plans/plan-writable?')) return {plan: {...writablePlan, state}};
    if (call.path.endsWith('/task-plans/plan-writable/start?manager=work')) {
      startBody = call.body;
      state = 'started';
      return {plan: {...writablePlan, state}};
    }
    return {};
  });

  assert.equal(feed.beginEditPlan(writablePlan.id), false, 'a feed snapshot alone cannot authorize editing');
  assert.equal(await feed.refreshPlan(writablePlan.id), true);
  assert.equal(feed.beginEditPlan(writablePlan.id), true);
  feed.updateEditTask(0, 'permission', 'auto');
  assert.equal(feed.editTasks[0].permission, 'default');
  assert.equal(await feed.startEditedPlan(), false);
  assert.equal(startBody, undefined);
  feed.updateEditTask(0, 'permission', 'bypassPermissions');
  assert.equal(await feed.startEditedPlan(), true);
  assert.equal(startBody.tasks[0].permission, 'bypassPermissions');
});

test('paged refresh advances the older cursor while merging each feed identity once', async () => {
  const cursors = new Map([
    ['cursor-1', feedPage([
      feedItem('feed-1', 'notice', {body: {text: 'Updated card'}}),
      feedItem('feed-2', 'notice')
    ], {}, {next_cursor: 'cursor-2'})],
    ['cursor-2', feedPage([feedItem('feed-3', 'notice')], {}, {next_cursor: 'cursor-3'})],
    ['cursor-3', feedPage([feedItem('feed-4', 'notice')], {}, {next_cursor: 'cursor-4'})],
    ['cursor-4', feedPage([feedItem('feed-5', 'notice')])]
  ]);
  const {feed, repository} = await opened(async (call) => {
    if (!call.path.includes('/feed')) return {};
    if (call.path.includes('cursor=')) return cursors.get(new URL('https://hub.test' + call.path).searchParams.get('cursor'));
    return feedPage([feedItem('feed-1', 'notice', {body: {text: 'Original card'}})], {}, {next_cursor: 'cursor-1'});
  });

  assert.deepEqual(feed.items.map((item) => item.id), ['feed-1', 'feed-2', 'feed-3', 'feed-4']);
  assert.equal(feed.items.find((item) => item.id === 'feed-1').body.text, 'Updated card');
  assert.equal(feed.nextCursor, 'cursor-4');
  await feed.loadMore();
  assert.deepEqual(feed.items.map((item) => item.id), ['feed-1', 'feed-2', 'feed-3', 'feed-4', 'feed-5']);
  assert.equal(feed.nextCursor, '');
  assert.ok(repository.calls.some((call) => call.path.includes('cursor=cursor-4')));
});



test('live assistant card events update without transcript messages and cannot be downgraded by a raced feed',async()=>{
 const f=fixture(async()=>feedPage()),feed=new AssistantFeedModel();await feed.open(f.model,f.row);
 const emit=frame=>f.state.handlers.forEach(handler=>handler(JSON.stringify({manager:managerId,conversation:conversationId,...frame})));
 emit({type:'assistant_view',view:{id:'view_live',conversation:conversationId,version:2,view:{title:'Current',sections:[]}}});
 emit({type:'assistant_view_block',key:'item#0/0'});
 emit({type:'assistant_view_action',action:{key:'view_live',action:'choice',client_msg_id:'reply',status:'sent',revision:2,version:2,values:{a:'b'}}});
 await feed.refresh();assert.equal(feed.views.view_live.version,2);assert.equal(feed.viewActions.view_live.status,'sent');assert.ok(feed.viewBlocks.includes('item#0/0'));
 emit({type:'assistant_view',view:{id:'view_live',conversation:conversationId,version:1,view:{title:'Old',sections:[]}}});
 emit({type:'assistant_view_action',action:{key:'view_live',action:'choice',client_msg_id:'reply',status:'pending',revision:1,version:2,values:{a:'b'}}});
 emit({type:'assistant_view_action',action:{key:'view_live',action:'another-choice',client_msg_id:'other',status:'sent',revision:9,version:2,values:{a:'b'}}});
 assert.equal(feed.views.view_live.version,2);assert.equal(feed.viewActions.view_live.status,'sent');assert.equal(feed.viewActions.view_live.client_msg_id,'reply');
 const callback=f.state.handlers[0];feed.close();assert.equal(f.state.handlers.length,0);callback(JSON.stringify({type:'assistant_view_block',manager:managerId,conversation:conversationId,key:'late/0'}));assert.deepEqual(feed.viewBlocks,[]);
});

test('assistant card events retain their exact manager and conversation scope',async()=>{
 const f=fixture(async()=>feedPage()),feed=new AssistantFeedModel();await feed.open(f.model,f.row);
 for(const frame of [{manager:'another',conversation:conversationId},{manager:managerId,conversation:'another'}]) f.state.handlers[0](JSON.stringify({type:'assistant_view_block',key:'foreign/0',...frame}));
 assert.deepEqual(feed.viewBlocks,[]);feed.close();
});

test('a plan write retired while its mutation journal is pending never reaches transport', async () => {
  let routeActive = true, signalJournal;
  const journalStarted = new Promise((resolve) => { signalJournal = resolve; });
  let releaseJournal;
  const journalWrite = new Promise((resolve) => { releaseJournal = resolve; });
  const f = fixture(async (call) => {
    if (call.path.includes('/feed')) return feedPage([feedItem('feed-plan', 'plan', {ref: 'plan-journal'})], {'plan-journal': plan('plan-journal')});
    if (call.path.startsWith('/api/v1/task-plans/plan-journal?')) return {plan: plan('plan-journal')};
    return {};
  });
  const repository = f.repository;
  const transportPosts = [];
  repository.call = async (path, method = 'GET', body = {}, op = '', admit) => {
    const call = {path, method, body, op, admit, repository};
    repository.calls.push(call);
    if (method === 'POST') {
      signalJournal();
      await journalWrite;
      if (admit && !admit()) {
        const error = new Error('request_updated');
        error.status = 409;
        throw error;
      }
      transportPosts.push(call);
      return {plan: {...plan('plan-journal'), state: 'started'}};
    }
    return call.path.includes('/feed') ?
      feedPage([feedItem('feed-plan', 'plan', {ref: 'plan-journal'})], {'plan-journal': plan('plan-journal')}) :
      {plan: plan('plan-journal')};
  };
  const feed = new AssistantFeedModel();
  await feed.open(f.model, f.row, false, () => routeActive);
  await feed.refresh();

  const started = feed.startPlan('plan-journal');
  await journalStarted;
  routeActive = false;
  f.state.epoch++;
  f.state.selected = conversation('replacement-conversation');
  releaseJournal();

  assert.equal(await started, false);
  assert.equal(transportPosts.length, 0, 'the admission callback is rechecked after journal completion and before transport');
});

test('direct Start and Dismiss stop when the fresh plan differs from the displayed plan', async () => {
  for (const action of ['start', 'dismiss']) {
    const id = 'plan-stale-' + action;
    const displayed = plan(id);
    const current = {...displayed, updated_at: '2026-11-12T10:00:00.000Z', tasks: [{...displayed.tasks[0], prompt: 'New unseen prompt'}]};
    let posts = 0;
    const {feed} = await opened(async (call) => {
      if (call.path.includes('/feed')) return feedPage([feedItem('feed-' + id, 'plan', {ref: id})], {[id]: displayed});
      if (call.path.startsWith('/api/v1/task-plans/' + id + '?')) return {plan: current};
      if (call.method === 'POST') posts++;
      return {};
    });

    const admitted = action === 'start' ? await feed.startPlan(id) : await feed.dismissPlan(id);
    assert.equal(admitted, false);
    assert.equal(posts, 0, action + ' never submits the unseen plan edit');
    assert.equal(feed.error, 'request_updated');
    assert.equal(feed.plan(id).tasks[0].prompt, 'New unseen prompt', 'the fresh plan replaces the stale display');
  }
});

test('Edit fetches the current plan before opening and retains the write capability check', async () => {
  let signalPlanRead, releasePlanRead;
  const planRead = new Promise((resolve) => { releasePlanRead = resolve; });
  const planReadStarted = new Promise((resolve) => { signalPlanRead = resolve; });
  const current = plan('plan-edit-current');
  const f = fixture(async (call) => {
    if (call.path.includes('/feed')) return feedPage([feedItem('feed-edit-current', 'plan', {ref: current.id})], {[current.id]: current});
    if (call.path.startsWith('/api/v1/task-plans/plan-edit-current?')) {
      signalPlanRead();
      await planRead;
      return {plan: current};
    }
    return {};
  });
  const feed = new AssistantFeedModel();
  await feed.open(f.model, f.row);
  const editing = feed.editPlan(current.id);
  await planReadStarted;
  assert.equal(feed.editing, false, 'the editor waits for the current Hub plan');
  f.state.canApprove = false;
  releasePlanRead();
  assert.equal(await editing, false, 'a capability downgrade while reading cannot open a writable editor');
  assert.equal(feed.editing, false);
});

test('plan Start and Dismiss recheck write capability after their mutation journal completes', async () => {
  for (const action of ['start', 'dismiss']) {
    let signalJournal, releaseJournal;
    const journalWrite = new Promise((resolve) => { releaseJournal = resolve; });
    const journalStarted = new Promise((resolve) => { signalJournal = resolve; });
    const current = plan('plan-capability-' + action);
    const f = fixture(async (call, state, admit) => {
      if (call.path.includes('/feed')) return feedPage([feedItem('feed-' + current.id, 'plan', {ref: current.id})], {[current.id]: current});
      if (call.method === 'POST') {
        signalJournal();
        await journalWrite;
        if (admit && !admit()) {
          const error = new Error('request_updated');
          error.status = 409;
          throw error;
        }
        return {plan: {...current, state: action === 'start' ? 'started' : 'dismissed'}};
      }
      if (call.path.startsWith('/api/v1/task-plans/' + current.id + '?')) return {plan: current};
      return {};
    });
    const feed = new AssistantFeedModel();
    await feed.open(f.model, f.row);
    const writing = action === 'start' ? feed.startPlan(current.id) : feed.dismissPlan(current.id);
    await journalStarted;
    f.state.canApprove = false;
    releaseJournal();
    assert.equal(await writing, false);
    assert.equal(feed.error, 'request_updated');
    assert.equal(f.repository.calls.filter((call) => call.method === 'POST').length, 1, 'only the journaled request was attempted');
  }
});

test('only a real failed-start receipt with the server retry facts can be retried', async () => {
  const failedReceipt = receipt('receipt-failed-start', 'todo-receipt', 'failed');
  const failedTodo = receiptTodo({done_at: '2026-11-12T09:00:00.000Z', start_error: 'Launcher unavailable'});
  const {feed} = await opened(async (call) => {
    if (call.path.includes('/feed')) return feedPage([failedReceipt]);
    if (call.path.startsWith('/api/v1/todos')) return {todos: [failedTodo]};
    return {};
  });

  assert.equal(feed.canRetryReceipt(failedReceipt.id, failedTodo.id), true);
  for (const invalid of [
    {...failedTodo, done_at: ''},
    {...failedTodo, start_error: ''},
    {...failedTodo, plan_id: ''},
    {...failedTodo, origin: 'another-conversation'},
    {...failedTodo, manager: 'personal'}
  ]) {
    feed.todos = [invalid];
    assert.equal(feed.canRetryReceipt(failedReceipt.id, failedTodo.id), false);
  }
  assert.equal(feed.canRetryReceipt('not-the-clicked-receipt', failedTodo.id), false);
});

test('Retry and Continue index a snapshot once across 2,000 receipts with equal timestamps', async (t) => {
  const {feed} = await opened(async () => feedPage(), {sessions: [listedSession()]});
  const linked = [{machine_id: 'machine-receipt', session_id: 'session-receipt'}];
  const failed = {done_at: timestamp, start_error: 'unavailable'};
  for (const sharedTask of [false, true]) {
    const rows = Array.from({length: 2000}, (_, i) => {
      const todoId = sharedTask ? 'shared' : 'task-' + i;
      return receipt('receipt-' + i, todoId, i % 2 === 0 ? 'failed' : 'interrupted');
    });
    feed.todos = rows.map((row, i) => receiptTodo({id: row.ref, ...(i % 2 === 0 ? failed : {agents: linked})}));
    let reads = 0;
    feed.items = new Proxy(rows, {
      get(target, key, receiver) {
        if (typeof key === 'string' && /^\d+$/.test(key)) reads++;
        return Reflect.get(target, key, receiver);
      }
    });
    for (const [i, row] of rows.entries()) {
      assert.equal(feed.canRetryReceipt(row.id, row.ref), !sharedTask && i % 2 === 0);
      assert.equal(feed.canContinueReceipt(row.id, row.ref), !sharedTask && i % 2 === 1);
    }
    t.diagnostic(rows.length + ' receipts, ' + (sharedTask ? 1 : rows.length) + ' tasks, ' + reads + ' feed row visits');
    assert.ok(reads >= rows.length && reads <= 2 * rows.length, 'bounded feed row visits: ' + reads);
  }
});

test('indexed feed helpers preserve blocked pinned views and dedupe task cards', () => {
  const feed = new AssistantFeedModel();
  feed.conversationId = conversationId;
  feed.owner = managerId;
  feed.items = [
    {id: 'item-1', kind: 'task', title: 'Alpha', ref: 'todo-1', conversation: conversationId, manager: managerId},
    {id: 'item-2', kind: 'task', title: 'Beta', ref: 'todo-2', conversation: conversationId, manager: managerId}
  ];
  feed.todos = [
    {id: 'todo-1', title: 'First todo', origin: conversationId, manager: managerId},
    {id: 'todo-2', title: 'Second todo', origin: conversationId, manager: managerId}
  ];
  feed.directoryTodos = [{id: 'todo-dir', title: 'Directory todo', conversation_id: conversationId}];
  feed.viewBlocks = ['view-blocked'];
  feed.views = {
    'view-blocked': {id: 'view-blocked', pin: 'top', conversation: conversationId, version: 5},
    'view-active': {id: 'view-active', pin: 'top', conversation: conversationId, version: 3}
  };
  assert.equal(feed.itemById('item-2')?.title, 'Beta');
  assert.equal(feed.todo('todo-1')?.title, 'First todo');
  assert.equal(feed.directoryTodoById('todo-dir')?.title, 'Directory todo');
  assert.equal(feed.pinnedTopView()?.id, 'view-active');
  feed.viewBlocks = [];
  assert.equal(feed.pinnedTopView()?.id, 'view-blocked');
  feed.taskCards = [
    {id: 'card-1', todo_id: 'todo-1'},
    {id: 'card-duplicate', todo_id: 'todo-1'}
  ];
  assert.deepEqual(feed.taskCardsForConversation().map(card => [card.id, card.todo_id]),
    [['card-1', 'todo-1'], ['todo:todo-2', 'todo-2']]);
});

test('receipt recovery compares different IDs and selects the first receipt in scope', async () => {
  const todo = receiptTodo({done_at: timestamp, start_error: 'unavailable'});
  const current = receipt('receipt', todo.id, 'failed');
  const {feed} = await opened(async call => call.path.includes('/feed') ? feedPage([current]) : {todos: [todo]});
  const older = {...receipt('other', todo.id, 'failed'), at: '2026-11-10T10:00:00Z'};
  const newerCopy = {...current, at: '2026-11-12T10:00:00Z'};
  feed.items = [{...current, kind: 'message'}, {...current, ref: 'elsewhere'}, {...current, manager: 'elsewhere'},
    {...current, conversation: 'elsewhere'}, current, newerCopy, older];
  assert.equal(feed.canRetryReceipt(current.id, todo.id), true, 'a newer copy of the same receipt ID is not a competitor');
  feed.items = [...feed.items, {...older, at: timestamp}];
  assert.equal(feed.canRetryReceipt(current.id, todo.id), false, 'another ID now ties the first matching receipt');
  feed.items = [{...current, manager: 'elsewhere'}];
  assert.equal(feed.canRetryReceipt(current.id, todo.id), false);
});

test('receipt recovery admits retry and continue after their own pending journal but rejects an existing one', async () => {
  for (const action of ['retry', 'continue']) {
    let currentTodo = receiptTodo(action === 'retry' ? {done_at: '2026-11-12T09:00:00.000Z', start_error: 'Launcher unavailable'} : {
      agents: [{machine_id: 'machine-receipt', session_id: 'session-receipt'}]
    });
    const currentReceipt = receipt('receipt-' + action, currentTodo.id, action === 'retry' ? 'failed' : 'interrupted', 'pending');
    let signalJournal, releaseJournal;
    const journalWrite = new Promise((resolve) => { releaseJournal = resolve; });
    const journalStarted = new Promise((resolve) => { signalJournal = resolve; });
    let transported = 0;
    const session = action === 'continue' ? listedSession({state: 'idle', turn_error: 'rate_limited'}) : undefined;
    const f = fixture(async (call, state, admit) => {
      if (call.path.includes('/feed')) return feedPage([currentReceipt]);
      if (call.path.startsWith('/api/v1/todos') && call.method === 'GET') return {todos: [currentTodo]};
      if (call.method === 'POST') {
        signalJournal();
        await journalWrite;
        state.blocked.add(call.path); // the local write journal is pending before transport admission
        if (admit && !admit()) {
          const error = new Error('request_updated');
          error.status = 409;
          throw error;
        }
        transported++;
        currentTodo = {...currentTodo, done_at: '', start_error: ''};
        return {todo: currentTodo};
      }
      return {};
    }, {sessions: session ? [session] : []});
    const feed = new AssistantFeedModel();
    await feed.open(f.model, f.row);
    const writing = feed.retryReceipt(currentReceipt.id, currentTodo.id, action);
    await journalStarted;
    releaseJournal();
    assert.equal(await writing, true, action + ' admits its own journal row at transport');
    assert.equal(transported, 1);

    const blockedTodo = receiptTodo(action === 'retry' ? {
      done_at: '2026-11-12T09:00:00.000Z', start_error: 'Launcher unavailable'
    } : {agents: [{machine_id: 'machine-receipt', session_id: 'session-receipt'}]});
    const blocked = fixture(async (call) => {
      if (call.path.includes('/feed')) return feedPage([currentReceipt]);
      if (call.path.startsWith('/api/v1/todos')) return {todos: [blockedTodo]};
      return {};
    }, {sessions: session ? [session] : []});
    const blockedFeed = new AssistantFeedModel();
    await blockedFeed.open(blocked.model, blocked.row);
    const blockedPath = '/api/v1/tasks/' + encodeURIComponent(blockedTodo.id) + '/retry?manager=' + encodeURIComponent(managerId);
    blocked.state.blocked.add(blockedPath);
    assert.equal(await blockedFeed.retryReceipt(currentReceipt.id, blockedTodo.id, action), false,
      'a pre-existing unresolved journal still blocks ' + action);
    assert.equal(blocked.repository.calls.filter((call) => call.method === 'POST').length, 0);
  }
});

test('a missing listed session never qualifies as continued or as a manual continuation target', async () => {
  const interrupted = receipt('receipt-no-session', 'todo-receipt', 'interrupted', 'pending');
  const missingSessionTodo = receiptTodo({agents: [{machine_id: 'machine-receipt', session_id: 'not-listed'}]});
  const {feed} = await opened(async (call) => {
    if (call.path.includes('/feed')) return feedPage([interrupted]);
    if (call.path.startsWith('/api/v1/todos')) return {todos: [missingSessionTodo]};
    return {};
  });
  assert.deepEqual(feed.receiptLeadAgent(missingSessionTodo.id), {});
  assert.equal(feed.canContinueReceipt(interrupted.id, missingSessionTodo.id), false);
});

test('an interrupted receipt honors work card deferral when offering Continue', async () => {
  const todo = receiptTodo({agents: [{machine_id: 'machine-receipt', session_id: 'session-receipt'}]});
  const interrupted = receipt('receipt-deferred-work', todo.id, 'interrupted', 'pending');
  for (const [work, canContinue] of [[{deferred: true}, false], [{deferred: false}, true], [{}, true]]) {
    const session = listedSession({turn_error: 'overloaded', work: {phase: 'blocked', on: 'user', ...work}});
    const {feed} = await opened(async (call) => {
      if (call.path.includes('/feed')) return feedPage([interrupted]);
      if (call.path.startsWith('/api/v1/todos')) return {todos: [todo]};
      return {};
    }, {sessions: [session]});
    assert.equal(feed.canContinueReceipt(interrupted.id, todo.id), canContinue, `work.deferred = ${work.deferred}`);
  }
});

test('an unrecognized recovery acknowledgment blocks another write while reconciling authoritative cards', async () => {
 for(const action of ['retry','continue'])for(const mismatch of ['missing','id','origin','manager']){
  const task=receiptTodo(action==='retry'?{done_at:timestamp,start_error:'Launcher unavailable'}:{agents:[{machine_id:'machine-receipt',session_id:'session-receipt'}]});
  const card=receipt('receipt-uncertain',task.id,action==='retry'?'failed':'interrupted','pending');
  const session=listedSession();let posts=0,readsAfterPost=0;
  const {feed}=await opened(async(call)=>{
   if(call.path.includes('/feed')){if(posts)readsAfterPost++;return feedPage([card]);}
   if(call.method==='GET'&&call.path.startsWith('/api/v1/todos'))return {todos:[task]};
   if(call.method==='POST'){
    posts++;const todo={...task};
    if(mismatch==='missing')return {};
    todo[mismatch]='another-'+mismatch;return {todo};
   }
   return {};
  },{sessions:[session]});
  assert.equal(await feed.retryReceipt(card.id,task.id,action),false);
  assert.equal(feed.error,'result_unknown',action+'/'+mismatch);
  assert.ok(readsAfterPost>0,'reconcile feed after the unrecognized acknowledgment');
  assert.equal(feed.busyKeys.length,0);
  assert.equal(action==='retry'?feed.canRetryReceipt(card.id,task.id):feed.canContinueReceipt(card.id,task.id),false);
  assert.equal(await feed.retryReceipt(card.id,task.id,action),false);assert.equal(posts,1,'uncertainty cannot dispatch a second recovery');
 }
});

test('uncertain recovery reads feed and todos after POST even while an earlier refresh is in flight',async()=>{
 const task=receiptTodo({done_at:timestamp,start_error:'Synthetic failure'}),card=receipt('receipt-refresh-race',task.id,'failed');
 let holdNext=false,posts=0,postFeedReads=0,postTodoReads=0,entered,release;
 const started=new Promise(resolve=>entered=resolve),gate=new Promise(resolve=>release=resolve);
 const {feed}=await opened(async(call)=>{
  if(call.path.includes('/feed')){
   if(holdNext){holdNext=false;entered();await gate;}
   else if(posts)postFeedReads++;
   return feedPage([card]);
  }
  if(call.method==='GET'&&call.path.startsWith('/api/v1/todos')){if(posts)postTodoReads++;return {todos:[task]};}
  if(call.method==='POST'){posts++;return {};}
  return {};
 });
 holdNext=true;const stale=feed.refresh();await started;
 try{
  assert.equal(await feed.retryReceipt(card.id,task.id,'retry'),false);
  assert.ok(postFeedReads>0&&postTodoReads>0,'fresh reconciliation cannot coalesce into the pre-POST read');
  assert.equal(feed.canRetryReceipt(card.id,task.id),false);
 }finally{release();await stale;}
});

test('a receipt updated to resumed cannot act on a later interruption', async () => {
  const oldReceipt = receipt('receipt-old', 'todo-receipt', 'interrupted', 'pending');
  const laterReceipt = receipt('receipt-later', 'todo-receipt', 'interrupted', 'pending');
  const currentTodo = receiptTodo({agents: [{machine_id: 'machine-receipt', session_id: 'session-receipt'}]});
  const session = listedSession({state: 'idle', turn_error: 'rate_limited'});
  let feedReads = 0, posts = 0;
  const {feed} = await opened(async (call) => {
    if (call.path.includes('/feed')) {
      feedReads++;
      return feedReads === 1 ? feedPage([oldReceipt]) : feedPage([
        {...oldReceipt, body: {...oldReceipt.body, resolution: 'resumed'}}, laterReceipt
      ]);
    }
    if (call.path.startsWith('/api/v1/todos') && call.method === 'GET') return {todos: [currentTodo]};
    if (call.method === 'POST') posts++;
    return {};
  }, {sessions: [session]});

  assert.equal(feed.canContinueReceipt(oldReceipt.id, currentTodo.id), true, 'the opened snapshot looks pending');
  assert.equal(await feed.retryReceipt(oldReceipt.id, currentTodo.id, 'continue'), false);
  assert.equal(feed.error, 'request_updated');
  assert.equal(feed.canContinueReceipt(oldReceipt.id, currentTodo.id), false);
  assert.equal(feed.canContinueReceipt(laterReceipt.id, currentTodo.id), true, 'only the later pending receipt may act');
  assert.equal(posts, 0);
});

test('cold detail lookup follows real cursors past four pages and reaches the requested receipt', async () => {
  const pages = new Map();
  let cursor = '';
  for (let index = 1; index <= 6; index++) {
    const next = index < 6 ? 'receipt-cursor-' + index : 'older-history';
    pages.set(cursor, feedPage([feedItem('item-' + index, index === 6 ? 'receipt' : 'notice')], {}, {next_cursor: next}));
    cursor = 'receipt-cursor-' + index;
  }
  const {feed, repository} = await opened(async (call) => {
    if (!call.path.includes('/feed')) return {};
    const pageCursor = new URL('https://hub.test' + call.path).searchParams.get('cursor') || '';
    return pages.get(pageCursor) || feedPage();
  });

  assert.equal(await feed.locateItem('item-6', 'receipt'), 'found');
  assert.ok(repository.calls.some((call) => call.path.includes('cursor=receipt-cursor-5')));
  assert.equal(feed.nextCursor, 'older-history');
});

test('detail lookup reports withdrawal only at the authoritative end and treats cursor loops as read errors', async () => {
  let calls = 0;
  const missingFixture = fixture(async (call) => {
    if (!call.path.includes('/feed')) return {};
    calls++;
    if (calls === 1) return feedPage([feedItem('head', 'notice')], {}, {next_cursor: 'cursor-a'});
    if (calls === 2) return feedPage([feedItem('middle', 'notice')], {}, {next_cursor: 'cursor-b'});
    return feedPage([feedItem('tail', 'notice')]);
  });
  const missingFeed = new AssistantFeedModel();
  await missingFeed.open(missingFixture.model, missingFixture.row, false);
  assert.equal(await missingFeed.locateItem('withdrawn-item', 'receipt'), 'missing');
  assert.equal(calls, 3, 'the old first four pages alone never claim an item is missing');

  const loopFixture = fixture(async (call) => {
    if (!call.path.includes('/feed')) return {};
    const pageCursor = new URL('https://hub.test' + call.path).searchParams.get('cursor') || '';
    const next = pageCursor === 'cursor-a' ? 'cursor-b' : 'cursor-a';
    return feedPage([feedItem('loop-' + (pageCursor || 'head'), 'notice')], {}, {next_cursor: next});
  });
  const loopFeed = new AssistantFeedModel();
  await loopFeed.open(loopFixture.model, loopFixture.row, false);
  assert.equal(await loopFeed.locateItem('absent', 'receipt'), 'error');
  assert.equal(loopFeed.error, 'failed');
});


test('legacy API-error receipts continue only the current interruption without a newer receipt or reroute',async()=>{
 const old=receipt('legacy','todo-receipt','done');old.body.summary='API Error: service unavailable';
 const task=receiptTodo({agents:[{machine_id:'machine-receipt',session_id:'session-receipt'}]});
 const {feed}=await opened(async call=>call.path.includes('/feed')?feedPage([old]):call.path.startsWith('/api/v1/todos')?{todos:[task]}:{},{sessions:[listedSession({state:'idle',turn_error:'overloaded'})]});
 assert.equal(feed.canContinueReceipt(old.id,task.id),true);
 feed.items=[old,{...receipt('newer',task.id,'interrupted'),at:'2026-11-12T00:00:00Z'}];assert.equal(feed.canContinueReceipt(old.id,task.id),false);
 feed.items=[old];task.agents[0].linked_at='2026-11-12T00:00:00Z';assert.equal(feed.canContinueReceipt(old.id,task.id),false);
});


test('a successful page retry reports its current success and a repeated cursor remains retryable',async()=>{
 let fail=true,repeat=false;const {feed}=await opened(async call=>{if(call.path.includes('cursor=tail')){if(fail)throw Error('offline');return feedPage([],{},{next_cursor:repeat?'tail':''});}if(call.path.includes('/feed'))return feedPage([]);if(call.path.startsWith('/api/v1/todos'))return {todos:[]};return {};});
 feed.nextCursor='tail';assert.equal(await feed.loadMore(),false);assert.ok(feed.error);assert.equal(feed.nextCursor,'tail');
 fail=false;repeat=true;assert.equal(await feed.loadMore(),false);assert.equal(feed.nextCursor,'tail','a cursor loop is not authoritative exhaustion');
 repeat=false;assert.equal(await feed.loadMore(),true);assert.equal(feed.error,'');assert.equal(feed.nextCursor,'');
});

test('a legacy Hub without a conversation feed keeps its message history usable and probes again after reopening', async () => {
  let supported = false, reads = 0;
  const f = fixture(async call => {
    if (call.path.includes('/feed?')) {
      reads++;
      if (!supported) throw Object.assign(new Error('not found'), {status: 404});
      return {items: []};
    }
    return {todos: []};
  });
  const feed = new AssistantFeedModel();
  await feed.open(f.model, f.row);
  assert.equal(feed.feedUnavailable, true);
  assert.equal(feed.error, '');
  await feed.refresh();
  assert.equal(reads, 1);
  supported = true;
  await feed.open(f.model, f.row);
  assert.equal(reads, 2);
  assert.equal(feed.hasLoaded, true);
  assert.equal(feed.feedUnavailable, false);
});

test('a failed or denied activity-feed read remains visible and retryable', async () => {
  let status = 403;
  const {feed} = await opened(async () => { throw Object.assign(new Error('failed'), {status}); });
  assert.equal(feed.feedUnavailable, false);
  assert.equal(feed.error, 'permission_denied');
  status = 503; await feed.refresh();
  assert.equal(feed.feedUnavailable, false);
  assert.equal(feed.error, 'failed');
});

test('the task dock includes linked work from this supervising conversation even when its activity scrolled out of the feed', async () => {
  const {feed}=await opened(({path})=>{
    if (path.includes('/feed?')) return {items:[],task_cards:[]};
    if (path.startsWith('/api/v1/todos?')) return {todos:[
      {id:'local-task',title:'Owned work',origin:conversationId,manager:managerId,created_at:timestamp},
      {id:'other-chat',origin:'another-conversation',manager:managerId},
      {id:'other-manager',origin:conversationId,manager:'other-manager'}
    ]};
    return {};
  });
  assert.deepEqual(feed.taskCardsForConversation().map(card=>card.todo_id),['local-task']);
  assert.equal(feed.openTodo('local-task').title,'Owned work');
  assert.equal(feed.openTodo('other-chat'),undefined);
  assert.equal(feed.openTodo('other-manager'),undefined);
});

test('starting a plan refused with plan_overlap preserves the localized message and existing to-do id', async () => {
  const existingTodo = { id: 'todo_existing_1', title: 'Fix parser edge cases', origin: conversationId, manager: managerId, created_at: timestamp };
  const plan = { id: 'plan_overlap', conversation: conversationId, state: 'open', tasks: [{ title: 'Follow up', machine: 'm1', cwd: '/app' }] };
  const overlapMsg = 'This work is already covered by “Fix parser edge cases”.';
  const { feed } = await opened(async (call) => {
    if (call.path.includes('/feed?')) return feedPage([{ id: 'i1', kind: 'plan', ref: plan.id, body: { plan } }], { [plan.id]: plan });
    if (call.path.startsWith('/api/v1/todos')) return { todos: [existingTodo] };
    if (call.path.startsWith('/api/v1/task-plans/' + plan.id + '/start?manager=work') && call.method === 'POST') {
      throw Object.assign(new Error('plan_overlap'), {
        status: 409,
        code: 'plan_overlap',
        userMessage: overlapMsg,
        todoId: existingTodo.id,
        todoTitle: existingTodo.title,
        todoUrl: 'https://hub.example.com/todos/' + existingTodo.id,
      });
    }
    if (call.path.startsWith('/api/v1/task-plans/' + plan.id)) return { plan };
    if (call.path.startsWith('/api/v1/task-plans')) return { plans: [plan] };
    return {};
  });
  assert.equal(await feed.startPlan(plan.id, false, undefined, JSON.stringify(plan)), false);
  assert.equal(feed.planActionError(plan.id), 'plan_overlap');
  assert.equal(feed.planActionMessage(plan.id), overlapMsg);
  assert.equal(feed.planActionTodoId(plan.id), existingTodo.id);
  assert.equal(feed.openTodo(feed.planActionTodoId(plan.id))?.id, existingTodo.id);
});

test('AssistantFeedModel acceptVerifications posts conversation items, refreshes todos, and exposes partial detailCode', async () => {
  const calls = [];
  const { feed } = await opened(async (call) => {
    calls.push(call);
    if (call.path.includes('/feed?')) return feedPage([]);
    if (call.path.startsWith('/api/v1/tasks/accept-verifications') || call.path.startsWith('/api/v1/todos/accept-verifications')) {
      return {
        results: [
          { todo_id: 'v1', result: 'accepted' },
          { todo_id: 'v2', result: 'skipped', code: 'round_changed' }
        ],
        accepted: 1,
        handled: 0,
        skipped: 1,
        failed: 0
      };
    }
    if (call.path.startsWith('/api/v1/todos?')) return { todos: [] };
    return {};
  });

  const reply = await feed.acceptVerifications([
    { todo_id: 'v1', asked_at: '2026-11-27T09:00:00Z' },
    { todo_id: 'v2' }
  ]);
  assert.equal(feed.acceptingVerifications, false);
  assert.equal(reply?.accepted, 1);
  assert.equal(reply?.skipped, 1);
  assert.equal(reply?.detailCode, 'round_changed');
  const post = calls.find((c) => c.path.startsWith('/api/v1/tasks/accept-verifications') || c.path.startsWith('/api/v1/todos/accept-verifications'));
  assert.equal(post?.method, 'POST');
  assert.deepEqual(post?.body, {
    conversation: conversationId,
    items: [
      { todo_id: 'v1', asked_at: '2026-11-27T09:00:00Z' },
      { todo_id: 'v2' }
    ]
  });
});

test('answerTodoDecision and dismissTodoDecision share a synchronous mutex per decision round', async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const posts = [];
  const f = fixture(async (call) => {
    if (call.method === 'POST') {
      posts.push(call);
      await gate;
      return { ok: true };
    }
    return { items: [], todos: [] };
  });
  const feed = new AssistantFeedModel();
  await feed.open(f.model, f.row);
  const p1 = feed.answerTodoDecision('todo-mutex', '2026-12-19T10:00:00Z', 'Approve');
  const p2 = feed.dismissTodoDecision('todo-mutex', '2026-12-19T10:00:00Z', '', true);
  assert.equal(posts.length, 1, 'concurrent dismiss while resend is in flight must be rejected');
  release();
  assert.equal(await p1, true);
  assert.equal(await p2, false);

  // After completion, mutex releases cleanly and distinct rounds do not block each other
  const p3 = feed.dismissTodoDecision('todo-mutex', '2026-12-19T10:00:00Z', '', true);
  const p4 = feed.answerTodoDecision('todo-other-round', '2026-12-19T10:05:00Z', 'Approve');
  assert.equal(posts.length, 3, 'released round and distinct round should both dispatch');
  assert.equal(await p3, true);
  assert.equal(await p4, true);
});

test('setPlanPermissionOverride re-previews with task edits and startPlan submits the fresh snapshot', async () => {
  const planId = 'plan-perm-override';
  const taskPlan = {
    id: planId,
    conversation: conversationId,
    state: 'open',
    tasks: [{ title: 'Update config', machine: 'm1', cwd: '/app', permission: 'auto' }]
  };
  const previewBodies = [];
  const startBodies = [];
  let previewCount = 0;
  const f = fixture(async (call) => {
    if (call.path.includes('/feed?')) return feedPage([{ id: 'i1', kind: 'plan', ref: planId, body: { plan: taskPlan } }], { [planId]: taskPlan });
    if (call.path.startsWith('/api/v1/todos')) return { todos: [] };
    if (call.path.endsWith('/permission-preview?manager=work')) {
      previewBodies.push(call.body);
      previewCount++;
      const requested = call.body?.tasks?.[0]?.permission || 'auto';
      return {
        ready_count: 1,
        blocked_count: 0,
        permissions: [{
          requested,
          effective: requested,
          source: requested === 'default' ? 'explicit' : 'agent',
          revision: previewCount === 1 ? 'rev-initial-1' : 'rev-fresh-2',
          allowed_modes: ['default', 'auto'],
          machine: 'm1',
          workspace: '/app',
          agent: 'claude'
        }]
      };
    }
    if (call.path.endsWith('/permission-start?manager=work')) {
      startBodies.push(call.body);
      return { plan: { ...taskPlan, state: 'started', tasks: [{ ...taskPlan.tasks[0], todo_id: 't1' }] } };
    }
    if (call.path.startsWith('/api/v1/task-plans/' + planId)) return { plan: taskPlan };
    if (call.path.startsWith('/api/v1/task-plans')) return { plans: [taskPlan] };
    return {};
  });
  f.model.features = ['permissions.task-plan-preview'];
  const feed = new AssistantFeedModel();
  await feed.open(f.model, f.row);
  assert.equal(await feed.previewPlanPermissions(planId), true);
  assert.equal(feed.planPermissionPreview(planId).permissions[0].revision, 'rev-initial-1');

  feed.setPlanPermissionOverride(planId, 0, 'default');
  await new Promise((resolve) => setTimeout(resolve, 20));

  assert.equal(previewBodies.length, 2);
  assert.deepEqual(previewBodies[1], { tasks: [{ permission: 'default' }] });
  const freshReview = feed.planPermissionPreview(planId);
  assert.equal(freshReview.permissions[0].revision, 'rev-fresh-2');
  assert.equal(freshReview.permissions[0].source, 'explicit');

  const ok = await feed.startPlan(planId, false, feed.planPermissionTaskEdits(planId), JSON.stringify(taskPlan), freshReview.permissions, false);
  assert.equal(ok, true);
  assert.deepEqual(startBodies[0].tasks, [{ permission: 'default' }]);
  assert.equal(startBodies[0].permissions[0].revision, 'rev-fresh-2');
  assert.equal(startBodies[0].permissions[0].requested, 'default');
  assert.equal(startBodies[0].permissions[0].source, 'explicit');
  assert.equal(feed.planPermissionOverride(planId, 0), '');
});
