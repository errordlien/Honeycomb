// Types and helpers for the mautrix bridgev2 provisioning API (v3), which
// Honeycomb forwards at /api/bridges/<id>/provision/v3/...

import { ApiError } from './api';

/** Bridges send translatable messages either as a plain string or an object. */
export type L10n = string | Record<string, unknown> | null | undefined;

export function msg(m: L10n): string {
  if (!m) return '';
  if (typeof m === 'string') return m;
  for (const k of ['en', 'message', 'text', 'default']) {
    if (typeof m[k] === 'string') return m[k] as string;
  }
  const first = Object.values(m).find((v) => typeof v === 'string');
  return (first as string) ?? '';
}

export interface LoginFlow {
  id: string;
  name: L10n;
  description: L10n;
  relogin_only?: boolean;
}

export interface InputField {
  type: string;
  id: string;
  name: L10n;
  description?: L10n;
  default_value?: string;
  placeholder?: L10n;
  optional?: boolean;
  pattern?: string;
  options?: (string | { value: string; label: L10n })[];
}

export interface CookieSource {
  type: 'cookie' | 'local_storage' | 'request_header' | 'request_body' | 'redirect_url' | 'special';
  name: string;
  cookie_domain?: string;
  request_url_regex?: string;
}

export interface CookieField {
  id: string;
  required: boolean;
  sources: CookieSource[];
  pattern?: string;
}

export interface LoginStep {
  login_id: string;
  type: 'user_input' | 'cookies' | 'display_and_wait' | 'complete' | 'client_http' | 'webauthn';
  step_id: string;
  instructions?: L10n;
  display_and_wait?: { type: 'qr' | 'emoji' | 'code' | 'nothing'; data?: string; image_url?: string; can_cancel?: boolean };
  user_input?: { fields: InputField[] };
  cookies?: { url: string; user_agent?: string; fields: CookieField[] };
  complete?: { user_login_id?: string };
}

export interface WhoamiLogin {
  id: string;
  name: string;
  state_event?: string;
  state_reason?: string;
  state?: { state_event?: string; error?: string; message?: string; reason?: string };
  profile?: { name?: string; username?: string; phone?: string; email?: string };
}

export interface Whoami {
  network?: { displayname?: string; network_url?: string };
  login_flows: LoginFlow[];
  logins: WhoamiLogin[] | null;
  bridge_bot?: string;
}

// A bridge written "me/<id>" logs in as the person signed in to the portal,
// through /api/me; a plain id logs in as the admin's Matrix account.
function provisionBase(bridge: string): string {
  return bridge.startsWith('me/') ? `/api/me/bridges/${bridge.slice(3)}` : `/api/bridges/${bridge}`;
}

async function call<T>(bridge: string, method: 'GET' | 'POST', path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const res = await fetch(`${provisionBase(bridge)}/provision/v3/${path}`, {
    method,
    headers: method === 'POST' ? { 'Content-Type': 'application/json' } : {},
    body: method === 'POST' ? JSON.stringify(body ?? {}) : undefined,
    credentials: 'same-origin',
    signal,
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(data.error ?? data.message ?? `HTTP ${res.status}`, res.status);
  return data as T;
}

const caps = { client_capabilities: [] };

export const whoami = (b: string) => call<Whoami>(b, 'GET', 'whoami');
export const startLogin = (b: string, flow: string) =>
  call<LoginStep>(b, 'POST', `login/start/${encodeURIComponent(flow)}`, caps);
export const submitStep = (b: string, s: LoginStep, values: Record<string, string>) =>
  call<LoginStep>(b, 'POST', `login/step/${enc(s.login_id)}/${enc(s.step_id)}/${s.type}`, values);
export const waitStep = (b: string, s: LoginStep, signal: AbortSignal) =>
  call<LoginStep>(b, 'POST', `login/step/${enc(s.login_id)}/${enc(s.step_id)}/display_and_wait`, {}, signal);
export const cancelLogin = (b: string, loginID: string) => call(b, 'POST', `login/cancel/${enc(loginID)}`);
export const logout = (b: string, id: string) => call(b, 'POST', `logout/${enc(id)}`);

const enc = encodeURIComponent;

/** state of a login, from whichever field this bridge version fills. */
export function loginState(l: WhoamiLogin): { label: string; tone: 'good' | 'warn' | 'bad'; reason: string } {
  const ev = l.state_event ?? l.state?.state_event ?? '';
  const reason = l.state_reason ?? l.state?.message ?? l.state?.error ?? '';
  switch (ev) {
    case 'CONNECTED':
    case 'BACKFILLING':
      return { label: 'Connected', tone: 'good', reason };
    case 'CONNECTING':
    case 'STARTING':
    case 'TRANSIENT_DISCONNECT':
      return { label: 'Connecting', tone: 'warn', reason };
    case 'BAD_CREDENTIALS':
    case 'LOGGED_OUT':
      return { label: 'Needs a new login', tone: 'bad', reason };
    case '':
      return { label: 'Unknown', tone: 'warn', reason };
    default:
      return { label: ev.toLowerCase().replaceAll('_', ' '), tone: 'bad', reason };
  }
}

/**
 * Pulls cookie and header values out of something the user pasted: a
 * "Copy as cURL" command, a raw Cookie header, or name=value pairs.
 */
export function parsePasted(text: string): { cookies: Record<string, string>; headers: Record<string, string> } {
  const cookies: Record<string, string> = {};
  const headers: Record<string, string> = {};
  const addCookies = (s: string) => {
    for (const part of s.split(';')) {
      const i = part.indexOf('=');
      if (i > 0) cookies[part.slice(0, i).trim()] = part.slice(i + 1).trim();
    }
  };
  // Header flags in cURL: -H 'name: value' / --header "name: value" / -b 'cookies'
  const flag = /(?:-H|--header|-b|--cookie)\s+(?:\$?'((?:[^'\\]|\\.)*)'|"((?:[^"\\]|\\.)*)")/g;
  let m: RegExpExecArray | null;
  let sawFlag = false;
  while ((m = flag.exec(text))) {
    sawFlag = true;
    const val = (m[1] ?? m[2] ?? '').replace(/\\(.)/g, '$1');
    const isCookieFlag = /^(-b|--cookie)/.test(m[0]);
    const c = val.indexOf(':');
    if (isCookieFlag) addCookies(val);
    else if (c > 0) {
      const name = val.slice(0, c).trim().toLowerCase();
      const value = val.slice(c + 1).trim();
      if (name === 'cookie') addCookies(value);
      else headers[name] = value;
    }
  }
  if (!sawFlag) {
    // A bare header block or cookie string.
    for (const line of text.split(/\r?\n/)) {
      const c = line.indexOf(':');
      if (c > 0 && /^[A-Za-z-]+$/.test(line.slice(0, c).trim()) && !line.slice(0, c).includes('=')) {
        const name = line.slice(0, c).trim().toLowerCase();
        if (name === 'cookie') addCookies(line.slice(c + 1));
        else headers[name] = line.slice(c + 1).trim();
      } else if (line.includes('=')) addCookies(line);
    }
  }
  return { cookies, headers };
}

/** Fills cookie-step fields from parsed values, by each field's sources. */
export function fillCookieFields(fields: CookieField[], parsed: ReturnType<typeof parsePasted>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const f of fields) {
    for (const src of f.sources) {
      const v =
        src.type === 'cookie' ? parsed.cookies[src.name] :
        src.type === 'request_header' ? parsed.headers[src.name.toLowerCase()] : undefined;
      if (v) {
        out[f.id] = v;
        break;
      }
    }
  }
  return out;
}
