import { QuickCommandEntry } from '../core/QuickCommandPalette';
import { NativeEnvironment } from '../platform/NativeEnvironment';
import { NativeLiveView } from '../platform/NativeLiveView';
import { ClientModel } from './ClientModel';
import { ResourceRow } from './Wire';

export interface ShellNavigationCommandHost {
  model: () => ClientModel;
  environment: () => NativeEnvironment;
  liveView: () => NativeLiveView;
  openPickedChat: (row: ResourceRow) => void;
  openSpace: (space: string) => void;
  openComputers: () => void;
  supportsWorkbench: () => boolean;
  toggleInspector: () => void;
  switchWorkbenchTab: (tab: number) => void;
  openTokenUsage: () => void;
  openXiaoYi: () => void;
  liveViewPublished: () => void;
  openNotificationSettings: () => void;
  openStarred: () => void;
  openArchived: () => void;
  exportChat: () => void;
  openStandingAuth: () => void;
  openFullSearch: () => void;
  openAllChats: () => void;
  openSpaces: () => void;
  openDirections: () => void;
  openInboxHistory: () => void;
  openPushIntercepts: () => void;
  openOwnerApproval: () => void;
  openStorageMap: () => void;
}

export async function executeShellQuickCommand(entry: QuickCommandEntry, host: ShellNavigationCommandHost): Promise<void> {
  if (entry.category === 'agents') {
    const model = host.model();
    const rows = model.directoryReady && model.directorySessions.length ? model.directorySessions : model.sessions;
    const target = rows.find((row: ResourceRow) =>
      (entry.sessionKey && row.key() === entry.sessionKey) || (entry.sessionId && row.id === entry.sessionId)
    );
    if (target) host.openPickedChat(target);
    return;
  }
  switch (entry.id) {
    case 'workspace:persona': host.openSpace('persona'); return;
    case 'workspace:agents': host.openSpace('agents'); return;
    case 'workspace:inbox': if (host.model().inboxPageVisible()) host.openSpace('inbox'); return;
    case 'workspace:todos': if (host.model().todosPageVisible()) host.openSpace('todo'); return;
    case 'workspace:knowledge': if (host.model().knowledgePageVisible()) host.openSpace('knowledge'); return;
    case 'workspace:health': host.openSpace('health'); return;
    case 'workspace:machines': host.openComputers(); return;
    case 'workspace:settings': host.openSpace('settings'); return;
    case 'action:toggle_workbench': if (host.supportsWorkbench()) host.toggleInspector(); return;
    case 'action:workbench_code': if (host.supportsWorkbench()) host.switchWorkbenchTab(1); return;
    case 'action:workbench_machines': if (host.supportsWorkbench()) host.switchWorkbenchTab(2); return;
    case 'action:open_token_usage': host.openTokenUsage(); return;
    case 'action:open_xiaoyi': host.openXiaoYi(); return;
    case 'action:toggle_theme': {
      const nextMode = host.environment().dark ? 1 : 2;
      try {
        const saved = await host.model().setAppearance(nextMode);
        if (saved && host.model().appearance === nextMode) host.environment().dark = nextMode === 2;
      } catch (_) {}
      return;
    }
    case 'action:liveview_preview': {
      const liveView = host.liveView();
      if (!liveView.enabled) return;
      liveView.publishSample('needsYou').then((ok: boolean) => {
        if (ok) host.liveViewPublished();
      }).catch(() => {});
      host.openNotificationSettings();
      return;
    }
    case 'action:open_starred': host.openStarred(); return;
    case 'action:open_archived': host.openArchived(); return;
    case 'action:export_chat': host.exportChat(); return;
    case 'action:open_standing_auth': host.openStandingAuth(); return;
    case 'action:open_full_search': host.openFullSearch(); return;
    case 'action:open_all_chats': host.openAllChats(); return;
    case 'action:open_spaces': host.openSpaces(); return;
    case 'action:open_directions': host.openDirections(); return;
    case 'action:open_notifications': host.openInboxHistory(); return;
    case 'action:open_push_intercepts': host.openPushIntercepts(); return;
    case 'action:open_owner_approval': host.openOwnerApproval(); return;
    case 'action:open_storage_map': host.openStorageMap(); return;
  }
}
