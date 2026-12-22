import { onlyPlanUpdates } from '../entry/src/main/ets/core/ConversationPlan.ts';
import { groupUserImages, transcriptItemImageVersion, transcriptItemSourceMachine } from '../entry/src/main/ets/core/MessageImageGallery.ts';
import test from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { stripTypeScriptTypes } from 'node:module';
import { projectTranscriptRows, projectToolTurn, transcriptRecord } from '../entry/src/main/ets/core/Domain.ts';
import { collaborationCall } from '../entry/src/main/ets/core/CollaborationTranscript.ts';
import { isAgentInput, recordedDuration } from '../entry/src/main/ets/core/AgentEvents.ts';
import { turnChangesFromWork, workStatusFailed, workToolArguments, workToolName, workToolStatus, workToolSubject } from '../entry/src/main/ets/core/WorkPresentation.ts';
import { parseBranchGroup } from '../entry/src/main/ets/core/RewindEdit.ts';
import { workingTurnLabel } from '../entry/src/main/ets/core/PhoneDate.ts';
import { parseReplyTokenUsage } from '../entry/src/main/ets/core/ChatDiagnostics.ts';
import { stepsToItems } from '../../integrations/antigravity/lib/map.js';

const source = readFileSync(new URL('../entry/src/main/ets/models/ClientModel.ets', import.meta.url), 'utf8');

function method(name, input = source) {
  const match = new RegExp('  (?:private )?(?:async )?' + name + '\\(').exec(input);
  assert.ok(match, name);
  const start = match.index, body = input.indexOf('{', start);
  let depth = 1, quote = '', escape = false, index = body + 1;
  for (; index < input.length && depth; index += 1) {
    const character = input[index];
    if (quote) {
      if (escape) escape = false;
      else if (character === '\\') escape = true;
      else if (character === quote) quote = '';
    } else if (character === '"' || character === "'" || character === '`') quote = character;
    else if (character === '{') depth += 1;
    else if (character === '}') depth -= 1;
  }
  return input.slice(start, index);
}

class ChatMessage {
  constructor(id, role, text = '') {
    Object.assign(this, {
      id, role, text, recaps: [], running:false, toolCount:0, thoughtCount:0, terminalRecap:false,
      sourceMachine:'', imageVersion:'', imageMeta:{}
    });
  }
}

const ProjectionHarness = new Function(
  'turnChangesFromWork', 'groupUserImages', 'transcriptItemSourceMachine', 'transcriptItemImageVersion', 'projectTranscriptRows', 'isAgentInput', 'recordedDuration', 'transcriptRecord', 'parseBranchGroup', 'ChatMessage', 'messageDisplay', 'parseMessageContent', 'parseReplyTokenUsage',
  'Wire', 'collaborationCall', 'return ' + stripTypeScriptTypes('class ProjectionHarness {' + method('projectMessages') + method('expandWork') + '}'),
)(
  turnChangesFromWork, groupUserImages, transcriptItemSourceMachine, transcriptItemImageVersion, projectTranscriptRows, isAgentInput, recordedDuration, transcriptRecord, parseBranchGroup,
  ChatMessage,
  text => ({ text, sources: [] }),
  text => ({ text, images: [], files: [] }),
  parseReplyTokenUsage,
  {text:(record,key) => record[key] || ''},
  collaborationCall,
);

const configs = [
  { reading_case: true },
  { reading_case: true, reading_prepend: true },
  { reading_case: true, reading_prepend: true, reading_append: true },
];
const fixturePath = fileURLToPath(new URL('./native-ui-fixture.py', import.meta.url));
const python = [
  'import importlib.util, json, sys',
  "spec = importlib.util.spec_from_file_location('native_ui_fixture', sys.argv[1])",
  'fixture = importlib.util.module_from_spec(spec)',
  'spec.loader.exec_module(fixture)',
  'controls = json.loads(sys.argv[2])',
  'print(json.dumps([fixture.transcript(control=control)["items"] for control in controls]))',
].join('; ');
const transcripts = JSON.parse(execFileSync(
  'python3', ['-c', python, fixturePath, JSON.stringify(configs)], { encoding: 'utf8' },
));

function projectionModel(agent = '') {
  return Object.assign(new ProjectionHarness(), {
    target: () => 'fixture-reading-target',
    sessionRow: () => ({data:() => ({agent})}),
    chatCollaborationRolesEnabled: () => false,
    expandedAttachments:new Map(),
    itemTime: item => Date.parse(item.ts) || 0,
    workText: step => step.item?.text ?? '',
  });
}

function project(items, running = false, agent = '') {
  return projectionModel(agent).projectMessages(items, running);
}

test('completed exchanges keep identity across live updates and refresh correctly after late receipts, edits, prune or history replacement', () => {
  const model = projectionModel('claude');
  const items = Array.from({length: 4}, (_, index) => [
    {id:'q' + index + '#0', seq:4*index+1, kind:'text', role:'user', text:'Question ' + index},
    {id:'call' + index, seq:4*index+2, kind:'tool_use', role:'assistant', tool_name:'Read', tool_use_id:'tool' + index},
    {id:'answer' + index, seq:4*index+3, kind:'text', role:'assistant', text:'Answer ' + index},
    {id:'duration' + index, seq:4*index+4, kind:'turn_duration', role:'system', turn_duration:{duration_ms:200}},
  ]).flat();
  const initial = model.projectMessages(items, false);
  const at = (rows, item) => rows.find(row => row.itemId === item);
  let live = [...items, {id:'new#0', seq:17, kind:'text', role:'user', text:'Current'}];
  let next = model.projectMessages(live,true);
  assert.equal(at(initial,'q1#0'), at(next,'q1#0'));
  assert.equal(at(initial,'answer1'), at(next,'answer1'));
  assert.deepEqual(next,project(live,true,'claude'));

  // A late receipt is appended on the wire but belongs to an earlier command.
  live.push({id:'late', seq:18, kind:'tool_result', role:'user', tool_use_id:'tool1', text:'Read complete'});
  next = model.projectMessages(live,true);
  assert.deepEqual(next,project(live,true,'claude'));
  assert.equal(at(initial,'answer0'),at(next,'answer0'));
  assert.notEqual(at(initial,'answer1'),at(next,'answer1'));

  const edited = live.map(item => item.id === 'answer2' ? {...item,text:'Corrected',source_fingerprint:'new-fingerprint'} : item);
  next = model.projectMessages(edited,false);
  assert.deepEqual(next,project(edited,false,'claude'));
  assert.equal(at(next,'answer2').sourceFingerprint,'new-fingerprint');

  const older = edited.slice(4);
  assert.deepEqual(model.projectMessages(older,false),project(older,false,'claude'));
  assert.ok(!model.exchangeProjection.exchanges.has('q0#0'));
  const reloaded = model.projectMessages(edited,false);
  assert.deepEqual(reloaded,project(edited,false,'claude'));
  const immutable = at(reloaded,'answer1');
  const historical = model.projectMessages(edited,false,true);
  assert.ok(historical.every(message=>message.historical));
  assert.equal(immutable.historical,false);
  model.revisionHistory='replacement';
  assert.notEqual(at(model.projectMessages(edited,false),'answer1'),immutable);
});

