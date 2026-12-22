import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync,readFileSync } from 'node:fs';
const ets = new URL('../entry/src/main/ets/',import.meta.url);
const src = path => readFileSync(new URL(path,ets),'utf8');
const logic = new URL('core/ContextInspector.ts',ets);
test('the conversation usage entry can inspect loaded context, including when the window is unknown',()=>{
  assert.match(src('components/Conversation.ets'),/active: this.active && !this.viewingHistory/);
  assert.match(src('components/ContextUsageGauge.ets'),/onInspect\(/);
});
test('the client can attribute loaded payloads without asking for more history',()=>{
  assert.equal(existsSync(logic),true);
  assert.match(src('core/ContextInspector.ts'),/buildContextInspector/);
});

import {stripTypeScriptTypes} from 'node:module';
import {projectTranscriptRows} from '../entry/src/main/ets/core/Domain.ts';
import {collaborationCall} from '../entry/src/main/ets/core/CollaborationTranscript.ts';
import {buildContextInspector,contextPayloadPreview,contextPreviewLimit,contextSegmentLimit,
  registerContextLine,ContextInspection,ContextSource} from '../entry/src/main/ets/core/ContextInspector.ts';
import {legacyContextTag} from '../entry/src/main/ets/core/WireCompatibility.ts';
const item=(id,text='',extra={})=>({id,kind:'text',seq:1,role:'user',text,...extra});
const call=(id,tool_name,tool_input)=>item(id,'',{role:'assistant',kind:'tool_use',tool_name,tool_use_id:id,tool_input});
const result=(id,text)=>item('result-'+id,text,{role:'user',kind:'tool_result',tool_use_id:id});
const facts={context_tokens:1000,context_window:2000,context_breakdown:{source:'exact',system_and_rules:100,tools_and_mcp:200,conversation:400,tool_outputs:300,free:1000,auto_compact_threshold:1700}};
const rows=[item('s','A visible rule',{role:'system'}),item('u','<persona-context kind="memory" title="Packing list">Water</persona-context>Bring a jacket.'),call('tool','Read',{path:'notes.md'}),result('tool','A'.repeat(420)),item('answer','Here it is.',{role:'assistant'})];
const locations=items=>new Map(items.map(v=>[v.id,'row-'+v.id]));
const inspect=(items=rows,report=facts)=>buildContextInspector(items,report,locations(items));
const payloads=view=>view.buckets.flatMap(b=>b.segments.map(s=>s.preview().text)).join('\n');

test('conserves reported totals and estimates Persona separately without expanding tools',()=>{
  const v=inspect();
  assert.equal(v.occupied,1000);
  assert.equal(v.window,2000);
  assert.equal(v.free,1000);
  assert.equal(v.threshold,1700);
  assert.equal(v.partial,false);
  assert.deepEqual(v.buckets.slice(0,2).map(b=>b.tokens),[100,200]);
  assert.equal(v.buckets[2].tokens+v.buckets[3].tokens,700);
  assert.ok(v.buckets[2].tokens>0 && v.buckets[2].tokens<=400);
  const c=v.buckets[2].segments[0];
  assert.deepEqual([c.kind,c.title,c.itemId,c.lineId],['context','Packing list','u','row-u']);
  assert.equal(v.buckets[3].segments[0].preview().text,'Bring a jacket.');
  for (const b of v.buckets) {
    assert.equal(b.segments.reduce((n,s)=>n+(s.tokens||0),0),b.tokens);
    assert.ok(b.segments.every(s=>s.tokens===null || s.tokens>=0));
  }
  assert.equal(v.top[0].itemId,'tool');
  assert.equal(v.top[0].lineId,'row-tool');
  assert.equal(v.top[0].preview().text,'{"path": "notes.md"}\n\n'+'A'.repeat(420));
  assert.equal(v.buckets[1].segments.find(s=>s.kind==='tools').preview().text,'Read');
  assert.equal(v.buckets[1].segments[0].hasPayload(),false);
});

test('missing data stays distinct from measured zero and does not invent a prompt',()=>{
  const p=inspect(rows,{context_window:1000,context_tokens:500,context_breakdown:{source:'estimated',conversation:30}});
  assert.equal(p.partial,true);
  assert.equal(p.free,500);
  assert.deepEqual(p.buckets.slice(0,2).map(b=>b.tokens),[null,null]);
  const z=inspect([], {context_breakdown:{source:'exact',system_and_rules:0,tools_and_mcp:0,conversation:0,tool_outputs:0,free:0}});
  assert.deepEqual(z.buckets.map(b=>b.tokens),[0,0,null,0]);
  assert.equal(z.free,0);assert.equal(z.top.length,0);
  const missing=inspect([],{});
  assert.deepEqual(missing.buckets.map(b=>b.tokens),[null,null,null,null]);
  assert.equal(missing.free,null);assert.equal(missing.occupied,0);
  assert.ok(missing.buckets.flatMap(b=>b.segments).every(s=>!s.hasPayload() && !s.itemId));
  for (const invalid of [null,'10',-10,Infinity,NaN,1.1]) {
    const v=inspect([item('x','one two')],{context_breakdown:{source:'estimated',system_and_rules:invalid}});
    assert.equal(v.occupied,2);
  }
  const old=inspect([item('x','one two')],{context_breakdown:{source:'unsupported',system_and_rules:99}});
  assert.equal(old.occupied,2);assert.equal(old.window,0);assert.equal(old.reported,false);
});

test('leading blocks, named injections and recaps keep order; inline text and tool output stay literal',()=>{
  const tag='<persona-context kind="memory">abc</persona-context>';
  const recovery='<'+legacyContextTag+' kind="compaction-recovery">back</'+legacyContextTag+'>';
  const v=inspect([item('u',tag+recovery+'question'),item('r','recap',{kind:'recap',role:'system'}),
    item('e','',{injected:{title:'Files',line:'one',detail:'two'}}),item('q','quote: '+tag),result('orphan',tag)],{});
  assert.deepEqual(v.buckets[2].segments.map(s=>s.kind),['context','recovery','recovery','context']);
  assert.equal(v.buckets[2].segments[3].preview().text,'one\ntwo');
  assert.deepEqual(v.buckets[3].segments.map(s=>s.preview().text),['question','quote: '+tag,tag]);
  assert.equal(v.buckets[3].segments[2].kind,'tool');
});

test('preview is inert, Unicode safe, depth-limited and never serializes the whole payload',()=>{
  const text='x'.repeat(contextPreviewLimit-1)+'🐦';
  const p=contextPayloadPreview(text);
  assert.equal(p.truncated,true);assert.equal(p.text,'x'.repeat(contextPreviewLimit-1));
  const markup='<img src=x onerror=alert(1)>**note**';
  assert.equal(inspect([item('x',markup)],{}).top[0].preview().text,markup);
  const list=Array(500).fill(null);
  Object.defineProperty(list,300,{get(){throw new Error('visited a distant value');}});
  const cycle={};cycle.self=cycle;
  let deep={end:'beyond'};for(let i=0;i<12;i++)deep={node:deep};
  for(const value of [list,cycle,deep,{'x':'a'.repeat(30000)},Array(600).fill(42),{['x'.repeat(9999)]:1}]){
    const x=contextPayloadPreview(value);assert.equal(x.truncated,true);assert.ok(x.text.length<=6000);
    assert.ok(!x.text.includes('beyond'));
  }
});

test('large results share one budget per call; late heavy calls are ranked once beyond the row limit',()=>{
  const items=Array.from({length:120},(_,i)=>item('m'+i,'m'.repeat(i+1)));
  items.push(call('big','Read',{file:'a'}),result('big','z'.repeat(90000)),result('big','later'));
  const v=inspect(items,{});
  const bucket=v.buckets[3];
  assert.equal(v.limited,true);
  assert.equal(bucket.segments.length,contextSegmentLimit+1);
  assert.equal(bucket.segments.at(-1).kind,'other');
  assert.equal(bucket.segments.at(-1).hasPayload(),false);
  assert.equal(bucket.segments.reduce((n,s)=>n+s.tokens,0),bucket.tokens);
  assert.equal(v.top.length,5);assert.equal(v.top[0].itemId,'big');
  assert.ok(v.top[0].tokens>22000);
  assert.deepEqual(v.top.slice(1).map(s=>s.itemId),['m119','m118','m117','m116']);
  const p=v.top[0].preview();assert.equal(p.truncated,true);assert.equal(p.text.length,6000);
  assert.ok(!p.text.includes('later'));
});

test('withdrawn, internal, private tools, hidden thoughts, folds and foreign entries cannot enter previews',()=>{
  const items=[item('normal','inspect me'),item('hidden','private',{hidden:true}),item('thought','private',{kind:'thinking'}),
    item('supervised','private',{supervision_user:true}),item('withdrawn','private',{withdrawn:true}),
    item('wake','private',{wake:true}),item('fold','private',{fold:{items:2}}),item('away','private'),
    call('sec','mcp__persona__secret_run',{text:'private'}),result('sec','private'),item('image','private',{kind:'image'})];
  const loc=locations(items);loc.delete('away');
  const v=buildContextInspector(items,{},loc,true);
  assert.equal(v.limited,true);
  assert.equal(payloads(v).trim(),'inspect me');
  assert.equal(v.top.length,1);
});

test('ambiguous or missing locators cannot jump, even if the payload is present',()=>{
  const loc=new Map();
  registerContextLine(loc,'x','one');registerContextLine(loc,'x','two');registerContextLine(loc,'x','two');
  registerContextLine(loc,'y','');registerContextLine(loc,'','invalid');
  const v=buildContextInspector([item('x','ambiguous'),item('y','no locator'),item('','invalid')],{},loc);
  assert.equal(v.top.length,2);assert.ok(v.top.every(s=>s.lineId==='' && s.hasPayload()));
});

// Run the real Conversation methods with a synthetic roster, work batch and scroll target.
const conversation=src('components/Conversation.ets');
const gauge=src('components/ContextUsageGauge.ets');
const locate=gauge.slice(gauge.indexOf('export function contextLocations'),gauge.indexOf('@ComponentV2')).replace('export function','function');
const jump=conversation.slice(conversation.indexOf('  private jumpToCardLine('),conversation.indexOf('  private openReplyCost('));
const body=gauge.slice(gauge.indexOf('  private composerOwnerKey()'),gauge.indexOf('  @Builder contextInspectorBuilder()'))
  .replace(/^\s*@Monitor\(.*\)$/gm,'');
const Host = new Function('ContextInspection','buildContextInspector','registerContextLine','Wire','ScrollAlign','hidesBotmuxSentinel',
  stripTypeScriptTypes(locate+'class Host {\n'+body+jump+'\nonLocations(){return contextLocations(this.model,this.lines,this.messages.hiddenProcessAnchors)}\nonLocate(id){this.jumpToCardLine(id)}\n}')+'\nreturn Host;')(ContextInspection,buildContextInspector,registerContextLine,
  {bool:(o,k)=>o[k]===true,number:(o,k)=>o[k]||0},{CENTER:'center'},s=>s==='hidden-marker');

function host() {
  const c=new Host(), scrolls=[];
  const selected={id:'a',data:()=>facts};
  let reads=0;
  const data=[...rows,item('b','unrelated'),item('c','hidden-marker'),item('d','withdrawn',{withdrawn:true})];
  const message=(id,props={})=>({id,itemId:id,ownerTarget:'thread',role:'user',text:'',recaps:[],...props});
  const steps=[{kind:'tool',use:rows[2],results:[rows[3]]},{kind:'narration',role:'notice',item:rows[0]}];
  const messages=[message('u'),message('answer',{role:'assistant'}),message('work',{role:'work',itemId:'',work:{inspectionSteps:steps}}),
    message('b',{ownerTarget:'another'}),message('c',{text:'hidden-marker'}),message('d')];
  c.model={selected,connected:true,transcriptVersion:1,revisionSessionRow:()=>selected,transcriptItems:()=>{reads++;return data;},
    messages,target:()=> 'thread',repo:()=>{throw new Error('No transport allowed')}};
  c.lines=messages.map(m=>({id:'row-'+m.id,message:m}));
  c.messages={lineIndexCache:{get:(lines,v,mode,id)=>lines.findIndex(l=>l.id===id)},hiddenProcessAnchors:new Map()};
  c.reading={scroller:{scrollToIndex:(...args)=>scrolls.push(args)},readingPrefix:()=>2};
  c.mounted=true;c.active=true;c.model.manager='owner';c.model.generation=1;
  c.model.scope=()=>c.model.manager;c.model.connectionGeneration=()=>c.model.generation;
  c.environment={reduceMotion:true};
  return {c,scrolls,reads:()=>reads};
}
test('open is explicit, scoped and single-shot; jumps use the current message index and reading prefix',()=>{
  const {c,scrolls,reads}=host();
  assert.equal(reads(),0);
  c.openContextInspector();c.openContextInspector();assert.equal(reads(),1);
  const v=c.contextView;
  assert.equal(v.top[0].lineId,'row-work');
  assert.doesNotMatch(payloads(v),/unrelated|hidden-marker|withdrawn/);
  c.lines.unshift({id:'inserted'});
  c.jumpToContextSource(v.top[0]);
  assert.deepEqual(scrolls,[[5,false,'center']]);
  assert.equal(c.contextOpen,false);assert.equal(c.contextView.top.length,0);
  c.jumpToContextSource(v.top[0]);assert.equal(scrolls.length,1);
});

test('the tool locator uses a visible process header, never a stale or removed line',()=>{
  const {c,scrolls}=host();
  c.lines[2]={id:'process:answer'};
  c.messages.hiddenProcessAnchors.set('message:work','process:answer');
  c.openContextInspector();
  const tool=c.contextView.top[0];assert.equal(tool.lineId,'process:answer');
  c.lines.splice(2,1);
  c.jumpToContextSource(tool);
  assert.deepEqual(scrolls,[]);
  c.openContextInspector();
  assert.ok(!payloads(c.contextView).includes('notes.md'));
});

test('changing conversation, manager, branch, connection or version drops the open payload and retires late buttons',()=>{
  for(const change of [c=>c.model.manager='another',c=>c.model.generation++,c=>c.model.target=()=> 'another chat',
    c=>c.model.transcriptVersion++,c=>c.active=false,
    c=>c.model.connected=false,c=>c.model.selected.data=()=>({usage_unknown:true})]){
    const {c,scrolls}=host();
    c.openContextInspector();const selected=c.contextView.top[0];
    change(c);c.contextOwnerChanged();
    assert.equal(c.contextOpen,false);assert.equal(c.contextView.top.length,0);
    c.jumpToContextSource(selected);assert.equal(scrolls.length,0);
  }
  const {c,reads}=host();c.active=false;c.openContextInspector();assert.equal(reads(),0);
});

test('the inspector uses plain text, distinct navigation controls and all four language resource sets',()=>{
  const ui=src('components/ContextInspectorSheet.ets');
  assert.match(ui,/Text\(this.content\)/);assert.doesNotMatch(ui,/RichText|Web\(|Markdown|\.repo\(|\.call\(|\.request\(/);
  assert.match(ui,/onClick\(\(\) => this.choose\(i\)\)/);
  assert.match(ui,/if \(this.selected.lineId && this.selected.itemId\)/);
  for(const key of ['context.back','context.close','context.jump','context.preview.text','context.overview']) assert.ok(ui.includes(key));
  assert.doesNotMatch(body,/prefetch|loadOlder|\.call\(|\.repo\(|expandWork/);
  assert.match(gauge,/this.contextOpen, this.contextInspectorBuilder\(\)/);
  const sets=['base','en_US','zh_CN','ja_JP'].map(locale=>{
    const strings=JSON.parse(src('../resources/'+locale+'/element/context_inspector.json')).string;
    const keys=strings.map(row=>[row.name,(row.value.match(/\{[^}]+\}/g)||[]).sort()]);
    assert.ok(strings.every(row=>!!row.value.trim()));
    assert.equal(new Set(strings.map(row=>row.name)).size, strings.length);
    for (const k of ['system','tools','runtime','context','recovery','user','assistant','tool','other'])
      assert.ok(strings.some(row=>row.name==='ci_source_'+k));
    return keys;
  });
  for(const set of sets)assert.deepEqual(set,sets[0]);
});

test('a delayed click from a closed inspector cannot act on a fresh snapshot with reused item IDs',()=>{
  const {c,scrolls}=host();
  c.openContextInspector();const old=c.contextView.top[0];
  c.closeContextInspector();
  c.model.generation++;
  c.openContextInspector();
  assert.equal(c.contextView.contains(old),false);
  c.jumpToContextSource(old);assert.deepEqual(scrolls,[]);
});

test('an oversized tool reply and later outputs share a single retained character budget',()=>{
  const s=new ContextSource('tool','tool');
  s.add('one');for(let i=0;i<50;i++) s.add('a'.repeat(6001));
  const v=s.preview();
  assert.equal(v.text.length,6000);assert.equal(v.truncated,true);
  assert.equal(s.weight,3+6001*50);
  assert.equal(s.parts.join('\n\n').length,6000);
});

function cardFixture(kind, enabled=true, failed=false) {
  const spawn=kind==='collaboration';
  const use=spawn ? call('dispatch','mcp__persona__task_spawn',{tier:'review',title:'Review the plan'})
    : call('wrap','mcp__ccd_turn__wrap_up',{recap:'Plan ready',ask:'Check the dates?',actions:[{label:'Check dates'}]});
  const receipt=result(use.id,spawn ? '{"session_id":"child","todo_id":"private-receipt"}'
    : 'Shown in the next-step box. Write your closing answer.');
  const items=[item('prompt','Make a plan'),use,{...receipt,is_error:failed},
    item('reply','The plan is ready.',{role:'assistant'})].map((v,i)=>({...v,seq:i+1}));
  const projected=projectTranscriptRows(items,false,[],'',undefined,undefined,undefined,enabled);
  const state=host(), {c}=state;
  c.model.transcriptItems=()=>items;
  c.lines=projected.map(row=>{
    const message={role:row.kind,ownerTarget:'thread',text:'',recaps:[]};
    if(row.kind==='collaboration'){
      message.itemId=row.step.use.id;
      message.collaboration=collaborationCall(row.step,row.handle);
    } else if(row.kind==='next_step'){
      message.itemId=row.item.id;
      message.nextStep=row.proposal;
    } else if(row.kind==='work')message.work=row.work;
    return {id:'message:'+row.id,message};
  });
  return {...state,use,receipt,card:c.lines.find(line=>line.message.role===kind)};
}

for(const kind of ['collaboration','next_step']){
  test('the standalone '+kind+' call keeps its own source and jump without its hidden receipt',()=>{
    const {c,use,receipt,card,scrolls}=cardFixture(kind);
    assert.ok(card);
    assert.equal(card.message.itemId,use.id);
    assert.equal(c.onLocations().get(use.id),card.id);
    assert.equal(c.onLocations().has(receipt.id),false);
    c.openContextInspector();
    const entries=c.contextView.buckets[3].segments.filter(s=>s.itemId===use.id);
    assert.equal(entries.length,1);
    assert.equal(entries[0].preview().text,contextPayloadPreview(use.tool_input).text);
    assert.doesNotMatch(payloads(c.contextView),/private-receipt|Shown in the next-step box/);
    assert.equal(c.contextView.top[0],entries[0]);
    c.jumpToContextSource(entries[0]);
    assert.deepEqual(scrolls,[[c.reading.readingPrefix()+c.lines.indexOf(card),false,'center']]);
  });

  test('a removed, historical or foreign '+kind+' card cannot supply a jump',()=>{
    const {c,use,card,scrolls}=cardFixture(kind);
    assert.ok(card);
    for(const patch of [{ownerTarget:'another'},{historical:true},{held:true},{supervisionActivity:{}},{localOperation:'local'},
      {collaboration:undefined,nextStep:undefined}]){
      c.lines=[{...card,message:{...card.message,...patch}}];
      assert.equal(c.onLocations().has(use.id),false);
    }
    c.lines=[card];c.openContextInspector();
    const source=c.contextView.top[0];
    assert.equal(source?.lineId,card.id);
    c.lines=[];
    c.jumpToContextSource(source);
    assert.equal(scrolls.length,0);
    assert.equal(c.contextOpen,false);
    c.openContextInspector();
    assert.equal(c.contextView.top.length,0);
  });
}

test('disabled collaboration and failed spawns keep a single ordinary work locator',()=>{
  for(const [enabled,failed] of [[false,false],[true,true]]){
    const {c,card,use}=cardFixture('collaboration',enabled,failed);
    assert.equal(card,undefined);
    const work=c.lines.find(line=>line.message.role==='work');
    assert.ok(work);
    c.openContextInspector();
    const sources=c.contextView.buckets[3].segments.filter(s=>s.itemId===use.id);
    assert.equal(sources.length,1);
    assert.equal(sources[0].lineId,work.id);
  }
});
