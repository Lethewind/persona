import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {registerHooks, stripTypeScriptTypes} from 'node:module';
import * as mention from '../entry/src/main/ets/core/MentionMenu.ts';
import {forwardPrefix} from '../entry/src/main/ets/core/ChatForwardWire.ts';
import {utf8Bytes} from '../entry/src/main/ets/core/TranscriptCache.ts';
import {legacyContextTag} from '../entry/src/main/ets/core/WireCompatibility.ts';

const root=new URL('../entry/src/main/',import.meta.url);
const source=path=>readFileSync(new URL(path,root),'utf8');
const keys=locale=>JSON.parse(source('resources/'+locale+'/element/mention_directions.json')).string;
registerHooks({
  resolve(name,ctx,next){
    if(ctx.parentURL?.endsWith('/MentionMenuModel.ets')){
      if(name==='../design/Strings'||name==='./HubRepository')return {shortCircuit:true,url:'directions:stubs'};
      if(name==='../core/MentionMenu')return {shortCircuit:true,url:new URL(name+'.ts',ctx.parentURL).href};
    }
    if(name==='./Wire' && ctx.parentURL?.endsWith('.ets'))return {shortCircuit:true,url:new URL(name+'.ets',ctx.parentURL).href};
    return next(name,ctx);
  },
  load(href,ctx,next){
    if(href==='directions:stubs')return {shortCircuit:true,format:'module',source:'export const segment=encodeURIComponent, tr=k=>k;'};
    if(href.endsWith('.ets')){
      const code=readFileSync(new URL(href),'utf8').replace(/@(ObservedV2|Trace)\s+/g,'');
      return {shortCircuit:true,format:'module',source:stripTypeScriptTypes(code,{mode:'transform'})};
    }
    return next(href,ctx);
  }
});
const {MentionMenuModel}=await import('../entry/src/main/ets/models/MentionMenuModel.ets');
const {Wire,ResourceRow}=await import('../entry/src/main/ets/models/Wire.ets');
const {withSourceContext,messageDisplay}=await import('../entry/src/main/ets/models/Compatibility.ets');
const fixtureTitle='Travel notes';
const labels={quoteDirection:'Direction: {title}',quoteLast:'Last said: {text}',quoteSession:'{title}',quoteCwd:'{cwd}',untitled:'Untitled'};
function row(id,title,kind='conversation',props={}){
  return ResourceRow.from({id,session_id:id,machine_id:'desk',manager:'home',title,...props},kind);
}
const internal={id:'trip',name:'Plans',title:fixtureTitle};
const external={id:'review',name:'Design review',external:true,machine_id:'desk',session_id:'linked'};
const tick=()=>new Promise(resolve=>setImmediate(resolve));
function setup(){
  const calls=[],refs=[];
  const model={selected:row('current','Current'),connected:true,viewerRole:'full',draftLoading:false,
    profile:{id:'account',manager:'home'},rosterDefaultId:'home',mainId:'main',
    sidebarConfig:JSON.stringify({main:'main',background_supervisor:'background',leaders:['main','background','current','trip','trip','review','gone','unlinked','ended','other']}),
    conversations:[row('current','Current'),row('main','Main'),row('background','Hidden'),row('trip',fixtureTitle,'conversation',{last_text:'Book tomorrow.'}),
      row('gone','Gone','conversation',{archived:true}),row('ended','Ended'),row('other','Other','conversation',{manager:'away'})],
    sessions:[row('linked','Weather app','session',{last_text:'Rain tomorrow.'})],directorySessions:[],
    isChat:()=>true,scope:()=>model.profile.id+':'+model.profile.manager,connectionGeneration:()=>1,
    target:()=>model.selected.key(),owns:(generation,scope)=>generation===model.connectionGeneration() && scope===model.scope(),
    chatCollaborationRolesEnabled:()=>false,machineName:()=> 'Desk',transcriptItems:()=>[],
    repo:()=>({isDefaultManager:()=>model.profile.manager==='home',call:async()=>({workspaces:[]})}),
    canReadMention:r=>!r.readData().archived && !r.readData().deleted,canCompose:()=>true,
    async fetchAssistantLeaders(){calls.push('leaders');return [internal,external,{id:'unlinked',external:true},{id:'ended',ended:true}]},
    async addMentionContext(ref){refs.push(ref);return true;}
  };
  const menu=new MentionMenuModel();
  const open=async(text='@',groups)=>{menu.onDraftChange(model,text,text.length,groups);await tick();return menu.rows};
  return {model,menu,open,calls,refs};
}
test('both pickers load names lazily, keep the current destination and show an outside Agent separately',async()=>{
  for(const groups of [undefined,['roles','directions','workspaces']]){
    const {model,menu,open,calls}=setup();
    await open('hello');assert.deepEqual(calls,[]);
    const rows=await open('@',groups);
    assert.deepEqual(rows.filter(r=>r.kind==='direction').map(r=>r.title),['Plans','Design review']);
    assert.deepEqual(rows.filter(r=>r.kind==='session').map(r=>r.title),groups?[]:['Weather app']);
    for(const query of ['plANS','Travel','trip']){
      const found=await open('@'+query);assert.equal(found[0].id,'direction:trip');
    }
    assert.equal((await open('@linked'))[0].id,'direction:review');
    assert.equal(model.selected.id,'current');assert.deepEqual(calls,['leaders']);menu.close();
  }
});
test('Agent, secondary manager, file-only picker and browsing never load direction metadata',async()=>{
  for(const mode of ['session','manager','files','folder']){
    const {model,open,calls,menu}=setup();
    if(mode==='session')model.selected=model.sessions[0];
    if(mode==='manager')model.profile.manager='away';
    const rows=await open(mode==='folder'?'@/src/':'@',mode==='files'?['files']:undefined);
    assert.deepEqual(calls,[]);assert.equal(rows.some(r=>r.kind==='direction'),false);
    menu.close();
  }
});
test('a direction is a removable source, never a dispatch role, at the start or mid-sentence',async()=>{
  for(const prefix of ['','Please check ']){
    const {model,menu,open,refs}=setup(),draft=prefix+'@plan';
    const [choice]=await open(draft);const key=model.target();
    const result=await menu.pickRow(model,choice,draft,labels);
    assert.equal(result.addedContext,true);assert.equal(result.nextDraft,prefix);
    assert.equal(model.target(),key);
    const ref=refs[0];
    assert.equal(ref.title,'Plans');assert.equal(ref.url,'persona://session/desk/trip');
    for(const tag of ['persona-context',legacyContextTag]){
      const text=withSourceContext(prefix+'this screenshot.',JSON.stringify(ref),tag==='persona-context'?['persona_contracts_v1']:[]);
      assert.ok(text.startsWith('<'+tag+' '));const {entries:[parsed],rest}=forwardPrefix(text);
      assert.equal(parsed.kind,'context');assert.equal(parsed.direction_id,'trip');assert.equal(parsed.conversation_id,'trip');
      assert.equal(parsed.machine_id,'desk');assert.equal(parsed.session_id,'trip');assert.equal(parsed.manager,'home');
      assert.ok(parsed.text.includes('Book tomorrow.'));assert.equal(rest,prefix+'this screenshot.');
      assert.equal(messageDisplay(text).text,rest);
    }
  }
});

