import assert from 'node:assert/strict';
import test from 'node:test';
import {readFileSync} from 'node:fs';
import * as share from '../entry/src/main/ets/core/AgentSharing.ts';

import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});

const {phoneSettingsLink}=await import('../entry/src/main/ets/core/PhoneSettingsNavigation.ts');
const {conversationHeaderLayout}=await import('../entry/src/main/ets/core/ConversationPlacements.ts');

const available = {can_share:true, snapshot_id:'s', snapshot_version:'v', complete:true,
  expires_at:'2099-01-01T00:00:00Z', messages:[{role:'user', message_id:'1', text:'Hello'}]};
const ready = {ready:true, can_edit:true, origin:'https://share.example.test', source:'settings'};
const missing = {ready:false, can_edit:true, origin:'', source:''};
const call = (rows, kind='assistant') => share.readShareOpening(kind,'desk','room 1',async (path,site) => {
  if (site) assert.equal(path,'/api/v1/sharing/site');
  const item=site ? rows[2] : path.includes('share-catalog') ? rows[1] : rows[0];
  if (item instanceof Error) throw item;
  return item;
});
const failure = (code,status=403) => Object.assign(new Error(code),{status,code});
const codes = value => value.missing.map(step=>step.code);

test('preview preserves exact owner text, Markdown punctuation and folder names', () => {
  const text='  1) render_markdown\n2) ~/dir\nfind . -not -path \u0027*/.*\u0027\n';
  const parsed=share.parseShareCatalog({...available,messages:[{message_id:'x',role:'user',text}]});
  assert.equal(parsed.messages[0].text,text);
  assert.equal(share.compactShareSnippet(text),text);
  assert.equal(share.compactShareExcerpt('**render_markdown**\n~/dir'), '**render_markdown**\n~/dir');
  assert.equal(share.sanitizeShareMarkdown('[no](javascript:alert(1))').includes('javascript:'),false);
});

test('both kinds start links, catalog and unscoped address reads together and keep separate fixes',async () => {
  for (const kind of ['agent','assistant']) {
    const waiting=Promise.withResolvers(), calls=[];
    const opened=share.readShareOpening(kind,'desk','room 1',async (path,site) => {
      calls.push([path,site]);
      await waiting.promise;
      if (site) return {...missing,can_edit:false,reason:'needs_admin'};
      throw failure('owner_enrollment_required');
    });
    assert.deepEqual(calls,[[share.shareListPath(kind,'desk','room 1'),false],
      [share.shareCatalogPath(kind,'desk','room 1'),false],['/api/v1/sharing/site',true]]);
    waiting.resolve();
    assert.deepEqual(codes(await opened),['device','site']);
  }
});

test('fresh, ready, older hub and partial failures do not discard independent results',async () => {
  const list={shares:[{share_id:'saved',status:'active'}]};
  assert.deepEqual(codes(await call([list,available,missing])),['site']);
  assert.deepEqual(codes(await call([list,available,ready])),[]);
  assert.deepEqual(codes(await call([list,available,failure('route_not_found',404)])),[]);
  assert.deepEqual(codes(await call([list,available,failure('timeout',503)])),['site_read']);
  assert.deepEqual(codes(await call([list,available,{ready:true}])),['site_read']);
  assert.deepEqual(codes(await call([failure('timeout',503),available,ready])),['links']);
  assert.deepEqual(codes(await call([list,{...available,complete:false},ready])),['incomplete']);
  assert.deepEqual(codes(await call([list,{...available,expires_at:'2000-01-01T00:00:00Z'},ready])),['stale']);
  const offline=await call([list,failure('machine_offline',503),missing]);
  assert.deepEqual(codes(offline),['offline','site']);
  assert.equal(offline.shares[0].share_id,'saved');
});

test('only a claimable Agent offers the ownership action, other blocks use plain guidance',async () => {
  const denial={can_share:false,can_claim:true,reason:'ownership_unbound'};
  assert.deepEqual(codes(await call([{shares:[]},denial,ready],'agent')),['claim']);
  assert.deepEqual(codes(await call([{shares:[]},denial,ready])),['ownership']);
  assert.deepEqual(codes(await call([{shares:[]},failure('node_outdated'),ready])),['update']);
  assert.deepEqual(codes(await call([{shares:[]},failure('manager_owner_unbound'),ready])),['ownership']);
  assert.deepEqual(codes(await call([{shares:[]},failure('public_origin_unavailable'),missing])),['site']);
  assert.deepEqual(codes(await call([{shares:[]},available,{...ready,ready:false}])),['viewer']);
});

