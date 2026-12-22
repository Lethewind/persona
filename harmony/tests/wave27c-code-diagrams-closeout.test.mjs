import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const STUBS = new Map([
  ['w27c-stub:transport', `
    export class EndpointConfig {
      constructor(baseUrl = '', hubId = '', token = '', pin = '', managerId = '') {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId });
      }
    }
    export class HttpFailure extends Error {
      constructor(status = 0, code = 'request_failed', resultUnknown = false, resultPending = false) {
        super(code || 'request_failed');
        this.status = status;
        this.code = code;
        this.resultUnknown = resultUnknown;
        this.resultPending = resultPending;
      }
    }
    export class HubTransport {
      constructor(config) { this.config = config; }
      async request() { throw new Error('transport_must_not_be_used'); }
      async requestBytes() { throw new Error('transport_must_not_be_used'); }
      send() { throw new Error('transport_must_not_be_used'); }
      close() {}
    }
  `],
  ['w27c-stub:local-store', 'export class LocalStore {}'],
  ['w27c-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { throw new Error("demo_mutation_must_not_run"); } }'],
  ['w27c-stub:arkts', 'export const util = { generateRandomUUID: () => crypto.randomUUID(), TextDecoder: { create: () => ({ decodeToString: () => "" }) } };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (STUBS.has(specifier)) return { url: specifier, shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'w27c-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w27c-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w27c-stub:mutation-store', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w27c-stub:arkts', shortCircuit: true };
    if (specifier === '../core/DemoRichMediaFixtures') {
      return { url: new URL('../entry/src/main/ets/core/DemoRichMediaFixtures.ts', import.meta.url).href, shortCircuit: true };
    }
    if (specifier === '../core/ModelSpeed') {
      return { url: new URL('../entry/src/main/ets/core/ModelSpeed.ts', import.meta.url).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (STUBS.has(url)) return { format: 'module', source: STUBS.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const readFile = (rel) => readFileSync(new URL('../' + rel, import.meta.url), 'utf8');
const readEts = (rel) => readFile('entry/src/main/ets/' + rel);
const readResource = (locale, file) => JSON.parse(readFile('entry/src/main/resources/' + locale + '/element/' + file));

const { chatCodeLanguageLabel, chatCodeRuns } = await import('../entry/src/main/ets/core/ChatCode.ts');
const { inlineMathSpans, rewriteMathMarkdown, texFromMathUri, mathUriForTex } = await import('../entry/src/main/ets/core/MathMarkdown.ts');
const { parseMarkdown, markdownInlineText, markdownCodeSelection } = await import('../entry/src/main/ets/core/Markdown.ts');
const {
  RENDER_CACHE_VERSION,
  RENDER_CSP,
  RENDER_HTML_URL,
  MarkdownRenderMemoryCache,
  extractMathAlphaFromWhiteMatte,
  extractMermaidSummary,
  extractRgbaFromWhiteBlackMatte,
  formatMathFallback,
  hasMatteForegroundPixels,
  isAllowedMarkdownRenderUrl,
  renderCacheKey,
  sha256Hex
} = await import('../entry/src/main/ets/core/MarkdownRenderCache.ts');
const {
  CLOSEOUT_MARKDOWN_FEATURE,
  closeoutClaim,
  holdsCloseoutBlock,
  isCloseoutContradicted,
  parseCloseoutData,
  parseWorkArtifacts,
  shownSessionCloseout,
  stripCloseoutBlock,
  workArtifactLabel,
  workArtifactLink
} = await import('../entry/src/main/ets/core/Closeout.ts');
const {
  buildSubagentPayload,
  formatWorkflowDuration,
  isSubagentSessionId,
  parseSessionSubagents,
  parseSessionWorkflows,
  shownWorkflows,
  workflowPhaseBlockRows,
  workflowPhaseBlocks,
  workflowTally
} = await import('../entry/src/main/ets/core/WorkflowCards.ts');
const {
  extractBotmuxRepliesFromWork,
  hidesBotmuxSentinel,
  isBotmuxInbound,
  isBotmuxSessionData,
  needsBotmuxReplyPlaceholder,
  parseBotmuxExternalTrigger,
  parseBotmuxMessage
} = await import('../entry/src/main/ets/core/BotmuxPresentation.ts');
const {
  buildGitReviewPath,
  canReviewTurnChanges,
  gitReviewFilePatch,
  isInsideWorkspace,
  normalizeWorkspacePath,
  parseGitReviewResponse,
  relativeWorkspacePath,
  routeTurnReview,
  turnReviewInsideFiles
} = await import('../entry/src/main/ets/core/TurnChanges.ts');
const { extractTurnChangesFromRaw } = await import('../entry/src/main/ets/core/WorkPresentation.ts');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { SessionHeaderPermissions } = await import('../entry/src/main/ets/models/SessionHeaderPermissions.ets');
const { sessionModeAvailable } = await import('../entry/src/main/ets/models/SessionModes.ets');

test('1. ChatCode token highlighting and MarkdownText unified code card + wrap + SelectionContainer parity', () => {
  assert.equal(chatCodeLanguageLabel('yml'), 'YAML');
  assert.equal(chatCodeLanguageLabel('dockerfile'), 'Dockerfile');
  assert.equal(chatCodeLanguageLabel('ts'), 'TypeScript');

  const yamlRuns = chatCodeRuns('# config\nenabled: true\nport: 8080\nname: "persona"\n', 'yaml');
  assert.ok(yamlRuns.some((r) => r.ink === 'comment' && r.text.includes('# config')));
  assert.ok(yamlRuns.some((r) => r.ink === 'keyword' && r.text === 'enabled'));
  assert.ok(yamlRuns.some((r) => r.ink === 'literal' && r.text === 'true'));
  assert.ok(yamlRuns.some((r) => r.ink === 'literal' && r.text === '8080'));
  assert.ok(yamlRuns.some((r) => r.ink === 'string' && r.text === '"persona"'));

  const cssRuns = chatCodeRuns('/* theme */\ncolor: #fff;\nwidth: 44;\n', 'css');
  assert.ok(cssRuns.some((r) => r.ink === 'comment'));
  assert.ok(cssRuns.some((r) => r.ink === 'literal' && r.text === '44'));

  const huge = 'const x = 1;\n'.repeat(2000);
  const plainFallback = chatCodeRuns(huge, 'ts');
  assert.equal(plainFallback.length, 1);
  assert.equal(plainFallback[0].ink, 'plain');

  const markdownSrc = readEts('components/MarkdownText.ets');
  assert.doesNotMatch(markdownSrc, /block\.kind === 'code' && this\.agentTranscript[\s\S]*ConversationCode/, 'must unify agent code blocks to highlighted codeBlockCard');
  assert.ok(markdownSrc.includes('this.codeBlockRuns(metrics.trimmed, block.language)'));
  assert.ok(markdownSrc.includes('this.codeTokenInk(run.ink)'));
  assert.ok(markdownSrc.includes("tr(this.isCodeWrapped(blockKey) ? 'code_unwrap_lines' : 'code_wrap_lines')"));
  assert.ok(markdownSrc.includes('this.nativeTextSelection && !this.usesSelectionContainer() ? CopyOptions.LocalDevice : CopyOptions.None'));
});

test('2. MathMarkdown rewrite, Markdown.ts inline math parsing, and MarkdownRenderCache / ArkWeb sandbox contracts', () => {
  const sample = 'Formula $E = mc^2$ and cost is $5 or $10.\n\n$$\n\\sum_{i=1}^{n} w_i = 1\n$$\n\n```ts\nconst price = "$not_math$";\n```\n\n```mermaid\nflowchart TD\n  A --> B\n```';
  const rewritten = rewriteMathMarkdown(sample);
  assert.ok(rewritten.includes(mathUriForTex('E = mc^2')), 'inline math rewritten to persona-math URI');
  assert.ok(rewritten.includes('cost is $5 or $10'), 'currency amounts stay literal');
  assert.ok(rewritten.includes('```math\n\\sum_{i=1}^{n} w_i = 1\n```'), 'display $$ converts to math code fence');
  assert.ok(rewritten.includes('const price = "$not_math$";'), 'fenced code block stays untouched');
  assert.ok(rewritten.includes('```mermaid'), 'mermaid fence preserved');
  assert.equal(texFromMathUri(mathUriForTex('\\frac{a}{b}')), '\\frac{a}{b}');

  const parsed = parseMarkdown(rewritten);
  const para = parsed.find((b) => b.kind === 'paragraph');
  assert.ok(para);
  const mathNode = para.inlines.find((n) => n.kind === 'math');
  assert.ok(mathNode);
  assert.equal(mathNode.text, 'E = mc^2');
  assert.ok(markdownInlineText(para.inlines).includes('E = mc^2'));
  assert.equal(markdownCodeSelection(para.inlines, 0, markdownInlineText(para.inlines).length, true), undefined);

  assert.equal(RENDER_CACHE_VERSION, '11');
  assert.equal(RENDER_HTML_URL, 'resource://rawfile/render/render.html');
  assert.ok(RENDER_CSP.includes("default-src 'none'"));
  assert.ok(RENDER_CSP.includes("font-src data:"));

  assert.equal(isAllowedMarkdownRenderUrl('resource://rawfile/render/render.html'), true);
  assert.equal(isAllowedMarkdownRenderUrl('resource://rawfile/render/katex.min.js'), true);
  assert.equal(isAllowedMarkdownRenderUrl('resource://rawfile/render/mermaid.min.js'), true);
  assert.equal(isAllowedMarkdownRenderUrl('data:font/woff2;base64,AAA'), true);
  assert.equal(isAllowedMarkdownRenderUrl('about:blank'), true);
  assert.equal(isAllowedMarkdownRenderUrl('resource://rawfile/render/../secret'), false);
  assert.equal(isAllowedMarkdownRenderUrl('https://evil.test/x.js'), false);
  assert.equal(isAllowedMarkdownRenderUrl('file:///etc/passwd'), false);
  assert.equal(isAllowedMarkdownRenderUrl('javascript:alert(1)'), false);

  const hashA = renderCacheKey('mermaid', 'graph TD; A-->B', false, 17);
  const hashB = renderCacheKey('mermaid', 'graph TD; A-->B', true, 17);
  assert.notEqual(hashA, hashB, 'mermaid cache key separates light vs dark themes');
  assert.equal(renderCacheKey('inlineMath', 'x^2', false, 17), renderCacheKey('inlineMath', 'x^2', true, 17), 'template math key ignores theme');
  assert.equal(sha256Hex('').length, 64);

  const mem = new MarkdownRenderMemoryCache(300, 4);
  mem.storeSuccess({ key: 'k1', kind: 'inlineMath', widthVp: 10, heightVp: 10, byteCost: 200 });
  mem.storeSuccess({ key: 'k2', kind: 'inlineMath', widthVp: 10, heightVp: 10, byteCost: 200 });
  assert.equal(mem.getCached('k1'), undefined, 'LRU evicts oldest entry past byte budget');
  assert.ok(mem.getCached('k2'));

  assert.equal(mem.enqueue({ key: 'j1', kind: 'mermaid', source: 'A-->B', dark: false, points: 17 }, 'w1'), true);
  assert.equal(mem.enqueue({ key: 'j1', kind: 'mermaid', source: 'A-->B', dark: false, points: 17 }, 'w2'), false, 'coalesces duplicate jobs');
  assert.equal(mem.cancelWaiter('j1', 'w1'), false);
  assert.equal(mem.cancelWaiter('j1', 'w2'), true, 'drops queued job once last waiter cancels');

  assert.ok(formatMathFallback('\\frac{a}{b} \\le \\infty').includes('≤ ∞'));
  assert.equal(extractMermaidSummary('%% comment\nflowchart TD\n  A --> B'), 'flowchart TD');

  for (const asset of ['KaTeX-LICENSE.txt', 'katex.min.css', 'katex.min.js', 'mermaid-LICENSE.txt', 'mermaid.min.js', 'render.html', 'render.js']) {
    assert.ok(existsSync(new URL('../entry/src/main/resources/rawfile/render/' + asset, import.meta.url)), `missing rawfile asset: ${asset}`);
  }
  const renderHtml = readFileSync(new URL('../entry/src/main/resources/rawfile/render/render.html', import.meta.url), 'utf8');
  const renderJs = readFileSync(new URL('../entry/src/main/resources/rawfile/render/render.js', import.meta.url), 'utf8');
  assert.equal(/<script[^>]*mermaid/i.test(renderHtml), false, 'mermaid.min.js must not load eagerly in render.html');
  assert.ok(renderJs.includes('script.src = "mermaid.min.js"'));
  assert.match(renderJs, /renderMermaid\s*=\s*async\s*[^{]*\{\s*await loadMermaid\(\);/);
  assert.ok(readFileSync(new URL('../../THIRD_PARTY_NOTICES.md', import.meta.url), 'utf8').includes('harmony/entry/src/main/resources/rawfile/render'));

  const hostSrc = readEts('components/MarkdownRenderHost.ets');
  assert.ok(hostSrc.includes('incognitoMode: false'));
  assert.ok(hostSrc.includes('.fileAccess(false)'));
  assert.ok(hostSrc.includes('.geolocationAccess(false)'));
  assert.ok(hostSrc.includes('.onlineImageAccess(false)'));
  assert.ok(hostSrc.includes('.blockNetwork(true)'));
  assert.ok(hostSrc.includes('isAllowedMarkdownRenderUrl'));
  assert.ok(hostSrc.includes('enableWholeWebPageDrawing'));
  assert.ok(hostSrc.includes('webPageSnapshot'));

  const diagramSrc = readEts('components/MarkdownDiagramView.ets');
  assert.ok(diagramSrc.includes('presentCustomDialog'));
  assert.ok(diagramSrc.includes('PinchGesture'));
  assert.ok(diagramSrc.includes('PanGesture'));
  assert.ok(readEts('pages/Index.ets').includes('MarkdownRenderHost()'));

  // White-matte math alpha extraction (including BGRA & padded rowStride)
  const whiteMathBgra = new Uint8Array([
    255, 255, 255, 255, 0, 0, 0, 255, 99, 99, 99, 255,
    128, 128, 128, 255, 255, 255, 255, 255, 88, 88, 88, 255
  ]);
  const mathOut = extractMathAlphaFromWhiteMatte(whiteMathBgra, 2, 2, 12, true);
  assert.deepEqual(Array.from(mathOut), [
    0, 0, 0, 0,
    0, 0, 0, 255,
    0, 0, 0, 127,
    0, 0, 0, 0
  ]);

  // White/black difference matting for Mermaid (RGBA, padded stride, transparent bg, opaque red, 50% blue)
  const wbWhite = new Uint8Array([
    255, 255, 255, 255, 255, 0, 0, 255, 127, 127, 255, 255, 0, 0, 0, 0
  ]);
  const wbBlack = new Uint8Array([
    0, 0, 0, 255, 255, 0, 0, 255, 0, 0, 128, 255, 0, 0, 0, 0
  ]);
  const mermaidOut = extractRgbaFromWhiteBlackMatte(wbWhite, wbBlack, 3, 1, 16, false);
  assert.deepEqual(Array.from(mermaidOut), [
    0, 0, 0, 0,
    255, 0, 0, 255,
    0, 0, 128, 128
  ]);

  assert.equal(hasMatteForegroundPixels(new Uint8Array([255, 255, 255, 255, 0, 0, 0, 255]), 1, 1, 8, false), false);
  assert.equal(hasMatteForegroundPixels(new Uint8Array([255, 255, 255, 255, 0, 0, 0, 255, 240, 255, 255, 255, 255, 255, 255, 255]), 1, 2, 8, true), true);
});

test('3. Closeout parsing, Hub verification contradictions, report stripping, and closeout.markdown.v1 transport header', () => {
  assert.equal(CLOSEOUT_MARKDOWN_FEATURE, 'closeout.markdown.v1');
  const rawCloseout = {
    status: 'done',
    delivery: 'pr-22043',
    did: ['Implemented diagram renderer', 'Added closeout card'],
    merged: 'yes',
    deployed: 'no',
    verified: 'All tests pass',
    next: 'Monitor rollout',
    missing: 'Staging deploy',
    checked: { merged: 'no', deployed: 'no', local_deployment: true }
  };
  const closeout = parseCloseoutData(rawCloseout);
  assert.ok(closeout);
  assert.equal(isCloseoutContradicted(closeout), true);
  assert.deepEqual(closeoutClaim(closeout, 'merged'), { said: true, found: false, state: 'contradicted' });
  assert.deepEqual(closeoutClaim(closeout, 'deployed'), { said: false, found: false, state: 'confirmed' });

  const artifacts = parseWorkArtifacts([
    { kind: 'pr', ref: 'https://github.com/nwverse/persona/pull/22043' },
    { kind: 'pr', ref: 'https://gitlab.example/group/repo/-/merge_requests/9' },
    { kind: 'commit', ref: '9faede56d' },
    { kind: 'url', ref: 'javascript:alert(1)' },
    { kind: 'url', ref: 'https://user@evil.example/a' }
  ]);
  assert.equal(artifacts.length, 5);
  assert.equal(artifacts[0].label, 'PR #22043');
  assert.equal(artifacts[1].label, 'MR !9');
  assert.equal(workArtifactLabel('commit', '9faede56d'), '9faede56d');
  assert.equal(workArtifactLink('javascript:alert(1)'), undefined);
  assert.equal(artifacts[4].link, undefined);

  const pres = shownSessionCloseout({
    status: 'done',
    work: { closeout: { status: 'done', merged: 'yes' }, artifacts: [] }
  });
  assert.ok(pres);
  assert.equal(pres.missingDetailFields, true, 'list summary omitting did/verified flags detail refresh');

  const mdReport = 'Done building cards.\n\n### Persona work report\n- Status: done\n- Merged: yes\n- Deployed: no\n- Did: Shipped CloseoutCard\n---\n';
  assert.equal(holdsCloseoutBlock(mdReport), true);
  assert.equal(stripCloseoutBlock(mdReport), 'Done building cards.');

  const xmlReport = 'All tests ran.\n\n<closeout>\nstatus: done\n</closeout>';
  assert.equal(stripCloseoutBlock(xmlReport), 'All tests ran.');

  const fencedReport = '```markdown\n### Persona work report\n- Status: done\n```';
  assert.equal(stripCloseoutBlock(fencedReport), fencedReport, 'never strips inside fenced code block');

  const transportSrc = readEts('platform/HubTransport.ets');
  assert.ok(transportSrc.includes('CLOSEOUT_MARKDOWN_FEATURE'));
  const clientSrc = readEts('models/ClientModel.ets');
  assert.ok(readEts('models/ClientConnectionController.ets').includes('closeout.markdown.v1'));
  assert.ok(clientSrc.includes('refreshSessionDetail'));
});

test('4. Workflow & Subagent parsing plus strict @ subagent read-only enforcement across models & DemoRepository', async () => {
  const wf = parseSessionWorkflows({
    workflows: [{
      task_id: 'wf-1',
      name: 'CI Sweep',
      status: 'running',
      running: true,
      phases: ['Lint', 'Build'],
      phase: 'Build',
      phase_index: 2,
      phase_count: 2,
      phase_stats: [
        { title: 'Lint', started: 2, done: 2, running: 0, failed: 0 },
        { title: 'Build', started: 16, done: 3, running: 2, failed: 0 }
      ],
      agents: Array.from({ length: 15 }, (_, idx) => ({
        id: 'a' + idx,
        session_id: 'sess-1@a' + idx,
        phase: 'Build',
        running: idx === 13 || idx === 14,
        status: idx < 3 ? 'done' : idx >= 13 ? 'running' : 'done'
      }))
    }]
  });
  assert.equal(wf.length, 1);
  assert.equal(shownWorkflows(wf).length, 1);
  assert.deepEqual(workflowTally(wf[0]), { started: 15, done: 13, running: 2, failed: 0, stopped: 0 });
  const blocks = workflowPhaseBlocks(wf[0]);
  assert.equal(blocks.length, 2);
  assert.equal(blocks[0].state, 'done');
  assert.equal(blocks[1].state, 'current');
  const foldedRows = workflowPhaseBlockRows(blocks[1], false, 12);
  assert.equal(foldedRows.unlisted, 1);
  assert.ok(foldedRows.folded > 0);
  assert.ok(foldedRows.rows.some((r) => r.id === 'a13'));
  assert.equal(formatWorkflowDuration(125), '2m 5s');

  const subs = parseSessionSubagents({
    session_id: 'parent-1',
    subagents: [{ id: 'cov', description: 'Check coverage', running: false, steps: 5, tokens: 3200 }]
  });
  assert.equal(subs[0].session_id, 'parent-1@cov');
  assert.equal(isSubagentSessionId(subs[0].session_id), true);
  assert.equal(isSubagentSessionId('normal-session'), false);

  const subPayload = buildSubagentPayload({ id: 'parent-1', session_id: 'parent-1', machine_id: 'm1', manager: 'demo', cwd: '/demo' }, subs[0]);
  assert.equal(subPayload.read_only, true);
  assert.equal(subPayload.is_subagent, true);
  assert.equal(subPayload.capabilities.send, false);
  assert.equal(subPayload.capabilities.fork, false);
  assert.equal(subPayload.capabilities.rewind, false);
  assert.equal(subPayload.capabilities.modes, false);

  const subRow = ResourceRow.from(subPayload, 'session');
  subRow.machine = 'm1';
  const headerPerms = new SessionHeaderPermissions(subRow);
  assert.equal(headerPerms.visible, false);
  assert.equal(headerPerms.switchable, false);
  assert.equal(sessionModeAvailable(subRow, 'effort'), false);
  assert.equal(sessionModeAvailable(subRow, 'permission_mode'), false);
  assert.equal(sessionModeAvailable(subRow, 'service_tier'), false);

  const repo = new DemoRepository();
  const wfChild = await repo.call('/api/v1/sessions/demo-mac/demo-agent-changelog%40wf-a1', 'GET');
  assert.equal(wfChild.session.session_id, 'demo-agent-changelog@wf-a1');
  assert.equal(wfChild.session.read_only, true);
  const wfTranscript = await repo.call('/api/v1/sessions/demo-mac/demo-agent-changelog%40wf-a1/items', 'GET');
  assert.ok(wfTranscript.items.length >= 2);
  for (const [suffix, body] of [
    ['/messages', { text: 'hello' }],
    ['/fork', {}],
    ['/rewind', { prompt: 'hi', occurrence: 1, prompts_after: 0, restore: 'conversation' }],
    ['/modes', { effort: 'high' }]
  ]) {
    await assert.rejects(
      repo.call('/api/v1/sessions/demo-mac/demo-agent-changelog%40wf-a1' + suffix, 'POST', body),
      { status: 409, code: 'subagent_read_only' }
    );
  }
});

test('5. Botmux presentation decoding, sentinel hiding, placeholder, synthetic work replies, and DemoRepository thread', async () => {
  const msg = parseBotmuxMessage({
    kind: 'trigger',
    text: 'Decoded text',
    sender: 'Mina',
    sender_type: 'user',
    quoted: true,
    topic_context: true,
    thread: true,
    attachments: 2,
    mentions: ['ReleaseBot'],
    source: 'Lark',
    voice: true,
    truncated: false
  });
  assert.ok(msg);
  assert.equal(isBotmuxInbound(msg), true);
  assert.equal(hidesBotmuxSentinel('BOTMUX_NOTHING_TO_SEND', 'assistant', 'decode'), true);
  assert.equal(hidesBotmuxSentinel('BOTMUX_NOTHING_TO_SEND', 'assistant', 'all'), false);
  assert.equal(needsBotmuxReplyPlaceholder({ kind: 'reply', text: ' ', quoted: false, topic_context: false, thread: false, attachments: 0, attachment_meta: [], mentions: [], final: true, voice: false, truncated: false }), true);
  assert.equal(isBotmuxSessionData({ host: 'botmux' }), true);
  assert.deepEqual(parseBotmuxExternalTrigger({ botmux_external_trigger: true, botmux_external_trigger_reason: 'Webhook only' }), { active: true, reason: 'Webhook only' });

  const replies = extractBotmuxRepliesFromWork({
    workKey: 'w1',
    inspectionSteps: [
      { kind: 'tool', id: 't1', running: false, failed: false, images: [], use: { id: 'u1', seq: 1, role: 'assistant', kind: 'tool_use', botmux: { kind: 'reply', text: 'Sent ok', final: true } }, result: { id: 'r1', seq: 2, role: 'user', kind: 'tool_result' } },
      { kind: 'tool', id: 't2', running: false, failed: true, images: [], use: { id: 'u2', seq: 3, role: 'assistant', kind: 'tool_use', botmux: { kind: 'reply', text: 'Failed' } }, result: { id: 'r2', seq: 4, role: 'user', kind: 'tool_result', is_error: true } },
      { kind: 'fold', id: 'f1', item: { id: 'fi1', seq: 5, role: 'assistant', kind: 'work_fold', fold: { tool_count: 1, botmux: [{ kind: 'reply', text: 'Folded reply' }] } } }
    ],
    userMessages: [], events: [], toolCount: 2, thoughtCount: 0, unresolvedToolCount: 0, running: false, latestExchange: false, compactable: false, phaseTitle: ''
  });
  assert.equal(replies.length, 2);
  assert.equal(replies[0].botmux.text, 'Sent ok');
  assert.equal(replies[1].botmux.text, 'Folded reply');

  const repo = new DemoRepository();
  const botmuxSession = (await repo.call('/api/v1/sessions/demo-mac/demo-agent-botmux', 'GET')).session;
  assert.equal(isBotmuxSessionData(botmuxSession), true);
  assert.equal(parseBotmuxExternalTrigger(botmuxSession).active, true);
  const botmuxItems = (await repo.call('/api/v1/sessions/demo-mac/demo-agent-botmux/items', 'GET')).items;
  assert.ok(botmuxItems.some((it) => it.botmux?.kind === 'message'));
  assert.ok(botmuxItems.some((it) => it.text === 'BOTMUX_NOTHING_TO_SEND'));
  assert.ok(botmuxItems.some((it) => it.botmux?.kind === 'reply'));
});

test('6. Multi-file TurnChanges routing, git/review parsing, WorkPresentation fold_changes, and DemoRepository /git/review', async () => {
  assert.equal(normalizeWorkspacePath('/demo/ReleaseDesk/src/../src/release.ts/'), '/demo/ReleaseDesk/src/release.ts');
  assert.equal(isInsideWorkspace('/demo/ReleaseDesk', '/demo/ReleaseDesk/src/release.ts'), true);
  assert.equal(isInsideWorkspace('/demo/ReleaseDesk', '/demo/ReleaseDesk-evil/secret.ts'), false);
  assert.equal(relativeWorkspacePath('/demo/ReleaseDesk', '/demo/ReleaseDesk/src/release.ts'), 'src/release.ts');

  assert.equal(canReviewTurnChanges(['git_review'], '/demo/ReleaseDesk'), true);
  assert.equal(canReviewTurnChanges([], '/demo/ReleaseDesk'), false);
  assert.deepEqual(routeTurnReview(null, true, '/demo/ReleaseDesk'), { kind: 'review' });
  assert.deepEqual(routeTurnReview('/demo/ReleaseDesk/a.ts', true, '/demo/ReleaseDesk'), { kind: 'review', targetFile: '/demo/ReleaseDesk/a.ts' });
  assert.deepEqual(routeTurnReview('/tmp/outside.ts', true, '/demo/ReleaseDesk'), { kind: 'file', path: '/tmp/outside.ts' });
  assert.deepEqual(routeTurnReview('/demo/ReleaseDesk/a.ts', false, '/demo/ReleaseDesk'), { kind: 'file', path: '/demo/ReleaseDesk/a.ts' });

  const foldWork = JSON.stringify([
    {
      id: 'w1',
      seq: 1,
      role: 'assistant',
      kind: 'work_fold',
      fold: {
        tool_count: 2,
        changes: [
          { path: '/demo/ReleaseDesk/src/a.ts', add: 4, del: 1, exact: true },
          { path: '/demo/ReleaseDesk/src/b.ts', add: 2, del: 0, exact: true }
        ]
      }
    }
  ]);
  const extracted = extractTurnChangesFromRaw(foldWork);
  assert.ok(extracted);
  assert.equal(extracted.files.length, 2);
  assert.equal(extracted.totalAdditions, 6);
  assert.equal(turnReviewInsideFiles(extracted, '/demo/ReleaseDesk').length, 2);

  const review = parseGitReviewResponse({
    root: '/demo/ReleaseDesk',
    scope: 'branch',
    truncated: false,
    files: [{
      path: 'src/release.ts',
      status: 'modified',
      added: 1,
      deleted: 1,
      hunks: [{ header: 'verifyReleaseGate', old_start: 5, new_start: 5, lines: ['-  return false;', '+  return true;'] }]
    }]
  });
  const patch = gitReviewFilePatch(review.files[0]);
  assert.ok(patch.includes('--- a/src/release.ts'));
  assert.ok(patch.includes('+++ b/src/release.ts'));
  assert.ok(patch.includes('@@ -5,1 +5,1 @@ verifyReleaseGate'));

  const repo = new DemoRepository();
  const roster = repo.roster();
  assert.ok(roster.features.includes('git_review'));
  assert.ok(roster.features.includes('closeout.markdown.v1'));
  assert.equal(roster.sessions.length, 3, 'active sessions count remains 3 for demo parity');

  const multiReview = await repo.call('/api/v1/machines/demo-mac/git/review?cwd=%2Fdemo%2FReleaseDesk&path=src%2Frelease.ts&path=CHANGELOG.md', 'GET');
  assert.equal(multiReview.files.length, 2);

  const workStepsSrc = readEts('components/WorkStepsCard.ets');
  assert.ok(workStepsSrc.includes('this.onReview(this.changes)'));
  assert.ok(workStepsSrc.includes('this.onReviewFile(file, this.changes)'));
});

test('7. 4-locale rich_chat_diagrams_closeout.json parity and ArkUI design-system / no-chained-bindSheet hygiene', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const baseEntries = readResource('base', 'rich_chat_diagrams_closeout.json').string;
  const baseKeys = baseEntries.map((e) => e.name);
  assert.ok(baseKeys.length >= 70);
  const placeholders = (text) => Array.from(text.matchAll(/\{[a-zA-Z0-9_]+\}/g)).map((m) => m[0]).sort();

  for (const locale of locales) {
    const entries = readResource(locale, 'rich_chat_diagrams_closeout.json').string;
    assert.deepEqual(entries.map((e) => e.name), baseKeys, `key set mismatch for ${locale}`);
    const byName = new Map(entries.map((e) => [e.name, e.value]));
    for (const baseEntry of baseEntries) {
      const val = byName.get(baseEntry.name);
      assert.ok(typeof val === 'string' && val.trim().length > 0, `${locale}.${baseEntry.name} non-empty`);
      assert.deepEqual(placeholders(val), placeholders(baseEntry.value), `placeholder parity for ${locale}.${baseEntry.name}`);
    }
  }

  for (const rel of [
    'components/MarkdownRenderHost.ets',
    'components/MarkdownDiagramView.ets',
    'components/CloseoutCard.ets',
    'components/WorkflowSubagentCards.ets',
    'components/BotmuxMessagesView.ets',
    'components/TurnReviewSheet.ets',
    'components/MarkdownText.ets',
    'components/WorkStepsCard.ets'
  ]) {
    const src = readEts(rel);
    assert.equal(/#[0-9a-fA-F]{6,8}\b/.test(src), false, `no hardcoded hex colors in ${rel}`);
    assert.equal(/,\s*\([^)]*\)\s*=>\s*String\(index\)\s*\)/.test(src), false, `no bare String(index) ForEach key in ${rel}`);
  }

  const convSrc = readEts('components/Conversation.ets');
  const marker = 'Column().width(0).height(0).bindSheet($$this.turnReviewOpen';
  const startAt = convSrc.indexOf(marker);
  assert.ok(startAt >= 0);
  const tailAfterTurnReview = convSrc.slice(startAt + marker.length, convSrc.indexOf('    }.width(\'100%\').height(\'100%\')', startAt));
  assert.equal(/\.bindSheet\(/.test(tailAfterTurnReview), false, 'TurnReviewSheet bindSheet must not be chained');
});

test('8. Wave 27C review regressions: Closeout found=false, transient abandonActive, ForEach keys, Web recovery, BotMux reuse & @ guards', () => {
  // 1. Tightened data: allowlist & non-poisoning transient failures
  assert.equal(isAllowedMarkdownRenderUrl('resource://rawfile/render/render.html'), true);
  assert.equal(isAllowedMarkdownRenderUrl('data:image/png;base64,AAAA'), true);
  assert.equal(isAllowedMarkdownRenderUrl('data:text/html,<script>alert(1)</script>'), false);

  const mem = new MarkdownRenderMemoryCache(1024 * 1024, 16);
  const k = renderCacheKey('inlineMath', 'x^2', false, 16);
  mem.enqueue({ key: k, kind: 'inlineMath', source: 'x^2', dark: false, points: 16 }, 'w1');
  assert.ok(mem.nextPending());
  mem.abandonActive(k);
  assert.equal(mem.getFailure(k), undefined, 'transient abandonActive must not cache permanent failure');
  assert.equal(mem.isDrawing(), false);

  // 2. Closeout FENCE regex without invalid \z and found===false handling
  assert.equal(stripCloseoutBlock('```\n<closeout status="done">summary</closeout>\n```', false), '');
  assert.equal(stripCloseoutBlock('Done.\n```\n<closeout status="done">summary</closeout>\n```', false), 'Done.');
  const closeoutSrc = readEts('components/CloseoutCard.ets');
  assert.match(closeoutSrc, /claim\.state === 'found' && claim\.found === false/);
  assert.match(closeoutSrc, /syncSessionOpen\(\)/);
  assert.match(closeoutSrc, /minHeight:\s*Tokens\.controlBar/);

  // 3. ArkWeb epoch teardown & MarkdownText startup inline math + Wrap target + theme zoom
  const hostSrc = readEts('components/MarkdownRenderHost.ets');
  assert.match(hostSrc, /ForEach\(\[this\.webEpoch\]/);
  const mdSrc = readEts('components/MarkdownText.ets');
  assert.doesNotMatch(mdSrc, /prefetchInlineMath[\s\S]{0,80}isHostAvailable/);
  assert.match(mdSrc, /inlineMathPoints\(\)/);
  assert.match(mdSrc, /inlineMathTargetVp\(size\)/);
  assert.match(mdSrc, /\.responseRegion\(\{\s*x:\s*0,\s*y:\s*-9,\s*width:\s*'100%',\s*height:\s*Tokens\.controlBar\s*\}\)/);
  const diagramSrc = readEts('components/MarkdownDiagramView.ets');
  assert.match(diagramSrc, /exportCardDarkBg\s*:\s*Colors\.exportCardLightBg/);

  // 4. Repeat / ForEach keys & BotMux reuse + sentinel footer + @ guards
  const turnSrc = readEts('components/TurnReviewSheet.ets');
  assert.match(turnSrc, /file\.path === this\.selectedPath \? '1' : '0'/);
  const wfSrc = readEts('components/WorkflowSubagentCards.ets');
  assert.match(wfSrc, /block\.current \? '1' : '0'/);
  assert.match(wfSrc, /this\.isPhaseShowingAll\(block\.id\)/);
  assert.match(wfSrc, /Repeat<WorkflowRun>\(this\.runs\)/);
  assert.match(wfSrc, /\.key\(\(run: WorkflowRun\) => workflowRunId\(run\)\)/);
  const botmuxSrc = readEts('components/BotmuxMessagesView.ets');
  assert.match(botmuxSrc, /aboutToReuse\(\)/);
  assert.match(botmuxSrc, /const reqItemId = this\.itemId/);
  assert.match(botmuxSrc, /this\.itemId \+ ':tag:' \+ String\(idx\)/);
  const convSrc = readEts('components/Conversation.ets');
  const rowSrc = readEts('components/ConversationMessageRow.ets');
  assert.match(convSrc, /workflowsForWork: [^\n]*=> this\.workflowsForWork\(work\)/);
  assert.match(convSrc, /subagentsForWork: [^\n]*=> this\.subagentsForWork\(work\)/);
  assert.match(rowSrc, /Repeat<WorkflowRun>\(this\.messages\.workflowsForWork/);
  assert.match(rowSrc, /Repeat<SubagentItem>\(this\.messages\.subagentsForWork/);
  assert.match(readEts('models/ConversationMessages.ets'), /candidate\.role === 'user' \|\| candidate\.event\?\.supervision_user === true\) break/);
  assert.match(rowSrc, /text:\s*this\.line\.message!\.role === 'assistant' \? this\.messages\.renderedMessageText\(this\.line\.message!\) : this\.line\.message!\.text/);
  assert.match(convSrc, /!hidesBotmuxSentinel\(entry\.item\.message!\.text/);
  const idxSrc = readEts('pages/Index.ets');
  assert.match(idxSrc, /isSubagentChat/);
  const storeSrc = readEts('models/ClientSessionStore.ets');
  assert.match(storeSrc, /canAutoRenameAgent[\s\S]*?subagent_transcript/);
});

test('MathMarkdown encodes parentheses in persona-math URIs, handles lone surrogates, and skips escaped backslashes in \\( ... \\)', () => {
  const halfOpenRight = rewriteMathMarkdown('Range $[0, 1)$ and $\\left[0, \\infty\\right)$ here.');
  const rightBlocks = parseMarkdown(halfOpenRight);
  assert.equal(rightBlocks.length, 1);
  const rightMath = rightBlocks[0].inlines.filter((n) => n.kind === 'math').map((n) => n.text);
  assert.deepEqual(rightMath, ['[0, 1)', '\\left[0, \\infty\\right)']);
  assert.equal(markdownInlineText(rightBlocks[0].inlines), 'Range [0, 1) and \\left[0, \\infty\\right) here.');

  const halfOpenLeft = rewriteMathMarkdown('Domain $(0, 1]$ and $(-\\infty, 0]$ only.');
  const leftBlocks = parseMarkdown(halfOpenLeft);
  assert.equal(leftBlocks.length, 1);
  const leftMath = leftBlocks[0].inlines.filter((n) => n.kind === 'math').map((n) => n.text);
  assert.deepEqual(leftMath, ['(0, 1]', '(-\\infty, 0]']);
  assert.equal(markdownInlineText(leftBlocks[0].inlines), 'Domain (0, 1] and (-\\infty, 0] only.');

  const uri = mathUriForTex('[0, 1)');
  assert.equal(uri.includes('(') || uri.includes(')'), false);
  assert.equal(texFromMathUri(uri), '[0, 1)');

  const surrogateUri = mathUriForTex('x=\uD800+1');
  assert.equal(texFromMathUri(surrogateUri), 'x=\uFFFD+1');

  const spansBreak = inlineMathSpans('Line \\(a \\\\) + b\\) end');
  assert.equal(spansBreak.length, 1);
  assert.equal(spansBreak[0].tex, 'a \\\\) + b');

  const spansTrailingBreak = inlineMathSpans('End \\(a \\\\\\) ok');
  assert.equal(spansTrailingBreak.length, 1);
  assert.equal(spansTrailingBreak[0].tex, 'a \\\\');
});

test('MarkdownRenderCache blocks percent-encoded/query rawfile traversals, validates matte buffer bounds, and encodes lone surrogates as U+FFFD in sha256Hex', async () => {
  const { createHash } = await import('node:crypto');

  const unsafeRawfileUrls = [
    'resource://rawfile/render/%2e%2e/secret',
    'resource://rawfile/render/%252e%252e/secret',
    'resource://rawfile/render/100%25%2f%252e%252e/secret',
    'resource://rawfile/render/katex.min.js%2f..%2fsecret',
    'resource://rawfile/render/%5c..%5csecret',
    'resource://rawfile/render/x%00.js',
    'resource://rawfile/render/..?x=1',
    'resource://rawfile/render/..#frag',
    'resource://rawfile/render/bad%zz.js',
    'resource://rawfile/render/has space.js'
  ];
  for (const bad of unsafeRawfileUrls) {
    assert.equal(isAllowedMarkdownRenderUrl(bad), false, `expected rejected rawfile URL: ${bad}`);
  }
  assert.equal(isAllowedMarkdownRenderUrl('resource://rawfile/render/render.html'), true);
  assert.equal(isAllowedMarkdownRenderUrl('resource://rawfile/render/katex.min.js'), true);
  assert.equal(isAllowedMarkdownRenderUrl('about:blank'), true);
  assert.equal(isAllowedMarkdownRenderUrl('data:font/woff2;base64,AAA'), true);

  const lone = 'a\uD800b\uDC00c';
  const expected = createHash('sha256').update(new TextEncoder().encode(lone)).digest('hex');
  assert.equal(sha256Hex(lone), expected);

  assert.equal(extractMathAlphaFromWhiteMatte(new Uint8Array(8), 2, 2, 4, false).length, 0);
  assert.equal(extractMathAlphaFromWhiteMatte(new Uint8Array(8), 2, 2, 8, false).length, 0);
  assert.equal(extractRgbaFromWhiteBlackMatte(new Uint8Array(8), new Uint8Array(16), 2, 2, 8, false).length, 0);
  assert.equal(extractRgbaFromWhiteBlackMatte(new Uint8Array(16), new Uint8Array(8), 2, 2, 8, false).length, 0);
  assert.equal(extractRgbaFromWhiteBlackMatte(new Uint8Array(16), new Uint8Array(16), 2, 2, 4, false).length, 0);
});

test('Closeout workArtifactLink rejects backslashes, Unicode whitespace, malformed hosts/IPv6, and invalid TCP ports', () => {
  const unsafeRefs = [
    'https://evil.example\\@good.example/pull/1',
    'https://example.com/a\\b',
    'https://example.com/pull\u00a0/1',
    'https://example.com:0/pull/1',
    'https://example.com:65536/pull/1',
    'https://example.com:abc/pull/1',
    'https://example.com:1:2/pull/1',
    'https://a..b/pull/1',
    'https://host%20name/pull/1',
    'https://[bad]/pull/1',
    'https://[2001:db8::1/pull/1',
    'https://[2001:db8::1]:99999/pull/1'
  ];
  for (const ref of unsafeRefs) {
    assert.equal(workArtifactLink(ref), undefined, `expected rejected artifact link: ${ref}`);
  }
  assert.equal(workArtifactLink('https://example.com:8443/org/repo/pull/42'), 'https://example.com:8443/org/repo/pull/42');
  assert.equal(workArtifactLink('https://[2001:db8::1]:8443/org/repo/pull/42'), 'https://[2001:db8::1]:8443/org/repo/pull/42');
  assert.equal(workArtifactLabel('pr', 'https://example.com:8443/org/repo/pull/42'), 'PR #42');
});
