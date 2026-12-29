<script lang="ts">
  import { onMount } from 'svelte';
  import { followJob, get, post, type State, type Job, type ServiceStatus, type Settings } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';

  let services = $state<ServiceStatus[]>([]);
  let settings = $state<Settings | null>(null);
  let app = $state<State | null>(null);
  let logsFor = $state('');
  let logs = $state('');
  let job = $state<Job | null>(null);
  let error = $state('');

  async function load() {
    try {
      services = (await get<{ services: ServiceStatus[] }>('/api/services')).services;
      error = '';
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function showLogs(name: string) {
    if (logsFor === name) {
      logsFor = '';
      return;
    }
    logsFor = name;
    logs = 'Loading…';
    try {
      logs = (await get<{ logs: string }>(`/api/services/${name}/logs?tail=300`)).logs || '(no output yet)';
    } catch (e) {
      logs = (e as Error).message;
    }
  }

  async function restart(name: string) {
    try {
      const res = await post<{ job: Job }>(`/api/services/${name}/restart`);
      await followJob(res.job.id, (j) => (job = j));
    } catch (e) {
      error = (e as Error).message;
    }
    load();
  }

  function pill(s: ServiceStatus): [string, string] {
    if (!s.exists) return ['bad', 'Not installed'];
    if (s.state !== 'running') return ['bad', s.state];
    if (s.health === 'healthy' || s.health === '') return ['good', 'Healthy'];
    if (s.health === 'starting') return ['warn', 'Starting'];
    return ['bad', s.health];
  }

  onMount(() => {
    load();
    get<Settings>('/api/settings').then((s) => (settings = s));
    get<State>('/api/state').then((s) => (app = s));
    const t = setInterval(load, 10000);
    return () => clearInterval(t);
  });
</script>

<h1>Dashboard</h1>
{#if settings}
  <div class="card summary">
    <div>
      <div class="muted">Server name</div>
      <strong>{settings.serverName}</strong>
    </div>
    <div>
      <div class="muted">Apps connect to</div>
      <strong>{settings.publicBaseUrl}</strong>
    </div>
    <div>
      <div class="muted">Users look like</div>
      <strong>@name:{settings.serverName}</strong>
    </div>
  </div>
{/if}

{#if error}<div class="notice bad">{error}</div>{/if}
{#if app?.proxyUnknown}
  <div class="notice">
    You're visiting through a reverse proxy, at <code>{app.peer}</code>. Until Honeycomb knows that address is your proxy,
    everyone behind it counts as one visitor, so a stranger's wrong passwords can keep you from signing in on a new browser. If only your proxy reaches Honeycomb from that address, enter it as "Your proxy's address" in <a href="#settings">Settings</a>.
  </div>
{/if}

<div class="card">
  <h2>Services</h2>
  {#each services as s (s.name)}
    <div class="svc">
      <div class="grow">
        <strong>{s.title}</strong>
        <div class="muted small">{s.image || 'no container yet'}{s.startedAt ? ' · started ' + new Date(s.startedAt).toLocaleString() : ''}</div>
      </div>
      <span class={['pill', pill(s)[0]]}>{pill(s)[1]}</span>
      <button onclick={() => showLogs(s.name)}>{logsFor === s.name ? 'Hide logs' : 'Logs'}</button>
      <button onclick={() => restart(s.name)} disabled={!s.exists || job?.state === 'running'}>Restart</button>
    </div>
    {#if logsFor === s.name}
      <pre class="logs">{logs}</pre>
    {/if}
  {/each}
  {#if job}<JobLog {job} />{/if}
</div>

<div class="card">
  <h2>Next steps</h2>
  <ol>
    <li>Point your reverse proxy at Synapse and run the checks on <a href="#proxy">Proxy &amp; checks</a>.</li>
    <li>Add your networks on <a href="#bridges">Bridges</a>: WhatsApp, Signal, Messenger, Instagram, LinkedIn, Google Messages and WeChat.</li>
  </ol>
</div>

<style>
  .summary { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 16px; }
  .summary strong { word-break: break-all; }
  .svc { display: flex; align-items: center; gap: 12px; padding: 12px 0; border-bottom: 1px solid var(--line); flex-wrap: wrap; }
  .small { font-size: 13px; }
  .logs { max-height: 420px; margin: 10px 0; font-size: 12px; }
  ol { margin: 0; padding-left: 20px; }
</style>
