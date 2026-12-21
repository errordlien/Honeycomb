<script lang="ts">
  import { onMount } from 'svelte';
  import { followJob, get, post, type Job } from './api';
  import JobLog from './JobLog.svelte';

  interface Option {
    path: string;
    group: string;
    label: string;
    help?: string;
    kind: 'bool' | 'int' | 'text';
    min?: number;
  }

  let { bridge }: { bridge: string } = $props();

  let options = $state<Option[]>([]);
  let original = $state<Record<string, unknown>>({});
  let values = $state<Record<string, unknown>>({});
  let job = $state<Job | null>(null);
  let error = $state('');
  let loaded = $state(false);

  const groupOrder = ['History', 'Chats', 'Privacy and encryption', 'Network'];
  let groups = $derived(
    groupOrder
      .map((g) => ({ name: g, options: options.filter((o) => o.group === g) }))
      .filter((g) => g.options.length > 0),
  );
  let changes = $derived(
    Object.fromEntries(Object.entries(values).filter(([k, v]) => v !== original[k] && v !== null && v !== '')),
  );
  let dirty = $derived(Object.keys(changes).length > 0);

  async function load() {
    try {
      const r = await get<{ options: Option[]; values: Record<string, unknown> }>(`/api/bridges/${bridge}/settings`);
      options = r.options;
      original = r.values;
      values = { ...r.values };
      error = '';
    } catch (e) {
      error = (e as Error).message;
    } finally {
      loaded = true;
    }
  }

  async function save() {
    error = '';
    try {
      const res = await post<{ job: Job }>(`/api/bridges/${bridge}/settings`, { values: changes });
      const done = await followJob(res.job.id, (j) => (job = j));
      if (done.state === 'succeeded') await load();
    } catch (e) {
      error = (e as Error).message;
    }
  }

  onMount(load);
</script>

<div class="settings">
  {#if error}<div class="notice bad">{error}</div>{/if}
  {#if loaded && options.length === 0 && !error}
    <p class="muted">This bridge has no simple settings yet. Everything is in Advanced.</p>
  {/if}
  {#each groups as g (g.name)}
    <h3>{g.name}</h3>
    {#each g.options as o (o.path)}
      {#if o.kind === 'bool'}
        <label class="check">
          <input type="checkbox" checked={values[o.path] === true} onchange={(e) => (values[o.path] = e.currentTarget.checked)} />
          <span>
            {o.label}
            {#if o.help}<small>{o.help}</small>{/if}
          </span>
        </label>
      {:else if o.kind === 'int'}
        <label>
          <span>{o.label}</span>
          <input
            type="number"
            min={o.min}
            step="1"
            value={values[o.path] as number}
            oninput={(e) => (values[o.path] = e.currentTarget.value === '' ? null : Number(e.currentTarget.value))}
          />
          {#if o.help}<small>{o.help}</small>{/if}
        </label>
      {:else}
        <label>
          <span>{o.label}</span>
          <input type="text" value={(values[o.path] as string) ?? ''} oninput={(e) => (values[o.path] = e.currentTarget.value)} spellcheck="false" />
          {#if o.help}<small>{o.help}</small>{/if}
        </label>
      {/if}
    {/each}
  {/each}
  {#if options.length > 0}
    <div class="row">
      <button class="primary" onclick={save} disabled={!dirty || job?.state === 'running'}>Save and restart the bridge</button>
      <button onclick={() => (values = { ...original })} disabled={!dirty}>Discard</button>
      <span class="muted small">Saved as overrides, so they show in Advanced too. If the bridge doesn't come back, the change is undone.</span>
    </div>
  {/if}
  {#if job}<JobLog {job} />{/if}
</div>

<style>
  .settings { padding: 8px 0 14px; max-width: 720px; }
  h3 { font-size: 1rem; margin: 16px 0 8px; }
  label { margin-bottom: 10px; }
  input[type='number'] { max-width: 200px; }
  .small { font-size: 13px; }
</style>