function bindDraft(model){
  const client=source('ets/models/ClientModel.ets');
  const methods=['draftContexts','serializeDraftContexts','hasSameMentionContext','addMentionContext','draftMentionContexts',
    'removeMentionContext','hasSendableContext','prepareMessageText','send','sendPrepared','canReadMention','directionMentionTarget',
    'sentForwards','sentDirectionReferences','sentOtherSourceTitle'];
  const code=methods.map(name=>{
    const at=client.search(new RegExp('^  (?:private )?(?:async )?'+name+'\\(','m'));
    assert.ok(at>=0,name);
    return client.slice(at,client.indexOf('\n  }',at)+4);
  }).join('\n');
  let rev=0;
  const env={Wire,forwardPrefix,utf8Bytes,withSourceContext,isDuplicateMentionContext:mention.isDuplicateMentionContext,
    util:{generateRandomUUID:()=>String(++rev)},tr:k=>k};
  const harness=new Function(...Object.keys(env),'return '+stripTypeScriptTypes('class Draft {\n'+code+'\n}',{mode:'transform'}))(...Object.values(env));
  for(const name of methods)model[name]=harness.prototype[name];
  const sent=[],repo=model.repo();
  Object.assign(model,{generation:1,draft:'',sourceContext:'',features:['persona_contracts_v1'],repository:repo,repo:()=>repo,
    canSend:()=>true,capabilities:r=>({canRead:r.readData().capabilities?.read!==false}),
    target:(r=model.selected)=>r.key(),persistDraft:async()=>{},decisionBlocksMessage:()=>false,
    dispatchMessage:async(...args)=>{sent.push(args);return true;}});
  return sent;
}
test('outside direction and Agent share a URL but neither removes nor suppresses the other',async()=>{
  for(const reverse of [false,true]){
    const {model,open,menu}=setup();bindDraft(model);
    const kinds=reverse?['session','direction']:['direction','session'];
    for(const kind of [...kinds,...kinds]){
      const choice=(await open('@')).find(r=>r.kind===kind&&r.title===(kind==='session'?'Weather app':'Design review'));
      const result=await menu.pickRow(model,choice,'@',labels);assert.equal(result.addedContext,true);
    }
    const refs=model.draftMentionContexts();assert.equal(refs.length,2);
    assert.equal(refs[0].url,refs[1].url);
    const link=refs.find(r=>r.direction_id);
    assert.equal(link.direction_id,'review');assert.equal(link.conversation_id,undefined);
    assert.equal(link.session_id,'linked');assert.match(link.text,/Rain tomorrow/);
    assert.equal(model.directionMentionTarget(link),model.sessions[0]);
    model.removeMentionContext(link);assert.equal(model.draftMentionContexts().length,1);
    assert.equal(model.draftMentionContexts()[0].direction_id,undefined);
  }
});
test('real draft and prepared image sends keep the recipient, contextual attributes, searchable title and history target',async()=>{
  for(const prefix of ['','Ask '])for(const image of [false,true]){
    const {model,open,menu}=setup(),sent=bindDraft(model);
    model.draft=prefix+'@trip';
    const [choice]=await open(model.draft);
    const picked=await menu.pickRow(model,choice,model.draft,labels);
    model.draft=picked.nextDraft+'about this photo';
    const media=[{name:'preview.png',type:'image/png'}];
    const prepared={row:model.selected,modelTarget:model.target(),generation:1,scope:model.scope(),
      repository:model.repository,text:model.prepareMessageText(),images:media};
    if(image)assert.equal(await model.sendPrepared(prepared,model.draft,model.sourceContext),true);
    else assert.equal(await model.send(),true);
    assert.equal(sent.length,1);const [,recipient,body,images]=sent[0];
    assert.equal(recipient.id,'current');assert.deepEqual(images,image?media:[]);
    const display=messageDisplay(body);assert.equal(display.text,model.draft);assert.equal(display.sources,'Plans');
    assert.doesNotMatch(display.text,/direction_id|persona-context/);
    model.revisionItems=[{id:'msg',text:body}];
    const message={id:'msg',ownerTarget:model.target(),role:'user',source:display.sources};
    const [ref]=model.sentDirectionReferences(message);
    assert.equal(model.sentOtherSourceTitle(message),'');
    assert.equal(model.directionMentionTarget(ref).id,'trip');
    assert.equal(model.directionMentionTarget({...ref,manager:'other'}),undefined);
    assert.equal(model.directionMentionTarget({...ref,url:'persona://session/desk/other'}),undefined);
    assert.equal(model.directionMentionTarget({...ref,session_id:'linked'}),undefined);
    model.conversations=[row('trip','Trip','conversation',{capabilities:{read:false}})];
    assert.equal(model.directionMentionTarget(ref),undefined);
    model.selected=model.sessions[0];
    assert.deepEqual(model.sentDirectionReferences(message),[]);
    assert.equal(await model.sendPrepared(prepared,model.draft,model.sourceContext),false);
    assert.equal(sent.length,1);
  }
});
test('late name replies cannot leak across conversations, managers, disconnected generations or a closed picker',async()=>{
  for(const mode of ['owner','close','target','generation']){
    const {model,open,menu}=setup(),pending=Promise.withResolvers();
    model.fetchAssistantLeaders=()=>pending.promise;
    await open('@');
    if(mode==='owner')model.profile.manager='elsewhere';
    if(mode==='close')menu.close();
    if(mode==='target')model.selected=model.sessions[0];
    if(mode==='generation')model.connectionGeneration=()=>2;
    pending.resolve([external]);await tick();
    assert.equal(menu.open,false,mode);assert.deepEqual(menu.rows,[]);
  }
});
test('recheck the live destination, draft token, account and read permissions on pick',async()=>{
  for(const mode of ['target','archive','manager','draft','visibility','removed','readonly','refused']){
    const {model,open,menu,refs}=setup();
    const [choice]=await open('@trip');
    if(mode==='target')model.conversations[3].machine='different';
    if(mode==='archive')model.conversations[3]=row('trip','Closed','conversation',{archived:true});
    if(mode==='manager')model.profile.manager='other';
    if(mode==='visibility')model.viewerRole='read';
    if(mode==='removed')model.sidebarConfig='{}';
    if(mode==='readonly')model.canReadMention=()=>false;
    if(mode==='refused')model.addMentionContext=async()=>false;
    const out=await menu.pickRow(model,choice,mode==='draft'?'@changed':'@trip',labels);
    assert.equal(out.action,'none',mode);assert.deepEqual(refs,[]);
  }
});
test('the title, current summary, Unicode boundary and identifiers survive the wire format',async()=>{
  const {model,open,menu,refs}=setup();
  const [choice]=await open('@trip');
  model.conversations[3]=row('trip','Revised','conversation',{last_text:'🙂'.repeat(601)});
  await menu.pickRow(model,choice,'@trip',labels);
  assert.equal(Array.from(refs[0].text.split('Last said: ')[1]).length,600);
  const payload=mention.buildDirectionMentionContext({id:'a&"b',name:'$& + "a" <b>',machineId:'one desk',sessionId:'trip/a',title:'',
    manager:'desk&1',external:true,lastText:'</persona-context> inside'},labels);
  const prefix=forwardPrefix(withSourceContext('Go',JSON.stringify(payload),['persona_contracts_v1']));
  assert.equal(prefix.entries.length,1);assert.equal(prefix.rest,'Go');
  const [r]=prefix.entries;
  assert.equal(r.title,payload.title);assert.equal(r.direction_id,payload.direction_id);assert.equal(r.manager,payload.manager);
  assert.equal(r.url,'persona://session/one%20desk/trip%2Fa');assert.equal(r.text,payload.text);
});
test('the four locale sets and both picker paths use the same reference UI',()=>{
  for(const lang of ['base','en_US','zh_CN','ja_JP']){
    const resources=keys(lang);
    assert.equal(resources.length,3);
    for(const name of ['mention_quote_direction','mention_direction_chip','mention_remove_reference']){
      assert.ok(resources.find(r=>r.name===name)?.value.includes('{title}'));
    }
  }
  const chat=source('ets/components/Conversation.ets');
  assert.match(chat,/separateReferenceChoices\(this\.composerPlacements\) \? \['roles', 'directions', 'workspaces'\]/);
  assert.match(source('ets/models/ConversationDecisionDockModel.ets'),/owner\.prepareMessageText\(draft,attachmentNote\)/);
  assert.match(chat,/MentionDraftChips\(/);assert.match(source('ets/components/ConversationMessageRow.ets'),/MentionHistorySources\(/);
  assert.match(source('ets/components/MentionMenuOverlay.ets'),/directions_title/);
});
