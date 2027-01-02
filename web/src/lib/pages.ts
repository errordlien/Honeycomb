// Every page of the admin UI, in the groups the menu shows them in. A new page
// is one line here: the menu and the routing both come from this list.
import type { Component } from 'svelte';
import AI from '../pages/AI.svelte';
import Advanced from '../pages/Advanced.svelte';
import Backups from '../pages/Backups.svelte';
import Bridges from '../pages/Bridges.svelte';
import Calls from '../pages/Calls.svelte';
import Dashboard from '../pages/Dashboard.svelte';
import Monitor from '../pages/Monitor.svelte';
import Portal from '../pages/Portal.svelte';
import Proxy from '../pages/Proxy.svelte';
import Push from '../pages/Push.svelte';
import Settings from '../pages/Settings.svelte';
import SignIn from '../pages/SignIn.svelte';
import Swarm from '../pages/Swarm.svelte';
import Tools from '../pages/Tools.svelte';
import Updates from '../pages/Updates.svelte';
import Usage from '../pages/Usage.svelte';
import Users from '../pages/Users.svelte';

export interface Page {
  id: string;
  label: string;
  component: Component<any>;
  // What the page is given. arg is what follows the slash in #advanced/synapse.
  props?: (arg: string) => Record<string, unknown>;
}

export interface Group {
  label: string;
  pages: Page[];
}

export const groups: Group[] = [
  {
    label: 'Overview',
    pages: [
      { id: 'dashboard', label: 'Dashboard', component: Dashboard },
      { id: 'monitor', label: 'Monitor', component: Monitor },
      { id: 'usage', label: 'Usage', component: Usage },
    ],
  },
  {
    label: 'Messaging',
    pages: [
      { id: 'bridges', label: 'Bridges', component: Bridges },
      { id: 'calls', label: 'Calls', component: Calls },
      { id: 'push', label: 'Push', component: Push },
    ],
  },
  {
    label: 'People',
    pages: [
      { id: 'users', label: 'Users', component: Users },
      { id: 'signin', label: 'Sign-in', component: SignIn },
      { id: 'me', label: 'My account', component: Portal, props: () => ({ admin: true }) },
    ],
  },
  {
    label: 'AI',
    pages: [
      { id: 'swarm', label: 'Swarm', component: Swarm },
      { id: 'ai', label: 'AI access', component: AI },
      { id: 'tools', label: 'AI tools', component: Tools },
    ],
  },
  {
    label: 'System',
    pages: [
      { id: 'backups', label: 'Backups', component: Backups },
      { id: 'updates', label: 'Updates', component: Updates },
      { id: 'proxy', label: 'Proxy & checks', component: Proxy },
      { id: 'settings', label: 'Settings', component: Settings },
      { id: 'advanced', label: 'Advanced', component: Advanced, props: (arg) => ({ service: arg || 'synapse' }) },
    ],
  },
];

const all = groups.flatMap((g) => g.pages);

// An address that names no page shows the Dashboard.
export function findPage(id: string): Page {
  return all.find((p) => p.id === id) ?? all[0];
}
