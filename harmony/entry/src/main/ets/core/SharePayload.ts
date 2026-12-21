/** Pure incoming system-share payload parser. Stages shared content as a draft; never auto-sends. */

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

const MAX_RECORDS: number = 16;
const MAX_TITLE: number = 256;
const MAX_TEXT: number = 8000;
const MAX_URL: number = 2048;

function cleanText(raw: string, maxChars: number): string {
  const stripped = (raw || '').replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/g, '').trim();
  if (!stripped) return '';
  const chars = Array.from(stripped);
  return chars.length > maxChars ? chars.slice(0, maxChars).join('') : stripped;
}

function isValidTcpPort(port: string): boolean {
  if (!/^\d{1,5}$/.test(port)) return false;
  const num = Number(port);
  return Number.isInteger(num) && num >= 1 && num <= 65535;
}

function isValidHttpAuthority(authority: string): boolean {
  if (!authority || authority.includes('@') || authority.includes('\\')) return false;
  if (authority.startsWith('[')) {
    const close = authority.indexOf(']');
    if (close <= 1) return false;
    const inner = authority.slice(1, close);
    if (!inner.includes(':') || !/^[0-9a-fA-F:.]+$/.test(inner)) return false;
    const tail = authority.slice(close + 1);
    if (tail && (!tail.startsWith(':') || !isValidTcpPort(tail.slice(1)))) return false;
    return true;
  }
  if (authority.includes('[') || authority.includes(']')) return false;
  const colonIdx = authority.indexOf(':');
  let host = authority;
  if (colonIdx >= 0) {
    if (authority.indexOf(':', colonIdx + 1) >= 0) return false;
    if (!isValidTcpPort(authority.slice(colonIdx + 1))) return false;
    host = authority.slice(0, colonIdx);
  }
  return !!host && !host.startsWith('.') && !host.endsWith('.') && !host.includes('..') &&
    /^[a-zA-Z0-9.-]+$/.test(host);
}

function cleanHttpUrl(raw: string): string {
  const trimmed = (raw || '').trim();
  if (!trimmed || trimmed.length > MAX_URL || /[\u0000-\u001f\u007f\s\\]/.test(trimmed)) return '';
  const match = /^https?:\/\/([^/?#]+)/i.exec(trimmed);
  if (!match || !isValidHttpAuthority(match[1])) return '';
  return trimmed;
}

function isUrlText(value: string): boolean {
  return !!cleanHttpUrl(value);
}

/** Extract bounded title, text, and HTTP(S) URL from ShareKit records or Want fallback fields. */
export function parseShareRecords(
  records: readonly ShareRecordInput[],
  fallbackUri: string = '',
  fallbackParams?: Record<string, Object>
): ShareParseResult {
  let title = '';
  let url = '';
  const textParts: string[] = [];

  const capped = records.slice(0, MAX_RECORDS);
  for (let i = 0; i < capped.length; i++) {
    const rec = capped[i];
    const recTitle = cleanText(rec.title || '', MAX_TITLE);
    const recContent = cleanText(rec.content || '', MAX_TEXT);
    const recDesc = cleanText(rec.description || '', MAX_TEXT);
    const recUri = cleanHttpUrl(rec.uri || '');

    if (!title && recTitle) title = recTitle;
    if (!url && recUri) url = recUri;
    if (recContent) {
      if (!url && isUrlText(recContent)) {
        url = cleanHttpUrl(recContent);
      } else {
        textParts.push(recContent);
      }
    }
    if (recDesc && recDesc !== recContent && recDesc !== recTitle) {
      textParts.push(recDesc);
    }
  }

  if (!url && fallbackUri) {
    url = cleanHttpUrl(fallbackUri);
  }
  if (fallbackParams) {
    const paramText = fallbackParams['ohos.extra.param.key.shareAbstract'] ||
      fallbackParams['text'] ||
      fallbackParams['content'];
    const paramTitle = fallbackParams['ohos.extra.param.key.shareTitle'] || fallbackParams['title'];
    const paramUrl = fallbackParams['ohos.extra.param.key.shareUrl'] || fallbackParams['url'];
    if (!title && typeof paramTitle === 'string') title = cleanText(paramTitle, MAX_TITLE);
    if (!url && typeof paramUrl === 'string') url = cleanHttpUrl(paramUrl);
    if (textParts.length === 0 && typeof paramText === 'string') {
      const cleaned = cleanText(paramText, MAX_TEXT);
      if (cleaned) textParts.push(cleaned);
    }
  }

  const text = cleanText(textParts.join('\n'), MAX_TEXT);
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
