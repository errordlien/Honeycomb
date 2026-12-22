<script lang="ts">
  import { onMount } from 'svelte';
  import { followJob, get, post, type Job, type UpdatesInfo } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';

  let info = $state<UpdatesInfo | null>(null);
  let error = $state('');
  let job = $state<Job | null>(null);
  let picked = $state<Record<string, boolean>>({});

  let available = $derived((info?.services ?? []).filter((s) => s.state === 'available'));
  let chosen = $derived(available.filter((s) => picked[s.service]).map((s) => s.service));

  async function load() {
    try {
      info = await get<UpdatesInfo>('/api/updates');
      picked = Object.fromEntries((info.services ?? []).filter((s) => s.state === 'available').map((s) => [s.service, true]));
      error = '';
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function update(services: string[]) {
    error = '';
    try {
      const res = await post<{ job: Job }>('/api/updates', { services });
      await followJob(res.job.id, (j) => (job = j));
    } catch (e) {
      error = (e as Error).message;
    }
    await load();
  }

  const tag = (ref: string) => (ref.includes(':') ? ref.slice(ref.lastIndexOf(':') + 1) : 'latest');

  onMount(load);
</script>

<h1>Updates</h1>
<p class="muted">
  Each Honeycomb release is tested with particular versions of Synapse, the bridges and the other services. When a newer
  Honeycomb knows a newer version, it shows up here. Updating backs up the databases first, and a service that doesn't
  start on the new version goes back to the old one.
</p>

{#if error}<div class="notice bad">{error}</div>{/if}

{#if info}
  <div class="card">
    <h2>Honeycomb</h2>
    {#if info.honeycomb.newer}
      <div class="notice good">
        Honeycomb {info.honeycomb.latest} is out (you have {info.honeycomb.current}).
        {#if info.honeycomb.url}<a href={info.honeycomb.url} target="_blank" rel="noreferrer">What's new</a>.{/if}
      </div>
      <p class="muted">
        On Unraid, open the Docker tab and click <strong>apply update</strong> on Honeycomb (or turn on auto-updates for it).
        With Docker Compose, run <code>docker compose pull honeycomb &amp;&amp; docker compose up -d honeycomb</code>.
        Your server keeps running while Honeycomb restarts; new service versions then show up below.
      </p>
    {:else}
      <p>You have Honeycomb <strong>{info.honeycomb.current}</strong>{#if info.honeycomb.latest}, the latest release{/if}.</p>
    {/if}
    {#if info.honeycomb.note}<p class="muted small">{info.honeycomb.note}</p>{/if}
  </div>

  <div class="card">
    <h2>Services</h2>
    <table>
      <thead><tr><th></th><th>Service</th><th>Running</th><th>Tested with this Honeycomb</th></tr></thead>
      <tbody>
        {#each info.services as s}
          <tr class={{ off: !s.enabled }}>
            <td>
              {#if s.state === 'available'}<input type="checkbox" bind:checked={picked[s.service]} aria-label="Update {s.title}" />{/if}
            </td>
            <td>{s.title}{#if !s.enabled}<div class="muted small">Not turned on</div>{/if}</td>
            <td><code>{tag(s.current)}</code></td>
            <td>
              {#if s.state === 'current'}<span class="pill good">Up to date</span>
              {:else if s.state === 'available'}<code>{tag(s.latest)}</code> <span class="pill">Update</span>
              {:else}<span class="muted small">Your own image (<code>{s.current}</code>); Honeycomb leaves it alone. Tested: <code>{tag(s.latest)}</code></span>{/if}
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
    {#if available.length}
      <div class="row">
        <button class="primary" onclick={() => update(chosen)} disabled={!chosen.length || job?.state === 'running'}>
          Back up and update {chosen.length} service{chosen.length === 1 ? '' : 's'}
        </button>
      </div>
    {:else}
      <p class="muted">Everything runs the versions this Honeycomb was tested with.</p>
    {/if}
    <p class="muted small">PostgreSQL isn't updated here: a new major version needs its data moved, which a future Honeycomb release will do for you.</p>
  </div>

  {#if job}<JobLog {job} />{/if}
{/if}

<style>
  table { width: 100%; border-collapse: collapse; }
  th, td { text-align: left; padding: 6px 8px; border-bottom: 1px solid var(--line, #333); vertical-align: top; }
  tr.off td { opacity: 0.6; }
  .row { display: flex; gap: 8px; margin-top: 12px; }
</style>
