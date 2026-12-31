// The theme is one of the settings that follow a person across Hive apps.
// This browser remembers it too, to have it before they're signed in.
import { get, post } from './api';

export type Theme = 'system' | 'light' | 'dark';

const KEY = 'theme';
const light = matchMedia('(prefers-color-scheme: light)');
const isTheme = (v: unknown): v is Theme => v === 'system' || v === 'light' || v === 'dark';

function remembered(): Theme {
  try {
    const v = localStorage.getItem(KEY);
    if (isTheme(v)) return v;
  } catch {
    // Storage is blocked in this browser.
  }
  // Honeycomb was always dark before there was a choice.
  return 'dark';
}

let current = $state<Theme>(remembered());
let synced = $state(false);
// Counts choices made here, so a slow answer from the server can't undo one.
let choices = 0;

function show() {
  const isLight = current === 'light' || (current === 'system' && light.matches);
  document.documentElement.dataset.theme = isLight ? 'light' : 'dark';
}

function use(next: Theme) {
  current = next;
  try {
    localStorage.setItem(KEY, next);
  } catch {
    // Then it lasts until the page closes.
  }
  show();
}

export const theme = {
  get current() {
    return current;
  },
  /** Whether it goes to the person's other Hive apps. */
  get synced() {
    return synced;
  },
  start() {
    show();
    light.addEventListener('change', show);
  },
  /** Takes over the theme picked in another Hive app, if there is one. */
  async follow() {
    const before = choices;
    try {
      const got = await get<{ synced: boolean; theme: string }>('/api/me/settings');
      synced = got.synced;
      if (before === choices && isTheme(got.theme)) use(got.theme);
    } catch {
      // Not worth bothering anyone about: the remembered theme stands.
    }
  },
  /** Throws if it couldn't be saved for the other apps. */
  async choose(next: Theme) {
    choices++;
    use(next);
    synced = (await post<{ synced: boolean }>('/api/me/settings/theme', { theme: next })).synced;
  },
};
