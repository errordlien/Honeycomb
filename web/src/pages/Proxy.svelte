<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, type Check, type ProxyConfig, type Settings } from '../lib/api';

  let kind = $state('caddy');
  let config = $state<ProxyConfig | null>(null);
  let results = $state<Check[] | null>(null);
  let running = $state(false);
  let copied = $state(false);
  let error = $state('');

  async function load() {
    try {
      config = await get<ProxyConfig>(`/api/proxy/${kind}`);
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function copy() {
    if (!config) return;
    await navigator.clipboard.writeText(config.text);
    copied = true;
    setTimeout(() => (copied = false), 1500);
  }

  async function runChecks() {
    running = true;
    results = null;
    try {
      results = (await post<{ results: Check[] }>('/api/checks')).results;
    } catch (e) {
      error = (e as Error).message;
    } finally {
      running = false;
    }
  }

  onMount(async () => {
    const s = await get<Settings>('/api/settings');
    if (['caddy', 'nginx', 'traefik'].includes(s.proxy.kind)) kind = s.proxy.kind;
    load();
  });
</script>

<h1>Proxy &amp; checks</h1>
<p class="muted">
  Honeycomb doesn't touch your reverse proxy. Paste this config into it, reload, then run the checks.
  Change the upstream address and proxy type under <a href="#settings">Settings</a>.
</p>

<div class="card">
  <div class="row">
    <label class="inline"><span>Proxy</span>
      <select bind:value={kind} onchange={load}>
        <option value="caddy">Caddy</option>
        <option value="nginx">nginx</option>
        <option value="traefik">Traefik</option>
      </select>
    </label>
    <div class="grow"></div>
    <button onclick={copy}>{copied ? 'Copied' : 'Copy'}</button>
  </div>
  {#if config}
    <p class="muted">Goes in <code>{config.filename}</code>. {config.notes}</p>
    <pre>{config.text}</pre>
    {#if config.text.includes('YOUR-SERVER-IP')}
      <div class="notice">Replace <code>YOUR-SERVER-IP</code> with the LAN address of the machine running Honeycomb.</div>
    {/if}
  {/if}
  {#if error}<p class="error">{error}</p>{/if}
</div>

<div class="card">
  <div class="row">
    <h2 class="grow">Checks</h2>
    <button class="primary" onclick={runChecks} disabled={running}>{running ? 'Checking…' : 'Run checks'}</button>
  </div>
  <p class="muted small">
    These run from the Honeycomb container. If your router doesn't support NAT loopback, a check can fail here
    even though it works from outside your network.
  </p>
  {#if results}
    {#each results as r}
      <div class="check">
        <span class={["pill", r.ok ? "good" : r.warn ? "warn" : "bad"]}>{r.ok ? 'OK' : r.warn ? 'Improve' : 'Problem'}</span>
        <div>
          <strong>{r.name}</strong>
          <div class="muted">{r.detail}</div>
          {#if !r.ok && r.fix}<div>{r.fix}</div>{/if}
        </div>
      </div>
    {/each}
  {/if}
</div>

<style>
  .inline { display: flex; gap: 10px; align-items: center; margin: 0; }
  .inline span { margin: 0; }
  .inline select { width: auto; }
  pre { margin-top: 8px; }
  .check { display: flex; gap: 12px; align-items: flex-start; padding: 10px 0; border-bottom: 1px solid var(--line); }
  .small { font-size: 13px; }
</style>
