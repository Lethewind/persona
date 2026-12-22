import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {registerHooks,stripTypeScriptTypes} from 'node:module';
import { testFixture } from './support/test-resources.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
registerHooks({resolve(specifier, context, next) {
  if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.'))
    return resolveArkTSImport(specifier, context.parentURL);
  return next(specifier, context);
}, load(url, context, next) {
  if (url.endsWith('/ComposerOverlayWorkspace.ets')) {
    const data = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
    return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(data) };
  }
  if (url.endsWith('/ConversationComposerTools.ets')) {
    const data = readFileSync(new URL(url), 'utf8').split('@ComponentV2')[0]
      .replace(/^import (?!\{ nativeActionOrder).+;$/gm, '');
    const stubs = 'const $r = key => key; const tr = key => key; const Symbols = {}; ' +
      'export const NativeVisionTools = { isOcrSupported: () => false, isDocScanSupported: () => false };';
    return { format: 'module', shortCircuit: true, source: stubs + stripTypeScriptTypes(data) };
  }
  return next(url, context);
}});
const { ComposerChoice, composerAttachmentChoices, separateReferenceChoices, NativeVisionTools } =
  await import('../entry/src/main/ets/components/ConversationComposerTools.ets');
const { conversationActionLayout } = await import('../entry/src/main/ets/core/ConversationPlacements.ts');
const {ComposerOverlayWorkspace}=await import('../entry/src/main/ets/models/ComposerOverlayWorkspace.ets');
const createWorkspace = testFixture(ComposerOverlayWorkspace, workspace => workspace.close());
const host=readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets',import.meta.url),'utf8');
const dock = readFileSync(new URL('../entry/src/main/ets/models/ConversationDecisionDockModel.ets', import.meta.url), 'utf8');
function block(pattern, source = host){const match=pattern.exec(source);assert.ok(match);const start=match.index,body=source.indexOf('{',start);let depth=1,quote='',escape=false,i=body+1;for(;i<source.length&&depth;i++){const c=source[i];if(quote){if(escape)escape=false;else if(c==='\\')escape=true;else if(c===quote)quote='';}else if(c==='"'||c==="'"||c==='`')quote=c;else if(c==='{')depth++;else if(c==='}')depth--;}return source.slice(start,i);}
const methods=['preserveInput','composerMore','canShowDictation','assignChooser',
  'openAttachmentChooser','openComposerChooser','composerOwnerKey','composerAvailable','requestComposerActions','openFallbackActions','syncChooser','closeChooser','finishChooser','chooseItem','itemEnabled','nativeChooser','recordChooserHeight'];
const native = 'const SourceType = { TouchScreen: 2 }; const Tokens = { input: 56 }; const tr = key => key; const Symbols = {};';
const routeCode = stripTypeScriptTypes(block(/class ComposerActionIntent /)) + stripTypeScriptTypes(
  'class Route { get dock() { return this; }' + methods.map(name => ['composerOwnerKey', 'composerAvailable'].includes(name) ? block(new RegExp('  ' + name + '\\('), dock) : block(new RegExp('  private ' + name + '\\('))).join('\n') + '}');
const Route = new Function('ComposerChoice', 'composerAttachmentChoices', 'separateReferenceChoices',
  native + routeCode + '; return Route;')(ComposerChoice, composerAttachmentChoices, separateReferenceChoices);
