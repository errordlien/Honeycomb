<script lang="ts">
  import { onMount } from 'svelte';
  import { followJob, get, post, put, versionName, type BridgeInstance, type BridgesInfo, type Job, type Settings } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';
  import BridgeLogin from '../lib/BridgeLogin.svelte';
  import BridgeSettings from '../lib/BridgeSettings.svelte';
  import BridgeVersion from '../lib/BridgeVersion.svelte';

  let info = $state<BridgesInfo | null>(null);
  let serverName = $state('');
  let adminUser = $state('');
  let job = $state<Job | null>(null);
  let error = $state('');
  let logsFor = $state('');
  let logs = $state('');
  let adding = $state<{ type: string; id: string; version: string; values: Record<string, string | number | null> } | null>(null);
  let removing = $state<{ id: string; deleteData: boolean } | null>(null);
  let loginFor = $state('');
  let settingsFor = $state('');
  let versionFor = $state('');

  let testing = $state(false);
  let tested = $state(false);
  const problemText = { signed_out: 'signed out', needs_action: 'needs a check in its own app', disconnected: 'not connected' };

  let busy = $derived(job?.state === 'running');
  let typeTitle = (id: string) => info?.catalog.find((t) => t.id === id)?.title ?? id;
  let retired = (id: string) => info?.catalog.find((t) => t.id === id)?.retired;
  let countOf = (type: string) => info?.bridges.filter((b) => b.type === type).length ?? 0;

  async function load() {
    try {
      info = await get<BridgesInfo>('/api/bridges');
      error = '';
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function run(path: string, body: unknown = {}, method: 'post' | 'put' = 'post') {
    error = '';
    try {
      const res = method === 'put' ? await put<{ job: Job }>(path, body) : await post<{ job: Job }>(path, body);
      const done = await followJob(res.job.id, (j) => (job = j));
      await load();
      return done.state === 'succeeded';
    } catch (e) {
      error = (e as Error).message;
      return false;
    }
  }

  async function saveAdmin() {
    let id = adminUser.trim();
    if (id && !id.startsWith('@')) id = '@' + id;
    if (id && !id.includes(':')) id += ':' + serverName;
    adminUser = id;
    await run('/api/settings', { adminUser: id }, 'put');
  }

  async function testAlert() {
    testing = true;
    tested = false;
    error = '';
    try {
      await post('/api/alerts/test', {});
      tested = true;
    } catch (e) {
      error = (e as Error).message;
    } finally {
      testing = false;
    }
  }

  function startAdd(type: string) {
    adding = { type, id: info?.suggest[type] ?? type, version: '', values: {} };
  }

  async function add() {
    if (!adding) return;
    const { type, id, version, values } = adding;
    adding = null;
    await run('/api/bridges', { type, id, version, values });
  }

  async function setVersion(id: string, version: string) {
    if (await run(`/api/bridges/${id}/version`, { version })) versionFor = '';
  }

  let setupMissing = $derived.by(() => {
    const a = adding;
    return !!a && !!info?.catalog.find((t) => t.id === a.type)?.setup?.some((o) => !a.values[o.path]);
  });

  async function remove() {
    if (!removing) return;
    const { id, deleteData } = removing;
    removing = null;
    await run(`/api/bridges/${id}/remove`, { deleteData });
  }

  async function showLogs(id: string) {
    if (logsFor === id) {
      logsFor = '';
      return;
    }
    logsFor = id;
    logs = 'Loading…';
    try {
      logs = (await get<{ logs: string }>(`/api/services/bridge-${id}/logs?tail=300`)).logs || '(no output yet)';
    } catch (e) {
      logs = (e as Error).message;
    }
  }

  function pill(b: BridgeInstance): [string, string] {
    if (!b.enabled) return ['', 'Off'];
    if (b.state !== 'running') return ['bad', b.state];
    if (b.health === 'healthy') return ['good', 'Running'];
    if (b.health === 'starting') return ['warn', 'Starting'];
    return ['bad', b.health || 'Unknown'];
  }

  onMount(() => {
    load();
    get<Settings>('/api/settings').then((s) => {
      serverName = s.serverName;
      adminUser = s.adminUser ?? '';
    });
    const t = setInterval(() => !busy && load(), 10000);
    return () => clearInterval(t);
  });
</script>

<h1>Bridges</h1>
<p class="muted">
  Bridges connect your Matrix account to other networks. Honeycomb runs each one as its own container with its own
  database, keeps it on the newest release unless you pin a version, and sets it up the way Nectar expects: phone numbers on contacts so
  people merge across networks, encryption on, and your own messages from the phone apps shown as you.
</p>

{#if error}<div class="notice bad">{error}</div>{/if}

<div class="card">
  <h2>Your Matrix account</h2>
  <p class="muted">
    Bridge logins belong to this account, and it's the bridges' admin. Sign in to Nectar with it to see your
    bridged chats.
  </p>
  <div class="row">
    <input class="grow" type="text" bind:value={adminUser} placeholder={'@you:' + serverName} aria-label="Your Matrix ID" />
    <button class="primary" onclick={saveAdmin} disabled={busy || !adminUser.trim() || adminUser === info?.adminUser}>Save</button>
  </div>
  {#if !info?.adminUser}
    <p class="warnline small">Set this before logging in to a bridge.</p>
  {/if}
</div>

<div class="card">
  <h2>Bridge alerts</h2>
  <p class="muted">
    When a bridge signs someone out or stops working, Honeycomb sends them a message, and Nectar shows a notification
    with a sign-in button. Short drops that fix themselves are left out. You also hear when a bridge crashed or had to be
    restarted; <a href="#monitor">Monitor</a> shows how they're all doing.
  </p>
  <div class="row">
    <button onclick={() => run('/api/alerts', { on: !info?.alerts }, 'put')} disabled={busy || !info}>
      {info?.alerts === false ? 'Turn on' : 'Turn off'}
    </button>
    <button onclick={testAlert} disabled={testing || !info?.adminUser}>{testing ? 'Sending…' : 'Send me a test'}</button>
    {#if tested}<span class="muted small">Sent to {info?.adminUser}.</span>{/if}
  </div>
</div>

{#if job}<div class="card"><JobLog {job} /></div>{/if}

<div class="card">
  <h2>Your bridges</h2>
  {#if info && info.bridges.length === 0}
    <p class="muted">None yet. Add one below.</p>
  {/if}
  {#each info?.bridges ?? [] as b (b.id)}
    <div class="bridge">
      <div class="grow">
        <strong>{b.title || typeTitle(b.type)}</strong>
        {#if b.id !== b.type}<span class="muted">· {b.id}</span>{/if}
        <div class="muted small">
          {#if b.botUser}Bot {b.botUser} · contacts appear as @{b.prefix}…{/if}
          {#if b.version}
            <br />{b.update === 'custom' ? b.image : versionName(b.version)}
            {#if b.update === 'custom'}· your own image
            {:else if b.pinned}· pinned{#if b.newest !== b.version}, newest is {versionName(b.newest)}{/if}
            {:else if b.update === 'available'}· {b.failed ? `${versionName(b.newest)} didn't start here, so it stayed on this one` : `${versionName(b.newest)} is out`}
            {:else}· newest{/if}
          {/if}
        </div>
        {#if retired(b.type)}<div class="small warnline">{retired(b.type)}</div>{/if}
        {#each (info?.problems ?? []).filter((p) => p.bridge === b.id) as p}
          <div class="small warnline">
            {p.name || p.user}{p.name && p.user !== info?.adminUser ? ` (${p.user})` : ''}: {problemText[p.problem]}{p.message ? `. ${p.message}` : ''}
          </div>
        {/each}
      </div>
      <span class={['pill', pill(b)[0]]}>{pill(b)[1]}</span>
      {#if b.enabled}
        <button onclick={() => run(`/api/bridges/${b.id}/disable`)} disabled={busy}>Turn off</button>
      {:else}
        <button onclick={() => run(`/api/bridges/${b.id}/enable`)} disabled={busy}>Turn on</button>
      {/if}
      {#if b.enabled && b.health === 'healthy'}
        <button class={loginFor === b.id ? '' : 'primary'} onclick={() => (loginFor = loginFor === b.id ? '' : b.id)} disabled={!info?.adminUser}>
          {loginFor === b.id ? 'Close' : 'Accounts'}
        </button>
      {/if}
      {#if b.enabled && b.editable}
        <button onclick={() => (settingsFor = settingsFor === b.id ? '' : b.id)}>{settingsFor === b.id ? 'Close settings' : 'Settings'}</button>
      {/if}
      <button onclick={() => (versionFor = versionFor === b.id ? '' : b.id)}>{versionFor === b.id ? 'Close version' : 'Version'}</button>
      <button onclick={() => showLogs(b.id)}>{logsFor === b.id ? 'Hide logs' : 'Logs'}</button>
      {#if b.editable && b.enabled}<a class="button" href={'#advanced/bridge-' + b.id}>Advanced</a>{/if}
      <button class="danger" onclick={() => (removing = { id: b.id, deleteData: false })} disabled={busy}>Remove</button>
    </div>
    {#if versionFor === b.id && info}
      <BridgeVersion bridge={b} versions={info.versions[b.type] ?? []} checks={info.checks} {busy} onsave={(v) => setVersion(b.id, v)} />
    {/if}
    {#if settingsFor === b.id}
      <BridgeSettings bridge={b.id} />
    {/if}
    {#if loginFor === b.id}
      <BridgeLogin bridge={b.id} hint={info?.catalog.find((t) => t.id === b.type)?.loginHint ?? ''} />
    {/if}
    {#if logsFor === b.id}<pre class="logs">{logs}</pre>{/if}
    {#if removing?.id === b.id}
      <div class="notice bad confirm">
        <p>Remove <strong>{b.id}</strong>? It stops and Synapse forgets it.</p>
        <label class="check">
          <input type="checkbox" bind:checked={removing.deleteData} />
          <span>Also delete its database and files. Its logins and message history links are lost for good.</span>
        </label>
        <div class="row">
          <button class="danger" onclick={remove}>Remove</button>
          <button onclick={() => (removing = null)}>Cancel</button>
        </div>
      </div>
    {/if}
  {/each}
</div>

<div class="card">
  <h2>Add a bridge</h2>
  <div class="catalog">
    {#each info?.catalog.filter((t) => !t.retired) ?? [] as t (t.id)}
      <div class="type">
        <div class="row">
          <strong class="grow">{t.title}</strong>
          <span class="muted small">{versionName(info?.versions[t.id]?.[0] ?? t.version)}</span>
        </div>
        <p class="muted small">{t.loginHint}</p>
        {#if t.note}<p class="small warnline">{t.note}</p>{/if}
        {#if adding?.type === t.id}
          <label>
            <span class="small">Name for this bridge</span>
            <input type="text" bind:value={adding.id} />
            <small>
              {adding.id === t.id
                ? 'Contacts appear with the bridge\'s usual prefix.'
                : `Contacts appear as @${adding.id}_…, so this can run next to another ${t.title} bridge.`}
            </small>
          </label>
          {#each t.setup ?? [] as o (o.path)}
            <label>
              <span class="small">{o.label}</span>
              {#if o.kind === 'int'}
                <input type="number" min={o.min} step="1" bind:value={adding.values[o.path]} />
              {:else}
                <input type="text" bind:value={adding.values[o.path]} autocomplete="off" spellcheck="false" />
              {/if}
              {#if o.help}<small>{o.help}</small>{/if}
            </label>
          {/each}
          {#if (info?.versions[t.id]?.length ?? 0) > 0}
            <label>
              <span class="small">Version</span>
              <select bind:value={adding.version}>
                <option value="">Newest, and keep it up to date</option>
                {#each info?.versions[t.id] ?? [] as v}<option value={v}>Pin to {versionName(v)}</option>{/each}
              </select>
            </label>
          {/if}
          <div class="row">
            <button class="primary" onclick={add} disabled={busy || setupMissing}>Add {t.title}</button>
            <button onclick={() => (adding = null)}>Cancel</button>
          </div>
        {:else}
          <button onclick={() => startAdd(t.id)} disabled={busy}>
            {countOf(t.id) > 0 ? 'Add another' : 'Add'}
          </button>
        {/if}
      </div>
    {/each}
  </div>
  <p class="muted small">
    iMessage isn't here because its bridge only runs on a Mac. Adding a bridge downloads it, sets up its database, registers it with Synapse
    (which restarts) and starts it. If it doesn't come up, everything is put back.
  </p>
</div>

<style>
  .bridge { display: flex; align-items: center; gap: 10px; padding: 12px 0; border-bottom: 1px solid var(--line); flex-wrap: wrap; }
  .catalog { display: grid; grid-template-columns: repeat(auto-fill, minmax(240px, 1fr)); gap: 12px; margin-bottom: 12px; }
  .type { border: 1px solid var(--line); border-radius: 10px; padding: 14px; background: var(--ink); display: grid; gap: 6px; align-content: start; }
  .type p { margin: 0; }
  .type label { margin: 4px 0; }
  .small { font-size: 13px; }
  .logs { max-height: 380px; margin: 10px 0; font-size: 12px; }
  .warnline { color: var(--warn); }
  .confirm { margin: 10px 0; }
  .confirm p { margin: 0 0 8px; }
</style>
