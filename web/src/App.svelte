<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, type State } from './lib/api';
  import { theme } from './lib/theme.svelte';
  import Login from './pages/Login.svelte';
  import Setup from './pages/Setup.svelte';
  import Dashboard from './pages/Dashboard.svelte';
  import SettingsPage from './pages/Settings.svelte';
  import Advanced from './pages/Advanced.svelte';
  import Proxy from './pages/Proxy.svelte';
  import Bridges from './pages/Bridges.svelte';
  import SignIn from './pages/SignIn.svelte';
  import Push from './pages/Push.svelte';
  import Calls from './pages/Calls.svelte';
  import Swarm from './pages/Swarm.svelte';
  import AI from './pages/AI.svelte';
  import Users from './pages/Users.svelte';
  import Usage from './pages/Usage.svelte';
  import Monitor from './pages/Monitor.svelte';
  import Backups from './pages/Backups.svelte';
  import Updates from './pages/Updates.svelte';
  import Portal from './pages/Portal.svelte';
  import Tools from './pages/Tools.svelte';

  let info = $state<State | null>(null);
  let loadError = $state('');
  let route = $state(location.hash.slice(1) || 'dashboard');
  // Routes can carry one argument: #advanced/bridge-whatsapp.
  let page = $derived(route.split('/')[0]);
  let arg = $derived(route.split('/').slice(1).join('/'));

  const nav = [
    { id: 'dashboard', label: 'Dashboard' },
    { id: 'monitor', label: 'Monitor' },
    { id: 'users', label: 'Users' },
    { id: 'usage', label: 'Usage' },
    { id: 'bridges', label: 'Bridges' },
    { id: 'signin', label: 'Sign-in' },
    { id: 'push', label: 'Push' },
    { id: 'calls', label: 'Calls' },
    { id: 'swarm', label: 'Swarm' },
    { id: 'ai', label: 'AI access' },
    { id: 'tools', label: 'AI tools' },
    { id: 'backups', label: 'Backups' },
    { id: 'updates', label: 'Updates' },
    { id: 'settings', label: 'Settings' },
    { id: 'proxy', label: 'Proxy & checks' },
    { id: 'advanced', label: 'Advanced' },
    { id: 'me', label: 'My account' },
  ];

  async function refresh() {
    try {
      info = await get<State>('/api/state');
      loadError = '';
      if (info.setupComplete && (info.authenticated || info.user)) theme.follow();
    } catch (e) {
      loadError = (e as Error).message;
    }
  }

  async function logout() {
    await post('/api/logout');
    await refresh();
  }

  async function logoutEverywhere() {
    if (!confirm('Sign out of Honeycomb on every browser, this one included?')) return;
    await post('/api/logout-everywhere');
    await refresh();
  }

  // Passwords typed on a plain http page can be read on the network.
  const insecure = location.protocol === 'http:' && !['localhost', '127.0.0.1', '[::1]'].includes(location.hostname);

  onMount(() => {
    refresh();
    const onHash = () => (route = location.hash.slice(1) || 'dashboard');
    window.addEventListener('hashchange', onHash);
    return () => window.removeEventListener('hashchange', onHash);
  });
</script>

<div class="shell">
  <header>
    <a class="brand" href="#dashboard">
      <img src="/honeycomb.svg" alt="" width="32" height="32" />
      <span>Honeycomb</span>
    </a>
    {#if !info?.authenticated && info?.user}
      <nav><a href="#me" class="active">My account</a></nav>
    {:else if info?.authenticated && info.setupComplete}
      <nav>
        {#each nav as item}
          <a href={'#' + item.id} class={{ active: page === item.id }}>{item.label}</a>
        {/each}
      </nav>
    {/if}
    {#if info?.authenticated || info?.user}
      <button onclick={logoutEverywhere} title="End every sign-in to Honeycomb, on every browser">Sign out everywhere</button>
      <button onclick={logout}>Sign out</button>
    {/if}
  </header>

  <main>
    {#if insecure}
      <div class="notice">
        This page isn't encrypted, so others on your network could read passwords you type here. Open Honeycomb through
        your reverse proxy with https, or only use this address on a network you trust.
      </div>
    {/if}
    {#if loadError}
      <div class="notice bad">Can't reach Honeycomb: {loadError}</div>
    {:else if !info}
      <p class="muted">Loading…</p>
    {:else if !info.hasAdmin || (info.authenticated && !info.setupComplete)}
      <Setup {info} onchange={refresh} />
    {:else if !info.authenticated && info.user}
      <Portal linkAdmin={info.linkAdmin} onlinked={refresh} />
    {:else if !info.authenticated}
      <Login onchange={refresh} masLogin={info.masLogin} portalMas={info.portalMas} portalClosed={info.portalClosed} installed={info.setupComplete} />
    {:else if page === 'me'}
      <Portal admin />
    {:else if page === 'bridges'}
      <Bridges />
    {:else if page === 'signin'}
      <SignIn />
    {:else if page === 'push'}
      <Push />
    {:else if page === 'calls'}
      <Calls />
    {:else if page === 'swarm'}
      <Swarm />
    {:else if page === 'ai'}
      <AI />
    {:else if page === 'users'}
      <Users />
    {:else if page === 'tools'}
      <Tools />
    {:else if page === 'usage'}
      <Usage />
    {:else if page === 'monitor'}
      <Monitor />
    {:else if page === 'backups'}
      <Backups />
    {:else if page === 'updates'}
      <Updates />
    {:else if page === 'settings'}
      <SettingsPage />
    {:else if page === 'proxy'}
      <Proxy />
    {:else if page === 'advanced'}
      <Advanced service={arg || 'synapse'} />
    {:else}
      <Dashboard />
    {/if}
  </main>

  <footer class="muted">
    Honeycomb {info?.version ?? ''} · part of Hive ·
    <a href="https://github.com/errordlien/Honeycomb">source (AGPL-3.0)</a>
  </footer>
</div>

<style>
  .shell { max-width: 1240px; margin: 0 auto; padding: 0 20px; }
  header { display: flex; align-items: center; gap: 16px; padding: 18px 0; border-bottom: 1px solid var(--line); margin-bottom: 24px; flex-wrap: wrap; }
  .brand { display: flex; align-items: center; gap: 10px; color: var(--text); text-decoration: none; font-weight: 700; font-size: 1.15rem; }
  .brand img { border-radius: 8px; }
  nav { display: flex; gap: 2px; flex-wrap: wrap; flex: 1; min-width: 0; }
  nav a { color: var(--muted); text-decoration: none; padding: 6px 10px; border-radius: 8px; white-space: nowrap; }
  nav a:hover { color: var(--text); }
  nav a.active { color: var(--text); background: var(--ink-3); }
  main { min-height: 70vh; }
  footer { padding: 24px 0; font-size: 13px; }
</style>