function fixture(){const p=new Route(),repo={},effects=[];let allowed=true,generation=1;const model={connected:true,draftLoading:false,selected:{kind:'conversation'},scope:()=> 'hub/manager',connectionGeneration:()=>generation,target:()=> 'chat',owns:(g,s)=>g===generation&&s==='hub/manager',isChat:()=>true,canCompose:()=>allowed,repo(){if(!this.connected)throw Error('offline');return repo;}};Object.assign(p,{model,composerPlacements:conversationActionLayout(undefined, 'compact', 'composer'),voiceHost:{talkMode:false},expandedComposer:()=>false,active:true,showContextMenu:true,fieldFocused:true,chooser:createWorkspace(),chooserItems:[],chooserHeights:[],environment:{fontScale:1},actionsVisible:false,actionsRequest:0,actionItems:[],attachments:{busy:false,choosePhotos:()=>effects.push('photos'),chooseFiles:()=>effects.push('files')},onHideActions:request=>{if(request===p.actionsRequest)p.actionsVisible=false;},onShowActions:()=>{p.actionsRequest++;p.actionsVisible=true;p.actionItems=[{title:'History',action:()=>effects.push('history')}];}});return{p,model,effects,capability:value=>allowed=value,bump:()=>generation++};}
test('only an explicitly touch-activated focused editor uses a non-focusable chooser',()=>{const {p}=fixture();for(const source of [0,1,4,5])assert.equal(p.preserveInput({source}),false);assert.equal(p.preserveInput({source:2}),true);p.fieldFocused=false;assert.equal(p.preserveInput({source:2}),false);});
test('an Agent with a current pending request retains its composer action menu',()=>{
 const {p}=fixture();p.model.selected.kind='session';p.model.decision={id:'approval'};p.model.decisionBlocksMessage=()=>false;
 assert.equal(p.composerAvailable(),true);p.requestComposerActions(p.preserveInput({source:2}));p.syncChooser();assert.ok(p.chooser.session);
});
test('native host removal before or after presentation retires the old picker and permits a new explicit open',()=>{for(const shown of [false,true])for(const reason of ['decision','capability']){const f=fixture(),{p,model,effects}=f;p.openAttachmentChooser({source:2});const old=p.chooser.session,choice=p.chooserItems[0];if(shown)p.chooser.begin(old);if(reason==='decision')model.decision={id:'blocking'};else f.capability(false);p.syncChooser();assert.equal(p.chooser.shown,false);assert.equal(p.chooser.presenting,false);p.chooseItem(choice);assert.deepEqual(effects,[]);model.decision=undefined;f.capability(true);p.syncChooser();assert.equal(p.chooser.shown,false);p.openAttachmentChooser({source:2});assert.notEqual(p.chooser.session.id,old.id);p.finishChooser(old);assert.equal(p.chooser.shown,true);}});
test('a More request during exit waits for the old presentation and consumes its own input-source intent once',()=>{const {p,effects}=fixture();p.requestComposerActions(p.preserveInput({source:2}));p.syncChooser();const old=p.chooser.session;p.chooser.begin(old);p.requestComposerActions(p.preserveInput({source:4}));p.syncChooser();assert.equal(p.chooser.shown,false);assert.equal(p.nativeChooser('actions'),false);p.finishChooser(old);const fresh=p.chooser.session;assert.notEqual(fresh.id,old.id);assert.equal(fresh.request,2);assert.equal(fresh.preserveInput,false);assert.equal(p.nativeChooser('actions'),true);p.chooseItem(p.chooserItems[0]);assert.deepEqual(effects,['history']);p.finishChooser(fresh);p.syncChooser();assert.equal(p.chooser.shown,false);});
test('replacing More never hides the replacement through the native parent callback',()=>{
 const parentSource=readFileSync(new URL('../entry/src/main/ets/pages/Index.ets',import.meta.url),'utf8');
 const close=parentSource.match(/  private closeChatActions\(revision: number\): void \{[^}]*\}/)[0];
 const Parent=new Function('return '+stripTypeScriptTypes('class Parent {'+close+'}'))();
 for(const presenting of [false,true]){
  const {p}=fixture(),parent=new Parent(),hidden=[];
  const show=p.onShowActions;
  p.onShowActions=()=>{show();parent.chatMenuRevision=p.actionsRequest;parent.chatBodyMenuVisible=p.actionsVisible;};
  p.onHideActions=request=>{hidden.push(request);parent.closeChatActions(request);p.actionsVisible=parent.chatBodyMenuVisible;};
  p.requestComposerActions(p.preserveInput({source:2}));p.syncChooser();const old=p.chooser.session;
  if(presenting)p.chooser.begin(old);
  p.requestComposerActions(p.preserveInput({source:4}));p.syncChooser();
  assert.equal(p.actionsVisible,true);assert.equal(parent.chatBodyMenuVisible,true);
  assert.ok(!hidden.includes(2),'no callback withdraws the replacement request');
  if(presenting)p.finishChooser(old);
  const fresh=p.chooser.session;assert.notEqual(fresh.id,old.id);assert.equal(fresh.request,2);
  p.finishChooser(old);assert.equal(p.actionsVisible,true);assert.equal(p.nativeChooser('actions'),true);
  assert.ok(!hidden.includes(2));
 }
});
test('blocking fallback never inherits a prior touch intent or reopens it when composing returns',()=>{const {p,model}=fixture();p.requestComposerActions(p.preserveInput({source:2}));p.syncChooser();const old=p.chooser.session;p.chooser.begin(old);model.decision={id:'blocking'};p.syncChooser();p.openFallbackActions();p.syncChooser();assert.equal(p.actionsVisible,true);assert.equal(p.chooser.session,undefined);model.decision=undefined;p.syncChooser();assert.equal(p.chooser.shown,false);p.finishChooser(old);assert.equal(p.chooser.shown,false);});
test('offline photos stay local while context choices require the captured online repository',()=>{const {p,model,effects}=fixture();model.connected=false;p.openAttachmentChooser({source:4});assert.equal(p.nativeChooser('attachments'),true);const photo=p.chooserItems[0],knowledge=p.chooserItems[2];assert.equal(p.itemEnabled(photo),true);assert.equal(p.itemEnabled(knowledge),false);p.chooseItem(knowledge);assert.deepEqual(effects,[]);assert.equal(p.attachmentSheet,false);p.chooseItem(photo);assert.deepEqual(effects,['photos']);});
test('old owner clicks and layout callbacks cannot affect a new chooser',()=>{const {p,effects}=fixture();p.openAttachmentChooser({source:2});const old=p.chooser.session,choice=p.chooserItems[0];p.chooser.close(old);p.chooser.finish(old);p.openAttachmentChooser({source:2});const heights=p.chooserHeights.slice();p.recordChooserHeight(choice,0,999);p.chooseItem(choice);assert.deepEqual(p.chooserHeights,heights);assert.deepEqual(effects,[]);assert.equal(p.chooser.shown,true);const current=p.chooserItems[0];p.model={...p.model};p.chooseItem(current);assert.deepEqual(effects,[]);});

