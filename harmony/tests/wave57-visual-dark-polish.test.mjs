import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { formatActionBatchExpiresLabel } from '../entry/src/main/ets/core/ActionBatchApproval.ts';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');

function readRepoFile(relPath) {
  return fs.readFileSync(path.join(ROOT, relPath), 'utf8');
}

test('formatActionBatchExpiresLabel formats RFC3339 timestamps as clean UTC labels and keeps fallbacks', () => {
  assert.equal(formatActionBatchExpiresLabel('2026-12-17T06:57:44.305Z'), '2026-12-17 06:57 UTC');
  assert.equal(formatActionBatchExpiresLabel('2026-12-31T15:05:00+08:00'), '2026-12-31 07:05 UTC');
  assert.equal(formatActionBatchExpiresLabel('  '), '');
  assert.equal(formatActionBatchExpiresLabel('custom-deadline'), 'custom-deadline');
});

test('Index.ets applies dark-mode ink tint on header menu symbols and reserves full phone chrome width', () => {
  const indexSrc = readRepoFile('harmony/entry/src/main/ets/pages/Index.ets');
  assert.match(indexSrc, /SymbolGlyph\(\)\.attributeModifier\(item\.symbolIcon\)\.fontSize\(Tokens\.symbolFont\)\.fontColor\(\[Colors\.ink\]\)/);
  assert.match(indexSrc, /adminMenus\([\s\S]*?new SymbolGlyphModifier\(\$r\('sys\.symbol\.arrow_clockwise'\)\)\.fontColor\(\[Colors\.ink\]\)/);
  assert.match(indexSrc, /extensionMenus\([\s\S]*?new SymbolGlyphModifier\(\$r\('sys\.symbol\.arrow_clockwise'\)\)\.fontColor\(\[Colors\.ink\]\)/);
  assert.match(readRepoFile('harmony/entry/src/main/ets/models/ShellPhoneNavigation.ets'), /const pinnedReserve = pinnedCount \* \(action \+ gap\);[\s\S]*?pinnedReserve \+ 8 \+ gap \* 4;/);
});

test('the decision pager chevron uses the legible disabled color in Dark Mode', () => {
  const approval = readRepoFile('harmony/entry/src/main/ets/components/AssistantApprovalCard.ets');
  assert.match(approval, /PhoneOutlineIcon\(\{\s*name:\s*'decisionChevron',\s*color:\s*canMoveDecision\(next\)\s*\?\s*Colors\.ink\s*:\s*\(Colors\.systemControls && Colors\.styleID\s*===\s*'glass'\s*\?\s*\$r\('app\.color\.decision_pager_disabled'\)\s*:\s*Colors\.secondary\)\s*\}\)/);
  const darkColors = JSON.parse(readRepoFile('harmony/entry/src/main/resources/dark/element/color.json'));
  const entry = darkColors.color.find((c) => c.name === 'decision_pager_disabled');
  assert.equal(entry?.value, '#A8A8B0');
});

test('PhoneSessionHeading wraps OpenAI emblem in dark-mode contrast badge and ActionBatch omits redundant plain summary', () => {
  const headingSrc = readRepoFile('harmony/entry/src/main/ets/components/PhoneSessionHeading.ets');
  assert.match(headingSrc, /project_agent_openai[\s\S]*?backgroundColor\(this\.env\.dark \? Colors\.ink : Color\.Transparent\)/);

  const batchCardSrc = readRepoFile('harmony/entry/src/main/ets/components/ActionBatchApprovalCard.ets');
  assert.match(batchCardSrc, /formatActionBatchExpiresLabel\(this\.view\.expiresAt\)/);

  const decisionFormSrc = readRepoFile('harmony/entry/src/main/ets/components/InteractionDecisionForm.ets');
  assert.match(decisionFormSrc, /if \(!this\.actionBatchView\(\)\) \{\s*this\.permissionPlainExplanationSection\(\)\s*\}/);
});

test('UI v17 chart deduplicates leading header title and boosts Dark-Mode axis/goal contrast', () => {
  const extSrc = readRepoFile('harmony/entry/src/main/ets/components/ExtensionView.ets');
  assert.match(extSrc, /private hasDuplicateLeadingHeaderTitle\(\): boolean/);
  assert.match(extSrc, /!this\.hasDuplicateLeadingHeaderTitle\(\)/);

  const chartSrc = readRepoFile('harmony/entry/src/main/ets/components/AssistantChartV17View.ets');
  assert.match(chartSrc, /const TICK_FONT: number = 11\.5;/);
  assert.match(chartSrc, /const LABEL_AREA_H: number = 22;/);
  assert.match(chartSrc, /isDark \? palette\.ink : palette\.inkSecondary/);
  assert.match(chartSrc, /X-axis category labels[\s\S]*?fillStyle = palette\.inkSecondary;/);
});

test('Workflow card, remote call capsule, CoreTasks detail padding, CardLinks, AgentList fade, and Talk hint are polished', () => {
  const workflowSrc = readRepoFile('harmony/entry/src/main/ets/components/WorkflowSubagentCards.ets');
  assert.match(workflowSrc, /this\.run\.running \? Colors\.ink : Colors\.secondary/);
  assert.match(workflowSrc, /bottom: Tokens\.spaceM/);
  assert.match(workflowSrc, /\.margin\(\{ bottom: Tokens\.spaceXs \}\)/);

  const callSrc = readRepoFile('harmony/entry/src/main/ets/components/CallReturnPill.ets');
  const remoteIdx = callSrc.indexOf("id('call.live.remote.end')");
  assert.ok(remoteIdx > 0);
  const remoteTail = callSrc.slice(remoteIdx, remoteIdx + 420);
  assert.match(remoteTail, /\.clip\(true\)/);
  assert.equal(remoteTail.includes('BlurStyle.COMPONENT_THICK'), false);

  const tasksSrc = readRepoFile('harmony/entry/src/main/ets/components/CoreTasksView.ets');
  assert.match(tasksSrc, /bottom: Tokens\.section \+ Tokens\.spaceL/);

  const linksSrc = readRepoFile('harmony/entry/src/main/ets/components/CardLinksView.ets');
  assert.match(linksSrc, /arrow_up_right[\s\S]*?\.fontColor\(\[Colors\.secondary\]\)/);

  const agentsSrc = readRepoFile('harmony/entry/src/main/ets/components/AgentListPage.ets');
  assert.match(agentsSrc, /\.contentEndOffset\(Tokens\.spaceM\)/);
  assert.match(agentsSrc, /\.fadingEdge\(true, \{ fadingEdgeLength: LengthMetrics\.vp\(Tokens\.spaceL\) \}\)/);

  const talkSrc = readRepoFile('harmony/entry/src/main/ets/components/ComposerTalkCapsule.ets');
  assert.match(talkSrc, /padding\(\{ left: Tokens\.spaceS, right: Tokens\.spaceS \}\)/);
});