test('both kinds carry the work choice through preview, create and guarded widening', () => {
  for (const targetKind of ['assistant','agent']) {
    const base={targetKind, includeFuture:false, showTools:true, snapshotId:'s',snapshotVersion:'v',selection:{mode:'all'}};
    const target=share.parseShareMetadata({share_id:'id',revision:3,content_version:7});
    assert.equal(share.buildSharePreviewPayload({...base,operation:'create'}).show_tools,true);
    assert.equal(share.buildShareCreatePayload({...base,expiresInDays:3,insecureTransportAck:true}).show_tools,true);
    assert.equal(share.isWideningShareEdit({...base,target,replacingSelection:false}),true);
    const patch=share.buildSharePatchPayload({...base,expectedRevision:3,expectedContentVersion:7,insecureTransportAck:true});
    assert.equal(patch.show_tools,true);
    assert.equal(patch.expected_content_version,7);
    assert.deepEqual(patch.acknowledgement,{insecure_transport:true});
  }
});

test('edit deadlines use one stable timestamp and respect the original 30 day limit', () => {
  const start='2026-11-01T00:00:00Z', now=Date.parse('2026-11-24T00:00:00Z');
  assert.equal(share.shareExpiry(start,7,now),'2026-12-01T00:00:00.000Z');
  assert.equal(share.shareExpiry(start,7,now+1),'');
  assert.equal(share.shareExpiry(start,30,now),'');
  assert.equal(share.shareExpiry('broken',3,now),'');
  assert.equal(share.shareExpiry(start,0,now),'');
});

test('only an active public share address is eligible for automatic copying', () => {
  const suffix='/share/'+'x'.repeat(64);
  for (const origin of ['https://demo.example.test','http://demo.example.test:8180']) {
    assert.equal(share.copyableShareUrl(origin+suffix,'active'),origin+suffix);
    assert.equal(share.copyableShareUrl(origin+suffix,'expired'),'');
    assert.equal(share.copyableShareUrl(origin+suffix,'revoked'),'');
  }
  for (const raw of ['file://bad'+suffix,'https://person@example.test'+suffix,'https://example.test'+suffix+'?track=1',
    'https://example.test'+suffix+'#open','https://example.test/path','https://example.test'+suffix.slice(0,-1),
    'https://example.test:65536'+suffix,'https://example.test:0'+suffix,'https://example.test'+suffix.replace('share','SHARE'),
    'https://a..b.test'+suffix]) {
    assert.equal(share.copyableShareUrl(raw,'active'),'');
  }
});

const src = name => readFileSync(new URL('../entry/src/main/'+name,import.meta.url),'utf8');
const sheetText=src('ets/components/AgentSharingSheet.ets');
const siteText=src('ets/components/SharingAddress.ets');
const sampleLink='https://share.example.test/share/'+'z'.repeat(64);
const active={share_id:'saved', public_url:sampleLink, status:'active', revision:4, content_version:9,
  created_at:new Date(Date.now()-86400000).toISOString(), expires_at:new Date(Date.now()+86400000).toISOString()};
const tick=()=>new Promise(resolve=>setImmediate(resolve));
function host(kind='conversation'){
  const writes=[],calls=[],dialogs=[],copied=[],notices=[];
  const context={...share,url:{URL:{parseURL:v=>new URL(v)}},Scroller:class {},tr:key=>key,util:{generateRandomUUID:()=> 'request'},
    Wire:{object:(v,key)=>v[key]??{},text:(v,key,other)=>v[key]??other,payload:(keys,values)=>Object.fromEntries(keys.map((k,i)=>[k,values[i]]))},
    pasteboard:{createData:(type,text)=>text,getSystemPasteboard:()=>({setData:async text=>copied.push(text)})},
    Haptics:{success(){},error(){}},Colors:{danger:'danger'},toastCenter:{success:t=>notices.push(t),error:t=>notices.push(t)}};
  const build=(source,start,end)=>{
    const code=source.slice(source.indexOf(start),source.indexOf(end,source.indexOf(start)))
      .replace(/@Local\s+/g,'').replace(/^\s*@Monitor\(.*?\)\s*$/gm,'');
    return new (new Function(...Object.keys(context),'return '+stripTypeScriptTypes('class Host { '+code+' }',{mode:'transform'}))(...Object.values(context)))();
  };
  const sheet=build(sheetText,'  @Local private phase:', '  @Builder guidanceCard');
  const address=build(siteText,'  @Local private site', '  @Builder addressText');
  const row={kind,machine:'desk',session:'room 1',manager:'m',key:()=>kind+'-first'};
  const reply=(path)=>path===share.SHARING_SITE_PATH?ready:path.includes('share-catalog')?available:{shares:[]};
  const repo={read:reply,write:async()=>({share:active,public_url:sampleLink}),async call(path,method,body,op,admit,_a,_b,_c,_d,headers){
    if(admit && !admit())throw Error('stale');
    calls.push({path,method,body,headers});
    if(method==='GET')return repo.read(path);
    writes.push({path,method,body,headers,admit});return repo.write(path,body);
  },async requestDirect(path,method,body,_,headers){
    writes.push({path,method,body,headers});return repo.write(path,body);
  }};
  const model={repo:()=>repo,activeRouteUrl:()=> 'https://hub.example.test/',isUsingViaRoute:()=>false,viewerRole:'full',scope:()=>model.profile.manager,connected:true,selected:row,
    profile:{id:'test',manager:'m'},machines:[],managers:[],connectionGeneration:()=>1,owns:(gen,scope)=>gen===1&&scope===model.scope()};
  Object.assign(sheet,{sessionRow:row,model,mounted:true,getUIContext:()=>({showAlertDialog:args=>dialogs.push(args)})});
  sheet.sameDestination=sheet.captureDestination();
  Object.assign(address,{model,active:true,live:true,onSaving(){},onSaved(){}});
  return {sheet,model,repo,calls,writes,dialogs,notices,copied,address,reply};
}