test('removing a split-only More anchor retires its session but leaves the attachment entry usable',()=>{for(const source of [2,4])for(const presenting of [false,true]){const {p}=fixture();p.requestComposerActions(p.preserveInput({source}));p.syncChooser();const old=p.chooser.session;if(presenting)p.chooser.begin(old);p.showContextMenu=false;p.syncChooser();assert.equal(p.chooser.shown,false);assert.equal(p.chooser.presenting,false);assert.equal(p.actionsVisible,false);p.openAttachmentChooser({source:2});const fresh=p.chooser.session;assert.equal(fresh.kind,'attachments');p.finishChooser(old);assert.equal(p.chooser.session,fresh);assert.equal(p.chooser.shown,true);}});

test('removing More while an old presentation exits withdraws the queued request as well',()=>{const {p}=fixture();p.requestComposerActions(p.preserveInput({source:2}));p.syncChooser();const old=p.chooser.session;p.chooser.begin(old);p.requestComposerActions(p.preserveInput({source:4}));p.syncChooser();assert.equal(p.actionsRequest,2);p.showContextMenu=false;p.syncChooser();assert.equal(p.actionsVisible,false);assert.equal(p.chooser.presenting,false);p.finishChooser(old);p.showContextMenu=true;p.model.decision={id:'blocking'};p.syncChooser();assert.equal(p.actionsVisible,false);});

