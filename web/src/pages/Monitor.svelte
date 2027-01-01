<script lang="ts">
  import { onMount } from 'svelte';
  import { bytes, followJob, get, post, put, type Job, type MonitorInfo, type MonitorPoint, type MonitorService } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';
  import Spark from '../lib/Spark.svelte';

  const span = 30 * 60 * 1000;

  let info = $state.raw<MonitorInfo | null>(null);
  // The server only sends what's new, so the graphs are kept here.
  let points = $state.raw<Record<string, MonitorPoint[]>>({});
  let now = $state(Date.now());
  let error = $state('');
  let job = $state<Job | null>(null);
  let rebuilding = $state('');
  let logsFor = $state('');
  let logs = $state('');
  let saving = $state(false);
  let loading = false;

  let busy = $derived(job?.state === 'running');
  let bridges = $derived((info?.services ?? []).filter((s) => s.bridge));
  let core = $derived((info?.services ?? []).filter((s) => !s.bridge));
  let on = $derived(bridges.filter((s) => s.status !== 'off'));
  let failed = $derived(bridges.filter((s) => s.status === 'failed'));
  let blocked = $derived(core.filter((s) => s.status !== 'ok' && s.status !== 'unknown'));

  const latest = (s: MonitorService) => (['ok', 'starting', 'down', 'failed'].includes(s.status) ? points[s.name]?.at(-1) : undefined);
  const fresh = (p: MonitorPoint | undefined) => (p && now - p[0] < 90_000 ? p : undefined);
  const sum = (i: number) => on.reduce((n, s) => n + (fresh(latest(s))?.[i] ?? 0), 0);

  const problemText = { signed_out: 'signed out', needs_action: 'needs a check in its own app', disconnected: 'not connected' };
  const pills: Record<MonitorService['status'], [string, string]> = {
    ok: ['good', 'Healthy'],
    starting: ['warn', 'Starting'],
    down: ['bad', 'Down'],
    waiting: ['warn', 'Waiting'],
    restarting: ['warn', 'Restarting'],
    failed: ['bad', 'Needs you'],
    off: ['', 'Off'],
    unknown: ['', 'Unknown'],
  };
  const kinds = { restarted: ['warn', 'Restarted'], crashed: ['warn', 'Crashed'], failed: ['bad', 'Needs you'], recovered: ['good', 'Working again'], rebuilt: ['good', 'Rebuilt'] };

  async function load() {
    if (loading) return;
    loading = true;
    try {
      const since = Math.max(0, ...Object.values(points).map((p) => p.at(-1)?.[0] ?? 0));
      const next = await get<MonitorInfo>(`/api/monitor?since=${since}`);
      now = new Date(next.now).getTime();
      const merged: Record<string, MonitorPoint[]> = {};
      for (const s of next.services) merged[s.name] = [...(points[s.name] ?? []), ...s.points].filter((p) => p[0] > now - span);
      points = merged;
      info = next;
      error = '';
    } catch (e) {
      error = (e as Error).message;
    } finally {
      loading = false;
    }
  }

  async function run(path: string) {
    error = '';
    rebuilding = '';
    try {
      const res = await post<{ job: Job }>(path, {});
      await followJob(res.job.id, (j) => (job = j));
    } catch (e) {
      error = (e as Error).message;
    }
    await load();
  }

  async function setAuto(on: boolean) {
    saving = true;
    try {
      await put('/api/monitor/recovery', { on });
      await load();
    } catch (e) {
      error = (e as Error).message;
    } finally {
      saving = false;
    }
  }

  async function showLogs(name: string) {
    if (logsFor === name) {
      logsFor = '';
      return;
    }
    logsFor = name;
    logs = 'Loading…';
    let text: string;
    try {
      text = (await get<{ logs: string }>(`/api/services/${name}/logs?tail=300`)).logs || '(no output yet)';
    } catch (e) {
      text = (e as Error).message;
    }
    if (logsFor === name) logs = text;
  }

  const pct = (n: number) => `${n < 10 ? n.toFixed(1) : Math.round(n)}%`;
  const rate = (n: number) => `${bytes(Math.round(n))}/s`;

  function lasted(ms: number) {
    const min = Math.floor(ms / 60_000);
    if (min < 1) return 'under a minute';
    if (min < 60) return `${min} min`;
    if (min < 48 * 60) return `${Math.floor(min / 60)} h ${min % 60} min`;
    return `${Math.floor(min / 1440)} days`;
  }

  function when(iso: string) {
    const d = new Date(iso);
    const time = d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
    return d.toDateString() === new Date(now).toDateString() ? time : `${d.toLocaleDateString([], { day: 'numeric', month: 'short' })}, ${time}`;
  }

  function detail(s: MonitorService) {
    if (!s.restartAt) return s.detail ?? '';
    const left = Math.ceil((new Date(s.restartAt).getTime() - now) / 60_000);
    return `${s.detail} Honeycomb restarts it ${left > 1 ? `in ${left} minutes` : 'within a minute'} if it stays like this.`;
  }

  onMount(() => {
    load();
    const t = setInterval(() => !document.hidden && load(), 5000);
    const back = () => !document.hidden && load();
    document.addEventListener('visibilitychange', back);
    return () => {
      clearInterval(t);
      document.removeEventListener('visibilitychange', back);
    };
  });
