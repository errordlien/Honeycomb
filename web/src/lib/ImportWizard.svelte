<script lang="ts">
  import {
    bytes,
    followJob,
    get,
    post,
    type ImportOptions,
    type ImportPlan,
    type ImportSource,
    type Job,
    type OldContainer,
    type Settings,
  } from './api';
  import JobLog from './JobLog.svelte';

  let { settings, onchange }: { settings: Settings; onchange: () => void } = $props();

  // Step 1: where the old server is.
  let containers = $state<OldContainer[]>([]);
  let containersError = $state('');
  let useFolder = $state(false);
  let more = $state(false);
  let source = $state<ImportSource>({
    container: '',
    folder: '',
    configPath: '',
    dbHost: '',
    dbPort: 0,
    bridges: {},
    skip: [],
  });

  get<{ containers: OldContainer[] }>('/api/import/containers')
    .then((r) => {
      containers = r.containers;
      const synapse = r.containers.find((c) => c.image.includes('synapse'));
      if (synapse) source.container = synapse.name;
      else useFolder = r.containers.length === 0;
    })
    .catch((e) => (containersError = (e as Error).message));

  // Step 2: the dry run.
  let job = $state<Job | null>(null);
  let plan = $state<ImportPlan | null>(null);
  let error = $state('');
  let busy = $state(false);

  // Step 3: choices for the import.
  let options = $state<ImportOptions>({
    adminUser: '',
    stopOld: true,
    synapseHostPort: 0,
    uid: 0,
    gid: 0,
    proxy: '',
    proxyAddress: '',
  });
  $effect(() => {
    if (!options.synapseHostPort) {
      options.synapseHostPort = settings.synapse.hostPort;
      options.uid = settings.host.uid;
      options.gid = settings.host.gid;
      options.proxy = settings.proxy.kind;
      options.proxyAddress = settings.proxy.upstream;
    }
  });
  let imported = $state<Job | null>(null);

  function body(): ImportSource {
    const s = $state.snapshot(source);
    if (useFolder) s.container = '';
    else s.folder = '';
    return s;
  }

  async function dryRun() {
    error = '';
    plan = null;
    imported = null;
    busy = true;
    try {
      const res = await post<{ job: Job }>('/api/import/inspect', body());
      job = res.job;
      const done = await followJob(res.job.id, (j) => (job = j));
      const r = await get<{ plan: ImportPlan | null; error: string }>('/api/import/plan');
      plan = r.plan;
      for (const b of plan?.bridges ?? []) {
        const id = b.bridge.registration.id;
        if (b.bridge.blockers?.length && !source.bridges[id]) source.bridges[id] = { container: '', folder: '' };
      }
      lastRun = JSON.stringify(source);
      if (!plan && done.state !== 'succeeded') error = done.error || r.error;
      if (plan?.admins?.length && !plan.admins.includes(options.adminUser)) options.adminUser = plan.admins[0];
    } catch (e) {
      error = (e as Error).message;
    } finally {
      busy = false;
    }
  }

  async function runImport() {
    error = '';
    busy = true;
    try {
      const res = await post<{ job: Job }>('/api/import/run', { source: body(), options: $state.snapshot(options) });
      imported = res.job;
      const done = await followJob(res.job.id, (j) => (imported = j));
      if (done.state === 'succeeded') setTimeout(onchange, 2500);
    } catch (e) {
      error = (e as Error).message;
    } finally {
      busy = false;
    }
  }

  function skipped(id: string) {
    return source.skip.includes(id);
  }
  function toggleSkip(id: string) {
    source.skip = skipped(id) ? source.skip.filter((s) => s !== id) : [...source.skip, id];
  }
  let lastRun = $state('');
  let dirty = $derived(plan !== null && JSON.stringify(source) !== lastRun);

  let running = $derived(
    plan ? [plan.running ? plan.container : '', ...(plan.bridges ?? []).map((b) => (b.running ? b.container : ''))].filter(Boolean) : [],
  );
</script>