test('blocking host removal withdraws an unpresented or queued request without reopening fallback',()=>{for(const queue of [false,true]){const {p,model}=fixture();p.requestComposerActions(p.preserveInput({source:2}));if(queue){p.syncChooser();p.chooser.begin(p.chooser.session);p.requestComposerActions(p.preserveInput({source:4}));p.syncChooser();}model.decision={id:'blocking'};p.syncChooser();assert.equal(p.actionsVisible,false);assert.equal(p.chooser.presenting,false);p.openFallbackActions();p.syncChooser();assert.equal(p.actionsVisible,true);}});

test('the single phone plus exposes scoped More actions without consuming or retyping the draft',()=>{
  for (const source of [2,4]) {
    const {p,effects}=fixture();
    p.openAttachmentChooser({source});
    const attachment=p.chooser.session;
    const other=p.chooserItems.find(c=>c.key==='actions');
    assert.ok(other);p.chooser.begin(attachment);
    p.chooseItem(other);p.syncChooser();p.finishChooser(attachment);p.syncChooser();
    assert.equal(p.chooser.session.kind,'actions');assert.equal(p.chooser.session.preserveInput,attachment.preserveInput);
    assert.deepEqual(effects,[]);p.chooseItem(p.chooserItems[0]);assert.deepEqual(effects,['history']);
  }
});

test('pinned and hidden attachments affect the chooser while local pickers keep their existing admission', () => {
  const { p, effects } = fixture();
  const positions = p.composerPlacements.visibility;
  positions.set('core/composer.attach-local', 'pinned');
  p.openAttachmentChooser({ source: 2 });
  assert.deepEqual(p.chooserItems.map(choice => choice.key), ['knowledge', 'todo', 'inbox', 'mention', 'actions']);
  p.finishChooser(p.chooser.session);

  p.openAttachmentChooser({ source: 2 }, 'local');
  assert.equal(p.chooser.session.preserveInput, true);
  assert.deepEqual(p.chooserItems.map(choice => choice.key), ['photos', 'files']);
  const session = p.chooser.session;
  p.chooseItem(p.chooserItems[1]);
  assert.deepEqual(effects, ['files']);
  p.finishChooser(session);

  positions.set('core/composer.open-attachments', 'more');
  positions.set('core/composer.attach-local', 'more');
  p.openAttachmentChooser({ source: 4 });
  const top = p.chooser.session;
  p.chooser.begin(top);
  assert.equal(p.chooserItems[0].key, 'open-attachments');
  p.chooseItem(p.chooserItems[0]);
  assert.equal(p.chooser.session, top);
  assert.equal(p.chooser.shown, false);
  p.finishChooser(top);
  assert.deepEqual(p.chooserItems.map(choice => choice.key), ['photos', 'files', 'knowledge', 'todo', 'inbox']);
  p.finishChooser(p.chooser.session);

  positions.set('core/composer.open-attachments', 'hidden');
  positions.set('core/composer.attach-local', 'hidden');
  p.openAttachmentChooser({ source: 4 });
  assert.deepEqual(p.chooserItems.map(choice => choice.key), ['knowledge', 'todo', 'inbox', 'mention', 'actions']);
  assert.deepEqual(effects, ['files']);
});

test('More orders individual composer entries and excludes a hidden reference without disabling the other reference', () => {
  const { p } = fixture();
  const model = 'core/composer.model', references = 'core/composer.reference-session', dictation = 'module/voice/dictation';
  p.composerModelAvailable = () => true;
  p.composerPlacements.visibility.set('core/composer.reference-file', 'hidden');
  p.composerPlacements.visibility.set(model, 'more');
  p.composerPlacements.visibility.set(dictation, 'more');
  p.composerPlacements.orders.push([dictation, references, model]);
  p.openAttachmentChooser({ source: 4 });
  assert.deepEqual(p.chooserItems.map(choice => choice.key),
    ['photos', 'files', 'knowledge', 'todo', 'inbox', 'mention', dictation, references, model, 'actions']);
  let chosen;
  p.triggerMentionInput = groups => { chosen = groups; };
  p.chooseItem(p.chooserItems.find(choice => choice.key === references));
  assert.deepEqual(chosen, ['sessions']);
});