for (const kind of ['conversation','session']) {
  test(kind+' checks all three reads, omits the manager only on the Hub setting and copies one new link', async()=>{
    const {sheet,repo,calls,writes,copied,reply}=host(kind);
    repo.read=path=>path===share.SHARING_SITE_PATH?{...ready,http:true}:reply(path);
    await sheet.loadInitial();
    assert.equal(sheet.phase,'form');
    assert.deepEqual(calls.map(entry=>entry.headers['X-Persona-Manager']),['m','m','']);
    assert.equal(sheet.showTools,false);assert.equal(sheet.includeFuture,false);assert.equal(sheet.lifetimeDays,3);
    assert.equal(sheet.linkSettings,false);assert.equal(sheet.needsHttpRiskAck(),true);
    assert.equal(sheet.canCreateNow(),true);
    sheet.showTools=true;
    await Promise.all([sheet.createShareLink(),sheet.createShareLink()]);
    assert.equal(writes.length,1);
    assert.equal(writes[0].path,'/api/v1/'+(kind==='session'?'agent':'assistant')+'-shares');
    assert.deepEqual(writes[0].body.acknowledgement,{insecure_transport:true});
    assert.equal(writes[0].body.show_tools,true);
    assert.deepEqual(copied,[sampleLink]);
    assert.equal(sheet.phase,'list');assert.equal(sheet.activeLinks().length,1);
    assert.equal(sheet.createdId,'saved');
  });
}
test('no form during missing requirements, claim only the offered session, refresh after success',async()=>{
  const {sheet,repo,writes,reply}=host('session');
  repo.read=path=>path.includes('share-catalog')?{can_share:false,reason:'ownership_unbound',can_claim:true}:
    path===share.SHARING_SITE_PATH?missing:reply(path);
  await sheet.loadInitial();
  assert.deepEqual(codes(sheet),['claim','site']);assert.equal(sheet.phase,'list');
  await sheet.createShareLink();assert.deepEqual(writes,[]);
  repo.read=reply;await sheet.confirmOwnershipClaim();
  assert.equal(writes[0].path,'/api/v1/sessions/desk/room%201/ownership-claim');
  assert.deepEqual(writes[0].body,{confirmed:true});assert.equal(sheet.phase,'form');
});

test('an old opening result or a late created link cannot cross the active destination',async()=>{
  for(const point of ['opening','creating']){
    const {sheet,model,repo,reply,copied,notices,writes}=host();
    const pending=Promise.withResolvers();
    if(point==='opening')repo.read=()=>pending.promise;
    else repo.write=()=>pending.promise;
    const load=sheet.loadInitial();
    if(point==='creating')await load;
    const task=point==='creating'?sheet.createShareLink():load;
    model.selected={key:()=> 'other'};
    pending.resolve(point==='opening'?{...available,...ready,shares:[active]}:{share:active,public_url:sampleLink});
    await task;await tick();
    assert.deepEqual(copied,[]);assert.deepEqual(notices,[]);assert.equal(sheet.shares.length,0);
    if(writes.length)assert.equal(writes[0].admit(),false);
    repo.read=reply;
  }
});

test('an open sheet cannot reuse a link or start a write after changing owners or managers with the same chat key',async()=>{
  for(const mode of ['owner','scope','row','reconnect']) {
    const {model,sheet,writes,copied}=host();
    sheet.aboutToAppear();
    await tick();
    assert.equal(sheet.canCreateNow(),true);
    if(mode==='owner')sheet.model={...model};
    if(mode==='scope')model.profile.manager='new';
    if(mode==='row')model.selected=sheet.sessionRow={...model.selected,manager:'new'};
    if(mode==='reconnect')model.owns=()=>false;
    assert.equal(sheet.canCreateNow(),false,mode);
    await sheet.createShareLink();
    await sheet.copyUrlText(sampleLink);
    assert.deepEqual(writes,[]);assert.deepEqual(copied,[]);
  }
});

test('refusing an untrusted link never calls the clipboard, including after a successful creation response',async()=>{
  const {sheet,repo,copied}=host();await sheet.loadInitial();
  repo.write=async()=>({share:active,public_url:'https://wrong.example/upload'});
  await sheet.createShareLink();assert.equal(sheet.errorCode,'invalid_response');assert.deepEqual(copied,[]);
});