test('cached exchanges preserve user image grouping, clipped attachment changes, and Wave 38D image sourceMachine/imageVersion', () => {
  const model=projectionModel();
  const prevQ={id:'q0',seq:1,role:'user',kind:'text',text:'Earlier'};
  const prevA={id:'a0',seq:2,role:'assistant',kind:'text',text:'Earlier answer'};
  const user={id:'multi#0',seq:3,role:'user',kind:'text',text:'Picture',full_size:50};
  const image={id:'multi#1',seq:4,role:'user',kind:'image',source_machine:'mac-a',image:{version:'v1'}};
  const standalone={id:'solo-img',seq:5,role:'assistant',kind:'image',source_machine:'mac-b',image:{version:'v2'}};
  const reply={id:'answer',seq:6,role:'assistant',kind:'text',text:'Answer'};
  const next={id:'next',seq:7,role:'user',kind:'text',text:'Next'};
  const before=model.projectMessages([prevQ,prevA,user,image,standalone,reply,next],false);
  const groupedBefore=before.find(m=>m.itemId==='multi#0');
  const soloBefore=before.find(m=>m.itemId==='solo-img');
  assert.deepEqual(groupedBefore.imageIds,['multi#1']);
  assert.deepEqual(groupedBefore.imageMeta['multi#1'],{sourceMachine:'mac-a',imageVersion:'v1'});
  assert.equal(soloBefore.sourceMachine,'mac-b');
  assert.equal(soloBefore.imageVersion,'v2');
  assert.deepEqual(soloBefore.imageMeta['solo-img'],{sourceMachine:'mac-b',imageVersion:'v2'});

  // Appending a new turn reuses the completed turn's reply while still refreshing image grouping & metadata.
  const appended=model.projectMessages([prevQ,prevA,user,image,standalone,reply,next,{id:'next-a',seq:8,role:'assistant',kind:'text',text:'Next answer'}],false);
  assert.equal(appended.find(m=>m.itemId==='answer'),before.find(m=>m.itemId==='answer'),'unchanged completed reply keeps identity');
  assert.notEqual(appended.find(m=>m.itemId==='multi#0'),groupedBefore,'grouped anchor is rebuilt cleanly');
  assert.deepEqual(appended.find(m=>m.itemId==='multi#0').imageMeta['multi#1'],{sourceMachine:'mac-a',imageVersion:'v1'});

  // Updating source_machine / image.version in an exchange refreshes both grouped and standalone image metadata while earlier turns keep identity.
  const updatedImage={...image,source_machine:'mac-d',image:{version:'v4'}};
  const updatedStandalone={...standalone,source_machine:'mac-c',image:{version:'v3'}};
  const withUpdatedMeta=model.projectMessages([prevQ,prevA,user,updatedImage,updatedStandalone,reply,next],false);
  assert.equal(withUpdatedMeta.find(m=>m.itemId==='a0'),before.find(m=>m.itemId==='a0'),'earlier completed turn keeps identity');
  assert.deepEqual(withUpdatedMeta.find(m=>m.itemId==='multi#0').imageMeta['multi#1'],{sourceMachine:'mac-d',imageVersion:'v4'});
  const soloAfter=withUpdatedMeta.find(m=>m.itemId==='solo-img');
  assert.equal(soloAfter.sourceMachine,'mac-c');
  assert.equal(soloAfter.imageVersion,'v3');
  assert.deepEqual(soloAfter.imageMeta['solo-img'],{sourceMachine:'mac-c',imageVersion:'v3'});

  const after=model.projectMessages([user,reply,next],false);
  assert.deepEqual(after,project([user,reply,next]));
  assert.deepEqual(groupedBefore.imageIds,['multi#1']);
  model.expandedAttachments.set(user.id,{history:'',seq:3,at:0,preview:'Picture',images:['new-image'],files:['new-file']});
  model.revisionHistory='';
  const expanded=model.projectMessages([user,reply,next],false);
  assert.deepEqual(expanded[0].imagePaths,['new-image']);
  assert.deepEqual(expanded[0].filePaths,['new-file']);
});

test('a live turn has a readable work row before its first tool, and a finished text-only turn has none', () => {
  const user = { id: 'input', seq: 1, role: 'user', kind: 'text', text: 'Check the tests' };
  const live = project([user], true);
  assert.equal(live[1].work.running, true);
  assert.equal(live[1].work.inspectionSteps.length, 0);
  const finished = project([user, { id: 'reply', seq: 2, role: 'assistant', kind: 'text', text: 'Ready' }]);
  assert.deepEqual(finished.map(row => row.role), ['user', 'assistant']);
});

test('a completed exchange keeps wire tool names, arguments, results and folded counts out of the reply', () => {
  const rows = project([
    { id: 'question', seq: 1, role: 'user', kind: 'text', text: 'Check the settings' },
    { id: 'fold', seq: 2, kind: 'fold', fold: { through_seq: 6, through_id: 'six', tools: 3, thoughts: 1 } },
    { id: 'call', seq: 7, role: 'assistant', kind: 'tool_use', tool_use_id: 'sh', tool_name: 'Bash', tool_input: { command: 'npm test' } },
    { id: 'result', seq: 8, role: 'user', kind: 'tool_result', tool_use_id: 'sh', text: '1 failed', outcome: { status: 'failed' } },
    { id: 'answer', seq: 9, role: 'assistant', kind: 'text', text: 'One test failed.' },
  ]);
  assert.deepEqual(rows.map(row => row.role), ['user', 'work', 'assistant']);
  assert.equal(rows[2].text, 'One test failed.');
  const { work, ownerTarget } = rows[1];
  assert.equal(ownerTarget, 'fixture-reading-target');
  assert.equal(work.toolCount, 4);
  assert.deepEqual(work.inspectionSteps.map(step => step.kind), ['fold', 'tool']);
  const call = work.inspectionSteps[1];
  assert.equal(workToolName(call.use), 'Bash');
  assert.equal(workToolSubject(call.use), 'npm test');
  assert.deepEqual(JSON.parse(workToolArguments(call.use)), { command: 'npm test' });
  assert.equal(call.results[0].text, '1 failed');
  assert.equal(workStatusFailed(workToolStatus(call, false)), true);
});