test('talk mode suppresses a resting dictation choice even when a chooser is already open', () => {
  const { p } = fixture();
  const dictation = 'module/voice/dictation';
  p.dictationRequest = 0;
  p.composerPlacements.visibility.set(dictation, 'more');
  p.openAttachmentChooser({ source: 4 });
  const shown = p.chooserItems.find(choice => choice.key === dictation);
  assert.ok(shown);
  p.voiceHost.talkMode = true;
  assert.equal(p.itemEnabled(shown), false);
  p.chooseItem(shown);
  assert.equal(p.dictationRequest, 0);
  p.finishChooser(p.chooser.session);
  p.openAttachmentChooser({ source: 4 });
  assert.ok(!p.chooserItems.some(choice => choice.key === dictation));
});

test('composer choices forward both typed resources and plain labels to accessibility', () => {
  for (const title of ['Camera', { id: 17, type: 10003, params: ['app.string.camera'] }]) {
    const calls = [];
    new ComposerChoice({}, 'camera', title).applyNormalAttribute({
      accessibilityGroup: value => calls.push(['group', value]),
      accessibilityText: value => calls.push(['label', value])
    });
    assert.deepEqual(calls, [['group', true], ['label', title]]);
    assert.equal(calls[1][1], title);
  }
});

test('every native tool goes through placement admission, including submenus and late clicks', t => {
  t.mock.method(NativeVisionTools, 'isOcrSupported', () => true);
  t.mock.method(NativeVisionTools, 'isDocScanSupported', () => true);
  const { p, model } = fixture();
  model.canAskOnTheSide = () => true;
  p.openAttachmentChooser({ source: 4 });
  const session = p.chooser.session;
  assert.deepEqual(p.chooserItems.map(choice => choice.key),
    ['photos', 'files', 'knowledge', 'todo', 'inbox', 'ask_side', 'mention', 'ocr', 'doc_scan', 'actions']);
  const layout = p.composerPlacements;
  const keys = surface => composerAttachmentChoices(session, surface, layout, true, true, true).map(choice => choice.key);
  const menu = p.chooserItems.filter(choice => choice.key !== 'actions');
  for (const choice of menu) {
    layout.visibility.set(choice.placementID, 'hidden');
    assert.equal(p.itemEnabled(choice), false);
    for (const surface of ['local', 'tools', 'attachment-submenu']) assert.ok(!keys(surface).includes(choice.key));
    layout.visibility.delete(choice.placementID);
    assert.ok(!keys('tools').includes(choice.key));
    assert.equal(p.itemEnabled(choice), false);
  }
  // The independent reference choices still work without the grouped mention shortcut.
  assert.deepEqual(keys('tools'), ['core/composer.reference-file', 'core/composer.reference-session']);
  layout.visibility.clear();
  for (const surface of ['local', 'tools', 'attachment-submenu']) assert.deepEqual(keys(surface), []);
  model.demo = true;
  assert.deepEqual(keys('tools'), []);
  layout.visibility.set('core/composer.attach-local', 'more');
  assert.deepEqual(keys('tools'), ['demo_annotate']);
});

test('hiding all optional tools leaves the host send and stop action intact', () => {
  const { p } = fixture();
  p.composerPlacements.visibility.clear();
  p.openAttachmentChooser({ source: 2 });
  assert.deepEqual(p.chooserItems.map(choice => choice.key), ['actions']);
  p.finishChooser(p.chooser.session);
  p.showContextMenu = false;
  p.openAttachmentChooser({ source: 2 });
  assert.equal(p.chooser.shown, false);
  const source = host;
  const primary = source.slice(source.lastIndexOf('.onClick(', source.indexOf(".id('chat.send')")), source.indexOf(".id('chat.send')"));
  assert.doesNotMatch(primary, /composerPlacements|composerMore|composerPinned/);
  assert.match(primary, /if \(this\.dock\.primaryStop\(\)\).*this\.model\.stop\([\s\S]*?else .*this\.dock\.sendDraft\(\)/);
});
