import { isDebugAppBuild, isDebugLoopbackMockUrl } from './HubTransport';

export { isDebugAppBuild, isDebugLoopbackMockUrl };

export interface DebugMockHubLaunch {
  url: string;
  token: string;
  appearance?: number;
  language?: string;
  section?: string;
}

/** Want parameters are untrusted even in a debug bundle. Never accept a host or credential from pairing state. */
export function parseDebugMockHubLaunch(params: Record<string, Object> | undefined,
  debugBuild: boolean = isDebugAppBuild()): DebugMockHubLaunch | undefined {
  if (!params || debugBuild !== true) return undefined;
  const url = params['mockHubUrl'];
  if (typeof url !== 'string' || !isDebugLoopbackMockUrl(url, debugBuild)) return undefined;
  const token = params['mockHubToken'] ?? 'mock';
  if (typeof token !== 'string' || !/^[\x21-\x7e]{1,128}$/.test(token)) return undefined;
  const appearance = params['mockAppearance'];
  const language = params['mockLanguage'];
  const section = params['mockSection'];
  if (appearance !== undefined && appearance !== 'light' && appearance !== 'dark') return undefined;
  if (language !== undefined && language !== 'en-US' && language !== 'zh-CN') return undefined;
  if (section !== undefined && section !== 'assistant') return undefined;
  return {
    url: url,
    token: token,
    appearance: appearance === 'light' ? 1 : appearance === 'dark' ? 2 : undefined,
    language: typeof language === 'string' ? language : undefined,
    section: typeof section === 'string' ? section : undefined
  };
}