<div class="wizard">
  <p class="muted">
    Honeycomb copies your old server in and never changes it: it reads the old files with read-only access, dumps the
    databases, and copies everything into its own data folder. Your server name, signing key, accounts, passwords,
    rooms, messages and uploads come across, and each bridge keeps its logins. To go back, start the old containers
    again.
  </p>

  <h2>1. Where is the old server?</h2>
  {#if !useFolder}
    <label>
      <span>Old Synapse container</span>
      <select bind:value={source.container}>
        <option value="">Choose…</option>
        {#each containers as c (c.id)}
          <option value={c.name}>{c.name} · {c.image} · {c.state}</option>
        {/each}
      </select>
      <small>
        Honeycomb reads its folders and network from Docker, then finds your bridges from Synapse's appservice
        registrations.
      </small>
    </label>
    {#if containersError}<p class="error">{containersError}</p>{/if}
    <button type="button" class="link" onclick={() => (useFolder = true)}>It isn't running in Docker on this machine</button>
  {:else}
    <label>
      <span>Old Synapse's data folder on this machine</span>
      <input type="text" bind:value={source.folder} placeholder="/mnt/user/appdata/synapse" />
      <small>The folder that holds homeserver.yaml and the signing key (mounted at /data in the official image).</small>
    </label>
    {#if containers.length}
      <button type="button" class="link" onclick={() => (useFolder = false)}>Choose a container instead</button>
    {/if}
  {/if}

  <button type="button" class="link" onclick={() => (more = !more)}>{more ? 'Fewer options' : 'More options'}</button>
  {#if more}
    <div class="grid2">
      <label>
        <span>homeserver.yaml inside the container</span>
        <input type="text" bind:value={source.configPath} placeholder="/data/homeserver.yaml" />
      </label>
      <span></span>
      <label>
        <span>Database address</span>
        <input type="text" bind:value={source.dbHost} placeholder="from homeserver.yaml" />
        <small>Only if Honeycomb can't reach the database by the name in homeserver.yaml, e.g. 192.168.1.10.</small>
      </label>
      <label>
        <span>Database port</span>
        <input type="number" bind:value={source.dbPort} placeholder="5432" />
      </label>
    </div>
  {/if}

  <div class="actions">
    <button type="button" class="primary" disabled={busy || (!source.container && !source.folder)} onclick={dryRun}>
      {plan ? 'Run the dry run again' : 'Dry run'}
    </button>
    <span class="muted small">Reads everything and changes nothing.</span>
  </div>
  {#if error}<p class="error">{error}</p>{/if}
  {#if job && !plan}<JobLog {job} />{/if}

  {#if plan}
    <h2>2. What will come across</h2>
    <div class="tiles">
      <div class="tile"><span class="muted">Server</span><strong>{plan.synapse.serverName}</strong><small class="muted">key {plan.signingKey || 'missing'}</small></div>
      <div class="tile"><span class="muted">Accounts</span><strong>{plan.users}</strong><small class="muted">{plan.rooms} room{plan.rooms === 1 ? '' : 's'}</small></div>
      <div class="tile">
        <span class="muted">Database</span><strong>{bytes(plan.dbBytes)}</strong>
        <small class="muted">{plan.synapse.database.kind === 'sqlite' ? 'SQLite, moved to PostgreSQL' : `PostgreSQL ${plan.dbVersion ?? ''}`}</small>
      </div>
      <div class="tile"><span class="muted">Uploads</span><strong>{plan.mediaError ? '?' : bytes(plan.mediaBytes)}</strong><small class="muted">media folder</small></div>
    </div>

    {#each plan.blockers ?? [] as b}<div class="notice bad">{b}</div>{/each}
    {#each plan.warnings ?? [] as w}<div class="notice">{w}</div>{/each}

    <h3>Bridges</h3>
    {#if !(plan.bridges ?? []).length}<p class="muted">No bridges found in homeserver.yaml.</p>{/if}
    {#each plan.bridges ?? [] as b (b.bridge.registration.id)}
      <div class={["bridge", { off: skipped(b.bridge.registration.id) }]}>
        <div class="row">
          <strong>{b.title || b.bridge.registration.id}</strong>
          {#if b.container}<span class="pill">{b.container}</span>{/if}
          {#if b.bridge.blockers?.length}<span class="pill bad">Needs attention</span>
          {:else}<span class="pill good">Ready</span>{/if}
          <span class="grow"></span>
          <label class="check"><input type="checkbox" checked={skipped(b.bridge.registration.id)} onchange={() => toggleSkip(b.bridge.registration.id)} /> Leave behind</label>
        </div>
        {#if !b.bridge.blockers?.length}
          <p class="muted small">
            Becomes <code>{b.id}</code>. Keeps @{b.bridge.botUsername} and its contacts as
            @{b.bridge.usernameTemplate.replace('{{.}}', '…')}, its encryption keys, {b.logins} login{b.logins === 1 ? '' : 's'}
            and {bytes(b.dbBytes)} of {b.bridge.database.kind === 'sqlite' ? 'SQLite' : 'PostgreSQL'} data.
            {#if b.bridge.carried?.length}Your changed settings come too: {b.bridge.carried.join(', ')}.{/if}
          </p>
        {/if}
        {#each b.bridge.blockers ?? [] as e}<p class="error small">{e}</p>{/each}
        {#each b.bridge.warnings ?? [] as w}<p class="muted small">{w}</p>{/each}
        {#if b.bridge.dropped?.length}
          <details><summary class="small">Settings this version no longer has ({b.bridge.dropped.length})</summary>
            <ul>{#each b.bridge.dropped as d}<li><code>{d.key}</code></li>{/each}</ul>
          </details>
        {/if}
        {#if source.bridges[b.bridge.registration.id] && !skipped(b.bridge.registration.id)}
          <div class="grid2">
            <label>
              <span>Its container</span>
              <select bind:value={source.bridges[b.bridge.registration.id].container}>
                <option value="">Choose…</option>
                {#each containers as c (c.id)}<option value={c.name}>{c.name} · {c.image}</option>{/each}
              </select>
            </label>
            <label>
              <span>Or its data folder</span>
              <input type="text" bind:value={source.bridges[b.bridge.registration.id].folder} placeholder="/mnt/user/appdata/mautrix-whatsapp" />
            </label>
          </div>
        {/if}
      </div>
    {/each}
    {#if plan.appservices?.length}
      <details>
        <summary>Other appservices, left behind ({plan.appservices.length})</summary>
        <ul>{#each plan.appservices as a}<li><code>{a.key}</code>: {a.what}</li>{/each}</ul>
      </details>
    {/if}

    <details>
      <summary>Synapse settings</summary>
      {#if plan.synapse.carried?.length}
        <p class="small">Kept as they are, in the Advanced view: {#each plan.synapse.carried as k, i}{i ? ', ' : ''}<code>{k}</code>{/each}</p>
      {/if}
      <p class="small">Set by Honeycomb:</p>
      <ul>{#each plan.synapse.replaced ?? [] as n}<li><code>{n.key}</code>: {n.what}</li>{/each}</ul>
      {#if plan.synapse.dropped?.length}
        <p class="small">Left out:</p>
        <ul>{#each plan.synapse.dropped as n}<li><code>{n.key}</code>: {n.what}</li>{/each}</ul>
      {/if}
    </details>

    {#if dirty}
      <div class="notice">You changed something above. Run the dry run again before importing.</div>
    {/if}

    <h2>3. Import</h2>
    <div class="grid2">
      <label>
        <span>Your admin account</span>
        {#if plan.admins?.length}
          <select bind:value={options.adminUser}>
            {#each plan.admins as a}<option value={a}>{a}</option>{/each}
          </select>
        {:else}
          <input type="text" bind:value={options.adminUser} placeholder={`@you:${plan.synapse.serverName}`} />
        {/if}
        <small>Gets admin rights in every bridge, and Honeycomb's own page for it.</small>
      </label>
      <label>
        <span>Server address for the proxy (optional)</span>
        <input type="text" bind:value={options.proxyAddress} placeholder="192.168.1.10" spellcheck="false" />
        <small>Leave empty when your reverse proxy can join Honeycomb's Docker network. Otherwise enter this server's LAN address.</small>
      </label>
      <label>
        <span>Synapse port on this machine</span>
        <input type="number" bind:value={options.synapseHostPort} />
        <small>Only opened when you enter a server address. The old server's port is free once it's stopped.</small>
      </label>
      <label>
        <span>Files owned by user ID</span>
        <input type="number" bind:value={options.uid} />
        <small>99 and 100 on Unraid.</small>
      </label>
      <label>
        <span>Group ID</span>
        <input type="number" bind:value={options.gid} />
      </label>
    </div>
    {#if running.length}
      <label class="check">
        <input type="checkbox" bind:checked={options.stopOld} />
        Stop the old containers first ({running.join(', ')}). They aren't removed.
      </label>
      <p class="muted small">
        They have to be stopped so no messages arrive during the copy. Turn off their autostart afterwards so a reboot
        doesn't start them next to Honeycomb.
      </p>
    {/if}
    <div class="actions">
      <button type="button" class="primary" disabled={busy || !plan.ok || dirty || imported?.state === 'running'} onclick={runImport}>Import</button>
      {#if !plan.ok}<span class="error small">Fix the problems above, then run the dry run again.</span>{/if}
    </div>
    {#if imported}<JobLog job={imported} />{/if}
  {/if}
</div>

<style>
  .wizard { display: grid; gap: 12px; }
  h2 { font-size: 17px; margin: 14px 0 0; }
  h3 { font-size: 15px; margin: 8px 0 0; }
  .grid2 { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
  .actions { display: flex; align-items: center; gap: 12px; }
  .tiles { display: grid; grid-template-columns: repeat(4, 1fr); gap: 10px; }
  .tile { display: grid; gap: 2px; padding: 12px; border: 1px solid var(--line, #3a3150); border-radius: 10px; }
  .tile strong { font-size: 18px; overflow-wrap: anywhere; }
  .bridge { border: 1px solid var(--line, #3a3150); border-radius: 10px; padding: 12px; display: grid; gap: 6px; }
  .bridge.off { opacity: 0.55; }
  .row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .grow { flex: 1; }
  .check { display: flex; align-items: center; gap: 6px; font-size: 14px; }
  .check input { width: auto; }
  .small { font-size: 13px; margin: 0; }
  .link { background: none; border: none; padding: 0; color: var(--honey); text-align: left; cursor: pointer; justify-self: start; }
  ul { margin: 6px 0; padding-left: 20px; font-size: 13px; }
  details { font-size: 14px; }
  @media (max-width: 700px) { .grid2, .tiles { grid-template-columns: 1fr 1fr; } }
</style>
