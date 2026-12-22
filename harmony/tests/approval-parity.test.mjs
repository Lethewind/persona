import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier.startsWith('.') && context.parentURL && !/\.(?:ts|ets|js|mjs|json)$/.test(specifier)) {
      const candidate = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
    }
    return nextResolve(specifier, context);
  }
});

const approvalExplain = await import('../entry/src/main/ets/core/ApprovalExplanation.ts');
const workPresentation = await import('../entry/src/main/ets/core/WorkPresentation.ts');

const testDir = new URL('.', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', testDir);
const etsRoot = new URL('../entry/src/main/ets/', testDir);
const serverI18nRoot = new URL('../../server/internal/i18n/locales/', testDir);

function loadStringMap(relPath) {
  const json = JSON.parse(readFileSync(new URL(relPath, resRoot), 'utf8'));
  const map = new Map();
  for (const entry of json.string || []) map.set(entry.name, entry.value);
  return map;
}

test('N14: benign redirects produce identical read-only summary as plain variant while real redirects stay unknown', () => {
  const plain = approvalExplain.approvalAction({
    kind: 'permission',
    tool_name: 'Bash',
    tool_input: { command: 'find ~/Documents/notes -maxdepth 2 | sort' }
  });
  const withNullRedirect = approvalExplain.approvalAction({
    kind: 'permission',
    tool_name: 'Bash',
    tool_input: { command: 'find ~/Documents/notes -maxdepth 2 2>/dev/null | sort' }
  });
  assert.deepEqual(plain, { verbs: ['read_files'], impact: 'local_read', complex: false });
  assert.deepEqual(withNullRedirect, plain);

  for (const benignCmd of [
    'ls -la >/dev/null',
    'grep foo bar.txt &>/dev/null',
    'cat README.md 2>&1 | head -n 5'
  ]) {
    const res = approvalExplain.approvalAction({
      kind: 'permission',
      tool_name: 'Bash',
      tool_input: { command: benignCmd }
    });
    assert.deepEqual(res, { verbs: ['read_files'], impact: 'local_read', complex: false }, benignCmd);
  }

  // Real-file redirections, suffixed tricks, force-clobber, and input redirects remain conservative unknown.
  for (const unsafeCmd of [
    'ls > out.txt',
    'ls 2>/dev/null.pwned',
    'ls >&1.pwned',
    'ls >| /dev/null',
    'cat < secret.txt',
    'find . -exec rm {} ; 2>/dev/null'
  ]) {
    const res = approvalExplain.approvalAction({
      kind: 'permission',
      tool_name: 'Bash',
      tool_input: { command: unsafeCmd }
    });
    assert.equal(res.complex, true, unsafeCmd);
    assert.equal(res.impact, 'unknown', unsafeCmd);
  }

  // Policy literalShellCommands stays unloosened.
  assert.equal(approvalExplain.literalShellCommands('find . 2>/dev/null'), undefined);
});

test('N14: sentence-cases joined approval action phrases across all four locales', () => {
  for (const [dir, locale] of [
    ['base', 'en'],
    ['en_US', 'en'],
    ['zh_CN', 'zh-CN'],
    ['ja_JP', 'ja-JP']
  ]) {
    const strings = loadStringMap(`${dir}/element/wave38c_meetings_ext_approvals.json`);
    const trFn = (key) => strings.get(key) ?? key;
    const plain = approvalExplain.approvalAction({
      kind: 'permission',
      tool_name: 'Bash',
      tool_input: { command: 'find ~/notes | sort && echo done' }
    });
    const redirected = approvalExplain.approvalAction({
      kind: 'permission',
      tool_name: 'Bash',
      tool_input: { command: 'find ~/notes 2>/dev/null | sort && echo done' }
    });
    assert.deepEqual(redirected, plain);
    const sentence = approvalExplain.formatApprovalActionSentence(redirected, trFn, locale);
    assert.equal(sentence, approvalExplain.formatApprovalActionSentence(plain, trFn, locale));
    if (locale === 'en') {
      assert.equal(sentence, 'Inspect local files and display text.');
    }
  }

  assert.deepEqual(
    approvalExplain.sentenceCaseActions(['Inspect local files', 'Display text', 'MCP tool call', 'GitHub action']),
    ['Inspect local files', 'display text', 'MCP tool call', 'GitHub action']
  );
});

test('N13: pending permission card marks matching tool step as work_awaiting_approval and distinguishes approval denials', async () => {
  const approvalWait = await import('../entry/src/main/ets/core/ApprovalWait.ts');

  const stepNoResult = {
    kind: 'tool',
    id: 'step-1',
    use: { id: 'u1', kind: 'tool_use', tool_use_id: 'call-1', tool_name: 'Bash', tool_input: { command: 'rm -rf tmp' }, ts: '2026-12-16T01:00:00Z' },
    failed: false,
    images: []
  };
  assert.equal(workPresentation.workToolStatus(stepNoResult, false, true), 'work_awaiting_approval');
  assert.equal(workPresentation.workToolStatus(stepNoResult, true, true), 'work_awaiting_approval');
  assert.equal(workPresentation.workToolStatus(stepNoResult, false, false), 'work_no_result');

  // Structured denied outcome and shipped receipt prefixes classify as work_denied; OS Permission denied stays failed.
  const structuredDenied = {
    ...stepNoResult,
    failed: true,
    result: { id: 'r1', kind: 'tool_result', is_error: true, outcome: { status: 'denied' }, text: 'Declined' }
  };
  assert.equal(workPresentation.workToolStatus(structuredDenied, false, true), 'work_denied');

  const osDenied = {
    ...stepNoResult,
    failed: true,
    result: { id: 'r2', kind: 'tool_result', is_error: true, text: 'cat: /root/file: Permission denied' }
  };
  assert.equal(workPresentation.workToolStatus(osDenied, false, false), 'failed');

  for (const lang of ['en', 'zh-Hans', 'ja']) {
    const receipts = JSON.parse(readFileSync(new URL(`${lang}/agent-receipts.json`, serverI18nRoot), 'utf8'));
    for (const key of ['perm_prefix_owner', 'perm_prefix_dispatcher', 'perm_prefix_chain', 'perm_prefix_policy']) {
      const prefix = receipts[key];
      assert.ok(prefix, `missing ${lang}/${key}`);
      const legacyDenied = {
        ...stepNoResult,
        failed: true,
        result: { id: `r-${lang}-${key}`, kind: 'tool_result', is_error: true, text: `${prefix} details` }
      };
      assert.equal(workPresentation.workToolStatus(legacyDenied, false, false), 'work_denied', `${lang}/${key}`);
      // Non-error output quoting the prefix must not be relabelled as denied.
      const quotedOk = {
        ...stepNoResult,
        failed: false,
        result: { id: `ok-${lang}-${key}`, kind: 'tool_result', is_error: false, text: `${prefix} quoted` }
      };
      assert.equal(workPresentation.workToolStatus(quotedOk, false, false), 'done', `non-error ${lang}/${key}`);
    }
  }

  // One-to-one step assignment: tool_use_id wins, command fallback pins finished calls, display mirrors skipped.
  const steps = [
    {
      kind: 'tool', id: 's-finished',
      use: { id: 'u0', kind: 'tool_use', tool_name: 'Bash', tool_input: { command: 'ls -la' }, ts: '2026-12-16T01:00:00Z' },
      result: { id: 'r0', kind: 'tool_result', text: 'ok' }, failed: false, images: []
    },
    {
      kind: 'tool', id: 's-live-id',
      use: { id: 'u1', kind: 'tool_use', tool_use_id: 'tu-99', tool_name: 'Bash', tool_input: { command: 'git status' }, ts: '2026-12-16T01:00:05Z' },
      failed: false, images: []
    },
    {
      kind: 'tool', id: 's-live-cmd',
      use: { id: 'u2', kind: 'tool_use', tool_name: 'Bash', tool_input: { command: 'ls -la' }, ts: '2026-12-16T01:00:10Z' },
      failed: false, images: []
    }
  ];
  const decisions = [
    {
      id: 'd-id', kind: 'permission', status: 'open', machine: 'm1', session: 'sess-1',
      raw: JSON.stringify({ kind: 'permission', tool_use_id: 'tu-99', tool_input: { command: 'git status' }, created_at: '2026-12-16T01:00:06Z' })
    },
    {
      id: 'd-finished', kind: 'permission', status: 'open', machine: 'm1', session: 'sess-1',
      raw: JSON.stringify({ kind: 'permission', tool_input: { command: 'ls -la' }, created_at: '2026-12-16T01:00:02Z' })
    },
    {
      id: 'd-mirror', kind: 'permission', status: 'open', machine: 'm1', session: 'sess-1',
      raw: JSON.stringify({ kind: 'permission', display_only: true, tool_input: { command: 'ls -la' }, created_at: '2026-12-16T01:00:11Z' })
    }
  ];
  const awaiting = approvalWait.awaitingApprovalStepIds(decisions, steps, 'm1', 'sess-1');
  assert.deepEqual(awaiting, ['s-live-id']);
});

test('Point A & i18n: decision_scope_commands warns about later change/delete commands and work_awaiting_approval exists in all 4 locales', () => {
  const expectedPatterns = {
    base: /change or delete/i,
    en_US: /change or delete/i,
    zh_CN: /修改或删除/,
    ja_JP: /変更.*削除/
  };
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const strings = loadStringMap(`${locale}/element/string.json`);
    const scope = strings.get('decision_scope_commands') || '';
    assert.match(scope, expectedPatterns[locale], `${locale} decision_scope_commands: ${scope}`);
    const waiting = strings.get('work_awaiting_approval') || '';
    assert.ok(waiting.length > 0, `${locale} missing work_awaiting_approval`);
  }

  // Verify UI wiring in Conversation, ConversationWork, and BeautifulUI.
  const convSrc = readFileSync(new URL('components/Conversation.ets', etsRoot), 'utf8');
  const rowSrc = readFileSync(new URL('components/ConversationMessageRow.ets', etsRoot), 'utf8');
  const workSrc = readFileSync(new URL('components/ConversationWork.ets', etsRoot), 'utf8');
  const buiSrc = readFileSync(new URL('components/BeautifulUI.ets', etsRoot), 'utf8');
  assert.match(convSrc, /ConversationMessageRow\(\{/);
  assert.match(rowSrc, /awaitingStepIds:.*awaitingApprovalStepIds\(/);
  assert.match(workSrc, /awaitingApproval/);
  assert.match(workSrc, /work_awaiting_approval/);
  assert.match(buiSrc, /awaitingStepIds/);
  assert.match(buiSrc, /work_awaiting_approval/);
  assert.match(buiSrc, /work_no_result/);
});

test('N13 regressions: projectToolTurn null result, non-permission/mirror cards, and denial receipt with failed outcome', async () => {
  const domain = await import('../entry/src/main/ets/core/Domain.ts');
  const approvalWait = await import('../entry/src/main/ets/core/ApprovalWait.ts');

  // 1. Real projectToolTurn unfinished steps carry result: null and results: [].
  const turn = domain.projectToolTurn('turn-1', [
    {
      id: 'u-perm',
      seq: 1,
      role: 'assistant',
      kind: 'tool_use',
      tool_use_id: 'tu-perm',
      tool_name: 'Bash',
      tool_input: { command: 'rm -rf build' },
      ts: '2026-12-16T02:00:00Z'
    },
    {
      id: 'u-ask',
      seq: 2,
      role: 'assistant',
      kind: 'tool_use',
      tool_use_id: 'tu-ask',
      tool_name: 'AskUserQuestion',
      tool_input: { question: 'Proceed?' },
      ts: '2026-12-16T02:00:01Z'
    },
    {
      id: 'u-cmd-sibling',
      seq: 3,
      role: 'assistant',
      kind: 'tool_use',
      tool_use_id: 'tu-sibling',
      tool_name: 'Bash',
      tool_input: { command: 'rm -rf build' },
      ts: '2026-12-16T02:00:02Z'
    }
  ], false);

  const toolSteps = turn.inspectionSteps.filter((s) => s.kind === 'tool');
  assert.equal(toolSteps.length, 3);
  assert.equal(toolSteps[0].result, null);

  const decisions = [
    // Authoritative permission card for tu-perm.
    {
      id: 'd-perm',
      kind: 'permission',
      status: 'open',
      machine: 'm1',
      session: 's1',
      raw: JSON.stringify({
        interaction: {
          kind: 'permission',
          machine_id: 'm1',
          session_id: 's1',
          tool_use_id: 'tu-perm',
          tool_input: { command: 'rm -rf build' },
          created_at: '2026-12-16T02:00:00Z'
        }
      })
    },
    // Non-permission question card (and nested question mismatch) sharing tu-ask must be excluded.
    {
      id: 'd-ask',
      kind: 'question',
      status: 'open',
      machine: 'm1',
      session: 's1',
      raw: JSON.stringify({
        interaction: {
          kind: 'question',
          machine_id: 'm1',
          session_id: 's1',
          tool_use_id: 'tu-ask',
          tool_name: 'AskUserQuestion'
        }
      })
    },
    {
      id: 'd-ask-nested',
      kind: 'permission',
      status: 'open',
      machine: 'm1',
      session: 's1',
      raw: JSON.stringify({
        interaction: {
          kind: 'question',
          machine_id: 'm1',
          session_id: 's1',
          tool_use_id: 'tu-ask',
          tool_name: 'AskUserQuestion'
        }
      })
    },
    // Hub approval mirror (mirror_of) with command-only fields must not claim u-cmd-sibling.
    {
      id: 'd-mirror-top',
      kind: 'permission',
      status: 'open',
      machine: 'm1',
      session: 's1',
      raw: JSON.stringify({
        kind: 'permission',
        mirror_of: 'd-perm',
        machine_id: 'm1',
        session_id: 's1',
        tool_input: { command: 'rm -rf build' },
        created_at: '2026-12-16T02:00:03Z'
      })
    },
    {
      id: 'd-mirror-nested',
      kind: 'permission',
      status: 'open',
      machine: 'm1',
      session: 's1',
      raw: JSON.stringify({
        interaction: {
          kind: 'permission',
          mirror_of: 'd-perm',
          machine_id: 'm1',
          session_id: 's1',
          tool_input: { command: 'rm -rf build' },
          created_at: '2026-12-16T02:00:04Z'
        }
      })
    }
  ];

  const awaiting = approvalWait.awaitingApprovalStepIds(decisions, turn.inspectionSteps, 'm1', 's1');
  assert.deepEqual(awaiting, [toolSteps[0].id]);

  // 2. Denial receipt with outcome.status === 'failed' still reports work_denied (not ordinary failed).
  const deniedWithFailedOutcome = {
    ...toolSteps[0],
    failed: true,
    result: {
      id: 'r-denied-failed',
      kind: 'tool_result',
      is_error: true,
      outcome: { status: 'failed' },
      text: 'The owner rejected this tool call from the Persona app.'
    }
  };
  assert.equal(workPresentation.workToolStatus(deniedWithFailedOutcome, false, false), 'work_denied');

  // Non-error ok result quoting the denial text remains done.
  const okQuotingDenial = {
    ...toolSteps[0],
    failed: false,
    result: {
      id: 'r-ok-quote',
      kind: 'tool_result',
      is_error: false,
      outcome: { status: 'ok' },
      text: 'The owner rejected this tool call from the Persona app.'
    }
  };
  assert.equal(workPresentation.workToolStatus(okQuotingDenial, false, false), 'done');
});