test('projected work keeps file changes and the reply fingerprint used by starring', () => {
  const rows = project([
    { id: 'question', seq: 1, kind: 'text', role: 'user', text: 'Update a sample file' },
    { id: 'edit', seq: 2, kind: 'tool_use', role: 'assistant', tool_name: 'Edit', tool_id: 'a',
      input: { file_path: 'sample.txt', old_string: 'one', new_string: 'two' } },
    { id: 'result', seq: 3, kind: 'tool_result', role: 'tool', tool_id: 'a', text: 'Done' },
    { id: 'answer', seq: 4, kind: 'text', role: 'assistant', text: 'Updated', source_fingerprint: 'fixture-fingerprint' }
  ]);
  assert.equal(rows.find(row => row.work)?.turnChanges?.files[0]?.path, 'sample.txt');
  assert.equal(rows.find(row => row.itemId === 'answer')?.sourceFingerprint, 'fixture-fingerprint');
});

test('older tool spellings remain inspectable and stopped or denied tools are not reported as running or failed', () => {
  const use = { id: 'read', seq: 1, kind: 'tool_use', tool: 'Read', input: { file_path: 'src/settings.ts' } };
  assert.equal(workToolName(use), 'Read');
  assert.equal(workToolSubject(use), 'src/settings.ts');
  assert.deepEqual(JSON.parse(workToolArguments(use)), use.input);
  assert.equal(workToolArguments({ ...use, input: undefined, text: 'legacy input' }), 'legacy input');
  const step = projectToolTurn('test', [use], true).inspectionSteps[0];
  assert.equal(workToolStatus(step, true), 'working');
  assert.equal(workToolStatus(step, false), 'work_no_result');
  assert.equal(workToolStatus({ ...step, failed: true, result: { outcome: { status: 'denied' } } }, false), 'work_denied');
});

test('a delayed fold expansion cannot request the next range on a replacement transcript', async () => {
  const model = new ProjectionHarness(), calls = [];
  let release;
  model.target = () => 'first';
  model.transcript = { unfold(id) { calls.push(id); return new Promise(resolve => { release = resolve; }); } };
  const message = { ownerTarget: 'first', work: { inspectionSteps: [{ kind: 'fold', id: 'a' }, { kind: 'fold', id: 'b' }] } };
  const expanding = model.expandWork(message);
  model.target = () => 'second';
  model.transcript = { async unfold(id) { calls.push('wrong: ' + id); } };
  release();
  await expanding;
  await model.expandWork(message);
  assert.deepEqual(calls, ['a']);
});

test('a live final turn keeps its work line between the real input and answer without fabricating tool activity', () => {
  const at='2026-11-23T01:00:00Z';
  const items=[{id:'input',role:'user',kind:'text',text:'Convert to JPEG',ts:at},
               {id:'answer',role:'assistant',kind:'text',text:'The plan is ready',ts:'2026-11-23T01:04:00Z'}];
  const rows=project(items,true);
  assert.deepEqual(rows.map(row=>row.role),['user','work','assistant']);
  assert.equal(rows[1].at,Date.parse(at));assert.deepEqual(rows[1].work.inspectionSteps,[]);assert.equal(rows[1].running,true);
  assert.equal(rows[1].toolCount,0);assert.equal(rows[1].thoughtCount,0);
  assert.deepEqual(project(items).map(row=>row.role),['user','assistant']);
  const strings={working:'Working',phone_working_seconds:'Working {s} s',phone_working_minutes:'Working {m} min',
                 phone_working_minutes_seconds:'Working {m}m {s}s',phone_working_hours_minutes:'Working {h} hr {m} min'};
  const label=(delta,start=rows[1].at)=>workingTurnLabel(start,rows[1].at+delta*1000,key=>strings[key]);
  assert.equal(label(9),'Working 9 s');assert.equal(label(60),'Working 1 min');
  assert.equal(label(91),'Working 1m 31s');assert.equal(label(3661),'Working 1 hr 1 min');
  assert.equal(label(-1),'Working');assert.equal(label(20,0),'Working');
});

test('native transcript projection keeps a middle stable ID across prepend and append phases', () => {
  const middleId = 'visible-fixture-reading-50#0';
  const initial = project(transcripts[0]);
  assert.equal(initial.length, 20);
  assert.ok(initial.some(message => message.id === middleId));

  const prepended = project(transcripts[1]);
  assert.equal(prepended.length, 40);
  assert.equal(prepended[31].id, middleId);

  const appended = project(transcripts[2]);
  assert.equal(appended.length, 45);
  assert.equal(appended[31].id, middleId);
  assert.equal(appended[31].itemId, 'fixture-reading-51#0');
});

test('an Antigravity wake keeps the finished reply and its attachment in the conversation', () => {
  const raw = readFileSync(new URL('../../integrations/antigravity/test/fixtures/autonomous-wake.jsonl', import.meta.url), 'utf8');
  const steps = raw.trim().split('\n').map(line => JSON.parse(line));
  const prior = project(stepsToItems(steps.slice(0, 3)).items);
  const history = stepsToItems(steps).items;
  const after = project(history);
  const replies = after.filter(row => row.role === 'assistant');
  assert.deepEqual(replies.map(row => row.text), [steps[2].content, steps[5].content, steps[8].content]);
  assert.deepEqual(replies[0], prior.find(row => row.role === 'assistant'));
  assert.match(replies[0].text, /file: \/synthetic\/chart\.png/);
  assert.equal(after.filter(row => row.role === 'user').length, 2);
  assert.ok(after.every(row => !row.work?.inspectionSteps.some(step=>step.item?.text===steps[2].content)));

  const wake = history.findIndex(item => item.wake === true);
  assert.ok(wake >= 0);
  const recap = { id: 'before-wake-recap', role: 'system', kind: 'recap', text: 'The chart is ready.' };
  const withRecap = project([...history.slice(0, wake), recap, ...history.slice(wake)]);
  assert.deepEqual(withRecap.filter(row => row.role === 'assistant').map(row => row.text), replies.map(row => row.text));
  assert.equal(withRecap.find(row => row.role === 'recap').terminalRecap, false);
});

