<script lang="ts">
  import { onMount } from 'svelte';
  import { bytes, get, post, type MyAccount } from '../lib/api';
  import Assistant from '../lib/Assistant.svelte';
  import AIAccess from '../lib/AIAccess.svelte';
  import Appearance from '../lib/Appearance.svelte';
  import BridgeLogin from '../lib/BridgeLogin.svelte';

  let { admin = false, linkAdmin = false, onlinked }: { admin?: boolean; linkAdmin?: boolean; onlinked?: () => void } = $props();
  let adminPassword = $state('');
  let linkError = $state('');
  let acc = $state<MyAccount | null>(null);
  let error = $state('');
  let open = $state('');

  async function load() {
    try {
      acc = await get<MyAccount>('/api/me');
      error = '';
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function removeDevice(id: string) {
    if (!confirm(`Sign out ${id}? That app or browser has to sign in again.`)) return;
    try {
      await post(`/api/me/devices/${encodeURIComponent(id)}/remove`);
      await load();
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function link(e: SubmitEvent) {
    e.preventDefault();
    linkError = '';
    try {
      await post('/api/auth/link', { password: adminPassword });
      location.hash = '#dashboard';
      onlinked?.();
    } catch (err) {
      linkError = (err as Error).message;
    } finally {
      adminPassword = '';
    }
  }

  function ago(ms: number) {
    if (!ms) return 'never';
    const m = Math.round((Date.now() - ms) / 60000);
    if (m < 2) return 'just now';
    if (m < 60) return `${m} minutes ago`;
    if (m < 48 * 60) return `${Math.round(m / 60)} hours ago`;
    return `${Math.round(m / 1440)} days ago`;
  }

  onMount(load);
</script>

<h1>{acc?.displayName || acc?.userId || 'My account'}</h1>
{#if acc}<p class="muted">{acc.userId}{#if admin}{' · '}this is your own account, the one Honeycomb's admin side uses for bridges{/if}</p>{/if}

{#if error}<div class="notice bad">{error}</div>{/if}
{#if linkAdmin}
  <form class="card" onsubmit={link}>
    <h2>Open the admin side</h2>
    <p class="muted">
      This Matrix ID is set as Honeycomb's admin. Enter Honeycomb's admin password once to link the two; after that,
      signing in with this account opens the admin side by itself.
    </p>
    <label><span>Admin password</span><input type="password" bind:value={adminPassword} autocomplete="current-password" required /></label>
    {#if linkError}<p class="error">{linkError}</p>{/if}
    <button class="primary">Link</button>
  </form>
{/if}
{#if acc?.note}<div class="notice">{acc.note}</div>{/if}

{#if acc}
  <div class="tiles">
    <div class="card tile"><span class="muted">Uploads</span><strong>{bytes(acc.mediaBytes)}</strong><span class="muted small">{acc.mediaCount} files</span></div>
    <div class="card tile"><span class="muted">Devices</span><strong>{acc.devices.length}</strong><span class="muted small">signed in</span></div>
    <div class="card tile">
      <span class="muted">Bridged accounts</span>
      <strong>{acc.bridges.reduce((n, b) => n + b.logins.length, 0)}</strong>
      <span class="muted small">of {acc.bridges.length} {acc.bridges.length === 1 ? 'network' : 'networks'}</span>
    </div>
  </div>

  <div class="card">
    <h2>Bridges</h2>
    <p class="muted">Connect your own WhatsApp, Signal or Messenger account, and your chats appear in Nectar. Only you can see your bridged chats.</p>
    {#each acc.bridges as b (b.id)}
      <div class="bridge">
        <div class="row">
          <div class="grow">
            <strong>{b.title}</strong>
            {#each b.logins as l}<span class="pill good">{l}</span>{:else}<span class="pill">Not connected</span>{/each}
          </div>
          <button class={open === b.id ? '' : 'primary'} onclick={() => (open = open === b.id ? '' : b.id)}>
            {open === b.id ? 'Close' : b.logins.length ? 'Manage' : 'Connect'}
          </button>
        </div>
        {#if open === b.id}
          <BridgeLogin bridge={'me/' + b.id} hint={b.loginHint} onchange={load} />
        {/if}
      </div>
    {:else}
      <p class="muted">The admin hasn't turned on any bridges yet.</p>
    {/each}
  </div>

  <Assistant />

  <AIAccess />

  <Appearance />

  <div class="card">
    <h2>Devices</h2>
    {#if acc.accountUrl}
      <p class="muted">To change your password or sign devices out, use <a href={acc.accountUrl} target="_blank" rel="noreferrer">your account page</a>.</p>
    {/if}
    <table>
      <tbody>
        {#each acc.devices as d (d.id)}
          <tr>
            <td><strong>{d.name || d.id}</strong><div class="muted small">{d.id}</div></td>
            <td class="small">Last active {ago(d.lastSeen)}{#if d.lastIp}<div class="muted">{d.lastIp}</div>{/if}</td>
            <td class="actions">{#if acc.canRemoveDevices}<button class="danger" onclick={() => removeDevice(d.id)}>Sign out</button>{/if}</td>
          </tr>
        {:else}
          <tr><td class="muted">No devices signed in.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
{/if}

<style>
  .small { font-size: 13px; }
  .tiles { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 16px; }
  .tile { display: flex; flex-direction: column; gap: 4px; }
  .tile strong { font-size: 1.6rem; }
  .bridge { border-top: 1px solid var(--line); padding: 14px 0; }
  .bridge .pill { margin-left: 8px; }
  table { width: 100%; border-collapse: collapse; }
  td { padding: 10px 8px; border-top: 1px solid var(--line); vertical-align: top; }
  .actions { text-align: right; }
  .actions button { padding: 5px 10px; font-size: 13px; }
</style>
