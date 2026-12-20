<script lang="ts">
  import { onMount } from 'svelte';
  import { followJob, get, put, type Job, type Settings } from '../lib/api';
  import SettingsForm from '../lib/SettingsForm.svelte';
  import JobLog from '../lib/JobLog.svelte';

  let settings = $state<Settings | null>(null);
  let overridden = $state<string[]>([]);
  let job = $state<Job | null>(null);
  let error = $state('');

  async function load() {
    settings = await get<Settings>('/api/settings');
    overridden = (await get<{ overridden: string[] }>('/api/config/synapse')).overridden;
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    error = '';
    try {
      const res = await put<{ job: Job }>('/api/settings', settings);
      const done = await followJob(res.job.id, (j) => (job = j));
      if (done.state === 'succeeded') load();
    } catch (err) {
      error = (err as Error).message;
    }
  }

  onMount(load);
</script>

<h1>Settings</h1>
<p class="muted">
  Saving checks the new configuration with Synapse first, restarts it, and rolls back automatically if it
  doesn't come back healthy. For anything not listed here, use <a href="#advanced">Advanced</a>.
</p>
{#if settings}
  <form class="card" onsubmit={save}>
    <SettingsForm bind:settings {overridden} />
    {#if error}<p class="error">{error}</p>{/if}
    <button class="primary" disabled={job?.state === 'running'}>Save and apply</button>
    {#if job}<JobLog {job} />{/if}
  </form>
{/if}