test('real recap entries retain original answers, time ordering and all consecutive source texts', () => {
  const inputs = [
    { id: 'ask', seq: 1, role: 'user', kind: 'text', text: '看一下 PR #42' },
    { id: 'answer', seq: 2, role: 'assistant', kind: 'text', text: '两条命名建议' },
    { id: 'recap1', seq: 3, role: 'system', kind: 'recap', text: '旧回顾' },
    { id: 'recap2', seq: 4, role: 'system', kind: 'recap', text: '最新回顾：`fetchAll`' }
  ];
  const legacy = project(inputs.slice(0, 2));
  const withRecap = project(inputs);
  assert.deepEqual(withRecap.slice(0, 2), legacy);
  const last = withRecap.at(-1);
  assert.equal(last.role, 'recap');
  assert.equal(last.terminalRecap, true);
  assert.equal(last.ownerTarget, 'fixture-reading-target');
  assert.deepEqual(last.recaps.map(item => [item.id, item.text]), [['recap1', '旧回顾'], ['recap2', '最新回顾：`fetchAll`']]);
  const next = project(inputs.concat({ id: 'next', seq: 5, role: 'assistant', kind: 'text', text: '已补测试' }));
  assert.equal(next.find(item => item.role === 'recap').terminalRecap, false);
  assert.equal(next.at(-1).text, '已补测试');
  assert.ok(project([{ id: 'pretend', seq: 1, role: 'user', kind: 'recap', text: '文档' }]).every(item => item.role !== 'recap'));
});

