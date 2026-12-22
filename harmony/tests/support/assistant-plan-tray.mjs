import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { computePlanStartReadiness, parsePlanPermissionReview, previewToWireObject } from '../../entry/src/main/ets/core/ExecutionPermission.ts';

const read = name => readFileSync(new URL(`../../entry/src/main/ets/components/${name}.ets`, import.meta.url), 'utf8');
const cards = read('AssistantCards');
const planFile = read('AssistantPlanCard');
const plan = planFile.match(/export struct AssistantPlanCard \{[^]*?^}/m)[0];

function member(source, name) {
  const match = source.match(new RegExp(`^  (?:private (?:get )?|@Computed get |@Builder )?${name}\\([^]*?^  }`, 'm'));
  assert.ok(match, `missing ${name}`);
  return match[0].replace('@Computed get ', 'get ').replace('@Builder ', '');
}

function component(members, dependencies) {
  const source = stripTypeScriptTypes(`class View {\n${members.join('\n')}\n}`);
  const View = new Function(...Object.keys(dependencies), `return ${source}`)(...Object.values(dependencies));
  return new View();
}

// Run the production slot calls and button chains, omitting only the ArkUI layout containers.
function slot(name) {
  const match = plan.match(new RegExp(`^( +)if \\(this\\.${name}\\) \\{[^]*?^\\1}`, 'm'));
  assert.ok(match, `missing ${name} slot`);
  return match[0];
}

export function planTray(Wire, tr = key => key) {
  const footer = component([
    ...['build', 'pinnedTrayPlan', 'trayPlanAction', 'startPlan', 'startReviewedPlan', 'planReviewFor',
      'trayPlanAllBlocked', 'canStartPlan', 'trayPlanStartLabel', 'planId', 'plan'].map(name => member(plan, name)),
    `pinnedPlanActions(entry, owner) { ${slot('trayButtons')} }`,
    `inlineActions(item) { ${slot('startButton')} }`
  ], { Wire, tr, ForEach, parsePlanPermissionReview, computePlanStartReadiness, previewToWireObject,
    assistantPlanId: new Function('Wire', 'return ' + stripTypeScriptTypes(planFile.match(/function assistantPlanId\([^]*?^}/m)[0]))(Wire) });

  let buttons, mountedKey = '', mountedItem, mountedIndex = 0;
  function Button(label) {
    return {
      label,
      attributeModifier() { return this; }, flexGrow() { return this; }, flexShrink() { return this; },
      id(id) { buttons[id] = this; return this; },
      enabled(value) { this.isEnabled = value; return this; },
      onClick(handler) { this.tap = handler; return this; }
    };
  }
  function ForEach(items, itemBuilder, keyGenerator) {
    for (let index = 0; index < items.length; index++) {
      const item = items[index];
      const nextKey = keyGenerator(item, index);
      if (nextKey !== mountedKey) {
        mountedKey = nextKey;
        mountedItem = item;
        mountedIndex = index;
      }
      buttons = {};
      itemBuilder(mountedItem, mountedIndex);
    }
  }
  const builder = member(cards, 'trayPlanButtons');
  const chains = builder.match(/^ +Button\([^\n]*(?:\n +\.[^\n]*)*/gm);
  assert.equal(chains?.length, 3);
  const tray = component([
    ...['pinnedTrayPlan', 'alignOpenedTrayPlan', 'activateTray', 'trayHeight', 'pinnedPlanActions', 'renderPlan']
      .map(name => member(cards, name)),
    builder.split('\n')[0] + '\n' + chains.join('\n') + '\n}'
  ], { Wire, tr, Button, ButtonStyles: {}, AssistantPlanCard: props => Object.assign(footer, props) });
  return { tray, footer, render() {
    footer.build();
    return buttons;
  } };
}
