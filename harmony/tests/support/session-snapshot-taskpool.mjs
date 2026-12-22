import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './arkts-import.mjs';

const worker = new URL('../../entry/src/main/ets/platform/SessionSnapshotWorker.ets', import.meta.url).href;

// Exercise the production worker entry point, including its structured-clone and asynchronous boundary.
export const taskpool = {
  Task: class {
    constructor(fn, ...args) {
      this.args = structuredClone(args);
      this.fn = fn;
    }
  },
  async execute(task) {
    await new Promise(resolve => setImmediate(resolve));
    return task.fn(...task.args);
  }
};

export function registerSnapshotTaskpool() {
  registerHooks({
    resolve(specifier, context, next) {
      // Load the real delegates under the same platform mocks as their owning model.
      if (/\/Client(ConnectionController|SessionStore|InteractionController|ResourceController|MessagingController)\.ets$/.test(context.parentURL))
        context = { ...context, parentURL: new URL('./ClientModel.ets', context.parentURL).href };
      if (context.parentURL?.endsWith('/ClientModel.ets') &&
          ['./ClientConnectionController', './ClientSessionStore', './ClientInteractionController',
            './ClientResourceController', './ClientMessagingController', './ConversationMembership'].includes(specifier) ||
          context.parentURL?.endsWith('/ConversationMembership.ets') && specifier === './Wire')
        return resolveArkTSImport(specifier, context.parentURL);
      if (context.parentURL?.endsWith('/ClientModel.ets') &&
        ['../core/ReconnectEpochFence', '../core/CollaborationRoles', '../core/CollaborationTranscript', '../core/UIPlacementReads',
          '../core/UIPlacementsLegacyCompat', '../core/ConversationPlacements', '../core/SecondaryPlacements', '../core/SavedPromptPlacements',
          '../core/SavedPrompts', '../core/ChatDiagnostics', '../core/MentionMenu', '../core/LocalRagEngine'].includes(specifier))
        return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
      if (context.parentURL && specifier.startsWith('.') &&
        ['/UIPlacementReads.ts', '/ConversationPlacements.ts', '/UIPlacementProjection.ts',
          '/SavedPromptPlacements.ts', '/SecondaryPlacements.ts'].some(path => context.parentURL.endsWith(path)))
        return resolveArkTSImport(specifier, context.parentURL);
      if (context.parentURL?.endsWith('/Compatibility.ets') && specifier === '../core/EngineSwitch.ts')
        return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
      if (specifier === '../platform/SessionSnapshotWorker') return { url: worker, shortCircuit: true };
      if (context.parentURL === worker && specifier === '@kit.ArkTS') return { url: import.meta.url, shortCircuit: true };
      if (context.parentURL === worker && specifier === '../core/SessionSnapshot')
        return { url: new URL(specifier + '.ts', worker).href, shortCircuit: true };
      return next(specifier, context);
    },
    load(url, context, next) {
      if (url !== worker) return next(url, context);
      const code = readFileSync(new URL(url), 'utf8').replace(/^@Concurrent$/m, '');
      return { format: 'module', source: stripTypeScriptTypes(code), shortCircuit: true };
    }
  });
}
