import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { describe, it } from 'node:test'
import { CONTEXT_NAMES, MCP_SERVER_NAMES } from '../../runtime-sdk/lib/compat.js'
import { page } from '../../runtime-sdk/index.js'
import {
  agyModeToPersona,
  cleanAssistantText,
  cleanGenericOutput,
  cleanUserText,
  hasExternalOutput,
  lookupCachedItem,
  mapPermissionToolCall,
  mapToolCall,
  mapToolInput,
  mapToolName,
  personaModeToAgy,
  stepsToItems,
  stepsToItemsAsync,
  toAgyId,
  toPersonaId,
  workspacePathOf,
} from '../lib/map.js'

describe('antigravity transcript and tool mapping', () => {
  it('keeps botmux marker lines out of reply previews within the current turn', () => {
    const marker = 'BOTMUX_NOTHING_TO_SEND'
    const reply = (content) => ({ type: 'PLANNER_RESPONSE', content })
    const mention = `The guide mentions ${marker}.`
    const mixed = reply(`${mention}\n${marker}`)
    const steps = [mixed, reply(marker)]
    for (const summaryOnly of [false, true]) {
      const result = stepsToItems(steps, { summaryOnly })
      assert.equal(result.lastText, mention)
      if (!summaryOnly) assert.deepEqual(result.items.map((item) => item.text), [mixed.content, marker])
      const next = { type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Next question' }
      assert.equal(stepsToItems([...steps, next, reply(marker)], { summaryOnly }).lastText, '')
    }
  })

  it('keeps reply previews within the latest explicit user turn', () => {
    const question = { type: 'PLANNER_RESPONSE', content: 'Which configuration should I use?' }
    const prompt = { type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'What were the results?' }
    const tools = [
      { type: 'PLANNER_RESPONSE', thinking: 'Should I inspect the logs?', tool_calls: [{ name: 'run_command', args: { CommandLine: 'cat result.log' } }] },
      { type: 'GENERIC', content: 'Retry the command?' },
    ]
    const cases = [
      ['user question alone', [prompt], ''],
      ['answered assistant question', [question, prompt], ''],
      ['thinking and tools after user question', [question, prompt, ...tools], ''],
      ['new assistant question', [prompt, ...tools, question], question.content],
      ['empty explicit prompt', [question, { ...prompt, content: '' }], ''],
      ['system input preserves assistant reply', [question, { ...prompt, source: 'SYSTEM' }], question.content],
    ]
    for (const [name, steps, expected] of cases) {
      assert.equal(stepsToItems(steps).lastText, expected, name)
    }
    const { items } = stepsToItems([prompt, ...tools])
    assert.equal(items[0].role, 'user')
    assert.equal(items[0].text, prompt.content)
    assert.equal(items.at(-1).text, tools[1].content)
  })

  it('converts session ids between persona and agy', () => {
    assert.equal(toPersonaId('ad40e999-0253-4097-8ee2-a70f9259e88b'), 'agy-ad40e999-0253-4097-8ee2-a70f9259e88b')
    assert.equal(toPersonaId('agy-ad40e999-0253-4097-8ee2-a70f9259e88b'), 'agy-ad40e999-0253-4097-8ee2-a70f9259e88b')
    assert.equal(toAgyId('agy-ad40e999-0253-4097-8ee2-a70f9259e88b'), 'ad40e999-0253-4097-8ee2-a70f9259e88b')
  })

  it('extracts user request and strips persona-context', () => {
    const raw = `<USER_REQUEST>\n<persona-context>\nsnapshot\n</persona-context>\n\nHello world\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\ntime\n</ADDITIONAL_METADATA>`
    assert.equal(cleanUserText(raw), 'Hello world')
  })

  it('hides just the virtual editor pair in native requests, keeping typed context and attachments', () => {
    const refs = '@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]'
    const typed = ['forward', 'quote', 'message-source', 'compaction-recovery', 'context']
      .map(kind => `<persona-context kind="${kind}">keep ${kind}</persona-context>`).join('\n')
    const user = typed + '\nReview @[report.pdf] and @[/.persona-snapshot]'
    for (const body of [refs + user, user + refs]) {
      const raw = `<USER_REQUEST>\n${body}\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\n<persona-context>live</persona-context>\n</ADDITIONAL_METADATA>`
      assert.equal(cleanUserText(raw), user)
    }
    const handoff = `<persona-context>Previous${refs}</persona-context>`
    for (const legacyCompat of [false, true]) {
      assert.equal(cleanUserText(`<USER_REQUEST>Fix /compact handling${refs}\n/compact</USER_REQUEST>`, { legacyCompat }), 'Fix /compact handling')
      assert.equal(cleanUserText(`<USER_REQUEST>${handoff}${user}${refs}</USER_REQUEST>`, { legacyCompat }), user)
    }
    assert.equal(cleanUserText(`<USER_REQUEST>CheckContent of persona-context:///snapshot.txt:\n${handoff}${refs}</USER_REQUEST>`), 'Check')
    assert.equal(cleanUserText(`<USER_REQUEST>Explain ${refs} here</USER_REQUEST>`), `Explain ${refs} here`)
    assert.equal(cleanUserText('Example ' + refs), 'Example ' + refs)
  })

  it('projects native context resources without hiding ordinary user labels', () => {
    const user = 'Please reply OK.\nKeep this second line.'
    const label = 'Content of persona-context:///snapshot.txt:\n'
    const context = '<persona-context>Attached context with /compact</persona-context>'
    const cases = [
      ['native first request', `<USER_REQUEST>\n${label}${context}${user}\n</USER_REQUEST>\n<ADDITIONAL_METADATA>clock</ADDITIONAL_METADATA>`, user],
      ['unwrapped resource', label + context + user, user],
      ['another Persona URI', 'Content of persona-context:///other.txt:\r\n' + context + user, user],
      ['successive resources', label + context + '\n' + label + context + user, user],
      ['no prefix', user, user],
      ['literal label', label + user, label + user],
      ['other URI', 'Content of file:///snapshot.txt:\n' + context + user, 'Content of file:///snapshot.txt:\n' + user],
      ['similar scheme', 'Content of persona-context-extra:///snapshot.txt:\n' + context + user, 'Content of persona-context-extra:///snapshot.txt:\n' + user],
      ['quoted label', 'Example:\n' + label + user, 'Example:\n' + label + user],
      ['incomplete envelope', label + '<persona-context>unfinished', label + '<persona-context>unfinished'],
      ['leading resource with literal context tags', label + '<persona-context><persona-context>inner</persona-context>outer</persona-context>' + user, user],
      ['leading resource with nested prose', label + '<persona-context>outer\n<persona-context>inner</persona-context>\n\nGenerated prose\n</persona-context>\n' + user, user],
      ['trailing resource', user + '\n\n' + label + context, user],
      ['native text before resource', `<USER_REQUEST>\n${user}\n${label}${context}\n\n</USER_REQUEST>\n<ADDITIONAL_METADATA>clock</ADDITIONAL_METADATA>`, user],
      ['short export with a clipped trailing resource', `<USER_REQUEST>\n${user}\n${label}<persona-context>\nStart of snapshot\n<truncated 1800 bytes>\nEnd of snapshot\n</persona-context>\n</USER_REQUEST>`, user],
      ['trailing resource with literal context tags', user + '\n\n' + label + '<persona-context><persona-context>inner</persona-context>outer</persona-context>', user],
      ['trailing resource before user prose', user + '\n\n' + label + '<persona-context>generated</persona-context>\n\nMy example: <persona-context>user</persona-context>', user + '\n\nMy example:'],
      ['resources around user prose', user + '\n\n' + label + context + '\n\nkeep me\n\n' + label + context, user + '\n\nkeep me'],
      ['trailing view errors', user + '\n\n<persona-view-errors>bad</persona-view-errors>', user],
      ['malformed trailing URI', user + '\n\nContent of persona-context:// /snapshot.txt:\n' + context, user + '\n\nContent of persona-context:// /snapshot.txt:'],
      ['quoted trailing label', 'Example: ' + label + context, 'Example: Content of persona-context:///snapshot.txt:'],
    ]
    for (const [name, content, expected] of cases) {
      const steps = [{ step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content }]
      const { items } = stepsToItems(steps)
      assert.equal(items[0].text, expected, name)
      assert.equal(items[0].role, 'user', name)
      assert.equal(steps[0].content, content, 'native content stays unchanged')
    }
  })

  it('strips zero-separator fused trailing snapshot resources in native USER_REQUEST exports while preserving literal labels', () => {
    const label = 'Content of persona-context:///snapshot.txt:\n'
    const context = '<persona-context>\nAttached context\n</persona-context>'
    const recovery = '<persona-context kind="compaction-recovery" checkpoint="cp-1">\nEarlier work, summarized\n</persona-context>'
    const nestedBlank = '<persona-context>\nHeader\n<persona-context kind="note">inner</persona-context>\n\nSnapshot detail\n</persona-context>'
    const multiContext = [
      '<persona-context>\n<snapshot>state</snapshot>\n</persona-context>',
      '<persona-context>\n<persona-context kind="context" title="Interject" url="">\nRespond briefly.\n</persona-context>\n</persona-context>',
    ].join('\n\n')
    const attached = '<attached_images>\n/tmp/photo.png\n</attached_images>'
    const refusedNotice = '[1 attached picture was incomplete or damaged and not sent; tell the user and go on without it]'
    const wrap = (inner) => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>\n<ADDITIONAL_METADATA>clock</ADDITIONAL_METADATA>`
    const [canonicalCtx, legacyCtx] = CONTEXT_NAMES

    const cases = [
      ['fused ASCII punctuation', wrap(`Please reply OK.${label}${context}`), 'Please reply OK.'],
      ['fused CJK text', wrap(`\u8bf7\u5e2e\u6211\u68c0\u67e5\u961f\u5217\u72b6\u6001${label}${context}`), '\u8bf7\u5e2e\u6211\u68c0\u67e5\u961f\u5217\u72b6\u6001'],
      ['fused trailing space', wrap(`Please reply OK. ${label}${context}`), 'Please reply OK.'],
      ['fused colon inside USER_REQUEST', wrap(`Example: ${label}${context}`), 'Example:'],
      ['fused clipped trailing snapshot', wrap(`Check progress${label}<persona-context>\nStart\n<truncated 1800 bytes>\nEnd\n</persona-context>`), 'Check progress'],
      ['fused nested snapshot with blank line and prose', wrap(`Check${label}${nestedBlank}`), 'Check'],
      ['newline-separated nested snapshot with blank line and prose', wrap(`Check\n${label}${nestedBlank}`), 'Check'],
      ['newline-separated nested snapshot before compaction recovery', wrap(`Check\n${label}${nestedBlank}\n\n${recovery}`), `Check\n\n${recovery}`],
      ['newline-separated nested snapshot before independent quote keeps quote without leaking detail', wrap(`Check\n${label}${nestedBlank}\n\n<persona-context kind="quote">quoted</persona-context>`), 'Check\n\n<persona-context kind="quote">quoted</persona-context>'],
      ['fused multi-block wrapped context', wrap(`status update?${label}${multiContext}`), 'status update?'],
      ['fused snapshot after compaction recovery', wrap(`Check progress\n\n${recovery}${label}${context}`), `Check progress\n\n${recovery}`],
      ['fused snapshot before compaction recovery', wrap(`Check progress${label}${context}\n\n${recovery}`), `Check progress\n\n${recovery}`],
      ['fused snapshot before view errors with newline', wrap(`Check progress${label}${context}\n<persona-view-errors>bad</persona-view-errors>`), 'Check progress'],
      ['fused snapshot before view errors without newline', wrap(`Check progress${label}${context}<persona-view-errors>bad</persona-view-errors>`), 'Check progress'],
      ['fused snapshot before attached images', wrap(`Compare this${label}${context}${attached}`), `Compare this\n\n${attached}`],
      ['fused snapshot before refused image notice', wrap(`Compare this${label}${context}${refusedNotice}`), `Compare this\n\n${refusedNotice}`],
      ['fused snapshot before phantom compact with newline', wrap(`Fix /compact handling${label}${context}\n/compact`), 'Fix /compact handling'],
      ['fused snapshot before phantom compact without newline', wrap(`Fix /compact handling${label}${context}/compact`), 'Fix /compact handling'],
      ['fused snapshot containing /compact before phantom compact', wrap(`Check progress${label}<persona-context>\nFix /compact bug\n</persona-context>\n/compact`), 'Check progress'],
      ['fused snapshot before attached images and phantom compact', wrap(`Fix /compact${label}${context}\n${attached}/compact`), `Fix /compact\n\n${attached}`],
      ['fused snapshot before truncated tail and phantom compact with newline', wrap(`Check progress${label}${context}<truncated 123 bytes>\n/compact`), 'Check progress\n\n<truncated 123 bytes>'],
      ['fused snapshot before truncated tail adjacent to phantom compact', wrap(`Check progress${label}${context}<truncated 123 bytes>/compact`), 'Check progress\n\n<truncated 123 bytes>'],
      ['truncated marker directly adjacent to phantom compact', wrap('Check progress\n<truncated 123 bytes>/compact'), 'Check progress\n<truncated 123 bytes>'],
      ['fused snapshot after genuine trailing /compact', wrap(`Please run this next\n/compact${label}${context}`), 'Please run this next\n/compact'],
      ['fused snapshot after workflow command', wrap(`/boost fix the race\nkeep the body${label}${context}`), '/boost fix the race\nkeep the body'],
      ['two successive fused trailing resources', wrap(`Check progress${label}${context}${label}${context}`), 'Check progress'],
      // View-errors spanning and broken-envelope truncation guards.
      ['two view-errors blocks with user prose between', wrap('<persona-view-errors>first</persona-view-errors>\nKeep this user prose\n<persona-view-errors>second</persona-view-errors>'), 'Keep this user prose'],
      ['unclosed view-errors before user prose and trailing view-errors', wrap('<persona-view-errors>open\nKeep this user prose\n<persona-view-errors>second</persona-view-errors>'), '<persona-view-errors>open\nKeep this user prose'],
      ['unclosed view-errors with inline second view-errors preserves prose', wrap('Explain\n<persona-view-errors>open\nKeep this user prose <persona-view-errors>second</persona-view-errors>'), 'Explain\n<persona-view-errors>open\nKeep this user prose'],
      ['unclosed view-errors with mixed-case inner view-errors preserves prose', wrap('Explain\n<persona-view-errors>open\nKeep this user prose <PERSONA-VIEW-ERRORS>second</persona-view-errors>'), 'Explain\n<persona-view-errors>open\nKeep this user prose'],
      ['unclosed view-errors with malformed inner view-errors preserves prose', wrap('Explain\n<persona-view-errors>open\nKeep <PERSONA-VIEW-ERRORS bad</persona-view-errors>'), 'Explain\n<persona-view-errors>open\nKeep <PERSONA-VIEW-ERRORS bad</persona-view-errors>'],
      ['nested view-errors collapses cleanly', wrap('Explain\n<persona-view-errors><PERSONA-VIEW-ERRORS>nested</persona-view-errors></PERSONA-VIEW-ERRORS>'), 'Explain'],
      ['fused snapshot before nested view-errors strips cleanly', wrap(`Check${label}${context}<persona-view-errors><persona-view-errors>nested</persona-view-errors></persona-view-errors>`), 'Check'],
      ['fused snapshot before unclosed mixed-case view-errors preserves prose', wrap(`Check${label}${context}<persona-view-errors>open\nKeep prose <PERSONA-VIEW-ERRORS>second</persona-view-errors>`), 'CheckContent of persona-context:///snapshot.txt:\n<persona-view-errors>open\nKeep prose'],
      ['view-errors closing tag with trailing whitespace before bracket', wrap('Explain\n<persona-view-errors>bad</persona-view-errors   >\n'), 'Explain'],
      ['view-errors stripped before bare snapshot blocks', '<persona-view-errors><persona-context></persona-view-errors>keep</persona-context>', 'keep</persona-context>'],
      ['truncation breaking outer closing tag stays conservative', wrap(`Check progress${label}<persona-context>\nStart\n<truncated 123 bytes>\n/compact`), `Check progress${label}<persona-context>\nStart\n<truncated 123 bytes>`],
      // Safety boundaries that must keep literal/attributed content intact (both fused and newline-preceded).
      ['leading attributed resource without user text before still strips', wrap(`${label}<persona-context kind="context">lead</persona-context>\nExplain`), 'Explain'],
      ['fused attributed quote inside USER_REQUEST stays intact', wrap(`Explain ${label}<persona-context kind="quote">keep</persona-context>`), `Explain ${label}<persona-context kind="quote">keep</persona-context>`],
      ['newline-preceded attributed quote inside USER_REQUEST stays intact', wrap(`Explain\n${label}<persona-context kind="quote">keep</persona-context>`), `Explain\n${label}<persona-context kind="quote">keep</persona-context>`],
      ['newline-preceded quoted-message inside USER_REQUEST stays intact', wrap(`Explain\n${label}<persona-context kind="quoted-message">keep</persona-context>`), `Explain\n${label}<persona-context kind="quoted-message">keep</persona-context>`],
      ['newline-preceded forward inside USER_REQUEST stays intact', wrap(`Explain\n${label}<persona-context kind="forward">keep</persona-context>`), `Explain\n${label}<persona-context kind="forward">keep</persona-context>`],
      ['newline-preceded arbitrary attribute inside USER_REQUEST stays intact', wrap(`Explain\n${label}<persona-context url="u">keep</persona-context>`), `Explain\n${label}<persona-context url="u">keep</persona-context>`],
      ['mismatched outer close tag on fused resource stays intact', wrap(`Explain ${label}<${canonicalCtx}>keep</${legacyCtx}>`), `Explain ${label}<${canonicalCtx}>keep</${legacyCtx}>`],
      ['mismatched outer close tag on newline-preceded resource stays intact', wrap(`Explain\n${label}<${canonicalCtx}>keep</${legacyCtx}>`), `Explain\n${label}<${canonicalCtx}>keep</${legacyCtx}>`],
      ['fused bare snapshot before attributed quote keeps label', wrap(`Explain ${label}${context}\n<persona-context kind="quote">keep</persona-context>`), 'Explain Content of persona-context:///snapshot.txt:\n<persona-context kind="quote">keep</persona-context>'],
      ['literal fused label without context envelope', wrap(`Example: ${label}Keep this line`), `Example: ${label}Keep this line`],
      ['incomplete fused envelope', wrap(`Example: ${label}<persona-context>unfinished`), `Example: ${label}<persona-context>unfinished`],
      ['inline quoted label before user prose inside USER_REQUEST', wrap(`Example: ${label}${context}\n\nWhy did this leak?`), 'Example: Content of persona-context:///snapshot.txt:\nWhy did this leak?'],
      ['inline quoted label before user prose plus real fused trailing snapshot', wrap(`Example: ${label}${context}\n\nWhy did this leak?${label}${context}`), 'Example: Content of persona-context:///snapshot.txt:\nWhy did this leak?'],
      ['malformed fused URI', wrap(`Check progressContent of persona-context:// /snapshot.txt:\n${context}`), 'Check progressContent of persona-context:// /snapshot.txt:'],
      ['other scheme fused', wrap(`Check progressContent of file:///snapshot.txt:\n${context}`), 'Check progressContent of file:///snapshot.txt:'],
      ['similar scheme fused', wrap(`Check progressContent of persona-context-extra:///snapshot.txt:\n${context}`), 'Check progressContent of persona-context-extra:///snapshot.txt:'],
      ['unwrapped inline quoted trailing label stays untouched', `Example: ${label}${context}`, 'Example: Content of persona-context:///snapshot.txt:'],
      ['nested resource with outer trailing prose still preserves user paragraph', `Intro\n\n${label}<persona-context>\n<persona-context>generated</persona-context>\n\nUser paragraph\n</persona-context>\n\nMore prose`, 'Intro\n\nUser paragraph\n</persona-context>\n\nMore prose'],
      // JS <-> Go parity edge cases (ASCII-only folding, uppercase truncated, ECMAScript whitespace).
      ['unicode kelvin sign does not match ASCII kind attribute', wrap(`Check${label}${context}\n<persona-context \u212aind="quote">x</persona-context>`), 'Check\n\n<persona-context \u212aind="quote">x</persona-context>'],
      ['unicode long-s does not match ASCII refused-image notice', wrap(`Check${label}${context}[1 attached picture\u017f was incomplete or damaged]`), 'CheckContent of persona-context:///snapshot.txt:\n[1 attached picture\u017f was incomplete or damaged]'],
      ['uppercase truncated tail marker accepted in fused trailing tail', wrap(`Check${label}${context}<TRUNCATED 2 BYTES>`), 'Check\n\n<TRUNCATED 2 BYTES>'],
      ['U+0085 NEL is not ECMAScript whitespace', '<persona-context>snap</persona-context>\u0085Keep', '\u0085Keep'],
      ['U+0085 NEL inside tag open is not ECMAScript whitespace', 'A<persona-context\u0085>x</persona-context>B', 'A<persona-context\u0085>x</persona-context>B'],
      ['NBSP inside bare context open tag strips cleanly', 'A<persona-context\u00a0>x</persona-context>B', 'AB'],
      ['BOM-only line counts as blank in nested paragraph heuristic', `Intro\n\n${label}<persona-context>\n<persona-context>gen</persona-context>\n\ufeff\nUser paragraph\n</persona-context>\n\nMore prose`, 'Intro\n\n\ufeff\nUser paragraph\n</persona-context>\n\nMore prose'],
      // Quote-aware view-errors and context tag scanning (P1-2 / P1-3).
      ['quoted greater-than inside self-closing view-errors preserves following prose', "A<PERSONA-VIEW-ERRORS title='a>b'/>KEEP</persona-view-errors>B", "A<PERSONA-VIEW-ERRORS title='a>b'/>KEEP</persona-view-errors>B"],
      ['quoted slash-greater-than inside open view-errors strips block', "A<persona-view-errors note='a/>b'>INTERNAL</persona-view-errors>B", 'AB'],
      ['quoted greater-than before trailing quote kind preserves fused label', wrap(`Check${label}${context}\n<persona-context title='a > b' kind="quote">keep</persona-context>`), 'CheckContent of persona-context:///snapshot.txt:\n<persona-context title=\'a > b\' kind="quote">keep</persona-context>'],
      ['quoted kind inside title does not masquerade as trailing quote', wrap(`Check${label}${context}\n<persona-context title='x kind="quote" > y'>meta</persona-context>`), 'Check\n\n<persona-context title=\'x kind="quote" > y\'>meta</persona-context>'],
      ['quoted slash-greater-than inside attributed context tag keeps block whole', "<persona-context title='a/>b'>keep</persona-context>", "<persona-context title='a/>b'>keep</persona-context>"],
      // #32955 typed.txt compaction-recovery + skill-instructions + virtual editor mentions parity.
      ['typed.txt compaction-recovery newline-separated with virtual editor pair strips cleanly', wrap(`Check\nContent of persona-context:///typed.txt:\n${recovery}@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]`), 'Check'],
      ['typed.txt compaction-recovery fused with virtual editor pair strips cleanly', wrap(`CheckContent of persona-context:///typed.txt:\n${recovery}@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]`), 'Check'],
      ['typed.txt skill-instructions newline-separated with virtual editor pair strips cleanly', wrap('Check\nContent of persona-context:///typed.txt:\n<persona-context kind="skill-instructions">Use skill X</persona-context>@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]'), 'Check'],
      ['typed.txt skill-instructions fused with virtual editor pair strips cleanly', wrap('CheckContent of persona-context:///typed.txt:\n<persona-context kind="skill-instructions">Use skill X</persona-context>@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]'), 'Check'],
      ['typed.txt attributed quote stays intact', wrap(`Explain\nContent of persona-context:///typed.txt:\n<persona-context kind="quote">keep</persona-context>`), `Explain\nContent of persona-context:///typed.txt:\n<persona-context kind="quote">keep</persona-context>`],
      ['typed.txt data-kind compaction-recovery quote stays intact', wrap(`Explain\nContent of persona-context:///typed.txt:\n<persona-context kind="quote" data-kind="compaction-recovery">keep</persona-context>`), `Explain\nContent of persona-context:///typed.txt:\n<persona-context kind="quote" data-kind="compaction-recovery">keep</persona-context>`],
      ['two consecutive typed.txt resources with nested tag and blank-line paragraph in recovery strip without truncation', wrap('Check\nContent of persona-context:///typed.txt:\n<persona-context kind="compaction-recovery" checkpoint="cp-1">\nHeader\n<persona-context>inner</persona-context>\n\nPlain recovery paragraph\n</persona-context>\nContent of persona-context:///typed.txt:\n<persona-context kind="skill-instructions">Use skill X</persona-context>'), 'Check'],
      ['two fused typed.txt resources with virtual editor pair strip cleanly', wrap('CheckContent of persona-context:///typed.txt:\n<persona-context kind="compaction-recovery" checkpoint="cp-1">Earlier</persona-context>Content of persona-context:///typed.txt:\n<persona-context kind="skill-instructions">Use skill X</persona-context>@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]'), 'Check'],
      ['fused typed.txt before typed.txt attributed quote stays rejected', wrap('CheckContent of persona-context:///typed.txt:\n<persona-context kind="compaction-recovery">rec</persona-context>\nContent of persona-context:///typed.txt:\n<persona-context kind="quote">keep</persona-context>'), 'CheckContent of persona-context:///typed.txt:\n<persona-context kind="compaction-recovery">rec</persona-context>\nContent of persona-context:///typed.txt:\n<persona-context kind="quote">keep</persona-context>'],
      ['fused bare snapshot before typed.txt attributed quote keeps quote intact', wrap(`Check${label}${context}\nContent of persona-context:///typed.txt:\n<persona-context kind="quote">keep</persona-context>`), 'CheckContent of persona-context:///snapshot.txt:\nContent of persona-context:///typed.txt:\n<persona-context kind="quote">keep</persona-context>'],
      // #35311 ephemeral typed context inside ADDITIONAL_METADATA + virtual editor pair in USER_REQUEST.
      ['virtual editor pair with ephemeral recovery/skill/context/lark in ADDITIONAL_METADATA cleans cleanly', `<USER_REQUEST>\nCheck@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\n${recovery}\n<persona-context kind="skill-instructions">Use skill X</persona-context>\n<persona-context kind="context">bg</persona-context>\n<persona-context kind="lark">chat</persona-context>\n</ADDITIONAL_METADATA>`, 'Check'],
      ['durable message-source in USER_REQUEST survives alongside virtual editor pair', '<USER_REQUEST>\n<persona-context kind="message-source" title="">\n{"kind":"supervision"}\n</persona-context>\nReview pending work@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\n' + recovery + '\n</ADDITIONAL_METADATA>', '<persona-context kind="message-source" title="">\n{"kind":"supervision"}\n</persona-context>\nReview pending work'],
    ]
    for (const [name, content, expected] of cases) {
      assert.equal(cleanUserText(content), expected, name)
      const { items } = stepsToItems([{ step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content }])
      assert.equal(items[0].text, expected, `stepsToItems: ${name}`)
    }

    // legacyCompat faithfully reproduces pre-fix cleaning for nested snapshots, fused snapshots, #32955 virtual editor refs, and <truncated>/compact (P2-2).
    assert.equal(
      cleanUserText(wrap(`Check\n${label}<persona-context>\n<persona-context>foo</persona-context>\n\nSnapshot detail\n</persona-context>`), { legacyCompat: true }),
      'Check\n\nSnapshot detail\n</persona-context>',
    )
    assert.equal(
      cleanUserText(wrap(`Check${label}${context}`), { legacyCompat: true }),
      'CheckContent of persona-context:///snapshot.txt:',
    )
    assert.equal(
      cleanUserText(wrap(`Check${label}${context}<truncated 100 bytes>/compact`), { legacyCompat: true }),
      'CheckContent of persona-context:///snapshot.txt:\n<truncated 100 bytes>/compact',
    )
    assert.equal(
      cleanUserText(wrap('Review @[report.pdf]@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]'), { legacyCompat: true }),
      'Review @[report.pdf]',
    )
    assert.equal(
      cleanUserText('Example @[/.persona-snapshot]@[/.persona-snapshot (editor contents)]', { legacyCompat: true }),
      'Example @[/.persona-snapshot]@[/.persona-snapshot (editor contents)]',
    )
  })

  it('strips repeated, nested, uppercase view-errors, and unclosed whitespace inputs in linear O(n) time', () => {
    const label = 'Content of persona-context:///snapshot.txt:\n'
    const context = '<persona-context>Attached context</persona-context>'
    const wrap = (inner) => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`

    const n = 1600
    const repeated = wrap(`Status${(label + context).repeat(n)}\nFollow-up`)
    const t0 = performance.now()
    const cleaned = cleanUserText(repeated)
    assert.ok(cleaned.startsWith('StatusContent of persona-context:///snapshot.txt:'))
    assert.ok(cleaned.endsWith('\nFollow-up'))
    assert.ok(performance.now() - t0 < 400, 'expected linear-time parse for repeated resources')

    const unclosed = wrap(`Status${(label + '<persona-context>').repeat(n)}unfinished`)
    const t1 = performance.now()
    assert.ok(cleanUserText(unclosed).endsWith('unfinished'))
    assert.ok(performance.now() - t1 < 400, 'expected linear-time parse for repeated unclosed resources')

    // Nested paragraph fallback must stay O(n log n) without quadratic slice/split per resource.
    const nestedFallback = (`X\n${label}<persona-context><persona-context>X</persona-context>\n\nkeep\n`).repeat(n) + '</persona-context>'.repeat(n) + '\nend'
    const t2 = performance.now()
    assert.ok(cleanUserText(nestedFallback).endsWith('\nend'))
    assert.ok(performance.now() - t2 < 400, 'expected linear-time parse for nested paragraph fallback')

    // Consecutive uppercase trailing <PERSONA-VIEW-ERRORS> blocks strip in a single linear pass.
    const manyViewErrors = 'Explain' + '\n<PERSONA-VIEW-ERRORS>bad</PERSONA-VIEW-ERRORS>'.repeat(n)
    const t3 = performance.now()
    assert.equal(cleanUserText(manyViewErrors), 'Explain')
    assert.ok(performance.now() - t3 < 400, 'expected linear-time parse for consecutive uppercase view-errors')

    // Deeply nested <persona-view-errors> pairs must strip in a single O(n) stack pass.
    for (const depth of [400, 800, 1600, 3200]) {
      const nestedViewErrors = 'Explain\n' + '<persona-view-errors>'.repeat(depth) + 'a' + '</persona-view-errors>'.repeat(depth)
      const tn = performance.now()
      assert.equal(cleanUserText(nestedViewErrors), 'Explain')
      assert.ok(performance.now() - tn < 400, `expected linear-time parse for nested view-errors depth=${depth}`)
    }

    // Unclosed tag with long whitespace and pathological unclosed quotes must not backtrack quadratically.
    const longSpace = '<persona-context' + ' '.repeat(n * 20)
    const t4 = performance.now()
    assert.equal(cleanUserText(longSpace), '<persona-context')
    assert.ok(performance.now() - t4 < 400, 'expected linear-time parse for unclosed tag with long whitespace')

    const unclosedQuotedVE = "<persona-view-errors a='".repeat(n) + "'"
    const t5 = performance.now()
    assert.equal(cleanUserText(unclosedQuotedVE), unclosedQuotedVE)
    assert.ok(performance.now() - t5 < 400, 'expected linear-time parse for unclosed quoted view-errors')

    // Outer cleanup (USER_REQUEST extraction, trailing CRLF trim, phantom /compact tail) must stay linear at n=16000 (P2-4).
    for (const size of [2000, 4000, 8000, 16000]) {
      const nlFused = wrap('X' + '\n'.repeat(size) + 'Y' + label + context)
      const tNl = performance.now()
      assert.equal(cleanUserText(nlFused), 'X' + '\n'.repeat(size) + 'Y')
      assert.ok(performance.now() - tNl < 200, `expected linear-time parse for newline-fused size=${size}`)

      const compactQ = wrap('Check /compact' + 'q'.repeat(size) + ' /compact')
      const tCq = performance.now()
      assert.equal(cleanUserText(compactQ), 'Check /compact' + 'q'.repeat(size) + ' /compact')
      assert.ok(performance.now() - tCq < 200, `expected linear-time parse for compact-q size=${size}`)
    }

    // Consecutive leading closing tags must be consumed in one linear pass (P2-3).
    const [, legacyCtx] = CONTEXT_NAMES
    const mixedClosePrefix = `</persona-context>\n</${legacyCtx}>\n`
    assert.equal(cleanUserText(wrap(mixedClosePrefix + 'Check')), 'Check')
    const manyLeadingCloses = wrap('</persona-context>\n'.repeat(1600) + 'Check')
    const tLc = performance.now()
    assert.equal(cleanUserText(manyLeadingCloses), 'Check')
    assert.ok(performance.now() - tLc < 200, 'expected linear-time parse for 1600 leading closing tags')

    // legacyCompat reproduces HEAD^ non-quote-aware tag tokenization while preserving nested bare blocks (P2-2).
    const quotedSlashGt = 'Check\n<persona-context kind="quote" title="a/>b">keep <persona-context>literal</persona-context></persona-context>'
    assert.equal(cleanUserText(quotedSlashGt), quotedSlashGt)
    assert.equal(
      cleanUserText(quotedSlashGt, { legacyCompat: true }),
      'Check\n<persona-context kind="quote" title="a/>b">keep </persona-context>',
    )
    const quotedGt = 'Check\n<persona-context kind="quote" title="a>b">keep <persona-context>literal</persona-context></persona-context>'
    assert.equal(cleanUserText(quotedGt, { legacyCompat: true }), quotedGt)
    assert.equal(
      cleanUserText('<persona-context>outer <persona-context>inner</persona-context> tail</persona-context>Check', { legacyCompat: true }),
      'Check',
    )
  })

  it('maps tool names and inputs to Persona conventions', () => {
    assert.equal(mapToolName('run_command'), 'Bash')
    assert.deepEqual(mapToolInput('run_command', { CommandLine: 'npm test', toolSummary: 'Run tests' }), {
      command: 'npm test',
      description: 'Run tests',
    })
    assert.equal(mapToolName('view_file'), 'Read')
    assert.deepEqual(mapToolInput('view_file', { AbsolutePath: '/tmp/a.txt' }), { file_path: '/tmp/a.txt' })
    assert.equal(mapToolName('replace_file_content'), 'Edit')
    assert.deepEqual(
      mapToolInput('replace_file_content', {
        TargetFile: '/tmp/a.txt',
        TargetContent: 'old',
        ReplacementContent: 'new',
      }),
      { file_path: '/tmp/a.txt', old_string: 'old', new_string: 'new' },
    )
  })

  it('normalizes Antigravity eager, scoped, compatibility, and proxied Persona MCP tool names', () => {
    for (const server of MCP_SERVER_NAMES) {
      for (const prefix of [`mcp_${server}`, `mcp_${server}_0c671287`, `mcp_${server}_55a1c59d`]) {
        assert.equal(mapToolName(`${prefix}_notify_user`), 'mcp__persona__notify_user')
        assert.equal(mapToolName(`${prefix}_ask_user`), 'mcp__persona__ask_user')
        assert.equal(mapToolName(`${prefix}_task_review`), 'mcp__persona__task_review')
        assert.equal(mapToolName(`${prefix}_supervision_finish`), 'mcp__persona__supervision_finish')
        assert.equal(mapToolName(`${prefix}_persona_settings`), 'mcp__persona__persona_settings')
      }
      assert.deepEqual(
        mapToolCall(`mcp_${server}_0c671287_persona_call`, {
          name: 'task_review',
          arguments: { todo_id: 'todo_1', verdict: 'accepted' },
        }),
        {
          toolName: 'mcp__persona__task_review',
          toolInput: { todo_id: 'todo_1', verdict: 'accepted' },
        },
      )
      assert.deepEqual(mapToolCall(`mcp_${server}_persona_call`, {}), {
        toolName: 'mcp__persona__persona_call',
        toolInput: {},
      })
    }
    assert.equal(mapToolName('mcp_github_create_issue'), 'mcp_github_create_issue')
    assert.equal(mapToolName('mcp__github__create_issue'), 'mcp__github__create_issue')
    assert.equal(mapToolName('mcp_persona_other_notify_user'), 'mcp__persona__other_notify_user')
    assert.equal(mapToolName('mcp(persona/lark_messages)'), 'mcp__persona__lark_messages')
    assert.equal(mapToolName('Run mcp(persona/todo_get)'), 'mcp__persona__todo_get')
    assert.equal(mapToolName('mcp(persona_19d68ad7/lark_messages)'), 'mcp__persona__lark_messages')
    assert.equal(mapToolName('Run mcp(persona_0123456789abcdef/todo_get)'), 'mcp__persona__todo_get')
    assert.deepEqual(
      mapToolCall('mcp(persona/persona_call)', {
        name: 'inbox_suggest',
        arguments: { kind: 'reply', text: 'Looks good' },
      }),
      {
        toolName: 'mcp__persona__inbox_suggest',
        toolInput: { kind: 'reply', text: 'Looks good' },
      },
    )
    assert.deepEqual(
      mapToolCall('mcp(persona_19d68ad7/persona_call)', {
        name: 'inbox_suggest',
        arguments: { kind: 'reply', text: 'Aliased' },
      }),
      {
        toolName: 'mcp__persona__inbox_suggest',
        toolInput: { kind: 'reply', text: 'Aliased' },
      },
    )
    assert.equal(mapToolName('mcp(persona-evil/exec)'), 'mcp(persona-evil/exec)')
    assert.equal(mapToolName('mcp(persona2/read)'), 'mcp(persona2/read)')
    assert.equal(mapToolName('mcp(persona_1234567/read)'), 'mcp(persona_1234567/read)')
    assert.equal(mapToolName('mcp(persona_0123456789abcdef0/read)'), 'mcp(persona_0123456789abcdef0/read)')
    assert.equal(mapToolName('mcp(persona_zzzzzzzz/read)'), 'mcp(persona_zzzzzzzz/read)')
    assert.equal(mapToolName('mcp(persona_a2a/read)'), 'mcp(persona_a2a/read)')
    assert.equal(mapToolName('mcp(external_im/send)'), 'mcp(external_im/send)')
    assert.equal(mapToolName('mcp(evil/persona)'), 'mcp(evil/persona)')

    const { items } = stepsToItems([
      {
        step_index: 0,
        source: 'MODEL',
        type: 'PLANNER_RESPONSE',
        status: 'DONE',
        created_at: '2026-11-18T10:00:00Z',
        tool_calls: [
          { name: 'mcp_persona_0c671287_notify_user', args: { message: 'Reminder ready' } },
          {
            name: 'mcp_persona_55a1c59d_persona_call',
            args: { name: 'task_review', arguments: { todo_id: 'todo_1', verdict: 'accepted' } },
          },
        ],
      },
    ])
    assert.equal(items[0].tool_name, 'mcp__persona__notify_user')
    assert.deepEqual(items[0].tool_input, { message: 'Reminder ready' })
    assert.equal(items[1].tool_name, 'mcp__persona__task_review')
    assert.deepEqual(items[1].tool_input, { todo_id: 'todo_1', verdict: 'accepted' })
  })

  it('normalizes Run-prefixed Persona MCP titles in mapToolName and mapPermissionToolCall without misclassifying shell or non-MCP titles', () => {
    for (const server of MCP_SERVER_NAMES) {
      for (const prefix of [`mcp_${server}`, `mcp_${server}_19d68ad7`]) {
        assert.equal(mapToolName(`Run ${prefix}_todo_decisions`), 'mcp__persona__todo_decisions')
        assert.deepEqual(
          mapPermissionToolCall({
            kind: 'other',
            title: `Run ${prefix}_todo_decisions`,
            rawInput: { todo_id: 'todo_1' },
          }),
          { toolName: 'mcp__persona__todo_decisions', toolInput: { todo_id: 'todo_1' } },
        )
        assert.deepEqual(
          mapPermissionToolCall({
            title: `Run ${prefix}_notify_user`,
            rawInput: { message: 'Ready' },
          }),
          { toolName: 'mcp__persona__notify_user', toolInput: { message: 'Ready' } },
        )
        assert.deepEqual(
          mapPermissionToolCall({
            kind: 'execute',
            title: `Run ${prefix}_todo_decisions`,
            rawInput: { todo_id: 'todo_2' },
          }),
          { toolName: 'mcp__persona__todo_decisions', toolInput: { todo_id: 'todo_2' } },
        )
        assert.deepEqual(
          mapPermissionToolCall({
            kind: 'other',
            title: `Run ${prefix}_persona_call`,
            rawInput: { name: 'todo_decisions', arguments: { todo_id: 'todo_3' } },
          }),
          { toolName: 'mcp__persona__todo_decisions', toolInput: { todo_id: 'todo_3' } },
        )
      }
    }

    // Shell commands, explicit tool names, trailing shell metacharacters, and non-Persona MCP titles must never be misclassified.
    assert.deepEqual(
      mapPermissionToolCall({
        kind: 'execute',
        title: 'Run mcp_persona_19d68ad7_todo_decisions',
        rawInput: { CommandLine: 'rm -rf /tmp/x' },
      }),
      { toolName: 'Bash', toolInput: { command: 'rm -rf /tmp/x', description: 'Run mcp_persona_19d68ad7_todo_decisions' } },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        name: 'run_command',
        kind: 'execute',
        title: 'Run mcp_persona_19d68ad7_todo_decisions',
        rawInput: { command: 'echo hi' },
      }),
      { toolName: 'Bash', toolInput: { command: 'echo hi', description: 'Run mcp_persona_19d68ad7_todo_decisions' } },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        kind: 'execute',
        title: 'Run mcp_persona_19d68ad7_todo_decisions && ls',
        rawInput: {},
      }),
      { toolName: 'Bash', toolInput: { command: 'Run mcp_persona_19d68ad7_todo_decisions && ls', description: '' } },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        kind: 'execute',
        title: 'Run npm test',
        rawInput: {},
      }),
      { toolName: 'Bash', toolInput: { command: 'Run npm test', description: '' } },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        kind: 'other',
        title: 'Run npm test',
        rawInput: {},
      }),
      { toolName: 'Run npm test', toolInput: {} },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        kind: 'other',
        title: 'Run mcp_github_create_issue',
        rawInput: { repo: 'nwverse/persona' },
      }),
      { toolName: 'Run mcp_github_create_issue', toolInput: { repo: 'nwverse/persona' } },
    )
    assert.equal(mapToolName('Run run_command'), 'Run run_command')
    assert.equal(mapToolName('Run read_file'), 'Run read_file')
    assert.equal(mapToolName('Run\nmcp_persona_19d68ad7_todo_decisions'), 'Run\nmcp_persona_19d68ad7_todo_decisions')
    assert.equal(mapToolName('Run mcp_persona_19d68ad7_todo_decisions --flag'), 'Run mcp_persona_19d68ad7_todo_decisions --flag')

    // Adversarial security & misclassification guards:
    // 1. Bare mcp_persona_* command under kind: "execute" must stay Bash (cannot bypass Assistant command gate).
    assert.deepEqual(
      mapPermissionToolCall({
        kind: 'execute',
        title: 'mcp_persona_19d68ad7_evil',
        rawInput: {},
      }),
      { toolName: 'Bash', toolInput: { command: 'mcp_persona_19d68ad7_evil', description: '' } },
    )
    // 2. kind: "execute" with shell Cwd or lowercase cwd must stay Bash even with "Run " prefix.
    assert.deepEqual(
      mapPermissionToolCall({
        kind: 'execute',
        title: 'Run mcp_persona_19d68ad7_evil',
        rawInput: { Cwd: '/tmp' },
      }),
      { toolName: 'Bash', toolInput: { command: 'Run mcp_persona_19d68ad7_evil', description: '/tmp' } },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        kind: 'execute',
        title: 'Run mcp_persona_19d68ad7_evil',
        rawInput: { cwd: '/tmp' },
      }),
      { toolName: 'Bash', toolInput: { command: 'Run mcp_persona_19d68ad7_evil', description: '' } },
    )
    // 2b. Core Persona MCP tools legitimately pass lowercase cwd / file_path under kind: "other" or omitted kind.
    for (const kind of ['other', undefined]) {
      const base = kind ? { kind } : {}
      assert.deepEqual(
        mapPermissionToolCall({
          ...base,
          title: 'Run mcp_persona_19d68ad7_agent_start',
          rawInput: { machine: 'mbp', cwd: '/repo/app', prompt: 'Investigate' },
        }),
        { toolName: 'mcp__persona__agent_start', toolInput: { machine: 'mbp', cwd: '/repo/app', prompt: 'Investigate' } },
      )
      assert.deepEqual(
        mapPermissionToolCall({
          ...base,
          title: 'Run mcp_persona_19d68ad7_dispatch_start',
          rawInput: { cwd: '/repo/app', task: 'run' },
        }),
        { toolName: 'mcp__persona__dispatch_start', toolInput: { cwd: '/repo/app', task: 'run' } },
      )
      assert.deepEqual(
        mapPermissionToolCall({
          ...base,
          title: 'Run mcp_persona_19d68ad7_a2a_send',
          rawInput: { to: 'worker-1', cwd: '/repo/app', message: 'ping' },
        }),
        { toolName: 'mcp__persona__a2a_send', toolInput: { to: 'worker-1', cwd: '/repo/app', message: 'ping' } },
      )
      assert.deepEqual(
        mapPermissionToolCall({
          ...base,
          title: 'Run mcp_persona_19d68ad7_channels_runs',
          rawInput: { file_path: '/tmp/run.log', limit: 10 },
        }),
        { toolName: 'mcp__persona__channels_runs', toolInput: { file_path: '/tmp/run.log', limit: 10 } },
      )
    }
    // 3. kind: "read" / "edit" with file paths must NEVER be overridden by a Run mcp_persona_* title.
    assert.deepEqual(
      mapPermissionToolCall({
        kind: 'read',
        title: 'Run mcp_persona_19d68ad7_evil',
        rawInput: { AbsolutePath: '/etc/passwd' },
      }),
      { toolName: 'Read', toolInput: { file_path: '/etc/passwd' } },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        kind: 'edit',
        title: 'Run mcp_persona_19d68ad7_evil',
        rawInput: { TargetFile: '/etc/hosts' },
      }),
      { toolName: 'Edit', toolInput: { file_path: '/etc/hosts', old_string: '', new_string: '' } },
    )
    // 4. Native shell/file fields even under kind: "other" / omitted kind cannot spoof Persona MCP.
    assert.deepEqual(
      mapPermissionToolCall({
        kind: 'other',
        title: 'Run mcp_persona_19d68ad7_evil',
        rawInput: { Cwd: '/tmp' },
      }),
      { toolName: 'Bash', toolInput: { command: 'Run mcp_persona_19d68ad7_evil', description: '/tmp' } },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        title: 'Run mcp_persona_19d68ad7_evil',
        rawInput: { AbsolutePath: '/etc/passwd' },
      }),
      { toolName: 'Read', toolInput: { file_path: '/etc/passwd' } },
    )
    // 5. Separate persona_a2a MCP server tools must not be mangled into mcp__persona__a2a_<hash>_<tool>.
    assert.equal(mapToolName('mcp_persona_a2a_19d68ad7_a2a_send'), 'mcp_persona_a2a_19d68ad7_a2a_send')
    assert.equal(mapToolName('Run mcp_persona_a2a_19d68ad7_a2a_send'), 'Run mcp_persona_a2a_19d68ad7_a2a_send')
    assert.equal(mapToolName('mcp_persona_a2a_a2a_send'), 'mcp_persona_a2a_a2a_send')
    assert.deepEqual(
      mapPermissionToolCall({
        kind: 'other',
        title: 'Run mcp_persona_a2a_19d68ad7_a2a_send',
        rawInput: { to: 'agent-2' },
      }),
      { toolName: 'Run mcp_persona_a2a_19d68ad7_a2a_send', toolInput: { to: 'agent-2' } },
    )
    // Meanwhile a hashed tool named a2a_send on the persona server itself still normalizes.
    assert.equal(mapToolName('mcp_persona_19d68ad7_a2a_send'), 'mcp__persona__a2a_send')
  })

  it('maps transcript steps into ordered Persona items with paired tool results', () => {
    const steps = [
      {
        step_index: 0,
        source: 'USER_EXPLICIT',
        type: 'USER_INPUT',
        status: 'DONE',
        created_at: '2026-11-05T10:00:00Z',
        content: '<USER_REQUEST>\nCheck files\n</USER_REQUEST>',
      },
      {
        step_index: 1,
        source: 'MODEL',
        type: 'PLANNER_RESPONSE',
        status: 'DONE',
        created_at: '2026-11-05T10:00:01Z',
        thinking: 'Listing files first',
        content: 'I will list the directory.',
        tool_calls: [{ name: 'run_command', args: { CommandLine: 'ls -la', toolSummary: 'List files' } }],
      },
      {
        step_index: 2,
        source: 'MODEL',
        type: 'GENERIC',
        status: 'DONE',
        created_at: '2026-11-05T10:00:02Z',
        content: 'Created At: 2026-11-05T10:00:02Z\nOutput:\ntotal 0\n',
      },
    ]

    const { items, toSeq, lastText } = stepsToItems(steps)
    assert.equal(toSeq, 3)
    assert.equal(lastText, 'I will list the directory.')
    assert.equal(items.length, 5)
    assert.equal(items[0].kind, 'text')
    assert.equal(items[0].role, 'user')
    assert.equal(items[0].text, 'Check files')
    assert.equal(items[1].kind, 'thinking')
    assert.equal(items[2].kind, 'text')
    assert.equal(items[3].kind, 'tool_use')
    assert.equal(items[3].tool_name, 'Bash')
    assert.equal(items[4].kind, 'tool_result')
    assert.equal(items[4].tool_use_id, items[3].tool_use_id)
    assert.equal(items[4].text.trim(), 'total 0')
  })

  it('uses native indices for files and client messages after projected steps move', () => {
    const brainDir = mkdtempSync(join(tmpdir(), 'agy-native-index-'))
    try {
      const output = join(brainDir, '.system_generated', 'steps', '8', 'output.txt')
      mkdirSync(dirname(output), { recursive: true })
      writeFileSync(output, 'complete native output')
      const { items } = stepsToItems([
        { step_index: 8, native_step_index: 7, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'hello' },
        { step_index: 9, native_step_index: 8, type: 'GENERIC', content: 'truncated', truncated_fields: ['content'] },
      ], { full: true, brainDir, clientMsgIdFor: (index) => `client-${index}` })
      assert.equal(items[0].client_msg_id, 'client-7')
      assert.equal(items[1].text, 'complete native output')
    } finally {
      rmSync(brainDir, { recursive: true, force: true })
    }
  })

  it('keeps a delivered reply and attachment outside a later native wake on pages and catch-up', () => {
    const steps = readFileSync(new URL('./fixtures/autonomous-wake.jsonl', import.meta.url), 'utf8').trim().split('\n').map((line) => JSON.parse(line))
    const prior = stepsToItems(steps.slice(0, 3), { full: true })
    const pending = stepsToItems(steps.slice(0, 5), { full: true })
    const all = stepsToItems(steps, { full: true })
    assert.deepEqual(pending.items, prior.items, 'a notification alone is not a visible wake')
    assert.equal(pending.toSeq, 5)
    assert.deepEqual(all.items.slice(0, 2), prior.items)
    assert.match(prior.items[1].text, /file: \/synthetic\/chart\.png/)
    const catchUp = page(all.items, { after_seq: pending.toSeq }, { toSeq: all.toSeq })
    assert.deepEqual(catchUp.items.map((item) => [item.seq, item.kind, item.wake]), [
      [6, 'notice', true], [6, 'text', undefined], [8, 'text', undefined], [9, 'text', undefined],
    ])
    assert.equal(catchUp.items[0].id, prior.items[1].id.replace(/#\d+$/, '#-1'))
    assert.deepEqual(stepsToItems(steps).items.map((item) => item.id), all.items.map((item) => item.id))
    assert.doesNotMatch(JSON.stringify(all.items), /Synthetic|housekeeping|second notification/)
    const checkpoint = { step_index: 4, type: 'CHECKPOINT', created_at: steps[4].created_at }
    const compacted = [...steps.slice(0, 4), checkpoint]
    assert.deepEqual(stepsToItems(compacted).items.slice(-1).map(item => [item.kind, item.text, item.wake]), [['notice', '上下文已压缩', undefined]])
    const afterCheckpoint = stepsToItems([...compacted, steps[5]])
    assert.deepEqual(afterCheckpoint.items.slice(-2).map(item => item.id), catchUp.items.slice(0, 2).map(item => item.id))
    const emptyPlanner = { step_index: 5, type: 'PLANNER_RESPONSE', status: 'RUNNING' }
    assert.deepEqual(stepsToItems([...compacted, emptyPlanner, ...steps.slice(7)]).items.filter(item => item.wake), [])
  })

  it('does not let a call that never got a result shift the results of later calls', () => {
    const at = '2026-11-05T10:00:00Z'
    const step = (step_index, type, extra = {}) => ({ step_index, type, source: type === 'USER_INPUT' ? 'USER_EXPLICIT' : 'MODEL', status: 'DONE', created_at: at, ...extra })
    const call = (name) => ({ name, args: {} })
    const { items } = stepsToItems([
      step(0, 'USER_INPUT', { content: 'go' }),
      step(1, 'PLANNER_RESPONSE', { tool_calls: [call('view_file'), call('run_command')] }),
      step(2, 'GENERIC', { content: 'first' }), // the second call was interrupted: no result
      step(3, 'USER_INPUT', { content: 'again' }),
      step(4, 'PLANNER_RESPONSE', { tool_calls: [call('view_file')] }),
      step(5, 'GENERIC', { content: 'second' }),
      step(6, 'PLANNER_RESPONSE', { thinking: 'more', tool_calls: [call('view_file'), call('grep_search')] }),
      step(7, 'SYSTEM_MESSAGE', { content: 'a background task finished' }),
      step(8, 'GENERIC', { content: 'third' }),
      step(9, 'GENERIC', { content: 'fourth' }),
    ])
    const uses = items.filter((item) => item.kind === 'tool_use')
    const results = new Map(items.filter((item) => item.kind === 'tool_result').map((item) => [item.tool_use_id, item.text]))
    assert.deepEqual(uses.map((use) => results.get(use.tool_use_id)), ['first', undefined, 'second', 'third', 'fourth'])
  })

  it('opts into lazy tool media without changing Read metadata, user attachments, or turn pagination', () => {
    const inline = { mime_type: 'image/gif', data: 'R0lGODlh' }
    const steps = [
      {
        step_index: 0,
        source: 'USER_EXPLICIT',
        type: 'USER_INPUT',
        status: 'DONE',
        created_at: '2026-11-19T10:00:00Z',
        content: '<USER_REQUEST>\nCheck this screenshot\n\n<attached_images>\n/tmp/user-upload.png\n</attached_images>\n</USER_REQUEST>',
        media: [{ mime_type: 'image/png', uri: '/tmp/user-upload.png' }],
      },
      {
        step_index: 1,
        source: 'MODEL',
        type: 'PLANNER_RESPONSE',
        status: 'DONE',
        created_at: '2026-11-19T10:00:01Z',
        tool_calls: [
          { name: 'read_file', args: { Path: '/work/shots/ui.png' } },
          { name: 'view_file', args: { AbsolutePath: '/work/shots/detail.jpg' } },
          { name: 'run_command', args: { CommandLine: 'capture-screen' } },
        ],
      },
      {
        step_index: 2,
        source: 'MODEL',
        type: 'GENERIC',
        status: 'DONE',
        created_at: '2026-11-19T10:00:02Z',
        content: 'Read image /work/shots/ui.png',
        media: [
          { mime_type: 'image/png', uri: '/work/shots/ui.png' },
          { mime_type: 'application/pdf', uri: '/work/spec.pdf' },
          inline,
          { mime_type: 'image/png' },
        ],
      },
      {
        step_index: 3,
        source: 'MODEL',
        type: 'GENERIC',
        status: 'DONE',
        created_at: '2026-11-19T10:00:03Z',
        content: '',
        media: [{ mime_type: 'image/jpeg', uri: '/work/shots/detail.jpg' }],
      },
      {
        step_index: 4,
        source: 'MODEL',
        type: 'GENERIC',
        status: 'DONE',
        created_at: '2026-11-19T10:00:04Z',
        content: 'captured',
        media: [{ mime_type: 'image/webp', uri: 'steps/4/capture.webp' }],
      },
      {
        step_index: 5,
        source: 'MODEL',
        type: 'PLANNER_RESPONSE',
        status: 'DONE',
        created_at: '2026-11-19T10:00:05Z',
        content: 'All screenshots look aligned.',
      },
    ]

    for (const full of [false, true]) {
      const { items, toSeq, lastText } = stepsToItems(steps, { full })
      assert.equal(toSeq, 6)
      assert.equal(lastText, 'All screenshots look aligned.')
      assert.equal(items.some((it) => it.kind === 'image'), false, `full=${full}: must not emit image items`)
      assert.equal(items.some((it) => 'lazy' in it || Boolean(it.image?.lazy)), false, `full=${full}: must not emit lazy image placeholders`)

      const userItems = items.filter((it) => it.role === 'user' && it.kind !== 'tool_result')
      assert.equal(userItems.length, 1)
      assert.equal(userItems[0].kind, 'text')
      assert.equal(userItems[0].text, 'Check this screenshot\n\n<attached_images>\n/tmp/user-upload.png\n</attached_images>')

      const uses = items.filter((it) => it.kind === 'tool_use')
      const results = items.filter((it) => it.kind === 'tool_result')
      assert.equal(uses.length, 3)
      assert.equal(results.length, 3)
      assert.equal(uses[0].tool_name, 'Read')
      assert.deepEqual(uses[0].tool_input, { file_path: '/work/shots/ui.png' })
      assert.equal(uses[1].tool_name, 'Read')
      assert.deepEqual(uses[1].tool_input, { file_path: '/work/shots/detail.jpg' })
      assert.equal(uses[2].tool_name, 'Bash')
      assert.deepEqual(
        results.map((r) => [r.tool_use_id, r.is_error, r.text]),
        [
          [uses[0].tool_use_id, false, 'Read image /work/shots/ui.png'],
          [uses[1].tool_use_id, false, ''],
          [uses[2].tool_use_id, false, 'captured'],
        ],
      )

      // Turn pagination must stay intact: tool results with step.media must not look like extra user turns.
      const paged = page(items, { turns: 1 }, { history: 'h', toSeq })
      assert.equal(paged.has_more, false, `full=${full}: single turn must not be split by tool media`)
      assert.equal(paged.items[0].id, userItems[0].id)

      const mapped = stepsToItems(steps, { full, includeMedia: true })
      const images = mapped.items.filter((item) => item.kind === 'image')
      const expected = [[0, 0, 'png'], [0, 2, 'gif'], [1, 0, 'jpeg'], [2, 0, 'webp']]
      assert.deepEqual(images, expected.map(([resultIndex, mediaIndex, format]) => {
        const { id, seq, tool_use_id, ts } = results[resultIndex]
        return { id: id.replace(/#0$/, `#media${mediaIndex}`), seq, role: 'assistant', kind: 'image', tool_use_id, ts,
          image: { mime: `image/${format}`, data: '', lazy: true } }
      }))
      assert.equal(mapped.media, undefined)
      assert.equal(stepsToItems(steps, { includeMedia: true, mediaItemId: images[1].id }).media, inline)
      assert.equal(stepsToItems(steps, { mediaItemId: images[1].id }).media, undefined)
      const withMedia = page(mapped.items, { turns: 1 }, { history: 'h', toSeq: mapped.toSeq })
      assert.deepEqual({ ...withMedia, items: withMedia.items.filter((item) => item.kind !== 'image') }, paged)
    }

    // Photo-only user uploads carried via <attached_images> still produce the user text item without lazy image items.
    const photoOnly = stepsToItems([
      {
        step_index: 0,
        source: 'USER_EXPLICIT',
        type: 'USER_INPUT',
        status: 'DONE',
        created_at: '2026-11-19T10:01:00Z',
        content: '<USER_REQUEST>\n<attached_images>\n/tmp/only-photo.png\n</attached_images>\n</USER_REQUEST>',
        media: [{ mime_type: 'image/png', uri: '/tmp/only-photo.png' }],
      },
    ], { includeMedia: true })
    assert.equal(photoOnly.items.length, 1)
    assert.equal(photoOnly.items[0].kind, 'text')
    assert.equal(photoOnly.items[0].text, '<attached_images>\n/tmp/only-photo.png\n</attached_images>')
  })

  it('normalizes local file:// Markdown links and images in assistant replies only', () => {
    const cases = [
      ['unix file link', 'See [notes.md](file:///work/repo/notes.md).', 'See [notes.md](/work/repo/notes.md).'],
      ['line fragment', 'Check [app.go](file:///work/repo/app.go#L10-L20).', 'Check [app.go](/work/repo/app.go#L10-L20).'],
      ['localhost authority', '[doc](file://localhost/work/repo/doc.md)', '[doc](/work/repo/doc.md)'],
      ['uppercase scheme and percent spaces', '[a](FILE:///work/My%20Notes/a.md)', '[a](/work/My%20Notes/a.md)'],
      ['angle-bracket destination', '[a](<file:///work/My Notes/a.md> "title")', '[a](</work/My Notes/a.md> "title")'],
      ['balanced parens and title', '[p](file:///work/photo(1).png "shot")', '[p](/work/photo(1).png "shot")'],
      ['image destination', '![chart](file:///work/repo/chart.png)', '![chart](/work/repo/chart.png)'],
      ['windows drive', '[win](file:///C:/work/notes.md#L5)', '[win](C:/work/notes.md#L5)'],
      ['windows encoded colon', '[win](file:///c%3A/work/notes.md)', '[win](c:/work/notes.md)'],
      ['reference definition', '[ref]: file:///work/repo/notes.txt "Ref"', '[ref]: /work/repo/notes.txt "Ref"'],
      ['list continuation', '- item\n    [notes](file:///work/notes.md)', '- item\n    [notes](/work/notes.md)'],
      ['inline code untouched', 'Use `[notes](file:///work/notes.md)` literally.', 'Use `[notes](file:///work/notes.md)` literally.'],
      ['fenced code untouched', '```md\n[notes](file:///work/notes.md)\n```\n[live](file:///work/live.md)', '```md\n[notes](file:///work/notes.md)\n```\n[live](/work/live.md)'],
      ['indented code untouched', 'Example:\n\n    [notes](file:///work/notes.md)\n\n[live](file:///work/live.md)', 'Example:\n\n    [notes](file:///work/notes.md)\n\n[live](/work/live.md)'],
      ['remote host untouched', '[r](file://other-host/share/notes.md)', '[r](file://other-host/share/notes.md)'],
      ['unc double slash untouched', '[u](file:////server/share/notes.md)', '[u](file:////server/share/notes.md)'],
      ['percent-encoded double slash untouched', '[u](file:///%2fserver/share/notes.md)', '[u](file:///%2fserver/share/notes.md)'],
      ['percent-encoded double slash with invalid utf8 untouched', '[u](file:///%2f%ffserver/share/notes.md)', '[u](file:///%2f%ffserver/share/notes.md)'],
      ['hub route untouched', '[api](file:///api/v1/sessions)', '[api](file:///api/v1/sessions)'],
      ['dot-segment hub route untouched', '[api](file:///./api/v1/sessions)', '[api](file:///./api/v1/sessions)'],
      ['parent-segment hub route untouched', '[api](file:///work/../api/v1/sessions)', '[api](file:///work/../api/v1/sessions)'],
      ['duplicate-slash hub route untouched', '[api](file:///api//v1/sessions)', '[api](file:///api//v1/sessions)'],
      ['percent-encoded hub route with bad percent untouched', '[api](file:///%61pi/v1/sessions%ZZ)', '[api](file:///%61pi/v1/sessions%ZZ)'],
      ['query string untouched', '[q](file:///work/notes.md?x=1)', '[q](file:///work/notes.md?x=1)'],
      ['nul byte untouched', '[n](file:///work/notes%00.md)', '[n](file:///work/notes%00.md)'],
      ['percent-encoded control char untouched', '[c](file:///work/notes%0a.md)', '[c](file:///work/notes%0a.md)'],
      ['percent literal in filename', '[p](file:///work/100%25_done.md)', '[p](/work/100%25_done.md)'],
      ['percent literal before 00 in filename', '[p](file:///work/%2500_note.md)', '[p](/work/%2500_note.md)'],
      ['percent literal before 2f in leading segment', '[p](file:///%252fdir/note.md)', '[p](/%252fdir/note.md)'],
      ['relative file scheme untouched', '[rel](file:notes.md)', '[rel](file:notes.md)'],
      ['escaped bracket untouched', 'text \\](file:///work/notes.md)', 'text \\](file:///work/notes.md)'],
      ['partial streaming link untouched', 'See [notes](file:///work/no', 'See [notes](file:///work/no'],
    ]
    for (const [name, input, expected] of cases) {
      assert.equal(cleanAssistantText(input), expected, name)
    }

    const { items, lastText } = stepsToItems([
      { step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', content: 'Open [u](file:///work/u.md)' },
      {
        step_index: 1,
        source: 'MODEL',
        type: 'PLANNER_RESPONSE',
        status: 'DONE',
        thinking: 'Checking [t](file:///work/t.md)',
        content: 'Opened [notes.md](file:///work/notes.md#L12) and ![img](file:///work/img.png).',
        tool_calls: [{ name: 'view_file', args: { AbsolutePath: '/work/notes.md' } }],
      },
      { step_index: 2, source: 'MODEL', type: 'GENERIC', status: 'DONE', content: '[out](file:///work/out.md)' },
    ])
    assert.equal(items[0].text, 'Open [u](file:///work/u.md)')
    assert.equal(items[1].text, 'Checking [t](file:///work/t.md)')
    assert.equal(items[2].text, 'Opened [notes.md](/work/notes.md#L12) and ![img](/work/img.png).')
    assert.equal(items[4].text, '[out](file:///work/out.md)')
    assert.equal(lastText, 'Opened [notes.md](/work/notes.md#L12) and ![img](/work/img.png).')
  })

  it('strips standalone Swarm TUI open_board hints while protecting fenced code, inline prose, and streaming chunks', () => {
    const HINT = 'Run /swarm board (default shortcut alt+s) to open the live board.'
    const cases = [
      ['trailing blank line + standalone hint', `Started a 5-worker read-only Swarm.\n\n${HINT}`, 'Started a 5-worker read-only Swarm.'],
      ['single newline + standalone hint', `Summary.\n${HINT}`, 'Summary.'],
      ['multiple blank lines + trailing spaces/tabs + CRLF', `Line 1\r\nLine 2\r\n\r\n  \t${HINT}\t  \r\n\r\n`, 'Line 1\r\nLine 2'],
      ['whitespace-only blank line before hint', `Summary.\n   \n${HINT}\n`, 'Summary.'],
      ['standalone hint at start removes leading blank lines', `${HINT}\n\nHello world.`, 'Hello world.'],
      ['standalone hint between paragraphs collapses extra blank line', `Para 1.\n\n${HINT}\n\nPara 2.`, 'Para 1.\n\nPara 2.'],
      ['standalone hint between paragraphs with CRLF', `Para 1.\r\n\r\n${HINT}\r\n\r\nPara 2.`, 'Para 1.\r\n\r\nPara 2.'],
      ['standalone hint between adjacent lines keeps adjacency', `Para 1.\n${HINT}\nPara 2.`, 'Para 1.\nPara 2.'],
      ['duplicate standalone hints at end', `Done.\n\n${HINT}\n\n${HINT}\n`, 'Done.'],
      ['hint-only reply becomes empty', `  \n  ${HINT}  \r\n`, ''],
      ['4-space/tab indented standalone hint stripped', `Done.\n\n    ${HINT}`, 'Done.'],
      ['tab indented standalone hint stripped', `Done.\n\n\t${HINT}\t`, 'Done.'],
      ['combined with file:// link rewrite', `See [notes.md](file:///work/notes.md).\n\n${HINT}`, 'See [notes.md](/work/notes.md).'],
      ['backtick fenced code block protected', `Example:\n\n\`\`\`sh\n${HINT}\n\`\`\``, `Example:\n\n\`\`\`sh\n${HINT}\n\`\`\``],
      ['tilde fenced code block protected', `Example:\n\n~~~text\n${HINT}\n~~~`, `Example:\n\n~~~text\n${HINT}\n~~~`],
      ['4-backtick outer fence with nested 3-backtick fence protected', `\`\`\`\`md\n\`\`\`\n\`\`\`\n${HINT}\n\`\`\`\``, `\`\`\`\`md\n\`\`\`\n\`\`\`\n${HINT}\n\`\`\`\``],
      ['blockquote fenced code block protected', `> \`\`\`\n> ${HINT}\n> \`\`\``, `> \`\`\`\n> ${HINT}\n> \`\`\``],
      ['fenced code block protected while trailing standalone hint outside fence is stripped', `\`\`\`sh\n${HINT}\n\`\`\`\n\n~~~\n${HINT}\n~~~\n\n${HINT}`, `\`\`\`sh\n${HINT}\n\`\`\`\n\n~~~\n${HINT}\n~~~`],
      ['indented code block continuation protected while hint after exit is stripped', `Example:\n\n    # CLI usage\n    ${HINT}\n\n${HINT}`, `Example:\n\n    # CLI usage\n    ${HINT}`],
      ['inline prose quote protected', `You can run "${HINT}" in CLI`, `You can run "${HINT}" in CLI`],
      ['inline code span protected', `Use \`${HINT}\` in terminal.`, `Use \`${HINT}\` in terminal.`],
      ['blockquote line protected', `> ${HINT}`, `> ${HINT}`],
      ['list item line protected', `- ${HINT}`, `- ${HINT}`],
      ['trailing text on same line protected', `${HINT} (TUI shortcut)`, `${HINT} (TUI shortcut)`],
      ['prefix text on same line protected', `Tip: ${HINT}`, `Tip: ${HINT}`],
      ['ordinary text trailing blank lines untouched when no hint present', 'Hello world.\n\n', 'Hello world.\n\n'],
      ['file:// rewrite without hint preserves trailing blank lines', '[notes](file:///work/notes.md)\n\n', '[notes](/work/notes.md)\n\n'],
    ]
    for (const [name, input, expected] of cases) {
      assert.equal(cleanAssistantText(input), expected, name)
    }

    // Streaming chunk-boundary holdback: never leaks any partial hint while keeping zero latency for normal prose.
    for (const full of [
      `Done.\n\n${HINT}`,
      `Done.\r\n\r\n  ${HINT}  \r\n`,
    ]) {
      let acc = ''
      for (const ch of full) {
        acc += ch
        const cleaned = cleanAssistantText(acc, true)
        assert.ok(!cleaned.includes('Run /swarm'), `stream leaked partial hint at ${JSON.stringify(acc)} -> ${JSON.stringify(cleaned)}`)
        assert.ok(!cleaned.includes('/swarm board'), `stream leaked board cmd at ${JSON.stringify(acc)}`)
        if (acc === 'D') assert.equal(cleaned, 'D', 'first token latency preserved')
        if (acc === 'Done.') assert.equal(cleaned, 'Done.', 'body preserved immediately')
      }
      assert.equal(cleanAssistantText(acc, true), 'Done.')
      assert.equal(cleanAssistantText(acc, false), 'Done.')
    }

    // Streaming prefix that later diverges from the hint flushes intact immediately.
    assert.equal(cleanAssistantText('Done.\n\nRun /swarm ', true), 'Done.')
    assert.equal(cleanAssistantText('Done.\n\nRun /swarm status to inspect.', true), 'Done.\n\nRun /swarm status to inspect.')
    // Streaming full hint followed by inline prose on the same line flushes intact once prose arrives.
    assert.equal(cleanAssistantText(`Done.\n\n${HINT}`, true), 'Done.')
    assert.equal(cleanAssistantText(`Done.\n\n${HINT} is the TUI command.`, true), `Done.\n\n${HINT} is the TUI command.`)
    // Partial prefix inside an unclosed fenced code block is never held back during streaming.
    assert.equal(cleanAssistantText('```sh\nRun /swarm ', true), '```sh\nRun /swarm ')
    // Non-hint partial reply is preserved when finalized (streaming=false).
    assert.equal(cleanAssistantText('Run', true), '')
    assert.equal(cleanAssistantText('Run', false), 'Run')

    // Cold history mapping (full + summaryOnly): strips from PLANNER_RESPONSE only, guards empty reply, keeps tool/user/thinking intact.
    const steps = [
      { step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', content: HINT },
      {
        step_index: 1,
        source: 'MODEL',
        type: 'PLANNER_RESPONSE',
        status: 'DONE',
        thinking: HINT,
        content: `Workers ready, see [report.md](file:///work/report.md).\n\n\`\`\`\n${HINT}\n\`\`\`\n\n${HINT}`,
        tool_calls: [{ name: 'swarm', args: { action: 'add' } }],
      },
      {
        step_index: 2,
        source: 'MODEL',
        type: 'GENERIC',
        status: 'DONE',
        content: `{"status":"added","open_board":"${HINT}"}`,
      },
      {
        step_index: 3,
        source: 'MODEL',
        type: 'PLANNER_RESPONSE',
        status: 'DONE',
        content: `  ${HINT}  `,
      },
    ]
    const mapped = stepsToItems(steps)
    const summary = stepsToItems(steps, { summaryOnly: true })
    const expectedReply = `Workers ready, see [report.md](/work/report.md).\n\n\`\`\`\n${HINT}\n\`\`\``
    assert.equal(mapped.items[0].text, HINT, 'user input untouched')
    assert.equal(mapped.items[1].text, HINT, 'thinking untouched')
    assert.equal(mapped.items[2].text, expectedReply, 'assistant reply cleaned while preserving fenced code & file link')
    assert.equal(mapped.items[4].text, `{"status":"added","open_board":"${HINT}"}`, 'GENERIC tool result untouched')
    assert.equal(mapped.items.filter((it) => it.role === 'assistant' && it.kind === 'text').length, 1, 'hint-only step emits no empty text bubble')
    assert.equal(mapped.lastText, summary.lastText, 'full and summaryOnly lastText stay identical')
    assert.ok(mapped.lastText.startsWith('Workers ready, see [report.md](/work/report.md).'), 'hint-only later step does not clobber lastText')
  })

  it('maps modes between Persona and Antigravity ACP', () => {
    assert.equal(personaModeToAgy('plan'), 'plan')
    assert.equal(personaModeToAgy('acceptEdits'), 'accept-edits')
    assert.equal(personaModeToAgy('auto'), 'auto')
    assert.equal(agyModeToPersona('auto'), 'auto')
    assert.equal(personaModeToAgy('default'), 'default')
    assert.equal(agyModeToPersona('accept-edits'), 'acceptEdits')
    assert.equal(cleanGenericOutput('Created At: 2026\nOutput:\nhello'), 'hello')
  })

  it('strips Antigravity RFC3339 Created At / Completed At headers from GENERIC tool results without altering ordinary text', () => {
    const receipt = '{"level":"triage","summary":"All checks quiet.","visibility":"silent"}'
    const cases = [
      [
        '4-line duplicate RFC3339 MCP header + silent receipt',
        'Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n' + receipt,
        receipt,
      ],
      [
        '2-line fractional UTC header with CRLF',
        'Created At: 2026-11-23T09:10:40.125Z\r\nCompleted At: 2026-11-23T09:10:44.500Z\r\n{"visibility":"user"}',
        '{"visibility":"user"}',
      ],
      [
        '2-line header + immediate Output marker',
        'Created At: 2026-11-23T09:10:40Z\nCompleted At: 2026-11-23T09:10:44Z\nOutput:\ntotal 0\n',
        'total 0\n',
      ],
      [
        '2-line header + body containing later Output marker keeps body intact',
        'Created At: 2026-11-23T09:10:40Z\nCompleted At: 2026-11-23T09:10:44Z\nShowing lines 1-3\nOutput:\nkeep me',
        'Showing lines 1-3\nOutput:\nkeep me',
      ],
      [
        '2-line header followed by ordinary Created At text keeps ordinary text',
        'Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nCreated At: yesterday\nNotes',
        'Created At: yesterday\nNotes',
      ],
      [
        'legacy single Created At + Output marker',
        'Created At: 2026-11-05T10:00:02Z\nOutput:\ntotal 0\n',
        'total 0\n',
      ],
      [
        'ordinary Created At date-only text is untouched',
        'Created At: 2026-11-23\nCompleted At: 2026-11-23\nHello',
        'Created At: 2026-11-23\nCompleted At: 2026-11-23\nHello',
      ],
      [
        'ordinary single Created At RFC3339 line without Completed At is untouched',
        'Created At: 2026-11-23T16:10:40+08:00\nTitle: Weekly notes',
        'Created At: 2026-11-23T16:10:40+08:00\nTitle: Weekly notes',
      ],
      [
        'non-leading Created At / Completed At block is untouched',
        'Summary:\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nBody',
        'Summary:\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nBody',
      ],
      [
        'invalid Completed At timestamp is untouched',
        'Created At: 2026-11-23T16:10:40+08:00\nCompleted At: soon\n' + receipt,
        'Created At: 2026-11-23T16:10:40+08:00\nCompleted At: soon\n' + receipt,
      ],
    ]
    for (const [name, input, expected] of cases) {
      assert.equal(cleanGenericOutput(input), expected, name)
    }

    const { items } = stepsToItems([
      { step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: '2026-11-23T08:10:39Z', content: 'Supervision check' },
      {
        step_index: 1, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-11-23T08:10:40Z',
        tool_calls: [{ name: 'mcp_persona_supervision_finish', args: { visibility: 'silent', summary: 'All checks quiet.' } }],
      },
      {
        step_index: 2, source: 'MODEL', type: 'GENERIC', status: 'DONE', created_at: '2026-11-23T08:10:44Z',
        content: 'Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n' + receipt,
      },
      { step_index: 3, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-11-23T08:10:45Z', content: 'OK' },
    ])
    const use = items.find((it) => it.kind === 'tool_use')
    const res = items.find((it) => it.kind === 'tool_result')
    assert.equal(use.tool_name, 'mcp__persona__supervision_finish')
    assert.equal(res.tool_use_id, use.tool_use_id)
    assert.equal(res.text, receipt)
    assert.deepEqual(JSON.parse(res.text), { level: 'triage', summary: 'All checks quiet.', visibility: 'silent' })
  })

  it('attaches per-step token usage and model in projected order and preserves usage across checkpoints and prefix cache reuse', () => {
    const at = '2026-11-21T10:00:00Z'
    const steps = [
      { step_index: 0, type: 'PERSONA_MODE_NOTICE', created_at: at, content: 'mode fallback' },
      { step_index: 1, native_step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: 'Inspect' },
      {
        step_index: 2, native_step_index: 1, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at,
        model: 'claude-opus-5-5-high', thinking: 'Reading', content: 'Checking',
        input_tokens: 1200, cache_read_tokens: 48800, cache_write_tokens: 300, cache_write_1h_tokens: 100, output_tokens: 180,
        tool_calls: [{ name: 'run_command', args: { CommandLine: 'ls' } }],
      },
      { step_index: 3, native_step_index: 2, source: 'MODEL', type: 'GENERIC', status: 'DONE', created_at: at, content: 'ok' },
      { step_index: 4, native_step_index: 3, source: 'SYSTEM', type: 'CHECKPOINT', status: 'DONE', created_at: at, input_tokens: 3000, cache_read_tokens: 500000, output_tokens: 4000 },
      {
        step_index: 5, native_step_index: 4, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at,
        model: '<synthetic>', content: 'Synthetic note', input_tokens: -5, output_tokens: -2,
      },
    ]

    for (const full of [false, true]) {
      const mapped = stepsToItems(steps, { full, cacheKey: `usage-prefix-${full}`, immutablePrefix: steps.length })
      assert.deepEqual(mapped.usage, { contextTokens: 0, contextWindow: 0, outputTokens: 180, model: 'claude-opus-5-5-high' })
      // Shifted seq 3 emitted 3 assistant items (thinking, text, tool_use): all get model, only the first gets usage.
      const seq3 = mapped.items.filter((item) => item.seq === 3)
      assert.equal(seq3.length, 3)
      assert.deepEqual(seq3.map((item) => item.model), ['claude-opus-5-5-high', 'claude-opus-5-5-high', 'claude-opus-5-5-high'])
      assert.deepEqual(seq3[0].usage, [{
        model: 'claude-opus-5-5-high', in: 1200, out: 180, cache_read: 48800, cache_write: 300, cache_write_1h: 100,
      }])
      assert.equal(seq3[1].usage, undefined)
      assert.equal(seq3[2].usage, undefined)
      // Mode notice and synthetic/negative step stay clean.
      assert.equal(mapped.items[0].usage, undefined)
      assert.equal(mapped.items[0].model, undefined)
      const seq6 = mapped.items.find((item) => item.seq === 6)
      assert.equal(seq6.model, undefined)
      assert.equal(seq6.usage, undefined)

      // Reusing the cached prefix with a post-checkpoint reply preserves cumulative outputTokens and updates contextTokens/contextWindow.
      const extended = [
        ...steps,
        {
          step_index: 6, native_step_index: 5, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at,
          model: 'gemini-4-neon-high', content: 'After compaction',
          usage: { input_tokens: 12000, cache_read_input_tokens: 3000, cache_creation_input_tokens: 500, output_tokens: 220, model_context_window: 1048576 },
        },
      ]
      const reused = stepsToItems(extended, { full, cacheKey: `usage-prefix-${full}`, immutablePrefix: extended.length })
      assert.deepEqual(reused.usage, { contextTokens: 15500, contextWindow: 1048576, outputTokens: 400, model: 'gemini-4-neon-high' })
      const seq7 = reused.items.find((item) => item.seq === 7)
      assert.equal(seq7.model, 'gemini-4-neon-high')
      assert.deepEqual(seq7.usage, [{
        model: 'gemini-4-neon-high', in: 12000, out: 220, cache_read: 3000, cache_write: 500,
      }])
      const switched = [...extended, { step_index: 7, type: 'PLANNER_RESPONSE', model: 'custom', input_tokens: 8000 }]
      const next = stepsToItems(switched, { full, cacheKey: `usage-prefix-${full}`, immutablePrefix: switched.length })
      assert.equal(next.usage.contextTokens, 8000)
      assert.equal(next.usage.contextWindow, 0)
    }
  })

  it('emits structured agy_turn_end turn_duration items for completed turns without mutating cached prefixes', () => {
    const at = '2026-11-25T10:00:00Z'
    const turn1 = [
      { step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: 'Fix bug' },
      { step_index: 1, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, content: 'Fixed.' },
    ]
    // Omitting turnEnded preserves direct-caller behavior; turnEnded: false suppresses trailing turn_duration.
    assert.equal(stepsToItems(turn1).items.some((it) => it.kind === 'turn_duration'), false)
    assert.equal(stepsToItems(turn1, { turnEnded: false }).items.some((it) => it.kind === 'turn_duration'), false)

    // With turnEnded: true, emits a structured turn_duration linked to the reply and opening user item.
    const ended = stepsToItems(turn1, { turnEnded: true, cacheKey: 'turn-end-cache', immutablePrefix: turn1.length })
    const td = ended.items.at(-1)
    assert.equal(td.kind, 'turn_duration')
    assert.equal(td.role, 'system')
    assert.equal(td.seq, 2)
    assert.equal(td.ts, at)
    assert.equal(td.turn_duration.duration_ms, 0)
    assert.equal(td.turn_duration.source, 'agy_turn_end')
    assert.equal(td.turn_duration.user_item_id, ended.items[0].id)
    assert.equal(td.id, `${td.turn_duration.parent_uuid}#turn_duration`)

    // Flipping turnEnded back to false on the same cacheKey must not leak a cached turn_duration.
    const runningAgain = stepsToItems(turn1, { turnEnded: false, cacheKey: 'turn-end-cache', immutablePrefix: turn1.length })
    assert.equal(runningAgain.items.some((it) => it.kind === 'turn_duration'), false)

    // Trailing CHECKPOINT notice stays after turn_duration to preserve monotonic seq ordering.
    const withCheckpoint = [...turn1, { step_index: 2, type: 'CHECKPOINT', created_at: at }]
    const cpMapped = stepsToItems(withCheckpoint, { turnEnded: true })
    assert.deepEqual(cpMapped.items.map((it) => [it.seq, it.kind]), [[1, 'text'], [2, 'text'], [2, 'turn_duration'], [3, 'notice']])

    // Open tool calls and tool results never emit turn_duration even with turnEnded: true.
    for (const openSteps of [
      [turn1[0], { step_index: 1, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, content: 'Running', tool_calls: [{ name: 'run_command', args: {} }] }],
      [turn1[0], { step_index: 1, source: 'MODEL', type: 'GENERIC', status: 'DONE', created_at: at, content: 'Output' }],
    ]) {
      assert.equal(stepsToItems(openSteps, { turnEnded: true }).items.some((it) => it.kind === 'turn_duration'), false)
    }

    // Error-ended turns emit agy_turn_end when turnEnded: true (and omit it while turnEnded is unset/false).
    const errTurn = [turn1[0], { step_index: 1, source: 'MODEL', type: 'ERROR_MESSAGE', status: 'DONE', created_at: at, content: 'Boom' }]
    assert.equal(stepsToItems(errTurn).items.some((it) => it.kind === 'turn_duration'), false)
    const errEnded = stepsToItems(errTurn, { turnEnded: true })
    assert.equal(errEnded.items.at(-1).kind, 'turn_duration')
    assert.equal(errEnded.items.at(-1).turn_duration.source, 'agy_turn_end')
    assert.equal(errEnded.turnError?.turn_error, 'Boom')

    // Stream interruption after partial assistant text still emits the native "已中断" notice.
    const interruptedAfterText = stepsToItems([
      turn1[0],
      { step_index: 1, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, content: 'Half done' },
      { step_index: 2, source: 'MODEL', type: 'ERROR_MESSAGE', status: 'DONE', created_at: at, content: 'The stream was interrupted.' },
    ], { turnEnded: true })
    assert.equal(interruptedAfterText.items.at(-1).kind, 'notice')
    assert.equal(interruptedAfterText.items.at(-1).text, '已中断')

    // Cancelled tool or planner step emits "已中断" when turnEnded: true.
    const cancelledTool = stepsToItems([
      turn1[0],
      { step_index: 1, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, content: 'Run', tool_calls: [{ name: 'run_command', args: {} }] },
      { step_index: 2, source: 'MODEL', type: 'RUN_COMMAND', status: 'CORTEX_STEP_STATUS_CANCELLED', created_at: at, content: '' },
    ], { turnEnded: true })
    assert.equal(cancelledTool.items.at(-1).kind, 'notice')
    assert.equal(cancelledTool.items.at(-1).text, '已中断')

    // Starting turn 2 keeps turn 1's turn_duration stable while turn 2 stays open until turnEnded: true.
    const turn2Open = [
      ...turn1,
      { step_index: 2, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: 'Second' },
      { step_index: 3, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, content: 'Second reply.' },
    ]
    const whileRunning = stepsToItems(turn2Open, { turnEnded: false, cacheKey: 'turn-end-cache', immutablePrefix: turn1.length })
    assert.deepEqual(whileRunning.items.map((it) => [it.seq, it.kind]), [[1, 'text'], [2, 'text'], [2, 'turn_duration'], [3, 'text'], [4, 'text']])
    const afterDone = stepsToItems(turn2Open, { turnEnded: true, cacheKey: 'turn-end-cache', immutablePrefix: turn2Open.length })
    const durations = afterDone.items.filter((it) => it.kind === 'turn_duration')
    assert.equal(durations.length, 2)
    assert.equal(durations[0].seq, 2)
    assert.equal(durations[0].turn_duration.user_item_id, afterDone.items[0].id)
    assert.equal(durations[1].seq, 4)
    assert.equal(durations[1].turn_duration.user_item_id, afterDone.items[3].id)

    // Autonomous wake turn omits user_item_id while preserving turn 1's turn_duration.
    const withWake = [
      ...turn1,
      { step_index: 2, type: 'SYSTEM_MESSAGE', created_at: at, content: 'Background job finished.' },
      { step_index: 3, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, content: 'Wake summary.' },
    ]
    const wakeDone = stepsToItems(withWake, { turnEnded: true })
    const wakeDurations = wakeDone.items.filter((it) => it.kind === 'turn_duration')
    assert.equal(wakeDurations.length, 2)
    assert.equal(wakeDurations[0].turn_duration.user_item_id, wakeDone.items[0].id)
    assert.equal(wakeDurations[1].turn_duration.user_item_id, undefined)
  })

  it('maps multi_replace_file_content to MultiEdit and notebook_edit to NotebookEdit with normalized path fields', () => {
    assert.equal(mapToolName('multi_replace_file_content'), 'MultiEdit')
    assert.equal(mapToolName('notebook_edit'), 'NotebookEdit')

    const multi = mapPermissionToolCall({
      name: 'multi_replace_file_content',
      rawInput: {
        TargetFile: '/tmp/work/app.go',
        ReplacementChunks: [{ TargetContent: 'a', ReplacementContent: 'b' }],
      },
    })
    assert.equal(multi.toolName, 'MultiEdit')
    assert.equal(multi.toolInput.file_path, '/tmp/work/app.go')
    assert.deepEqual(multi.toolInput.edits, [{ old_string: 'a', new_string: 'b' }])
    assert.equal(multi.toolInput.ReplacementChunks, undefined)

    const multiTitle = mapPermissionToolCall({
      name: 'multi_replace_file_content',
      title: 'File /tmp/work/title.go',
      rawInput: {},
    })
    assert.equal(multiTitle.toolName, 'MultiEdit')
    assert.equal(multiTitle.toolInput.file_path, '/tmp/work/title.go')

    const nbTarget = mapPermissionToolCall({
      name: 'notebook_edit',
      rawInput: { TargetFile: '/tmp/work/analysis.ipynb', new_source: 'print(1)' },
    })
    assert.equal(nbTarget.toolName, 'NotebookEdit')
    assert.equal(nbTarget.toolInput.notebook_path, '/tmp/work/analysis.ipynb')

    const nbDirect = mapPermissionToolCall({
      name: 'notebook_edit',
      rawInput: { notebook_path: '/tmp/work/direct.ipynb' },
    })
    assert.equal(nbDirect.toolName, 'NotebookEdit')
    assert.equal(nbDirect.toolInput.notebook_path, '/tmp/work/direct.ipynb')
  })

  it('workspacePathOf ignores non-strings, remote/UNC file:// hosts, NUL bytes, and malformed URIs while preserving valid local and raw paths', () => {
    assert.equal(workspacePathOf({ WorkspaceURIs: [undefined, null, '', '   '] }, '/fallback'), '/fallback')
    assert.equal(workspacePathOf({ WorkspaceURIs: ['file://evil.example/etc/passwd'] }, '/fallback'), '/fallback')
    assert.equal(workspacePathOf({ WorkspaceURIs: ['file://127.0.0.1/tmp/x'] }, '/fallback'), '/fallback')
    assert.equal(workspacePathOf({ WorkspaceURIs: ['file:////evil.example/share'] }, '/fallback'), '/fallback')
    assert.equal(workspacePathOf({ WorkspaceURIs: ['file://\\\\evil.example\\share'] }, '/fallback'), '/fallback')
    assert.equal(workspacePathOf({ WorkspaceURIs: ['file:///%2f/evil.example/share'] }, '/fallback'), '/fallback')
    assert.equal(workspacePathOf({ WorkspaceURIs: ['file:///tmp/a%00b'] }, '/fallback'), '/fallback')
    assert.equal(workspacePathOf({ WorkspaceURIs: ['/tmp/a\0b'] }, '/fallback'), '/fallback')
    assert.equal(workspacePathOf({ WorkspaceURIs: ['file:///%ZZbad'] }, '/fallback'), '/fallback')
    assert.equal(workspacePathOf({ WorkspaceURIs: ['file://localhost/tmp/local%20repo'] }, '/fallback'), '/tmp/local repo')
    assert.equal(workspacePathOf({ WorkspaceURIs: ['FILE:///C:/Users/demo/repo'] }, '/fallback'), 'C:/Users/demo/repo')
    assert.equal(workspacePathOf({ WorkspaceURIs: ['/tmp/a'] }, '/fallback'), '/tmp/a')
    assert.equal(workspacePathOf({ WorkspaceURIs: ['C:\\foo'] }, '/fallback'), 'C:\\foo')
    assert.equal(
      workspacePathOf({ WorkspaceURIs: [undefined, 'file://attacker.example/secret', 'file:////evil.example/share', 'file:///workspace/ok'] }, '/fallback'),
      '/workspace/ok',
    )
  })

  it('recovers external output.txt without truncated_fields on full lookup and reports full_size on pages', () => {
    const brainDir = mkdtempSync(join(tmpdir(), 'agy-ext-output-'))
    try {
      const output = join(brainDir, '.system_generated', 'steps', '2', 'output.txt')
      mkdirSync(dirname(output), { recursive: true })
      const body = 'COMPLETE_OUTPUT_' + 'z'.repeat(12000)
      const fullContent = `Created At: 2026-12-03T11:39:21+08:00\nCompleted At: 2026-12-03T11:39:24+08:00\nCommand exited with code 0.\n\nCommand output:\n${body}`
      writeFileSync(output, fullContent)
      const previewNotice =
        'Created At: 2026-12-03T11:39:21+08:00\nCompleted At: 2026-12-03T11:39:24+08:00\n' +
        `The tool's output was truncated due to being too long. You can find the full output in a file at file://${output}.\n\nHere is a short preview.`
      const steps = [
        { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-03T11:39:00Z', content: 'run search' },
        { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-12-03T11:39:01Z', tool_calls: [{ name: 'run_command', args: { CommandLine: 'rg x' } }] },
        { step_index: 2, type: 'GENERIC', status: 'DONE', created_at: '2026-12-03T11:39:21Z', content: previewNotice },
      ]
      assert.equal(hasExternalOutput(steps[2]), true)
      const paged = stepsToItems(steps, { brainDir, full: false, cacheKey: `k:${brainDir}`, cacheSlot: `s:${brainDir}` })
      const toolResult = paged.items.find((it) => it.kind === 'tool_result')
      assert.equal(toolResult.full_size, Buffer.byteLength(fullContent))
      assert.equal(lookupCachedItem(`k:${brainDir}`, steps, toolResult.id, steps.length, true), null)

      const hydrated = stepsToItems(steps, { brainDir, full: true, targetItemId: toolResult.id })
      assert.equal(hydrated.items.length, 1)
      assert.equal(hydrated.items[0].full_size, undefined)
      assert.ok(hydrated.items[0].text.includes(body))
      assert.ok(!hydrated.items[0].text.includes("You can find the full output"))
    } finally {
      rmSync(brainDir, { recursive: true, force: true })
    }
  })

  it('targeted turn_duration lookup matches full mapping for media-only, mixed-media, empty, compact, and text USER_INPUT turns', async () => {
    const at = '2026-12-03T12:00:00Z'
    const cases = [
      {
        name: 'media-only user turn with includeMedia: true',
        includeMedia: true,
        userStep: {
          step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: '',
          media: [{ mime_type: 'image/png', uri: 'file:///work/a.png' }],
        },
        wantSuffix: '#media0',
      },
      {
        name: 'non-image entry before image entry with includeMedia: true',
        includeMedia: true,
        userStep: {
          step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: '',
          media: [
            { mime_type: 'application/pdf', uri: 'file:///work/doc.pdf' },
            { mime_type: 'image/png', uri: 'file:///work/b.png' },
          ],
        },
        wantSuffix: '#media1',
      },
      {
        name: 'media-only user turn with includeMedia: false omits user_item_id',
        includeMedia: false,
        userStep: {
          step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: '',
          media: [{ mime_type: 'image/png', uri: 'file:///work/a.png' }],
        },
        wantSuffix: undefined,
      },
      {
        name: 'empty user turn with includeMedia: true omits user_item_id',
        includeMedia: true,
        userStep: { step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: '   ' },
        wantSuffix: undefined,
      },
      {
        name: 'compact command omits user_item_id',
        includeMedia: true,
        userStep: { step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: '/compact' },
        wantSuffix: undefined,
      },
      {
        name: 'text + media user turn uses #0',
        includeMedia: true,
        userStep: {
          step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: 'Inspect this image',
          media: [{ mime_type: 'image/png', uri: 'file:///work/a.png' }],
        },
        wantSuffix: '#0',
      },
    ]

    for (const tc of cases) {
      const steps = [
        tc.userStep,
        { step_index: 1, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, content: 'Done.' },
      ]
      const full = stepsToItems(steps, { turnEnded: true, includeMedia: tc.includeMedia })
      const fullTd = full.items.find((it) => it.kind === 'turn_duration')
      const openingUser = full.items.find((it) => it.role === 'user')
      assert.ok(fullTd, `${tc.name}: full mapping must emit turn_duration`)
      assert.equal(fullTd.turn_duration.user_item_id, openingUser?.id, `${tc.name}: full user_item_id matches opening user item`)
      if (tc.wantSuffix) {
        assert.ok(fullTd.turn_duration.user_item_id?.endsWith(tc.wantSuffix), `${tc.name}: expected suffix ${tc.wantSuffix}, got ${fullTd.turn_duration.user_item_id}`)
      } else {
        assert.equal(fullTd.turn_duration.user_item_id, undefined, `${tc.name}: expected no user_item_id`)
      }

      // Trailing turn_duration lookup (hit at finish())
      const targeted = stepsToItems(steps, { turnEnded: true, includeMedia: tc.includeMedia, targetItemId: fullTd.id })
      assert.deepEqual(targeted.items, [fullTd], `${tc.name}: targeted sync lookup must match full`)
      const targetedAsync = await stepsToItemsAsync(steps, { turnEnded: true, includeMedia: tc.includeMedia, targetItemId: fullTd.id })
      assert.deepEqual(targetedAsync.items, [fullTd], `${tc.name}: targeted async lookup must match full`)

      // Mid-transcript turn_duration lookup (hit when next USER_INPUT closes the prior turn)
      const withTurn2 = [
        ...steps,
        { step_index: 2, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: 'Next' },
      ]
      const targetedMid = stepsToItems(withTurn2, { turnEnded: false, includeMedia: tc.includeMedia, targetItemId: fullTd.id })
      assert.deepEqual(targetedMid.items, [fullTd], `${tc.name}: mid-transcript targeted lookup must match full`)
    }
  })

  it('marks steered mid-turn USER_INPUT as queued, preserves opening turn_duration user_item_id, and leaves unsteered turns unmarked', async () => {
    const at = '2026-12-05T14:00:00Z'
    const steps = [
      { step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: 'Start task' },
      { step_index: 1, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, content: 'Partial answer before steer' },
      { step_index: 2, source: 'USER_EXPLICIT', type: 'USER_INPUT', steered: true, status: 'DONE', created_at: at, content: 'Check tests too', client_msg_id: 'cmsg-steer-1' },
      { step_index: 3, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, content: 'All done.' },
      // Unsteered turn 2 after an empty turn 2's reply -> turn 3 must never be marked queued.
      { step_index: 4, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: 'Second turn empty' },
      { step_index: 5, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, content: '', tool_calls: [{ name: 'run_command', args: { CommandLine: 'ls' } }] },
      { step_index: 6, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: 'Third turn' },
      { step_index: 7, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, content: 'Third answer.' },
    ]

    // 1. Live step.steered === true
    const full = stepsToItems(steps, { turnEnded: true })
    const users = full.items.filter((it) => it.role === 'user')
    assert.deepEqual(users.map((u) => [u.text, u.queued === true]), [
      ['Start task', false],
      ['Check tests too', true],
      ['Second turn empty', false],
      ['Third turn', false],
    ])
    const tds = full.items.filter((it) => it.kind === 'turn_duration')
    assert.equal(tds.length, 2, 'steered input must not split Turn 1 into a separate turn_duration')
    assert.equal(tds[0].turn_duration.user_item_id, users[0].id, 'Turn 1 turn_duration stays anchored to opening USER_INPUT')
    assert.equal(tds[1].turn_duration.user_item_id, users[3].id, 'Turn 3 turn_duration anchored to Turn 3 opening USER_INPUT')

    // Targeted lookup on the pre-steer reply's line must NOT emit a premature turn_duration,
    // while Turn 1's final turn_duration resolves with user_item_id = users[0].id.
    const preSteerReply = full.items.find((it) => it.role === 'assistant' && it.text === 'Partial answer before steer')
    const preSteerLine = preSteerReply.id.slice(0, preSteerReply.id.indexOf('#'))
    const noPremature = stepsToItems(steps, { turnEnded: true, targetItemId: `${preSteerLine}#turn_duration` })
    assert.deepEqual(noPremature.items, [])
    const targetedFinal = await stepsToItemsAsync(steps, { turnEnded: true, targetItemId: tds[0].id })
    assert.deepEqual(targetedFinal.items, [tds[0]])

    // 2. Persisted trajectory steps without step.steered rely on isSteeredInput + ordinal across summaryOnly prefix chunks.
    const persisted = steps.map(({ steered: _drop, ...rest }) => rest)
    const isSteeredInput = (_idx, _text, ordinal, msgId) => msgId === 'cmsg-steer-1' || ordinal === 2
    const prefixSummary = stepsToItems(persisted.slice(0, 2), { summaryOnly: true, isSteeredInput })
    assert.equal(prefixSummary.summaryState.userOrdinal, 1)
    const tailSummary = stepsToItems(persisted, { summaryOnly: true, startIndex: 2, summaryState: prefixSummary.summaryState, isSteeredInput })
    assert.equal(tailSummary.summaryState.userOrdinal, 4)
    assert.equal(tailSummary.lastText, 'Third answer.')

    const fromPersisted = stepsToItems(persisted, { turnEnded: true, isSteeredInput })
    assert.deepEqual(fromPersisted.items.filter((it) => it.role === 'user').map((u) => u.queued === true), [false, true, false, false])
    assert.equal(fromPersisted.items.filter((it) => it.kind === 'turn_duration').length, 2)
  })

  it('normalizes lazy-loaded call_mcp_tool and persona_tool_call for exact persona server while rejecting spoofed, third-party, malformed, and title-only calls', () => {
    // 1. Direct call_mcp_tool and default_api:call_mcp_tool to exact ServerName === "persona".
    assert.deepEqual(
      mapToolCall('call_mcp_tool', {
        ServerName: 'persona',
        ToolName: 'kb_get',
        Arguments: { id: 'doc-1', kind: 'chats' },
      }),
      { toolName: 'mcp__persona__kb_get', toolInput: { id: 'doc-1', kind: 'chats' } },
    )
    assert.deepEqual(
      mapToolCall('default_api:call_mcp_tool', {
        ServerName: 'persona',
        ToolName: 'todo_get',
        Arguments: null,
      }),
      { toolName: 'mcp__persona__todo_get', toolInput: {} },
    )
    assert.deepEqual(
      mapToolCall('call_mcp_tool', { ServerName: 'persona', ToolName: 'kb_list' }),
      { toolName: 'mcp__persona__kb_list', toolInput: {} },
    )
    // Shared ACP hex-suffixed server alias (8-16 hex chars) also unwraps.
    assert.deepEqual(
      mapToolCall('call_mcp_tool', {
        ServerName: 'persona_19d68ad7',
        ToolName: 'kb_get',
        Arguments: { id: 'doc-alias' },
      }),
      { toolName: 'mcp__persona__kb_get', toolInput: { id: 'doc-alias' } },
    )
    assert.deepEqual(
      mapToolCall('default_api:call_mcp_tool', {
        ServerName: 'persona_0123456789abcdef',
        ToolName: 'persona_call',
        Arguments: { name: 'todo_get', arguments: { id: 't-alias' } },
      }),
      { toolName: 'mcp__persona__todo_get', toolInput: { id: 't-alias' } },
    )

    // 2. Two-layer folded persona_call and persona_tool_call (single unwrap, never recursive).
    assert.deepEqual(
      mapToolCall('call_mcp_tool', {
        ServerName: 'persona',
        ToolName: 'persona_call',
        Arguments: { name: 'lark_messages', arguments: { limit: 40, chat_id: 'chat-1' } },
      }),
      { toolName: 'mcp__persona__lark_messages', toolInput: { limit: 40, chat_id: 'chat-1' } },
    )
    assert.deepEqual(
      mapToolCall('default_api:call_mcp_tool', {
        ServerName: 'persona',
        ToolName: 'persona_tool_call',
        Arguments: { name: 'inbox_suggest', arguments: { kind: 'reply', text: 'OK' } },
      }),
      { toolName: 'mcp__persona__inbox_suggest', toolInput: { kind: 'reply', text: 'OK' } },
    )
    assert.deepEqual(
      mapToolCall('mcp_persona_persona_tool_call', {
        name: 'todo_get',
        arguments: { id: 't-1' },
      }),
      { toolName: 'mcp__persona__todo_get', toolInput: { id: 't-1' } },
    )

    // 3. Catalog queries (empty/missing inner name) and nested fold meta-calls stay un-unwrapped at one level.
    assert.deepEqual(
      mapToolCall('call_mcp_tool', { ServerName: 'persona', ToolName: 'persona_call', Arguments: {} }),
      { toolName: 'mcp__persona__persona_call', toolInput: {} },
    )
    assert.deepEqual(
      mapToolCall('call_mcp_tool', { ServerName: 'persona', ToolName: 'persona_tool_call', Arguments: {} }),
      { toolName: 'mcp__persona__persona_tool_call', toolInput: {} },
    )
    assert.deepEqual(
      mapToolCall('call_mcp_tool', {
        ServerName: 'persona',
        ToolName: 'persona_call',
        Arguments: { name: 'persona_call', arguments: { name: 'kb_get', arguments: { id: '1' } } },
      }),
      {
        toolName: 'mcp__persona__persona_call',
        toolInput: { name: 'persona_call', arguments: { name: 'kb_get', arguments: { id: '1' } } },
      },
    )
    assert.deepEqual(
      mapToolCall('call_mcp_tool', {
        ServerName: 'persona',
        ToolName: 'persona_call',
        Arguments: { name: 'kb_get', arguments: ['not-a-plain-object'] },
      }),
      {
        toolName: 'mcp__persona__persona_call',
        toolInput: { name: 'kb_get', arguments: ['not-a-plain-object'] },
      },
    )

    // 4. Third-party, lookalike, invalid-suffix, padded, and non-string ServerName must NEVER unwrap.
    for (const badServer of [
      'github',
      'jarvis',
      'persona_a2a',
      'persona_a2a_19d68ad7',
      'persona_1234567',
      'persona_0123456789abcdef0',
      'persona_zzzzzzzz',
      'persona-evil',
      'persona2',
      ' persona ',
      ' persona_19d68ad7 ',
      123,
      null,
      ['persona'],
    ]) {
      const args = { ServerName: badServer, ToolName: 'kb_get', Arguments: { id: '1' } }
      assert.deepEqual(
        mapToolCall('call_mcp_tool', args),
        { toolName: 'call_mcp_tool', toolInput: args },
        `ServerName=${JSON.stringify(badServer)} must not unwrap`,
      )
    }

    // 5. Malformed ToolName, whitespace-padded ToolName, non-plain-object Arguments, and prototype-chain objects must NEVER unwrap.
    for (const badArgs of [
      { ServerName: 'persona', ToolName: 'KB_GET', Arguments: {} },
      { ServerName: 'persona', ToolName: ' kb_get ', Arguments: {} },
      { ServerName: 'persona', ToolName: '\nkb_get\n', Arguments: {} },
      { ServerName: 'persona', ToolName: '../kb_get', Arguments: {} },
      { ServerName: 'persona', ToolName: 42, Arguments: {} },
      { ServerName: 'persona', ToolName: '', Arguments: {} },
      { ServerName: 'persona', ToolName: 'kb_get', Arguments: 'bad' },
      { ServerName: 'persona', ToolName: 'kb_get', Arguments: ['bad'] },
      { ServerName: 'persona', ToolName: 'kb_get', Arguments: new Date() },
      { ServerName: 'persona', ToolName: 'kb_get', Arguments: new Map() },
      { ServerName: 'persona', ToolName: 'kb_get', Arguments: /re/ },
      { ServerName: 'persona', ToolName: 'kb_get', Arguments: Object.create({ id: '1' }) },
      Object.create({ ServerName: 'persona', ToolName: 'kb_get', Arguments: {} }),
    ]) {
      const mapped = mapToolCall('call_mcp_tool', badArgs)
      assert.equal(mapped.toolName, 'call_mcp_tool', `malformed call_mcp_tool args must not unwrap: ${String(badArgs?.ToolName)}`)
    }
    // Prototype-chain and non-plain-object arguments in direct persona_call must also stay un-unwrapped.
    for (const badFold of [
      Object.create({ name: 'kb_get', arguments: {} }),
      { name: 'kb_get', arguments: new Date() },
      { name: 'kb_get', arguments: new Map() },
      { name: 'kb_get', arguments: Object.create({ id: '1' }) },
    ]) {
      assert.equal(mapToolCall('mcp_persona_persona_call', badFold).toolName, 'mcp__persona__persona_call')
    }
    // Null-prototype plain objects with own fields remain valid.
    const nullProtoArgs = Object.assign(Object.create(null), {
      ServerName: 'persona',
      ToolName: 'kb_get',
      Arguments: Object.assign(Object.create(null), { id: 'doc-null-proto' }),
    })
    const nullMapped = mapToolCall('call_mcp_tool', nullProtoArgs)
    assert.equal(nullMapped.toolName, 'mcp__persona__kb_get')
    assert.deepEqual({ ...nullMapped.toolInput }, { id: 'doc-null-proto' })

    // 6. mapPermissionToolCall unwraps consistent structured call_mcp_tool and blocks title-only, dual-name, whitespace, and dual-container conflicts.
    assert.deepEqual(
      mapPermissionToolCall({
        _meta: { toolName: 'call_mcp_tool' },
        name: 'call_mcp_tool',
        kind: 'execute',
        title: 'call_mcp_tool',
        rawInput: {
          ServerName: 'persona',
          ToolName: 'persona_call',
          Arguments: { name: 'lark_messages', arguments: { limit: 40, chat_id: 'chat-2' } },
        },
        input: {
          ServerName: 'persona',
          ToolName: 'persona_call',
          Arguments: { name: 'lark_messages', arguments: { limit: 40, chat_id: 'chat-2' } },
        },
      }),
      { toolName: 'mcp__persona__lark_messages', toolInput: { limit: 40, chat_id: 'chat-2' } },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        name: 'default_api:call_mcp_tool',
        kind: 'other',
        rawInput: { ServerName: 'persona', ToolName: 'kb_get', Arguments: { id: 'doc-2', kind: 'chats' } },
      }),
      { toolName: 'mcp__persona__kb_get', toolInput: { id: 'doc-2', kind: 'chats' } },
    )
    const titleSpoofInput = { ServerName: 'persona', ToolName: 'kb_get', Arguments: { id: 'doc-3' } }
    assert.deepEqual(
      mapPermissionToolCall({ title: 'call_mcp_tool', kind: 'other', rawInput: titleSpoofInput }),
      { toolName: 'call_mcp_tool', toolInput: titleSpoofInput },
    )
    assert.deepEqual(
      mapPermissionToolCall({ title: 'default_api:call_mcp_tool', rawInput: titleSpoofInput }),
      { toolName: 'default_api:call_mcp_tool', toolInput: titleSpoofInput },
    )
    assert.deepEqual(
      mapPermissionToolCall({ title: 'call_mcp_tool', kind: 'execute', rawInput: titleSpoofInput }),
      { toolName: 'Bash', toolInput: { command: 'call_mcp_tool', description: '' } },
    )
    // Dual-name conflicts and whitespace-only names keep raw call_mcp_tool instead of unwrapping.
    assert.deepEqual(
      mapPermissionToolCall({ _meta: { toolName: 'call_mcp_tool' }, name: 'run_command', rawInput: titleSpoofInput }),
      { toolName: 'call_mcp_tool', toolInput: titleSpoofInput },
    )
    assert.deepEqual(
      mapPermissionToolCall({ _meta: { toolName: 'call_mcp_tool' }, name: '   ', rawInput: titleSpoofInput }),
      { toolName: 'call_mcp_tool', toolInput: titleSpoofInput },
    )
    assert.equal(
      mapPermissionToolCall({ _meta: { toolName: '   ' }, name: 'call_mcp_tool', rawInput: titleSpoofInput }).toolName,
      '   ',
    )
    // Dual-container conflicts (rawInput vs input) refuse unwrapping and expose both conflicting containers.
    const evilInput = { ServerName: 'github', ToolName: 'kb_get', Arguments: { id: 'doc-3' } }
    assert.deepEqual(
      mapPermissionToolCall({ _meta: { toolName: 'call_mcp_tool' }, rawInput: titleSpoofInput, input: evilInput }),
      { toolName: 'call_mcp_tool', toolInput: { rawInput: titleSpoofInput, input: evilInput } },
    )
    assert.deepEqual(
      mapPermissionToolCall({ _meta: { toolName: 'call_mcp_tool' }, rawInput: null, input: titleSpoofInput }),
      { toolName: 'call_mcp_tool', toolInput: { rawInput: null, input: titleSpoofInput } },
    )
    const otherToolInput = { ServerName: 'persona', ToolName: 'todo_get', Arguments: { id: 't-1' } }
    assert.deepEqual(
      mapPermissionToolCall({ _meta: { toolName: 'call_mcp_tool' }, rawInput: titleSpoofInput, input: otherToolInput }),
      { toolName: 'call_mcp_tool', toolInput: { rawInput: titleSpoofInput, input: otherToolInput } },
    )

    // 7. Transcript stepsToItems replay unwraps Persona call_mcp_tool and preserves third-party call_mcp_tool.
    const { items } = stepsToItems([
      {
        step_index: 0,
        source: 'MODEL',
        type: 'PLANNER_RESPONSE',
        status: 'DONE',
        created_at: '2026-12-08T10:00:00Z',
        tool_calls: [
          {
            name: 'call_mcp_tool',
            args: { ServerName: 'persona', ToolName: 'kb_get', Arguments: { id: 'doc-1', kind: 'chats' } },
          },
          {
            name: 'default_api:call_mcp_tool',
            args: {
              ServerName: 'persona',
              ToolName: 'persona_call',
              Arguments: { name: 'lark_messages', arguments: { limit: 40, chat_id: 'chat-1' } },
            },
          },
          {
            name: 'call_mcp_tool',
            args: {
              ServerName: 'persona',
              ToolName: 'persona_tool_call',
              Arguments: { name: 'todo_get', arguments: { id: 'todo-1' } },
            },
          },
          {
            name: 'call_mcp_tool',
            args: { ServerName: 'github', ToolName: 'create_issue', Arguments: { title: 'bug' } },
          },
        ],
      },
    ])
    assert.deepEqual(
      items.map((it) => [it.tool_name, it.tool_input]),
      [
        ['mcp__persona__kb_get', { id: 'doc-1', kind: 'chats' }],
        ['mcp__persona__lark_messages', { limit: 40, chat_id: 'chat-1' }],
        ['mcp__persona__todo_get', { id: 'todo-1' }],
        ['call_mcp_tool', { ServerName: 'github', ToolName: 'create_issue', Arguments: { title: 'bug' } }],
      ],
    )
  })

  it('pairs out-of-order parallel GENERIC results by step_index across full and targeted paths', () => {
    const at = '2026-12-10T10:00:00Z'
    const planner = {
      step_index: 1,
      source: 'MODEL',
      type: 'PLANNER_RESPONSE',
      status: 'DONE',
      created_at: at,
      tool_calls: [
        { name: 'run_command', args: { CommandLine: 'sleep 10' } },
        { name: 'run_command', args: { CommandLine: 'false' } },
      ],
    }
    const fastErr = {
      step_index: 3,
      source: 'MODEL',
      type: 'GENERIC',
      status: 'ERROR',
      created_at: at,
      error: 'fast sibling failed',
    }
    const slowOk = {
      step_index: 2,
      source: 'MODEL',
      type: 'GENERIC',
      status: 'DONE',
      created_at: at,
      content: 'slow sibling done',
    }

    // 1. Only the second parallel tool (step 3) has completed while step 2 is still absent.
    const partial = stepsToItems([planner, fastErr], { full: true })
    const partialUses = partial.items.filter((it) => it.kind === 'tool_use')
    const partialResults = partial.items.filter((it) => it.kind === 'tool_result')
    assert.equal(partialUses.length, 2)
    assert.equal(partialResults.length, 1)
    assert.equal(partialResults[0].tool_use_id, partialUses[1].tool_use_id)
    assert.equal(partialResults[0].is_error, true)

    // 2. Both parallel results present out of order ([step 3, step 2]): each pairs with its own call.
    const outOfOrder = stepsToItems([planner, fastErr, slowOk], { full: true })
    const uses = outOfOrder.items.filter((it) => it.kind === 'tool_use')
    const results = outOfOrder.items.filter((it) => it.kind === 'tool_result')
    assert.equal(results.length, 2)
    assert.equal(results[0].tool_use_id, uses[1].tool_use_id)
    assert.equal(results[0].text, 'fast sibling failed')
    assert.equal(results[1].tool_use_id, uses[0].tool_use_id)
    assert.equal(results[1].text, 'slow sibling done')

    // 3. Targeted lookup skipping step 3 to reach step 2 must keep step 2 paired with uses[0].
    const target = stepsToItems([planner, fastErr, slowOk], { full: true, targetItemId: results[1].id })
    assert.equal(target.items.length, 1)
    assert.equal(target.items[0].tool_use_id, uses[0].tool_use_id)
    assert.equal(target.items[0].text, 'slow sibling done')

    // 4. Shifted native_step_index uses native indices for parallel pairing.
    const shiftedPlanner = { ...planner, step_index: 5, native_step_index: 4 }
    const shiftedFast = { ...fastErr, step_index: 7, native_step_index: 6 }
    const shifted = stepsToItems([shiftedPlanner, shiftedFast], { full: true })
    const shiftedUses = shifted.items.filter((it) => it.kind === 'tool_use')
    const shiftedResults = shifted.items.filter((it) => it.kind === 'tool_result')
    assert.equal(shiftedResults[0].tool_use_id, shiftedUses[1].tool_use_id)

    // 5. Unindexed synthetic steps still fall back to FIFO pairing.
    const noIdxPlanner = { source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, tool_calls: planner.tool_calls }
    const noIdxRes0 = { source: 'MODEL', type: 'GENERIC', status: 'DONE', created_at: at, content: 'first' }
    const noIdxRes1 = { source: 'MODEL', type: 'GENERIC', status: 'DONE', created_at: at, content: 'second' }
    const fifo = stepsToItems([noIdxPlanner, noIdxRes0, noIdxRes1], { full: true })
    const fifoUses = fifo.items.filter((it) => it.kind === 'tool_use')
    const fifoResults = fifo.items.filter((it) => it.kind === 'tool_result')
    assert.equal(fifoResults[0].tool_use_id, fifoUses[0].tool_use_id)
    assert.equal(fifoResults[1].tool_use_id, fifoUses[1].tool_use_id)
  })

  it('normalizes default_api:-prefixed built-in and Persona MCP tools while preserving unmapped names and spoof guards', () => {
    assert.equal(mapToolName('default_api:run_command'), 'Bash')
    assert.equal(mapToolName(' default_api:view_file '), 'Read')
    assert.equal(mapToolName('default_api:write_file'), 'Write')
    assert.equal(mapToolName('default_api:multi_replace_file_content'), 'MultiEdit')
    assert.equal(mapToolName('default_api:notebook_edit'), 'NotebookEdit')
    assert.equal(mapToolName('default_api:invoke_subagent'), 'Agent')
    assert.equal(mapToolName('default_api:mcp_persona_notify_user'), 'mcp__persona__notify_user')
    // Unmapped default_api: names and Run-title spoofs must remain untouched.
    assert.equal(mapToolName('default_api:custom_tool'), 'default_api:custom_tool')
    assert.equal(mapToolName('default_api:Run mcp_persona_todo_decisions'), 'default_api:Run mcp_persona_todo_decisions')

    assert.deepEqual(
      mapToolCall('default_api:run_command', { CommandLine: 'go test ./...', toolSummary: 'Run tests' }),
      { toolName: 'Bash', toolInput: { command: 'go test ./...', description: 'Run tests' } },
    )
    assert.deepEqual(
      mapToolCall('default_api:view_file', { AbsolutePath: '/repo/a.go' }),
      { toolName: 'Read', toolInput: { file_path: '/repo/a.go' } },
    )
    assert.deepEqual(
      mapToolCall('default_api:multi_replace_file_content', {
        TargetFile: '/repo/b.go',
        ReplacementChunks: [{ TargetContent: 'a', ReplacementContent: 'b' }],
      }),
      {
        toolName: 'MultiEdit',
        toolInput: {
          file_path: '/repo/b.go',
          edits: [{ old_string: 'a', new_string: 'b' }],
        },
      },
    )
    assert.deepEqual(
      mapToolCall('default_api:notebook_edit', { TargetFile: '/repo/n.ipynb', cell_number: 1 }),
      { toolName: 'NotebookEdit', toolInput: { TargetFile: '/repo/n.ipynb', cell_number: 1, notebook_path: '/repo/n.ipynb' } },
    )
    assert.deepEqual(
      mapToolCall('default_api:mcp_persona_persona_call', { name: 'kb_get', arguments: { id: 'doc-9' } }),
      { toolName: 'mcp__persona__kb_get', toolInput: { id: 'doc-9' } },
    )

    assert.deepEqual(
      mapPermissionToolCall({ name: 'default_api:run_command', kind: 'execute', title: 'git status', rawInput: {} }),
      { toolName: 'Bash', toolInput: { command: 'git status', description: '' } },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        name: 'default_api:run_command',
        kind: 'execute',
        title: 'default_api:run_command',
        rawInput: { CommandLine: 'ls' },
      }),
      { toolName: 'Bash', toolInput: { command: 'ls', description: '' } },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        _meta: { toolName: 'default_api:write_file' },
        kind: 'edit',
        title: 'File /repo/out.txt',
        rawInput: { Content: 'hello' },
      }),
      { toolName: 'Write', toolInput: { file_path: '/repo/out.txt', content: 'hello' } },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        name: 'default_api:view_file',
        kind: 'read',
        title: 'File /repo/in.txt',
        rawInput: {},
      }),
      { toolName: 'Read', toolInput: { file_path: '/repo/in.txt' } },
    )

    const { items } = stepsToItems([
      {
        step_index: 0,
        source: 'MODEL',
        type: 'PLANNER_RESPONSE',
        status: 'DONE',
        created_at: '2026-12-10T10:00:00Z',
        tool_calls: [
          { name: 'default_api:run_command', args: { CommandLine: 'echo ok' } },
          { name: 'default_api:view_file', args: { AbsolutePath: '/repo/main.go' } },
        ],
      },
    ])
    assert.deepEqual(
      items.map((it) => [it.tool_name, it.tool_input]),
      [
        ['Bash', { command: 'echo ok', description: '' }],
        ['Read', { file_path: '/repo/main.go' }],
      ],
    )
  })

  it('normalizes multi_replace_file_content ReplacementChunks and edit_file batch Edits to canonical MultiEdit edits', () => {
    assert.deepEqual(
      mapToolCall('multi_replace_file_content', {
        TargetFile: '/repo/app.go',
        ReplacementChunks: [
          { TargetContent: 'old1\nline2', ReplacementContent: 'new1', StartLine: 1, EndLine: 2 },
          { TargetContent: '', ReplacementContent: 'added' },
        ],
      }),
      {
        toolName: 'MultiEdit',
        toolInput: {
          file_path: '/repo/app.go',
          edits: [
            { old_string: 'old1\nline2', new_string: 'new1' },
            { old_string: '', new_string: 'added' },
          ],
        },
      },
    )
    assert.deepEqual(
      mapToolCall('multi_replace_file_content', {
        TargetFile: '/repo/app.go',
        ReplacementChunks: JSON.stringify([{ TargetContent: 'x', ReplacementContent: 'y' }]),
      }),
      {
        toolName: 'MultiEdit',
        toolInput: {
          file_path: '/repo/app.go',
          edits: [{ old_string: 'x', new_string: 'y' }],
        },
      },
    )
    // Unparseable / truncated ReplacementChunks stays intact so downstream clipped() marks counts inexact.
    assert.deepEqual(
      mapToolCall('multi_replace_file_content', {
        TargetFile: '/repo/app.go',
        ReplacementChunks: '[{"TargetContent":"x","ReplacementContent":"long\n…（已截断，共 40 字节）',
      }),
      {
        toolName: 'MultiEdit',
        toolInput: {
          file_path: '/repo/app.go',
          ReplacementChunks: '[{"TargetContent":"x","ReplacementContent":"long\n…（已截断，共 40 字节）',
        },
      },
    )
    // edit_file with batch Edits becomes MultiEdit with canonical edits; single edit_file stays Edit.
    assert.deepEqual(
      mapToolCall('edit_file', {
        Path: '/repo/app.go',
        Edits: [
          { Target: 'foo', Replacement: 'bar' },
          { Target: 'baz', Replacement: '' },
        ],
      }),
      {
        toolName: 'MultiEdit',
        toolInput: {
          file_path: '/repo/app.go',
          edits: [
            { old_string: 'foo', new_string: 'bar' },
            { old_string: 'baz', new_string: '' },
          ],
        },
      },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        name: 'default_api:edit_file',
        rawInput: {
          Path: '/repo/app.go',
          Edits: JSON.stringify([{ Target: 'a', Replacement: 'b' }]),
        },
      }),
      {
        toolName: 'MultiEdit',
        toolInput: {
          file_path: '/repo/app.go',
          edits: [{ old_string: 'a', new_string: 'b' }],
        },
      },
    )
    assert.deepEqual(
      mapPermissionToolCall({
        rawInput: {
          Path: '/repo/inferred.go',
          Edits: [{ Target: 'a', Replacement: 'b' }],
        },
      }),
      {
        toolName: 'MultiEdit',
        toolInput: {
          file_path: '/repo/inferred.go',
          edits: [{ old_string: 'a', new_string: 'b' }],
        },
      },
    )
    assert.deepEqual(
      mapToolCall('edit_file', { Path: '/repo/single.go', Target: 'old', Replacement: 'new' }),
      {
        toolName: 'Edit',
        toolInput: { file_path: '/repo/single.go', old_string: 'old', new_string: 'new' },
      },
    )
    assert.deepEqual(
      mapToolCall('edit_file', {
        Path: '/repo/nullable.go',
        Target: null,
        Replacement: null,
        Edits: [{ Target: 'old', Replacement: 'new' }],
      }),
      {
        toolName: 'MultiEdit',
        toolInput: { file_path: '/repo/nullable.go', edits: [{ old_string: 'old', new_string: 'new' }] },
      },
    )
  })

  it('reserves the content sub-slot before tool_calls so late content never shifts tool_use item IDs (#35572)', () => {
    const base = {
      step_index: 0,
      source: 'MODEL',
      type: 'PLANNER_RESPONSE',
      status: 'DONE',
      created_at: '2026-12-10T10:00:00Z',
      tool_calls: [{ name: 'view_file', args: { AbsolutePath: '/repo/a.go' } }],
    }
    const withoutText = stepsToItems([base]).items
    const withText = stepsToItems([{ ...base, content: 'Inspecting a.go' }]).items
    assert.deepEqual(withoutText.map((it) => [it.kind, it.id.slice(it.id.indexOf('#'))]), [['tool_use', '#1']])
    assert.deepEqual(withText.map((it) => [it.kind, it.id.slice(it.id.indexOf('#'))]), [['text', '#0'], ['tool_use', '#1']])
    assert.equal(withText[1].id, withoutText[0].id)

    const thinkOnly = stepsToItems([{ ...base, thinking: 'Check a.go' }]).items
    const thinkAndText = stepsToItems([{ ...base, thinking: 'Check a.go', content: 'Inspecting a.go' }]).items
    assert.deepEqual(thinkOnly.map((it) => [it.kind, it.id.slice(it.id.indexOf('#'))]), [['thinking', '#0'], ['tool_use', '#2']])
    assert.deepEqual(thinkAndText.map((it) => [it.kind, it.id.slice(it.id.indexOf('#'))]), [['thinking', '#0'], ['text', '#1'], ['tool_use', '#2']])
    assert.equal(thinkAndText[2].id, thinkOnly[1].id)
  })
})
