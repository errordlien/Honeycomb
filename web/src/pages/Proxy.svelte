<script lang="ts">
  import { onMount } from 'svelte';
  import { followJob, get, post, put, type Check, type Job, type ProxyConfig, type Settings } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';

  let kind = $state('caddy');
  let config = $state<ProxyConfig | null>(null);
  let results = $state<Check[] | null>(null);
  let running = $state(false);
  let copied = $state(false);
  let error = $state('');
  let keepPorts = $state(false);
  let job = $state<Job | null>(null);

  async function load() {
    try {
      config = await get<ProxyConfig>(`/api/proxy/${kind}`);
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function closePorts() {
    error = '';
    try {
      const res = await put<{ job: Job }>('/api/settings', { proxy: { keepPorts: false } });
      const done = await followJob(res.job.id, (j) => (job = j));
      if (done.state === 'succeeded') keepPorts = false;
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
    keepPorts = !!s.proxy.keepPorts;
    load();
  });
</script>

<h1>Proxy &amp; checks</h1>
<p class="muted">
  Honeycomb doesn't touch your reverse proxy. Paste this config into it, reload, then run the checks.
  It sends straight to the containers, unless you enter a server address for the proxy under <a href="#settings">Settings</a>.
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
    {#if config.byName}
      <div class="notice net">
        <strong>Your proxy has to be on the <code>honeycomb</code> Docker network.</strong>
        {#if config.neighbours?.length}
          On it now, besides Honeycomb's own: {config.neighbours.join(', ')}.
        {:else if config.neighbours}
          No other container is on it yet, so this config won't work until yours is.
        {/if}
        <ul>
          <li>
            Unraid 7.4 and newer: edit the proxy's container and add <code>honeycomb</code> to its networks. Before 7.4, choose
            <code>Custom: honeycomb</code> as its network type. Also turn on Preserve user defined networks in Unraid's Docker settings.
          </li>
          <li>Docker Compose: add <code>honeycomb</code> to the proxy's networks, marked <code>external: true</code>.</li>
          <li>To try it first: <code>docker network connect honeycomb &lt;your proxy's container&gt;</code>. That's lost when the container is recreated.</li>
          <li>
            A proxy on the host network, on another machine or not in Docker can't use container names. Enter this server's
            address under <a href="#settings">Settings</a> instead.
          </li>
        </ul>
      </div>
    {/if}
    {#if keepPorts}
      <div class="notice net">
        <strong>The services' ports are still open on this machine,</strong> because your proxy may be using them from before.
        Once it runs on this config and the checks below pass, close them. Synapse and the other services restart, which takes
        a minute or so. A proxy that still sends to this server's address stops working then.
        <div class="close"><button onclick={closePorts} disabled={job?.state === 'running'}>Close the ports</button></div>
      </div>
    {/if}
    {#if job}<JobLog {job} />{/if}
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
  .close { margin-top: 10px; }
  .net { margin-top: 12px; }
  ul { margin: 8px 0 0; padding-left: 20px; }
  .check { display: flex; gap: 12px; align-items: flex-start; padding: 10px 0; border-bottom: 1px solid var(--line); }
  .small { font-size: 13px; }
</style>