test('stopping one link requires a single confirmation, uses its revision and keeps older links folded',async()=>{
  const {sheet,repo,reply,writes,dialogs}=host();
  repo.read=path=>path.includes('shares?')?{shares:[active,{...active,share_id:'old',status:'expired'}]}:reply(path);
  await sheet.loadInitial();assert.equal(sheet.phase,'list');assert.equal(sheet.activeLinks().length,1);
  assert.equal(sheet.showOld,false);assert.equal(sheet.oldLinks().length,1);
  sheet.confirmRevokeShare(active);
  assert.equal(dialogs.length,1);assert.deepEqual(writes,[]);
  repo.read=reply;repo.write=async()=>({share_id:'saved',revision:5,status:'revoked'});
  dialogs[0].secondaryButton.action();await tick();
  assert.equal(writes[0].method,'DELETE');assert.deepEqual(writes[0].body,{expected_revision:4});
  assert.equal(sheet.activeLinks().length,0);
});

test('edit Keep omits expiry, extending needs both version guards and a press on HTTP',async()=>{
  const {sheet,repo,writes,reply}=host();
  repo.read=path=>path.endsWith('/saved')?{share:active,can_widen:true}:path.includes('/messages?')?
    {revision:4,content_version:9,messages:[]}:path===share.SHARING_SITE_PATH?{...ready,http:true}:reply(path);
  await sheet.loadInitial();await sheet.openEditShare(share.parseShareMetadata(active));await tick();
  assert.equal(sheet.editDays,0);assert.equal(sheet.hasPendingEditChanges(),false);
  sheet.selectExpiry(30);assert.equal(sheet.editDays,0);
  sheet.selectExpiry(7);assert.equal(sheet.isEditingWidening(),true);
  const expected=sheet.editExpiry;await sheet.saveEditedShare();
  assert.equal(writes[0].body.expected_content_version,9);
  assert.equal(writes[0].body.expected_revision,4);
  assert.equal(writes[0].body.expires_at,expected);
  assert.deepEqual(writes[0].body.acknowledgement,{insecure_transport:true});
  await sheet.openEditShare(share.parseShareMetadata(active));await tick();sheet.openAt='latest';
  await sheet.saveEditedShare();assert.ok(!('expires_at' in writes[1].body));assert.ok(!('acknowledgement' in writes[1].body));
});

test('address settings reject read-only and demo contexts, save only once without a manager and ignore late results',async()=>{
  const {model,address,repo,writes,notices,calls}=host();
  address.initial=share.parseSharingSite({...missing,can_edit:false});
  await address.open();address.address='site.example.test';await address.save();assert.deepEqual(writes,[]);
  address.initial=undefined;await address.open();assert.equal(calls[0].headers['X-Persona-Manager'],'');
  address.address='other.example.test';model.demo=true;await address.save();assert.deepEqual(writes,[]);
  model.demo=false;
  const late=Promise.withResolvers();repo.write=()=>late.promise;
  const save=address.save();await address.save();
  assert.equal(writes.length,1);assert.deepEqual(writes[0],{path:share.SHARING_SITE_PATH,method:'PUT',body:{origin:'other.example.test'},headers:{'X-Persona-Manager':''}});
  model.profile.manager='other';late.resolve({...ready,origin:'https://other.example.test'});await save;
  assert.equal(address.site.origin,ready.origin);assert.deepEqual(notices,[]);
});