</script>

{#snippet keeps()}
  <div class="keeps small">
    <div>
      <strong>Stays</strong>
      <ul>
        <li>Everyone's sign-ins</li>
        <li>Chats, and the messages in them</li>
        <li>Its database, files, settings and version</li>
      </ul>
    </div>
    <div>
      <strong>Goes</strong>
      <ul>
        <li>The old container and its logs</li>
        <li>Edits made by hand to its files in the container, or to its config file. Ones from Advanced stay</li>
      </ul>
    </div>
  </div>
{/snippet}

{#snippet chart(s: MonitorService, pick: (p: MonitorPoint) => number, floor: number, format: (n: number) => string, label: string)}
  <Spark points={(points[s.name] ?? []).map((p) => [p[0], pick(p)])} {now} {floor} {format} label={`${s.title}: ${label}`} />
{/snippet}

{#snippet row(s: MonitorService, p: MonitorPoint | undefined)}
  <div class={['line', s.status]}>
    <div class="name">
      <strong>{s.title}</strong>
      <span class={['pill', pills[s.status][0]]}>{pills[s.status][1]}</span>
      <div class="muted small facts">
        {#if s.startedAt && s.status === 'ok'}<span>Up {lasted(now - new Date(s.startedAt).getTime())}</span>{/if}
        {#if s.restarts}<span class="warnline">{s.restarts} {s.restarts === 1 ? 'restart' : 'restarts'} in 24 h</span>{/if}
        {#if s.crashes}<span class="warnline">{s.crashes} {s.crashes === 1 ? 'crash' : 'crashes'} in 24 h</span>{/if}
      </div>
      {#if s.status !== 'failed' && detail(s)}<div class="small warnline">{detail(s)}</div>{/if}
      {#each (info?.problems ?? []).filter((x) => x.bridge === s.bridge) as x}
        <div class="small warnline">{x.name || x.user}: {problemText[x.problem]}. <a href="#bridges">Sign-ins</a></div>
      {/each}
    </div>
    {#if s.status !== 'off'}
      <div class="metric">
        <div><span class="muted cap">CPU</span> <b>{p ? pct(p[1]) : '–'}</b></div>
        {@render chart(s, (p) => p[1], 10, pct, 'CPU')}
      </div>
      <div class="metric">
        <div><span class="muted cap">Memory</span> <b>{p ? bytes(p[2]) : '–'}</b></div>
        {@render chart(s, (p) => p[2], 50e6, bytes, 'memory')}
      </div>
      <div class="metric">
        <div><span class="muted cap">Network</span> <b>{p ? rate(p[3] + p[4]) : '–'}</b></div>
        {@render chart(s, (p) => p[3] + p[4], 10e3, rate, 'network, in and out')}
      </div>
      <div class="metric">
        <div><span class="muted cap">Disk</span> <b>{p ? rate(p[5] + p[6]) : '–'}</b></div>
        {@render chart(s, (p) => p[5] + p[6], 100e3, rate, 'disk, read and written')}
      </div>
    {/if}
    <div class="acts">
      {#if s.status !== 'off'}
        <button onclick={() => showLogs(s.name)}>{logsFor === s.name ? 'Hide logs' : 'Logs'}</button>
        <button onclick={() => run(`/api/services/${s.name}/restart`)} disabled={busy || s.status === 'restarting'}>Restart</button>
        {#if s.bridge && s.status !== 'failed'}
          <button onclick={() => (rebuilding = rebuilding === s.bridge ? '' : s.bridge!)} disabled={busy || s.status === 'restarting'}>Rebuild</button>
        {/if}
      {/if}
    </div>
  </div>
  {#if s.bridge && rebuilding === s.bridge && s.status !== 'failed'}
    <div class="notice">
      <p>Rebuild {s.title}? Honeycomb downloads the same version again and sets the bridge up from your settings. It's offline for a minute or so.</p>
      {@render keeps()}
      <div class="row">
        <button class="primary" onclick={() => run(`/api/bridges/${s.bridge}/rebuild`)} disabled={busy}>Rebuild now</button>
        <button onclick={() => (rebuilding = '')}>Cancel</button>
      </div>
    </div>
  {/if}
  {#if logsFor === s.name}<pre class="logs">{logs}</pre>{/if}
{/snippet}

<div class="row head">
  <h1 class="grow">Monitor</h1>
  {#if info}
    <span class="muted small" role="status">{#if error}Not updating{:else}<span class="dot"></span> Live, every 5 seconds{/if}</span>
  {/if}
</div>

{#if error}<div class="notice bad">{error}</div>{/if}

{#each blocked as s (s.name)}
  <div class="notice bad">{s.title} isn't working, and every bridge needs it. Bridges aren't restarted until it's back.</div>
{/each}

{#each failed as s (s.name)}
  <div class="card broken">
    <h2>{s.title} needs you</h2>
    <p>{s.detail} Honeycomb leaves it alone now. Rebuilding downloads the same version again and sets the bridge up from your settings.</p>
    {@render keeps()}
    <div class="row">
      <button class="primary" onclick={() => run(`/api/bridges/${s.bridge}/rebuild`)} disabled={busy}>Rebuild now</button>
      <button onclick={() => showLogs(s.name)}>{logsFor === s.name ? 'Hide logs' : 'Read its logs'}</button>
    </div>
    <p class="muted small last">
      If that doesn't help either, try an older version on <a href="#bridges">Bridges</a>. Removing the bridge with its data and adding it again is the last resort:
      everyone then has to sign in again, and old chats stop working.
    </p>
  </div>
{/each}

{#if job}<div class="card"><JobLog {job} /></div>{/if}

{#if info}
  <div class="tiles">
    <div class="card tile"><span class="muted">Bridges working</span><strong>{on.filter((s) => s.status === 'ok').length} of {on.length}</strong></div>
    <div class="card tile"><span class="muted">CPU, all bridges</span><strong>{pct(sum(1))}</strong><span class="muted small">of {info.cores * 100}% ({info.cores} cores)</span></div>
    <div class="card tile"><span class="muted">Memory, all bridges</span><strong>{bytes(sum(2))}</strong></div>
    <div class="card tile"><span class="muted">Network, all bridges</span><strong>{rate(sum(3) + sum(4))}</strong><span class="muted small">{rate(sum(3))} in, {rate(sum(4))} out</span></div>
  </div>

  <div class="card list">
    <h2>Bridges</h2>
    {#each bridges as s (s.name)}{@render row(s, fresh(latest(s)))}{:else}<p class="muted">None yet. Add one on <a href="#bridges">Bridges</a>.</p>{/each}
    <h2 class="next">What they run on</h2>
    {#each core as s (s.name)}{@render row(s, fresh(latest(s)))}{/each}
    <p class="muted small last">The graphs cover the last 30 minutes, each on its own scale. CPU is a share of one core. Point at a graph to read it.</p>
  </div>

  <div class="two">
    <div class="card">
      <h2>Automatic restarts</h2>
      <p class="muted">
        A bridge that stops answering or keeps crashing for 2 minutes is restarted. One that was stopped gets 10 minutes, in case a backup tool did it.
        If a restart doesn't help, or it took 3 in 6 hours, Honeycomb stops trying and asks you. It never rebuilds a bridge by itself, and it doesn't restart one because someone is signed out.
      </p>
      <button onclick={() => setAuto(!info?.auto)} disabled={saving}>{info.auto ? 'Turn off' : 'Turn on'}</button>
      <p class="small last">
        {#if !info.alerts}
          <span class="warnline">Nobody is told, because bridge alerts are off. Turn them on under <a href="#bridges">Bridges</a>.</span>
        {:else if !info.adminUser}
          <span class="warnline">Honeycomb doesn't know who to tell. Set your Matrix account on <a href="#bridges">Bridges</a>.</span>
        {:else}
          <span class="muted">Restarts, crashes and bridges that need you are sent to {info.adminUser}, in the chat with Honeycomb.</span>
        {/if}
      </p>
    </div>
    <div class="card">
      <h2>What happened</h2>
      <div class="events">
        {#each info.events as e}
          <div class="event small">
            <span class="muted">{when(e.time)}</span>
            <div><strong>{e.title}</strong> <span class={['pill', kinds[e.kind][0]]}>{kinds[e.kind][1]}</span>{#if e.text}<div class="muted">{e.text}</div>{/if}</div>
          </div>
        {:else}<p class="muted last">Nothing so far. Restarts and crashes show up here.</p>{/each}
      </div>
    </div>
  </div>
{:else if !error}
  <p class="muted">Loading…</p>
{/if}

<style>
  .small { font-size: 13px; }
  .warnline { color: var(--warn); }
  .facts span + span::before { content: '· '; }
  .last { margin: 12px 0 0; }
  .head { margin-bottom: 14px; }
  .head h1 { margin: 0; }
  .dot { display: inline-block; width: 8px; height: 8px; border-radius: 50%; background: var(--good); margin-right: 4px; }
  .broken { border-color: var(--bad); }
  .keeps { display: flex; gap: 32px; flex-wrap: wrap; margin-bottom: 12px; }
  .keeps ul { margin: 4px 0 0; padding-left: 18px; }
  .tiles { display: grid; grid-template-columns: repeat(auto-fit, minmax(170px, 1fr)); gap: 12px; margin-bottom: 16px; }
  .tile { display: flex; flex-direction: column; gap: 2px; padding: 12px 16px; margin: 0; }
  .tile strong { font-size: 1.4rem; }
  .list { padding: 16px 20px; }
  .next { margin-top: 20px; }
  .line {
    display: grid; grid-template-columns: minmax(190px, 1.7fr) repeat(4, minmax(90px, 1fr)) 215px; gap: 6px 16px; align-items: center;
    padding: 8px 0; border-top: 1px solid var(--line);
  }
  .line.off { opacity: 0.6; }
  .metric { font-size: 13px; min-width: 0; }
  .metric b { font-variant-numeric: tabular-nums; font-weight: 600; }
  .cap { font-size: 12px; }
  .acts { display: flex; gap: 6px; justify-content: flex-end; grid-column: -2; }
  .acts button { padding: 4px 10px; font-size: 13px; }
  .logs { max-height: 380px; margin: 10px 0; font-size: 12px; }
  .two { display: grid; grid-template-columns: repeat(auto-fit, minmax(320px, 1fr)); gap: 16px; align-items: start; }
  .events { max-height: 320px; overflow-y: auto; }
  .event { display: grid; grid-template-columns: 110px 1fr; gap: 10px; padding: 8px 0; border-top: 1px solid var(--line); }
  .event:first-child { border-top: none; }
  @media (max-width: 900px) {
    .line { grid-template-columns: 1fr 1fr; padding: 14px 0; }
    .name, .acts { grid-column: 1 / -1; }
    .acts { justify-content: flex-start; }
    .two { grid-template-columns: 1fr; }
    .tiles { grid-template-columns: 1fr 1fr; }
  }
</style>
