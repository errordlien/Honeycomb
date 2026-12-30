<script lang="ts">
  import { followJob, get, post, put, type Job, type Settings, type State } from '../lib/api';
  import SettingsForm from '../lib/SettingsForm.svelte';
  import JobLog from '../lib/JobLog.svelte';
  import ImportWizard from '../lib/ImportWizard.svelte';
  import RestoreWizard from '../lib/RestoreWizard.svelte';

  let { info, onchange }: { info: State; onchange: () => void } = $props();

  // Step 1: prove ownership with the setup token and choose a password.
  let token = $state('');
  let password = $state('');
  let confirm = $state('');
  let error = $state('');
  let busy = $state(false);

  async function createAdmin(e: SubmitEvent) {
    e.preventDefault();
    error = '';
    if (password !== confirm) {
      error = "The passwords don't match.";
      return;
    }
    busy = true;
    try {
      await post('/api/setup/admin', { token, password });
      onchange();
    } catch (err) {
      error = (err as Error).message;
    } finally {
      busy = false;
    }
  }

  // Step 2: server settings, then install.
  let settings = $state<Settings | null>(null);
  let job = $state<Job | null>(null);
  let mode = $state<'fresh' | 'import' | 'restore'>('fresh');

  // Load the settings once the admin is signed in (right after step 1, or
  // when coming back to an unfinished setup).
  let loaded = false;
  $effect(() => {
    if (!info.authenticated || loaded) return;
    loaded = true;
    get<Settings>('/api/settings').then((s) => (settings = s));
    if (info.activeJob) watch(info.activeJob.id);
  });

  // Suggest matrix.<server name> until the person types their own address.
  let lastSuggested = '';
  $effect(() => {
    if (!settings || !settings.serverName) return;
    const suggestion = `https://matrix.${settings.serverName}/`;
    if (settings.publicBaseUrl === '' || settings.publicBaseUrl === lastSuggested) {
      settings.publicBaseUrl = suggestion;
      lastSuggested = suggestion;
    }
  });

  async function watch(id: string) {
    const done = await followJob(id, (j) => (job = j));
    if (done.state === 'succeeded') setTimeout(onchange, 1200);
  }

  async function install(e: SubmitEvent) {
    e.preventDefault();
    if (!settings) return;
    error = '';
    busy = true;
    try {
      await put('/api/settings', settings);
      const res = await post<{ job: Job }>('/api/install');
      job = res.job;
      await watch(res.job.id);
    } catch (err) {
      error = (err as Error).message;
    } finally {
      busy = false;
    }
  }
</script>

<div class="setup">
  {#if !info.hasAdmin}
    <form class="card" onsubmit={createAdmin}>
      <h1>Welcome to Honeycomb</h1>
      <p class="muted">
        First, prove this is your server. The setup token is printed in the Honeycomb container's log
        (on Unraid: Docker tab, Honeycomb icon, Logs). It's also saved in <code>setup-token</code> in the data folder.
      </p>
      <label>
        <span>Setup token</span>
        <input type="text" bind:value={token} autocomplete="off" required />
      </label>
      <label>
        <span>Admin password for this page</span>
        <input type="password" bind:value={password} autocomplete="new-password" minlength="10" required />
        <small>At least 10 characters. Signing in with your Matrix account replaces this in a later version.</small>
      </label>
      <label>
        <span>Same password again</span>
        <input type="password" bind:value={confirm} autocomplete="new-password" required />
      </label>
      {#if error}<p class="error">{error}</p>{/if}
      <button class="primary" disabled={busy}>Continue</button>
    </form>
  {:else if settings}
    <div class="card">
      <h1>Set up your server</h1>
      <div class="modes">
        <button type="button" class={{ selected: mode === 'fresh' }} onclick={() => (mode = 'fresh')}>
          <strong>New server</strong>
          <span class="muted">Start fresh with a new database.</span>
        </button>
        <button type="button" class={{ selected: mode === 'import' }} onclick={() => (mode = 'import')}>
          <strong>Import an existing server</strong>
          <span class="muted">Move your Synapse and bridges into Honeycomb.</span>
        </button>
        <button type="button" class={{ selected: mode === 'restore' }} onclick={() => (mode = 'restore')}>
          <strong>Restore a backup</strong>
          <span class="muted">Bring back a Honeycomb from one of its backups.</span>
        </button>
      </div>

      {#if mode === 'import'}
        <ImportWizard {settings} {onchange} />
      {:else if mode === 'restore'}
        <RestoreWizard {onchange} />
      {:else}
        <form onsubmit={install}>
          <SettingsForm bind:settings initial />
          {#if error}<p class="error">{error}</p>{/if}
          <button class="primary" disabled={busy || job?.state === 'running'}>Install</button>
          <p class="muted small">
            This downloads Synapse and PostgreSQL, creates the database, generates every config file and a
            new signing key, and starts the server. It takes a few minutes the first time.
          </p>
          {#if job}<JobLog {job} />{/if}
        </form>
      {/if}
    </div>
  {/if}
</div>

<style>
  .setup { max-width: 820px; margin: 0 auto; }
  .modes { display: grid; grid-template-columns: repeat(auto-fit, minmax(200px, 1fr)); gap: 12px; margin-bottom: 20px; }
  .modes button { text-align: left; display: grid; gap: 4px; padding: 14px; }
  .modes button.selected { border-color: var(--honey); background: var(--ink-3); }
  .small { font-size: 13px; margin-top: 10px; }
</style>