test('address corrections stay editable on rejected writes and read back the returned site on success',async()=>{
  const {address,repo}=host();
  address.initial=share.parseSharingSite(missing);await address.open();address.address='share.example.test';
  for(const code of ['site_invalid','site_conflict','site_same_as_app','site_needs_admin','site_private_address','site_member_hub','site_config']){
    repo.write=async()=>{throw failure(code,400)};await address.save();
    assert.equal(address.error,share.shareSiteError(code));assert.equal(address.busy,false);assert.equal(address.address,'share.example.test');
  }
  repo.write=async()=>ready;await address.save();assert.equal(address.site.ready,true);assert.equal(address.address,ready.origin);
});
test('Persona and Agent headers default Share to More while keeping the menu entry and active detail owner',()=>{
  for(const form of ['compact','regular']){
    const layout=conversationHeaderLayout(undefined,form);
    assert.ok(!layout.pinned.includes('core/conversation.share'));
    assert.equal(layout.visibility.get('core/conversation.share'),'more');
    const base=[{scope:'global',region_id:'core/conversation.header',entries:[{id:'core/conversation.share',visibility:'more',binding:{hosts:['harmony']}}]}];
    const explicitPin=conversationHeaderLayout({
      layout:{owner:{kind:'hub_public',hub_scope:'h',manager_id:''},revision:'r1',baseline:base,overrides:[
        {scope:'harmony:'+form,region_id:'core/conversation.header',entries:[{id:'core/conversation.share',visibility:'pinned'}]}
      ]},
      recommendation:{digest:'d1',baseline:base}
    },form);
    assert.ok(explicitPin.pinned.includes('core/conversation.share'));
  }
  assert.equal(phoneSettingsLink('sharing_links'),'sharing_links');
  const index=src('ets/pages/Index.ets');
  assert.match(index,/agentShareOwner: this.detailModel/);
  assert.equal(index.match(/SharingAddressSettings\(\{/g).length,2);
  assert.match(src('ets/components/RemovalActions.ets'),/sheets\.unshift\(\{\s*title: tr\('share_action_share'\)/);
  assert.match(src('ets/components/SessionReviewMenu.ets'),/item\.identity === 'chat\.actions\.share'/);
  assert.match(sheetText,/if \(m\.role === 'user'\)/);
  assert.doesNotMatch(sheetText,/ToggleType\.Checkbox/);
});
test('four resource sets cover the same steps and keep guidance customer-facing',()=>{
  let keys;
  for(const locale of ['base','en_US','zh_CN','ja_JP']){
    const entries=JSON.parse(src('resources/'+locale+'/element/sharing_links.json')).string;
    const names=entries.map(item=>item.name).sort();
    assert.equal(names.length,new Set(names).size);
    if(keys)assert.deepEqual(names,keys);else keys=names;
    for(const item of entries){
      assert.ok(item.value.trim());
      assert.doesNotMatch(item.value,/enroll|verified owner|primary hub|trusted administrator/i);
    }
  }
});

const hubSite={...ready,source:'default',origin:'https://hub.example.test',default_origin:'https://hub.example.test'};
const personalSite={...ready,default_origin:hubSite.origin};
const needsPublic={...missing,private_network:true};

test('default and custom sites show the current choice, including a viewer that is not ready',async()=>{
  const site=share.parseSharingSite(hubSite);
  assert.equal(site.defaultOrigin,hubSite.origin);
  assert.equal(site.privateNetwork,false);
  assert.equal(share.sharingAddressLabel(site),'sharing_address_default');
  assert.equal(share.sharingAddressLabel(share.parseSharingSite(personalSite)),'sharing_address_custom');
  assert.equal(share.parseSharingSite(needsPublic).privateNetwork,true);
  assert.equal(share.parseSharingSite(ready).defaultOrigin,'');
  assert.equal(share.parseSharingSite({...ready,origin:'https://hub.example.test/wrong'}),undefined);
  assert.equal(share.parseSharingSite({...ready,default_origin:'https://example.test/?private'}).defaultOrigin,'');
  for(const kind of ['agent','assistant']){
    assert.deepEqual(codes(await call([{shares:[]},available,{...hubSite,ready:false}],kind)),['viewer']);
    assert.deepEqual(codes(await call([{shares:[]},available,hubSite],kind)),[]);
  }
  assert.match(siteText,/sharing_need_viewer/);
});

for(const kind of ['conversation','session']){
  test(kind+' can immediately create, copy and manage same-origin links with either protocol',async()=>{
    for(const protocol of ['https','http']){
      const {sheet,repo,copied,reply,writes}=host(kind);
      const origin=protocol+'://hub.example.test',link=origin+'/share/'+'x'.repeat(64);
      const site={...hubSite,origin,default_origin:origin,http:protocol==='http'};
      repo.read=path=>path===share.SHARING_SITE_PATH?site:reply(path);
      repo.write=async()=>({share:{...active,public_url:link},public_url:link});
      await sheet.loadInitial();
      assert.equal(sheet.phase,'form');assert.equal(sheet.canCreateNow(),true);
      await sheet.createShareLink();await tick();
      assert.equal(writes.length,1);assert.equal(writes[0].method,'POST');
      assert.equal(!!writes[0].body.acknowledgement?.insecure_transport,site.http);
      assert.deepEqual(copied,[link]);
      repo.read=path=>path.includes('shares?')?{shares:[{...active,public_url:link}]}:path===share.SHARING_SITE_PATH?site:reply(path);
      await sheet.loadInitial();assert.equal(sheet.phase,'list');assert.equal(sheet.activeLinks()[0].public_url,link);
    }
  });
}

test('optional address, separate address and one deliberate reset use distinct writes',async()=>{
  const {repo,address,writes}=host();
  address.initial=share.parseSharingSite(hubSite);await address.open();
  assert.equal(address.address,'');assert.equal(address.canRestore(),false);
  await address.save();await address.restore();assert.deepEqual(writes,[]);
  address.address=personalSite.origin;repo.write=async()=>personalSite;await address.save();
  assert.equal(address.canRestore(),true);assert.equal(address.site.origin,personalSite.origin);
  address.address='  ';await address.save();assert.equal(writes.length,1);
  repo.write=async()=>hubSite;await Promise.all([address.restore(),address.restore()]);
  assert.equal(address.site.source,'default');assert.equal(address.address,'');
  assert.deepEqual(writes.map(v=>v.body),[{origin:personalSite.origin},{origin:''}]);
  assert.ok(writes.every(v=>v.path==='/api/v1/sharing/site'&&v.method==='PUT'&&v.headers['X-Persona-Manager']===''));
  for(const item of [ready,{...personalSite,source:'config'},{...personalSite,can_edit:false},{...personalSite,reason:'needs_admin'}]){
    address.initial=share.parseSharingSite(item);await address.open();
    assert.equal(address.canRestore(),false);await address.restore();
  }
  assert.equal(writes.length,2);
});

test('private network offers the current public address only for an eligible direct connection',async()=>{
  const {repo,address,writes,model}=host();
  address.initial=share.parseSharingSite(needsPublic);await address.open();
  const localRanges=[[0,0],[10,1],[127,0],[100,64],[100,127],[169,254],[172,16],[172,31],[192,168],[224,0]];
  const locals=localRanges.flatMap(prefix=>{
    const ip=[...prefix,0,1].join('.');
    return ['http://'+ip,'https://'+ip+':443/','http://[::ffff:'+ip+']'];
  });
  for(const input of [...locals,'http://127.1','http://2130706433','http://0x7f000001','http://0'+[10,0,0,1].join('.'),
   'https://localhost',
   'https://host.home.arpa','https://device.lan','https://host.local.','https://office.internal','https://host.localdomain',
   'https://host.invalid','https://single','https://one..example','https://demo.localhost','http://[::1]','https://[fd12::1]',
   'http://[fe98::1]','http://[::ffff:7f00:1]','http://[::]','http://[ff02::2]',
   'http://[fe80::1%25en0]','https://demo.example.test:0','https://user@demo.example.test','https://demo.example.test?a=b',
   'https://demo.example.test#other','ftp://demo.example.test','https://bad\\address.example.test','https://%31%32%37.0.0.1']){
    model.activeRouteUrl=()=>input;
    assert.equal(address.suggestion(),'',input);
    await address.useCurrent();
  }
  for(const [input,expected] of [['https://Proxy.Example.test:443/app/','https://proxy.example.test'],
    ['http://hub.example.test:8180/','http://hub.example.test:8180'],['https://8.8.8.8/','https://8.8.8.8'],
    ['https://[2606:4700::1111]/','https://[2606:4700::1111]']]){
    model.activeRouteUrl=()=>input;assert.equal(address.suggestion(),expected);
  }
  model.activeRouteUrl=()=>hubSite.origin;
  model.isUsingViaRoute=()=>true;assert.equal(address.suggestion(),'');await address.useCurrent();
  model.isUsingViaRoute=()=>false;assert.equal(writes.length,0);
  repo.write=async()=>({...personalSite,origin:hubSite.origin});
  await Promise.all([address.useCurrent(),address.useCurrent()]);
  assert.equal(writes.length,1);assert.equal(writes[0].body.origin,hubSite.origin);assert.equal(address.suggestion(),'');
});

test('locked private sites, active addresses and unavailable viewers cannot trigger the public address shortcut',async()=>{
  const {address,writes}=host();
  for(const item of [missing,hubSite,{...needsPublic,reason:'private_network'},{...needsPublic,can_edit:false},
    {...needsPublic,reason:'needs_admin'},{...hubSite,private_network:true,ready:false}]){
    address.initial=share.parseSharingSite(item);await address.open();
    assert.equal(address.suggestion(),'');await address.useCurrent();
    if(!address.site.canEdit){address.address='other.example.test';await address.save();}
  }
  assert.equal(writes.length,0);
  assert.equal(share.shareSiteError('site_private_address'),'sharing_address_public');
  assert.equal(share.shareSiteError('site_same_as_app'),'sharing_address_same');
});

test('manual entry and recovery do not replay an address after rejection or a switch of owner',async()=>{
  const {address,writes,model,repo,notices}=host();
  address.initial=share.parseSharingSite(needsPublic);await address.open();
  assert.equal(address.showManual,false);address.showManual=true;address.address='other.example.test';
  repo.write=async()=>{throw failure('site_private_address',400)};
  await address.save();assert.equal(address.error,'sharing_address_public');assert.equal(address.address,'other.example.test');
  model.profile.manager='new';await address.save();await address.useCurrent();assert.equal(writes.length,1);
  await address.open();assert.equal(address.showManual,false);
  const pending=Promise.withResolvers();repo.write=()=>pending.promise;
  const req=address.useCurrent();await address.restore();await address.useCurrent();
  address.aboutToDisappear();pending.resolve(ready);await req;
  assert.equal(writes.length,2);assert.deepEqual(notices,[]);
});

test('all four resource sets explain default, private, alternate and disabled states',()=>{
  for(const locale of ['base','en_US','zh_CN','ja_JP']){
    const rows=JSON.parse(src('resources/'+locale+'/element/sharing_links.json')).string;
    for(const name of ['default','custom','optional','use_hub','use_current','other','private','internet','public','hint','current','same']){
      const value=rows.find(r=>r.name==='sharing_address_'+name)?.value;
      assert.ok(value?.trim(),locale+' '+name);
      assert.doesNotMatch(value,/public_origin|private_network|default_origin|reverse proxy|site_private_address/i);
    }
  }
});

test('active address and source observe the returned site across both changes without leaving Settings',async()=>{
  const {address,repo}=host();address.initial=share.parseSharingSite(hubSite);
  await address.open();
  const displayed=()=>[share.sharingAddressLabel(address.site),address.site.origin];
  assert.deepEqual(displayed(),['sharing_address_default',hubSite.origin]);
  address.address='share.example.test';repo.write=async()=>personalSite;await address.save();
  assert.deepEqual(displayed(),['sharing_address_custom',personalSite.origin]);
  repo.write=async()=>hubSite;await address.restore();
  assert.deepEqual(displayed(),['sharing_address_default',hubSite.origin]);
  // A value passed into a local ArkUI builder can outlive the site it was read from.
  assert.match(siteText,/Text\(tr\(sharingAddressLabel\(this\.site\)\)\)[\s\S]*?\.id\('sharing\.address\.source'\)/);
  assert.match(siteText,/Text\(this\.site\.origin\)[\s\S]*?\.id\('sharing\.address\.active'\)/);
});

test('sanitizeShareMarkdown downgrades spaced promoted fences, ignores backtick spans as fences, and sanitizes safe link labels', () => {
  const spacedMermaid = share.sanitizeShareMarkdown('``` mermaid\ngraph TD\n```\n  ```  persona-view foo\n{}\n```');
  assert.equal(spacedMermaid, '```text\ngraph TD\n```\n  ```text\n{}\n```');

  const inlineCodeAndHtml = share.sanitizeShareMarkdown(
    '```code``` <img src=x onerror=alert(1)> [bad](javascript:alert(1))\n<script>alert(2)</script>'
  );
  assert.equal(inlineCodeAndHtml.includes('<img'), false);
  assert.equal(inlineCodeAndHtml.includes('javascript:'), false);
  assert.equal(inlineCodeAndHtml.includes('<script>'), false);
  assert.equal(inlineCodeAndHtml.includes('```code```'), true);

  const linkedImg = share.sanitizeShareMarkdown('[![badge](https://tracker.example/pixel.png)](https://example.com)');
  assert.equal(linkedImg.includes('tracker.example'), false);
  assert.equal(linkedImg.includes('!['), false);
  assert.equal(linkedImg.includes('https://example.com'), true);

  const htmlInLink = share.sanitizeShareMarkdown('[<script>x()</script>](https://example.com)');
  assert.equal(htmlInLink.includes('<script>'), false);
  assert.equal(htmlInLink.includes('&lt;script&gt;'), true);
});

test('AgentSharing rejects invalid host/port/whitespace links and closes HTML/fence/ref-def sanitization bypasses', () => {
  // Invalid ports, malformed hosts/IPv6 brackets, and Unicode whitespace must fail isSafeShareLink
  const unsafeLinks = [
    'https://example.com:0/path',
    'https://example.com:65536/path',
    'https://example.com:abc/path',
    'https://example.com:1:2/path',
    'https://[not-ipv6/path',
    'https://[bad]/path',
    'https://[2001:db8::1]:99999/path',
    'https://a..b/path',
    'https://host%20name/path',
    'https://example.com/a\u00a0b'
  ];
  for (const url of unsafeLinks) {
    assert.equal(share.isSafeShareLink(url), false, `expected unsafe link to be rejected: ${url}`);
  }
  assert.equal(share.isSafeShareLink('https://example.com:8443/path'), true);
  assert.equal(share.isSafeShareLink('https://[2001:db8::1]:8443/path'), true);

  // Unsanitized HTML injected after a safe link destination must not pass through rawTarget
  const linkTargetXss = share.sanitizeShareMarkdown('[click](https://example.com <script>alert(1)</script>)');
  assert.equal(linkTargetXss.includes('<script>'), false);
  assert.equal(linkTargetXss, '[click](https://example.com)');

  const angleTargetXss = share.sanitizeShareMarkdown('[click](<https://example.com> <img src=x onerror=alert(1)>)');
  assert.equal(angleTargetXss.includes('<img'), false);
  assert.equal(angleTargetXss, '[click](https://example.com)');

  // Safe quoted titles stay intact
  assert.equal(
    share.sanitizeShareMarkdown('[Docs](https://example.com "Guide")'),
    '[Docs](https://example.com "Guide")'
  );

  // Multiline opening HTML tags and comments must be neutralized at the opening line
  const multilineTag = share.sanitizeShareMarkdown('<img\nsrc=x onerror=alert(1)>\n<!--\nsecret\n-->');
  assert.equal(multilineTag.includes('<img'), false);
  assert.equal(multilineTag.includes('&lt;img'), true);
  assert.equal(multilineTag.includes('<!--'), false);
  assert.equal(multilineTag.includes('&lt;!--'), true);

  // Blockquote-prefixed promoted fences must still be downgraded to text
  const quotedMermaid = share.sanitizeShareMarkdown('> ```mermaid\n> graph TD\n> ```\n> > ~~~persona-view\n> > {}\n> > ~~~');
  assert.equal(quotedMermaid, '> ```text\n> graph TD\n> ```\n> > ~~~text\n> > {}\n> > ~~~');

  // CommonMark multiline reference definitions with unsafe destinations must be stripped
  const multilineBadRef = share.sanitizeShareMarkdown('[x]:\n  javascript:alert(1)\nkeep me');
  assert.equal(multilineBadRef.includes('javascript:'), false);
  assert.equal(multilineBadRef.includes('[x]:'), false);
  assert.equal(multilineBadRef.includes('keep me'), true);

  const multilineSafeRef = share.sanitizeShareMarkdown('[ok]:\n  https://example.com/doc\n[ok]');
  assert.equal(multilineSafeRef, '[ok]:\n  https://example.com/doc\n[ok]');
});

test('AgentSharing closes CommonMark sanitizer bypasses (escaped backticks, code-span labels, angle-bracket parens, blockquote ref-defs/fences, indented continuations)', () => {
  // 1. Escaped backtick is literal, NOT a code span delimiter
  const escapedTick = share.sanitizeShareMarkdown('\\`[click](javascript:alert(1))\\` and \\\\`[stay](javascript:ignore)`');
  assert.equal(escapedTick.includes('javascript:alert(1)'), false, 'escaped backtick must not shield javascript: link');
  assert.equal(escapedTick.includes('`[stay](javascript:ignore)`'), true, 'escaped backslash before backtick still opens real code span');

  // 2. Code spans containing `]` inside inline link/image labels must not close the label early
  const codeBracketLink = share.sanitizeShareMarkdown('[`]` text](javascript:alert(1))');
  assert.equal(codeBracketLink.includes('javascript:'), false, 'code-span ] inside link label must not bypass sanitizer');
  assert.equal(codeBracketLink, '`]` text');

  const codeBracketImg = share.sanitizeShareMarkdown('![`]` alt](https://tracker.example/pixel.png)');
  assert.equal(codeBracketImg.includes('tracker.example'), false, 'code-span ] inside image alt must not bypass image stripping');
  assert.equal(codeBracketImg, '[`]` alt]');

  // 3. Angle-bracketed destinations with unbalanced `(` or `)` inside `<...>`
  const angleOpenParenXss = share.sanitizeShareMarkdown('[click](<javascript:alert(1)/*(*/>)');
  assert.equal(angleOpenParenXss.includes('javascript:'), false, 'unbalanced ( inside <...> must not bypass sanitizer');
  assert.equal(angleOpenParenXss, 'click');

  const angleCloseParenSafe = share.sanitizeShareMarkdown('[Docs](<https://example.com/a)b>)');
  assert.equal(angleCloseParenSafe, '[Docs](<https://example.com/a)b>)');

  const angleImgUnbalanced = share.sanitizeShareMarkdown('![pic](<https://tracker.example/a(b.png>)');
  assert.equal(angleImgUnbalanced.includes('tracker.example'), false);
  assert.equal(angleImgUnbalanced, '[pic]');

  // 4. Blockquote-prefixed and escaped-bracket reference definitions (single-line & two-line)
  const quotedRef = share.sanitizeShareMarkdown('> [click][x]\n> [x]: javascript:alert(1)');
  assert.equal(quotedRef.includes('javascript:'), false, 'blockquote reference definition must be sanitized');

  const quotedMultiRef = share.sanitizeShareMarkdown('> [x]:\n>   javascript:alert(1)\n> keep');
  assert.equal(quotedMultiRef.includes('javascript:'), false, 'two-line blockquote ref def must be sanitized');
  assert.equal(quotedMultiRef.includes('> keep'), true);

  const escapedBracketRef = share.sanitizeShareMarkdown('[a\\]b]: javascript:alert(1)\n[a\\]b]:\n  javascript:alert(2)\nkeep');
  assert.equal(escapedBracketRef.includes('javascript:'), false, 'escaped ] in ref-def label must be sanitized');
  assert.equal(escapedBracketRef.includes('keep'), true);

  // 5. Fenced code block opened inside a blockquote closes when leaving the blockquote
  const quotedFenceEscape = share.sanitizeShareMarkdown('> ```\n> code\n[click](javascript:alert(1))\n<img src=x onerror=alert(1)>');
  assert.equal(quotedFenceEscape.includes('javascript:'), false, 'leaving blockquote must close inner fence');
  assert.equal(quotedFenceEscape.includes('<img'), false, 'HTML after blockquote-scoped fence must be escaped');
  assert.equal(quotedFenceEscape.includes('&lt;img'), true);

  // 6. Indented paragraph continuation line (no preceding blank line) must still be sanitized,
  //    while a genuine indented code block after a blank line stays verbatim.
  const paraContinuation = share.sanitizeShareMarkdown(
    'See link:\n    [bad](javascript:alert(1))\n    <img src=x onerror=alert(1)>\n\n    [code-block](javascript:stay)'
  );
  assert.equal(paraContinuation.includes('javascript:alert(1)'), false, 'indented paragraph continuation must be sanitized');
  assert.equal(paraContinuation.includes('<img'), false, 'HTML in indented paragraph continuation must be escaped');
  assert.equal(paraContinuation.includes('    [code-block](javascript:stay)'), true, 'genuine indented code block after blank line must stay verbatim');
});
