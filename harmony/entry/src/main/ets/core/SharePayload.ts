/** Pure incoming system-share payload parser. Stages shared content as a draft; never auto-sends. */

import type { ShareExtensionPayload } from './ShareExtensionFlow';
import { normalizeIncomingShare } from './ShareExtensionFlow';
import type { XiaoYiRoute } from './XiaoYiRoutes';
import { createXiaoYiRoute, formatSharedDraftText } from './XiaoYiRoutes';

export interface ShareRecordInput {
  utd?: string;
  content?: string;
  uri?: string;
  title?: string;
  description?: string;
}

export interface ShareParseResult {
  hasContent: boolean;
  title: string;
  text: string;
  url: string;
  draftText: string;
  route?: XiaoYiRoute;
}

export function parseShareRecords(
  records: readonly ShareRecordInput[],
  fallbackUri: string = '',
  fallbackParams?: Record<string, Object>
): ShareParseResult {
  return shareDraftRoute(normalizeIncomingShare(records, fallbackUri, fallbackParams));
}

export function shareDraftRoute(payload: ShareExtensionPayload): ShareParseResult {
  const title = payload.title;
  const url = payload.url;
  const text = payload.text || (!title && !url ? payload.draftText : '');
  const draftText = formatSharedDraftText(title, text, url);
  if (!draftText) {
    return { hasContent: false, title: '', text: '', url: '', draftText: '' };
  }

  const route = createXiaoYiRoute('share');
  route.title = title;
  route.text = text;
  route.url = url;
  return {
    hasContent: true,
    title: title,
    text: text,
    url: url,
    draftText: draftText,
    route: route
  };
}
