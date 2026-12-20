<script lang="ts">
  import { onMount } from 'svelte';
  import { followJob, get, post, type CheckResult, type Job, type ServiceStatus, type Snapshot } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';

  // service comes from the route: #advanced (Synapse) or #advanced/bridge-whatsapp.
  let { service = 'synapse' }: { service?: string } = $props();
  let services = $state<ServiceStatus[]>([]);
  let isBridge = $derived(service.startsWith('bridge-'));
  let current = $derived(services.find((s) => s.name === service));
  let fileName = $derived(isBridge ? 'config.yaml' : 'homeserver.yaml');
  let original = $state('');
  let text = $state('');
  let overridden = $state<string[]>([]);
  let reason = $state('');
  let result = $state<CheckResult | null>(null);
  let checking = $state(false);
  let job = $state<Job | null>(null);
  let history = $state<Snapshot[]>([]);
  let viewing = $state<{ id: string; yaml: string } | null>(null);
  let error = $state('');

  let dirty = $derived(text !== original);
  let lineCount = $derived(text.split('\n').length);

  async function load() {
    error = '';
    job = null;
    viewing = null;
    const cfg = await get<{ yaml: string; overridden: string[] }>(`/api/config/${service}`);
    original = text = cfg.yaml;
    overridden = cfg.overridden;
    history = (await get<{ history: Snapshot[] }>(`/api/config/${service}/history`)).history;
    result = null;
  }

  async function validate() {
    checking = true;
    error = '';
    try {
      result = await post<CheckResult>(`/api/config/${service}/validate`, { yaml: text });
    } catch (e) {
      error = (e as Error).message;
    } finally {
      checking = false;
    }
  }

  async function apply() {
    error = '';
    try {
      const res = await post<{ job: Job }>(`/api/config/${service}/apply`, { yaml: text, reason });
      const done = await followJob(res.job.id, (j) => (job = j));
      if (done.state === 'succeeded') {
        reason = '';
        await load();
      }
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function view(id: string) {
    if (viewing?.id === id) {
      viewing = null;
      return;
    }
    const s = await get<{ yaml: string }>(`/api/config/${service}/history/${id}`);
    viewing = { id, yaml: s.yaml };
  }

  async function revert(id: string) {
    if (!confirm('Go back to this version? The current config is saved to history first.')) return;
    try {
      const res = await post<{ job: Job }>(`/api/config/${service}/history/${id}/revert`);
      const done = await followJob(res.job.id, (j) => (job = j));
      if (done.state === 'succeeded') await load();
    } catch (e) {
      error = (e as Error).message;
    }
  }

  // Tab inserts two spaces instead of leaving the editor.
  function onKey(e: KeyboardEvent) {
    if (e.key !== 'Tab' || e.shiftKey) return;
    e.preventDefault();
    const el = e.target as HTMLTextAreaElement;
    const { selectionStart: a, selectionEnd: b } = el;
    text = text.slice(0, a) + '  ' + text.slice(b);
    requestAnimationFrame(() => el.setSelectionRange(a + 2, a + 2));
  }

  let gutter: HTMLDivElement;
  function syncScroll(e: Event) {
    gutter.scrollTop = (e.target as HTMLTextAreaElement).scrollTop;
  }

  onMount(() => {
    get<{ services: ServiceStatus[] }>('/api/services').then((r) => (services = r.services.filter((s) => s.editable)));
  });
  // Reload whenever the route switches service.
  $effect(() => {
    service;
    load().catch((e) => (error = (e as Error).message));
  });

  function pick(e: Event) {
    const v = (e.target as HTMLSelectElement).value;
    if (dirty && !confirm('Discard your unsaved changes?')) {
      (e.target as HTMLSelectElement).value = service;
      return;
    }
    location.hash = v === 'synapse' ? 'advanced' : 'advanced/' + v;
  }
</script>

<div class="row title">
  <h1 class="grow">Advanced</h1>
  <label class="picker">
    <span class="muted">Service</span>
    <select value={service} onchange={pick}>
      {#each services as s (s.name)}<option value={s.name}>{s.title}</option>{/each}
      {#if !services.some((s) => s.name === service)}<option value={service}>{service}</option>{/if}
    </select>
  </label>
</div>
{#if isBridge}
  <p class="muted">
    This is the real <code>config.yaml</code> this bridge runs with: the bridge's own defaults, plus Honeycomb's
    wiring and Nectar's preset. Your edits are kept as overrides, so they survive updates. The keys that link the
    bridge to Synapse and Honeycomb are locked. Every apply restarts the bridge, waits for it to report ready, and
    rolls back automatically if it doesn't.
  </p>
{:else}
  <p class="muted">
    This is the real <code>homeserver.yaml</code> Synapse runs with. Your edits are kept as overrides on top of
    what Honeycomb generates, so they survive settings changes and updates. Every apply is checked by Synapse
    first, health-checked after the restart, and rolled back automatically if it fails.
  </p>
{/if}

<div class="layout">
  <div class="card editor-card">
    <div class="row head">
      <strong>{current?.title ?? service} · {fileName}</strong>
      {#if dirty}<span class="pill warn">Unsaved changes</span>{/if}
      <div class="grow"></div>
      <button onclick={() => { text = original; result = null; }} disabled={!dirty}>Discard</button>
    </div>
    <div class="editor">
      <div class="gutter" bind:this={gutter} aria-hidden="true">
        {#each { length: lineCount } as _, i}<div>{i + 1}</div>{/each}
      </div>
      <textarea class="code" bind:value={text} onkeydown={onKey} onscroll={syncScroll} spellcheck="false" wrap="off" aria-label={fileName}></textarea>
    </div>
    <label>
      <span>What changed (optional)</span>
      <input type="text" bind:value={reason} placeholder="e.g. raise upload limit for videos" />
      <small>Shown in the history so you can find this version later.</small>
    </label>
    <div class="row">
      <button onclick={validate} disabled={checking}>{checking ? 'Checking…' : 'Validate'}</button>
      <button class="primary" onclick={apply} disabled={!dirty || job?.state === 'running'}>Apply and restart</button>
    </div>
    {#if error}<p class="error">{error}</p>{/if}
    {#if result}
      <div class={["notice", result.ok ? "good" : "bad"]}>
        {#if result.ok}{isBridge ? 'This configuration passes Honeycomb\'s checks. The bridge itself checks the rest when it restarts.' : 'Synapse accepts this configuration.'}{:else}This configuration can't be applied.{/if}
        {#each result.errors as e}<div class="error">• {e}</div>{/each}
        {#each result.warnings as w}<div class="warnline">• {w}</div>{/each}
      </div>
      {#if result.output && !result.ok}<pre>{result.output}</pre>{/if}
    {/if}
    {#if job}<JobLog {job} />{/if}
  </div>

  <aside>
    <div class="card">
      <h2>Your overrides</h2>
      {#if overridden.length === 0}
        <p class="muted">None. Everything comes from Honeycomb's settings.</p>
      {:else}
        <ul>{#each overridden as p}<li><code>{p}</code></li>{/each}</ul>
        <p class="muted small">To drop one, change it back to the generated value (or delete your added key) and apply.</p>
      {/if}
    </div>
    <div class="card">
      <h2>History</h2>
      {#if history.length === 0}
        <p class="muted">No changes yet.</p>
      {/if}
      {#each history as h}
        <div class="hist">
          <div class="grow">
            <div>Before “{h.reason}”</div>
            <div class="muted small">{new Date(h.time).toLocaleString()}</div>
          </div>
          <button onclick={() => view(h.id)}>{viewing?.id === h.id ? 'Hide' : 'View'}</button>
          <button onclick={() => revert(h.id)} disabled={job?.state === 'running'}>Restore</button>
        </div>
        {#if viewing?.id === h.id}<pre class="snap">{viewing.yaml}</pre>{/if}
      {/each}
    </div>
  </aside>
</div>

<style>
  .title { align-items: flex-start; }
  .picker { min-width: 260px; margin: 0; }
  .picker span { font-weight: 400; font-size: 13px; }
  .layout { display: grid; grid-template-columns: minmax(0, 2fr) minmax(260px, 1fr); gap: 16px; align-items: start; }
  @media (max-width: 900px) { .layout { grid-template-columns: 1fr; } }
  .head { margin-bottom: 10px; }
  .editor { display: flex; border: 1px solid var(--line); border-radius: 8px; background: var(--ink); height: 60vh; margin-bottom: 14px; overflow: hidden; }
  .gutter { padding: 10px 8px; color: var(--muted); text-align: right; user-select: none; overflow: hidden; font-family: 'JetBrains Mono', ui-monospace, Menlo, monospace; font-size: 13px; line-height: 1.5; min-width: 44px; border-right: 1px solid var(--line); }
  textarea.code { flex: 1; border: none; border-radius: 0; resize: none; padding: 10px; line-height: 1.5; white-space: pre; overflow: auto; }
  textarea.code:focus { outline: none; }
  ul { margin: 0 0 10px; padding-left: 18px; }
  .hist { display: flex; gap: 8px; align-items: center; padding: 8px 0; border-bottom: 1px solid var(--line); }
  .hist button { padding: 4px 10px; font-size: 13px; }
  .small { font-size: 13px; }
  .snap { max-height: 300px; font-size: 12px; margin: 8px 0; }
  .warnline { color: var(--warn); }
</style>