test('full recap Markdown grows past interface type, with the body-relative reading metric and spacing between lines', () => {
  const markdown = readFileSync(new URL('../entry/src/main/ets/components/MarkdownText.ets', import.meta.url), 'utf8');
  const environment = {fontScale: 1};
  const Renderer = new Function('nativeEnvironment', 'hasHanProse', 'return ' + stripTypeScriptTypes(
    'class Renderer {' + ['readingPoints','readingFont','inlineSpacing','inlineLineHeight'].map(name=>method(name,markdown)).join('\n') + '}',
  ))(environment, () => true);
  const renderer = Object.assign(new Renderer(), {recapReading: true});
  assert.equal(renderer.readingFont(17), '17vp');
  environment.fontScale = 2;
  const intermediate = renderer.readingPoints(17);
  assert.ok(intermediate > 23 && intermediate < 48);
  environment.fontScale = 3.2;
  assert.equal(renderer.readingFont(17), '48vp');
  assert.equal(renderer.inlineSpacing(17,0.26),48*0.26);
  renderer.recapProse = true;
  assert.equal(renderer.inlineSpacing(17,0.26),0);
  assert.equal(parseFloat(renderer.inlineLineHeight(17,true,0.26,[])),66.48);
  renderer.recapProse = false;
  renderer.recapReading = false;
  assert.equal(renderer.readingFont(17), 17);
  renderer.promptBodyVp = 33;
  assert.equal(renderer.inlineSpacing(17,0.26),0);
  assert.equal(renderer.inlineLineHeight(17,false,0.26,[],true),'47.85vp');
  renderer.scaleAgentProse=true;
  for(const [points,advance] of [[26,38],[31,45],[48,69+1/3]]) {
    renderer.agentBodyVp=points;
    assert.ok(Math.abs(parseFloat(renderer.inlineLineHeight(17,true,0.26,[]))-advance)<0.001);
  }
  assert.match(markdown, /\.lineSpacing\(LengthMetrics\.vp\(this\.inlineSpacing\(size, lineSpacingEm, readingBody\)\), \{ onlyBetweenLines: true \}/);
});

test('recap history announces its count and identifies the newest entry only in a group', () => {
  const file = readFileSync(new URL('../entry/src/main/ets/components/ConversationRecap.ets', import.meta.url), 'utf8');
  const strings = JSON.parse(readFileSync(new URL('../entry/src/main/resources/en_US/element/string.json', import.meta.url), 'utf8'));
  const labels = new Map(strings.string.map(row => [row.name, row.value]));
  const methods = ['sheetTitle', 'written', 'historyLabel'].map(name => method(name, file)).join('\n');
  const Recap = new Function('tr', 'return ' + stripTypeScriptTypes('class Recap {' + methods + '}'))(key => labels.get(key));
  const recap = new Recap();
  recap.relative = date => date ? '10m ago' : '';
  recap.sheetItems = [{ id: 'newest' }];
  assert.equal(recap.sheetTitle(), 'While You Were Away');
  assert.equal(recap.historyLabel(1), 'Recap while you were away, tap to view');
  assert.equal(recap.written(1, 0), 'Written 10m ago');
  recap.sheetItems.push({ id: 'earlier' });
  assert.equal(recap.sheetTitle(), 'While You Were Away · 2');
  assert.equal(recap.historyLabel(2), '2 recaps while you were away, tap to view');
  assert.equal(recap.written(1, 0), 'Latest · Written 10m ago');
  assert.equal(recap.written(1, 1), 'Written 10m ago');
  assert.equal(recap.written(0, 0), '');
});

test('a recap dismissal belongs to its hub and session and an older storage read cannot close a new recap', async () => {
  const recapSource = readFileSync(new URL('../entry/src/main/ets/components/ConversationRecap.ets', import.meta.url), 'utf8');
  const Recap = new Function('return ' + stripTypeScriptTypes('class Recap {' +
    ['current', 'newest', 'syncOwner', 'open', 'dismiss'].map(name => method(name, recapSource)).join('\n') + '}'))();
  const reads = new Map(), writes = [], stored = new Map();
  let scope = 'hub-1', target = 'macbook/review';
  const v = Object.assign(new Recap(), {
    active: true, closed: '', ready: false, ownerKey: '', shown: false,
    model: { selected: {kind:'session'}, target: () => target, scope: () => scope, connectionGeneration: () => 1,
      captureView: key => {
        const address = scope + ':' + key, read = Promise.withResolvers(); reads.set(address, read);
        return { valid: () => true, read: () => read.promise, write: async value => { writes.push([address,value]);stored.set(address,value); } };
      }},
    message: {id:'recap:a', ownerTarget:target, terminalRecap:true, recaps:[{id:'a',text:'A'}]}
  });
  v.syncOwner();
  const oldAddress = 'hub-1:closed-recap:macbook/review';
  scope='hub-2';v.syncOwner();
  const address = 'hub-2:closed-recap:macbook/review';
  reads.get(address).resolve('');await Promise.resolve();
  assert.equal(v.open(),true);
  v.dismiss();
  assert.equal(v.open(),false);
  assert.deepEqual(writes,[[address,'a']]);
  reads.get(oldAddress).resolve('foreign-id');await Promise.resolve();
  assert.equal(v.closed,'a');
  target='macbook/other';v.message={id:'recap:b',ownerTarget:target,terminalRecap:true,recaps:[{id:'b'}]};v.syncOwner();
  reads.get('hub-2:closed-recap:macbook/other').resolve('');await Promise.resolve();assert.equal(v.open(),true);
  target='macbook/review';v.message={id:'recap:a',ownerTarget:target,terminalRecap:true,recaps:[{id:'a'}]};v.syncOwner();
  reads.get(address).resolve(stored.get(address));await Promise.resolve();assert.equal(v.open(),false);
  v.message={...v.message,recaps:[{id:'a'},{id:'new'}]};v.syncOwner();assert.equal(v.open(),true);
  v.active=false;v.syncOwner();v.dismiss();assert.equal(writes.length,1);
});

test('a recording profile retains its standard body and uses the measured mixed-script face and single line advance at display sizes',async()=>{
 const {agentReplyBodySize,hasHanProse,markdownProseRuns}=await import('../entry/src/main/ets/core/Markdown.ts');
 const markdown=readFileSync(new URL('../entry/src/main/ets/components/MarkdownText.ets',import.meta.url),'utf8');
 const model=readFileSync(new URL('../entry/src/main/ets/components/KnowledgeWorkspacePage.ets',import.meta.url),'utf8');
 const getters=['scaleAgentProse','recapProse','agentBodyVp','agentHanVp','profileDisplayProse']
   .map(name=>markdown.match(new RegExp('  @Computed (get '+name+'\\(\\)[^\\n]+)'))?.[1]);
 assert.ok(getters.every(Boolean));
 const environment={fontScale:1};
 const Renderer=new Function('agentReplyBodySize','hasHanProse','nativeEnvironment','Tokens',
   'return '+stripTypeScriptTypes('class Renderer {\n'+getters.concat(['inlineLineHeight','inlineSpacing','readingPoints','readingFont','proseFont']
     .map(name=>method(name,markdown))).join('\n')+'\n}'))(agentReplyBodySize,hasHanProse,environment,{body:17});
 const p=Object.assign(new Renderer(),{profileReading:true,recapReading:true,agentFontScale:1});
 const nodes=[{kind:'text',text:'[0:00] 核对项目工作树、知识库分类以及会议摘要。'}];
 assert.deepEqual(markdownProseRuns(nodes[0].text).map(r=>r.han),[false,true]);
 assert.equal(p.profileDisplayProse,false);
 assert.equal(p.readingFont(17),'17vp');
 assert.equal(p.inlineSpacing(17,0.45,false),17*0.45);
 p.agentFontScale=environment.fontScale=3.2;
 assert.equal(p.profileDisplayProse,true);assert.equal(p.agentBodyVp,48);
 assert.equal(p.proseFont(true),'45.293vp');assert.equal(p.proseFont(false),'48vp');
 assert.equal(p.inlineSpacing(17,0.26,true),0);
 assert.ok(Math.abs(parseFloat(p.inlineLineHeight(17,true,0.26,nodes))-(69+1/3))<0.001);
 // Same timestamp, measured with HarmonyOS Sans Regular at explicit 48vp and at the 16fp Span default (51.2vp).
 assert.equal(Math.floor((330-140.30)/p.agentHanVp),4);assert.equal(Math.floor((330-149.65)/p.agentHanVp),3);
 assert.equal(Math.floor(330/p.agentHanVp),7);
 assert.equal(Math.floor((330-140)/48),3);assert.equal(Math.floor(330/48),6);
 assert.equal(p.inlineSpacing(17,0.45,false),48*0.45,'headings, inline code and other block layouts retain their existing reading metrics');
 p.profileReading=false;assert.equal(p.profileDisplayProse,false);assert.equal(p.proseFont(false),undefined);
 assert.match(model,/export struct KnowledgeWorkspacePage\s*\{[^}]*@Local environment:NativeEnvironment=nativeEnvironment/);
 assert.match(model,/MarkdownText\(\{text:Wire\.text\(this\.workspace\.detail,'summary'\),recapReading:true,profileReading:true,\s*agentFontScale:this\.environment\.fontScale/);
 const action=model.slice(model.indexOf("if (this.workspace.supportsExpectedPinned) Button"),model.indexOf(".bindSheet(this.facts.open"));
 assert.match(action,/\.padding\(\{top:16\.15,bottom:16\.15\}\)/);
 assert.match(action,/constraintSize\(\{minHeight:this\.recordingMetric\(52\.3,59\.3\)\}\)/);
 assert.match(action,/\.onClick\(\(\) => this\.openFacts\(\)\)\.id\('knowledge\.facts\.open'\)/);
});

test('the docked plan folds native reading lines and keeps its full-text action in the body scroll', async () => {
  const form = readFileSync(new URL('../entry/src/main/ets/components/InteractionDecisionForm.ets', import.meta.url), 'utf8');
  const { composerReadingSize } = await import('../entry/src/main/ets/core/ComposerSize.ts');
  const { agentReplyBodySize } = await import('../entry/src/main/ets/core/Markdown.ts');
  const environment = { fontScale: 1 };
  const helpers = ['dockPlanLineHeight', 'dockPlanShownHeight', 'dockSkipTarget'].map(name => method(name, form)).join('\n');
  const Harness = new Function('nativeEnvironment', 'composerReadingSize', 'agentReplyBodySize',
    'return ' + stripTypeScriptTypes('class Dock {' + helpers + '}'))(environment, composerReadingSize, agentReplyBodySize);
  const dock = new Harness();
  dock.taskPlanSource = () => 'The complete plan';
  dock.dockPlanPreview = dock.taskPlanSource();
  dock.model = { style: 'glass' };
  dock.agentFontSize = points => points * Math.min(environment.fontScale, (points + 6) / points);
  dock.headerControlSide = () => 28 * Math.min(environment.fontScale, 67 / 51);
  dock.dockBodyLimit = () => 165;
  dock.planNaturalHeight = 163;
  assert.equal(dock.dockPlanShownHeight(), 163, 'a short plan stays completely visible at standard type');
  assert.equal(dock.dockSkipTarget() - 16, 28);
  environment.fontScale = 3.2;
  dock.dockBodyLimit = () => 151;
  dock.planNaturalHeight = 1180;
  const line = dock.dockPlanLineHeight(8);
  assert.ok(line > 73 && line < 75);
  assert.equal(dock.dockPlanShownHeight(), 2 * line, 'the short viewport still offers two full native reading lines');
  assert.ok(dock.dockPlanShownHeight() + 4 + dock.agentFontSize(13)*1.2 > dock.dockBodyLimit());
  assert.ok(dock.dockSkipTarget() - 16 > 41 && dock.dockSkipTarget() - 16 < 42);
  dock.dockBodyLimit = () => 550;
  assert.ok(dock.dockPlanShownHeight() > 6 * line, 'dragging the actual card taller reveals more of the same plan');
  dock.planNaturalHeight = 93;
  assert.equal(dock.dockPlanShownHeight(), 93);
  assert.match(form, /if \(this\.admission\(\)\) this\.fullPlan=true; \}\)\.id\('interaction\.task\.plan\.expand'\)/);
  assert.ok(form.indexOf('this.dockPlanWords()', form.indexOf('@Builder dockPanel')) < form.indexOf(".id('interaction.body')", form.indexOf('@Builder dockPanel')));
});

test('the dock fits long translated headings before a separate source button and scales its glyphs without scaling hit targets', () => {
  const component = name => readFileSync(new URL('../entry/src/main/ets/components/'+name, import.meta.url), 'utf8');
  const form = component('InteractionDecisionForm.ets');
  const dock = component('AssistantCards.ets');
  const heading = form.slice(form.indexOf('@Builder taskHeader()'), form.indexOf('private approveTaskPlan'));
  assert.match(heading, /Text\(this\.cardHeading\(\)\)[\s\S]*?\.maxLines\(1\)\s*\.layoutWeight\(this\.docked && !this\.cardFolded \? 1 : 0\)\.textOverflow\(\{overflow:TextOverflow\.Ellipsis\}\)/);
  assert.match(heading, /padding\(\{right:this\.docked \? 4 : 0\}\)\.clip\(this\.docked\)/);
  assert.match(heading, /\.accessibilityText\(this\.cardHeading\(\)\)/);
  assert.match(heading, /responseRegion\([\s\S]*?if \(this\.admission\(\)\) this\.onViewTask\(\)/);
  const sizes = new Function('Tokens', 'return '+stripTypeScriptTypes('class Header {'+method('dockGlyphScale',form)+'}'))({
    interfaceScaleFor: points => (points+6)/points
  });
  const header = new sizes();
  for (const [scale, captions, labels] of [[1,1,1],[3.2,19/13,18/12]]) {
    header.headerEnvironment = {fontScale:scale};
    assert.equal(header.dockGlyphScale(13), captions);
    assert.equal(header.dockGlyphScale(12), labels);
  }
  assert.match(dock, /responseRegion\(\{x:0,y:-8,width:this\.metric\(44\),height:this\.metric\(44\)\}\)/);
  assert.match(dock, /\.enabled\(this\.canMoveDecision\(next\)\)[\s\S]*?this\.moveDecision\(next \? 1 : -1\)/);
});

test('the main plan budgets fixed siblings independently of its own rendered edge', () => {
  const read = file => readFileSync(new URL('../entry/src/main/ets/components/' + file, import.meta.url), 'utf8');
  const conversation = read('../models/ConversationDecisionDockModel.ets');
  const dockSource = read('AssistantApprovalCard.ets');
  const tokens = { compactStatusInset: 62, gap: 8, page: 16, fine: 4, footer: 4, touch: 44 };
  const harness = (name, file) => new Function('Tokens',
    'return ' + stripTypeScriptTypes('class Layout {' + method(name, file) + '}'))(tokens);
  const Main = harness('mainDockSpace', conversation), Dock = harness('measuredMainPlanRoom', dockSource);
  const main = new Main(), dock = new Dock();
  const env = { isFullScreen: true, nativeHoverAvailable: false, keyboardHeightPx: 0, windowWidthPx: 1206,
    windowHeightPx: 2622, safeBottomPx: 2538, safeTopPx: 117 };
  let density = 3;
  main.environment = env;
  main.getUIContext = () => ({ px2vp: value => value / density });
  main.model = { mainId: 'main', mainMachineId: 'owner', profile: { id: 'test', manager: 'manager' },
    selected: { id: 'main', machine: 'owner', group: 'test', manager: 'manager', kind: 'conversation' } };
  main.controlsPadding = () => ({ bottom: 14 });
  dock.shownDecisions = [{ kind: 'plan' }];
  function room(paneTopPx, footerHeightPx, stripHeightPx, origin = 0) {
    main.availableHeight = (env.safeBottomPx - paneTopPx) / density;
    main.contentTop = paneTopPx / density + origin;
    main.assistantFooterHeight = footerHeightPx / density;
    dock.dockRoom = main.availableHeight;
    dock.actionBarHeight = stripHeightPx / density;
    dock.mainDockSpace = main.mainDockSpace();
    return dock.measuredMainPlanRoom();
  }
  const normal = room(346, 157, 84), large = room(374, 216, 103);
  assert.ok(normal > 413, 'the regular plan has room for its full body');
  assert.ok(Math.abs((175 - (495.7 - large)) - 151) < 1.5, 'large keeps its independently measured reading cap');
  assert.equal(room(374, 216, 103, -39), large, 'only the available span matters across window origins');
  assert.ok(room(374, 276, 103) < large, 'a growing footer gives space back to its actual controls');

  density = 3.5;
  Object.assign(env, { windowWidthPx: 1280, windowHeightPx: 2832, safeBottomPx: 2734, safeTopPx: 136.5 });
  const phone = room(403, 183, 98);
  // Wave 14: compact slab phones (<680vp) cap auto-expanded main Plan Card at 44% of dockRoom so transcript remains visible.
  assert.ok(Math.abs(phone - Math.round(dock.dockRoom * 0.44)) < 0.5 && phone < 433.72);
  assert.doesNotMatch(method('measuredMainPlanRoom', dockSource), /cardBottom|measuredDockHeight/);
  assert.doesNotMatch(method('mainDockSpace', conversation), /controlsHeight|editorHeight/);
  main.model.decision = { kind: 'plan' };
  main.showContextMenu = false;
  const withoutComposer = main.mainDockSpace();
  main.composerAvailable = () => false;
  main.showContextMenu = true;
  assert.equal(main.mainDockSpace(), withoutComposer - tokens.touch - tokens.gap);
  main.model.decision = undefined;
  main.assistantFooterHeight = 0;
  assert.equal(main.mainDockSpace(), -1, 'wait for the independent footer to be measured');
  main.assistantFooterHeight = 52;
  env.keyboardHeightPx = 500; assert.equal(main.mainDockSpace(), -1); env.keyboardHeightPx = 0;
  main.model.selected.machine = 'other'; assert.equal(main.mainDockSpace(), -1); main.model.selected.machine = 'owner';
  main.model.selected.kind = 'session'; assert.equal(main.mainDockSpace(), -1); main.model.selected.kind = 'conversation';
  env.windowWidthPx = 2800; assert.equal(main.mainDockSpace(), -1);
  dock.shownDecisions = [{ kind: 'permission' }]; assert.equal(dock.measuredMainPlanRoom(), 0);
  const limit = method('dockHeightLimit', dockSource);
  assert.match(limit, /this\.dragHeight[^]*?this\.measuredMainPlanRoom\(\)/);
  assert.match(limit, /share<0 \? this\.measuredMainPlanRoom\(\) \|\| fallback : shortest\+share/);
});

test('the selected language mark scales its painted strokes inside the accessibility-sized row', () => {
  const settings=readFileSync(new URL('../entry/src/main/ets/components/SettingsDirectory.ets',import.meta.url),'utf8');
  const row=settings.slice(settings.indexOf("if (this.model.language===lang)"),settings.indexOf(".id('settings.language.'+lang)") + 29);
  assert.match(row,/PhoneOutlineIcon\(\{name:'inlinePickerCheck',color:Colors\.link\}\)\s*\}\s*\.width\(15\)\.height\(14\.67\)\.scale\(\{x:this\.inlinePickerScale,y:this\.inlinePickerScale\}\)/);
  assert.match(row,/\.width\(15\*this\.inlinePickerScale\)\.height\(14\.67\*this\.inlinePickerScale\)/);
  assert.match(row,/accessibilitySelected\(this\.model\.language===lang\)[\s\S]*this\.choose\(lang\)/);
});

function conversationLineClass() {
  const source=readFileSync(new URL('../entry/src/main/ets/models/ConversationTranscriptReading.ets',import.meta.url),'utf8');
  const definition=source.match(/class ConversationLine \{[\s\S]*?^\}/m);
  assert.ok(definition);
  return new Function('return '+stripTypeScriptTypes(definition[0]))();
}

test('completed turns collapse independently; expanding preserves the reply, original order and child work keys', () => {
  const chat=readFileSync(new URL('../entry/src/main/ets/models/ConversationMessages.ets',import.meta.url),'utf8');
  const Line=conversationLineClass();
  const methods=method('processLines',chat);
  const View=new Function('ConversationLine','return '+stripTypeScriptTypes('class View {'+methods+'}'))(Line);
  const view=new View();view.reading={};view.openProcesses=[];view.hiddenProcessAnchors=new Map();view.model={messages:[]};
  const items=[
    {id:'q',seq:1,kind:'text',role:'user',text:'first'},
    {id:'progress',seq:2,kind:'text',role:'assistant',text:'update',narration:true},
    {id:'tool',seq:3,kind:'tool_use',tool_use_id:'t',tool_name:'Read'},
    {id:'receipt',seq:4,kind:'tool_result',tool_use_id:'t',text:'ok'},
    {id:'final',seq:5,kind:'text',role:'assistant',text:'answer'},
  ];
  const rows=(live=false)=>view.processLines(project(items,live).map(m=>new Line(m.id,m)));
  assert.equal(rows(true).length,4,'a tool receipt and a still-streaming answer leave the process visible');
  items.push({id:'duration',seq:6,kind:'turn_duration',turn_duration:{duration_ms:399000}},
    {id:'q2',seq:7,kind:'text',role:'user',text:'second'},
    {id:'note2',seq:8,kind:'text',role:'assistant',text:'more',narration:true},
    {id:'final2',seq:9,kind:'text',role:'assistant',text:'answer2'});
  assert.deepEqual(rows().map(l=>l.processReply?'header':l.message.text),['first','header','answer','second','header','answer2']);
  const header=rows()[1];assert.equal(header.processReply.turnMilliseconds,399000);
  assert.equal(view.hiddenProcessAnchors.get('message:progress'),header.id);
  view.openProcesses=['final'];
  const opened=rows();assert.deepEqual(opened.map(l=>l.processReply?'header':l.message.role),['user','header','assistant','work','assistant','user','header','assistant']);
  assert.equal(opened[3].message.work.inspectionSteps[0].result.id,'receipt');
  assert.equal(opened[4].hasProcess,true);assert.equal(opened[6].processReply.itemId,'final2');
  view.openProcesses=[];assert.deepEqual(rows().map(l=>l.id),['q','process:final','visible-q','q2','process:final2','visible-q2']);
  assert.equal(project([{id:'plain',seq:1,kind:'text',role:'assistant',text:'simple'}])[0].processIds,undefined);
  assert.ok(project(items.slice(0,4)).every(m=>!m.processIds),'unfinished work has no disclosure');
});

test('steers stay visible when collapsed, and expanding a single batch makes its calls available immediately', () => {
  const chat=readFileSync(new URL('../entry/src/main/ets/models/ConversationMessages.ets',import.meta.url),'utf8');
  const Line=conversationLineClass();
  const methods=method('processLines',chat);
  const View=new Function('ConversationLine','return '+stripTypeScriptTypes('class View {'+methods+'}'))(Line);
  const view=new View();Object.assign(view,{reading:{},openProcesses:[],hiddenProcessAnchors:new Map(),model:{hasMoreMessages:false}});
  const messages=[{id:'q',itemId:'q',role:'user'},{id:'w',role:'work',work:{}},
    {id:'add',role:'user',itemId:'add'},{id:'reply',itemId:'f',role:'assistant',processIds:['w']}];
  const visible=()=>view.processLines(messages.map(m=>new Line(m.id,m)));
  assert.deepEqual(visible().map(l=>l.id),['q','add','process:f','reply']);
  view.openProcesses=['f'];const open=visible();
  assert.deepEqual(open.map(l=>l.id),['q','process:f','w','add','reply']);assert.equal(open[2].soleProcessGroup,true);
  view.openProcesses=[];view.model.hasMoreMessages=true;
  const only=new Line('result',{id:'result',itemId:'f',role:'assistant',partialProcess:true,processIds:[]});
  assert.deepEqual(view.processLines([only]).map(l=>l.id),['process:f','result']);
});

test('large open disclosures reuse stable virtual batches and closing removes every continuation',()=>{
 const Controller=new Function('ConversationLine','inlineWorkLimit','workBatchSize','return '+stripTypeScriptTypes('class C {'+method('virtualWorkLines',readFileSync(new URL('../entry/src/main/ets/models/ConversationMessages.ets',import.meta.url),'utf8'))+'}'))(
   class Line{constructor(id,message){this.id=id;this.message=message;}},18,6);
 const view=new Controller();Object.assign(view,{expanded:['work'],closedSoloGroups:[],workBatches:new WeakMap()});
 const steps=Array.from({length:240},(_,i)=>({id:'c'+i,kind:'tool'})),message={id:'work',work:{inspectionSteps:steps}};
 const raw=()=>[{id:'header',readingId:'message:work',message}];
 const open=view.virtualWorkLines(raw());assert.equal(open.length,40);
 assert.deepEqual(open.flatMap(l=>l.workBatch.map(x=>x.id)),steps.map(x=>x.id));
 assert.equal(new Set(open.map(l=>l.id)).size,40);assert.equal(open[1].workBatch,view.virtualWorkLines(raw())[1].workBatch);
 view.expanded=[];assert.equal(view.virtualWorkLines(raw()).length,1);
});

test('the native Claude message view keeps a tool-bound text update in progress prose', () => {
  const rows = project([
    {id:'u',seq:1,kind:'text',role:'user',text:'inspect'},
    {id:'p',seq:2,kind:'text',role:'assistant',text:'Reading the logs'},
    {id:'b',seq:3,kind:'tool_use',tool_name:'Bash',tool_use_id:'b',tool_input:{description:'Wait for statistics'}},
  ],true,'claude');
  assert.equal(rows.find(row=>row.itemId==='p').narration,true);
  assert.equal(rows.at(-1).work.agent,'claude');
});

test('a plan on its own has no completed-process toggle; mixed turns retain their plan and tools', () => {
  const chat=readFileSync(new URL('../entry/src/main/ets/models/ConversationMessages.ets',import.meta.url),'utf8');
  const Line=conversationLineClass();
  const Controller=new Function('ConversationLine','return '+stripTypeScriptTypes('class View {'+method('processLines',chat)+'}'))(Line);
  const view=new Controller();view.reading={};view.hiddenProcessAnchors=new Map();
  const prompt={id:'u',seq:1,role:'user',kind:'text',text:'Review'};
  const planUse={id:'p',seq:2,role:'assistant',kind:'tool_use',tool_name:'TodoWrite',tool_use_id:'p',tool_input:{todos:[{content:'Prepare',status:'completed'}]}};
  const receipt={id:'r',seq:3,kind:'tool_result',tool_use_id:'p',text:'ok'};
  const reply={id:'a',seq:10,kind:'text',role:'assistant',text:'Result'};
  const plan={sourceId:'p'};
  const render=(extra=[],done=true,card=true,receiptItem=receipt)=>{
    const msgs=project([prompt,planUse,receiptItem,...extra,...(done?[reply]:[])],!done,'claude');
    view.model={messages:msgs,hasMoreMessages:false};
    const lines=msgs.map(m=>new Line(m.id,m)).filter(l=>!onlyPlanUpdates(l.message.work));
    if(card){const c=new Line('plan');c.plan=plan;lines.splice(1,0,c);}
    return view.processLines(lines,card?plan:undefined).map(l=>l.processReply?'process':l.plan?'plan':l.message.role);
  };
  for(const open of [[],['a']]){
    view.openProcesses=open;
    assert.deepEqual(render(),['user','assistant']);
    assert.deepEqual(render([],true,false),['user','assistant']);
    assert.ok(render([],false).includes('plan'));
  }
  const command={id:'b',seq:4,kind:'tool_use',role:'assistant',tool_name:'Bash',tool_use_id:'b'};
  assert.deepEqual(render([command,{id:'c',seq:5,kind:'tool_result',tool_use_id:'b',text:'ok'}]),
    ['user','process','plan','work','assistant']);
  assert.ok(render([],true,false,{...receipt,is_error:true}).includes('work'));
});

test('known plans open as checklists and refill their rows immediately on a second tap or scope change', () => {
  const source = readFileSync(new URL('../entry/src/main/ets/components/ConversationPlanCard.ets',import.meta.url),'utf8');
  const methods = ['receivePlan','syncRows','toggle'].map(name => method(name,source)).join('\n');
  const Card = new Function('reconcileBoundRows','return '+stripTypeScriptTypes('class Card {'+methods+'}'))(
    (_previous,values) => values.map(value=>({value})));
  const plan = {sourceId:'p',at:1,done:1,total:2,current:'Verify',complete:true,steps:[
    {id:'1',title:'Read',status:'completed'}, {id:'2',title:'Verify',status:'in_progress'}]};
  const card = Object.assign(new Card(),{scope:'chat',plan,shown:plan,expanded:false,active:true,request:0,
    hold:change=>change(),onExpansion:()=>{}});
  // ArkUI may still return the previous @Computed value during a state mutation.
  card.receivePlan();assert.deepEqual(card.rows.map(r=>r.value.id),['1','2']);
  card.expanded=true;card.toggle();assert.equal(card.rows.length,0);
  card.expanded=false;card.toggle();assert.deepEqual(card.rows.map(r=>r.value.id),['1','2']);
  card.userExpanded=false;card.scope='next';card.receivePlan();
  assert.deepEqual(card.rows.map(r=>r.value.id),['1','2']);
});

test('next-step buttons send once and retain the accepted choice on the original card', async () => {
  const chat = readFileSync(new URL('../entry/src/main/ets/models/ConversationDecisionDockModel.ets', import.meta.url), 'utf8');
  const methods = ['selectedNextStep','nextStepCurrent','canSendNextStep','sendAnchor','useNextStep'].map(name => method(name,chat)).join('\n');
  const View = new Function('return '+stripTypeScriptTypes('class V {'+methods+'}'))();
  for (const outcome of ['accepted','failed','switch','updated','pending','readonly']) {
    const message = {id:'wrap',ownerTarget:'chat',nextStep:{choices:[{label:'继续'}]}};
    const sent = [], receipts = [];
    let finish, scope = 'chat', admission;
    const model = {draft:'已有草稿',target:() => scope,messages:[message],canSend:() => outcome !== 'readonly',
      captureView(){return {write: async value => {receipts.push(JSON.parse(value));}};},
      operationState:outcome === 'pending' ? 'unknown' : '',send(current,text,staged) {
        assert.ok(current()); staged(); sent.push(text); admission = current; return new Promise(resolve => {finish=resolve;});
      }};
    const view = Object.assign(new View(),{model,reading:{readingEpoch:1,jumpToLatest(){}},sendCurrent:() => true,composerOwnerKey:() => scope,nextStepStateReady:true});
    const pending = view.useNextStep(message,'继续');
    await view.useNextStep(message,'另一项');
    assert.deepEqual(receipts,[]);
    if (outcome === 'switch') scope = 'another chat';
    if (outcome === 'updated') model.messages = [{...message,nextStep:{choices:[{label:'更新'}]}}];
    if (admission) assert.equal(admission(),!['switch','updated'].includes(outcome));
    if (finish) finish(outcome !== 'failed');
    await pending;
    if (outcome === 'accepted') await view.useNextStep(message,'继续');
    assert.deepEqual(sent,['pending','readonly'].includes(outcome) ? [] : ['继续']);
    assert.deepEqual(receipts,outcome === 'accepted' ? [{id:'wrap',answer:'继续'}] : []);
    assert.equal(view.selectedNextStep(message),outcome === 'accepted' ? '继续' : '');
    assert.equal(model.draft,'已有草稿');
  }
});
