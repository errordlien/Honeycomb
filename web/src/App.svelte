<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, type State } from './lib/api';
  import { theme } from './lib/theme.svelte';
  import Login from './pages/Login.svelte';
  import Setup from './pages/Setup.svelte';
  import Portal from './pages/Portal.svelte';
  import { findPage, groups } from './lib/pages';

  let info = $state<State | null>(null);
  let loadError = $state('');
  let route = $state(location.hash.slice(1) || 'dashboard');
  // Routes can carry one argument: #advanced/bridge-whatsapp.
  let page = $derived(route.split('/')[0]);
  let arg = $derived(route.split('/').slice(1).join('/'));

  let current = $derived(findPage(page));
  let admin = $derived(!!info?.authenticated && info.setupComplete);
  // On a narrow screen the menu is behind a button.
  let menuOpen = $state(false);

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
    const onHash = () => {
      route = location.hash.slice(1) || 'dashboard';
      menuOpen = false;
    };
    window.addEventListener('hashchange', onHash);
    return () => window.removeEventListener('hashchange', onHash);
  });
</script>

<svelte:window onkeydown={(e) => e.key === 'Escape' && (menuOpen = false)} />

<div class={['shell', { admin }]}>
  <header>
    {#if admin}
      <button class="menu" aria-expanded={menuOpen} aria-controls="menu" onclick={() => (menuOpen = !menuOpen)}>Menu</button>
    {/if}
    <a class="brand" href="#dashboard">
      <img src="/honeycomb.svg" alt="" width="32" height="32" />
      <span>Honeycomb</span>
    </a>
    {#if admin}
      <span class="here">{current.label}</span>
    {/if}
    <div class="grow"></div>
    {#if info?.authenticated || info?.user}
      <button onclick={logoutEverywhere} title="End every sign-in to Honeycomb, on every browser">Sign out everywhere</button>
      <button onclick={logout}>Sign out</button>
    {/if}
  </header>

  {#if admin}
    <nav id="menu" aria-label="Pages" class={{ open: menuOpen }}>
      {#each groups as group}
        <div class="group">
          <h2>{group.label}</h2>
          {#each group.pages as item}
            <a
              href={'#' + item.id}
              class={{ active: current.id === item.id }}
              aria-current={current.id === item.id ? 'page' : undefined}
              onclick={() => (menuOpen = false)}>{item.label}</a
            >
          {/each}
        </div>
      {/each}
    </nav>
  {/if}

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
    {:else}
      {#key current.id}
        <current.component {...current.props?.(arg)} />
      {/key}
    {/if}
  </main>

  <footer class="muted">
    Honeycomb {info?.version ?? ''} · part of Hive ·
    <a href="https://github.com/errordlien/Honeycomb">source (AGPL-3.0)</a>
  </footer>
</div>

<style>
  .shell { max-width: 1240px; margin: 0 auto; padding: 0 20px; }
  header { display: flex; align-items: center; gap: 12px; padding: 18px 0; border-bottom: 1px solid var(--line); margin-bottom: 24px; flex-wrap: wrap; }
  .brand { display: flex; align-items: center; gap: 10px; color: var(--text); text-decoration: none; font-weight: 700; font-size: 1.15rem; }
  .brand img { border-radius: 8px; }
  main { min-height: 70vh; min-width: 0; }
  footer { padding: 24px 0; font-size: 13px; }

  .admin { display: grid; grid-template-columns: 180px minmax(0, 1fr); grid-template-rows: auto 1fr auto; column-gap: 28px; }
  .admin header, .admin footer { grid-column: 1 / -1; }
  nav { align-self: start; position: sticky; top: 12px; max-height: calc(100vh - 24px); overflow-y: auto; }
  .group { margin-bottom: 18px; }
  h2 { margin: 0 0 4px; padding: 0 10px; font-size: 11px; font-weight: 700; letter-spacing: 0.08em; text-transform: uppercase; color: var(--muted); }
  nav a { display: block; color: var(--text); text-decoration: none; padding: 5px 10px; border-radius: 8px; }
  nav a:hover { background: var(--ink-2); }
  nav a.active { background: var(--ink-3); box-shadow: inset 3px 0 0 var(--honey); }
  .menu, .here { display: none; }

  @media (max-width: 800px) {
    .admin { display: block; }
    .admin .menu { display: inline-block; }
    .admin .here { display: inline; color: var(--muted); }
    /* The name goes, so the page's own name and the buttons fit. */
    .admin .brand span { display: none; }
    nav { display: none; position: static; max-height: none; margin-bottom: 20px; }
    nav.open { display: grid; grid-template-columns: repeat(auto-fill, minmax(140px, 1fr)); column-gap: 12px; }
  }
</style>
