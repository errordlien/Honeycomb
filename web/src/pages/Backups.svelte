<script lang="ts">
  import { onMount } from 'svelte';
  import { bytes, followJob, get, post, put, type BackupsInfo, type BackupSettings, type Job } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';

  let info = $state<BackupsInfo | null>(null);
  let form = $state<BackupSettings | null>(null);
  let error = $state('');
  let saved = $state('');
  let password = $state('');
  let repeat = $state('');
  let noPassword = $state(false);
  // Inside Honeycomb's own folder the secrets lie next to the backup anyway.
  const exposed = $derived(!!info && !info.password && !!info.settings.folder);
  let job = $state<Job | null>(null);

  async function load() {
    try {
      info = await get<BackupsInfo>('/api/backups');
      if (!form) form = { ...info.settings };
      error = '';
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function save() {
    if (!form) return;
    saved = '';
    if (!noPassword && password !== repeat) {
      error = "The two backup passwords aren't the same.";
      return;
    }
    try {
      const res = await put<{ settings: BackupSettings; folder: string }>('/api/backups/settings', {
        ...form,
        folder: form.folder.trim(),
        hour: Number(form.hour),
        keep: Number(form.keep),
        ...(noPassword ? { newPassword: '' } : password ? { newPassword: password } : {}),
      });
      password = repeat = '';
      noPassword = false;
      form = { ...res.settings };
      saved = 'Saved.';
      await load();
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function backupNow() {
    error = '';
    try {
      const res = await post<{ job: Job }>('/api/backups/run');
      await followJob(res.job.id, (j) => (job = j));
    } catch (e) {
      error = (e as Error).message;
    }
    await load();
  }

  function when(t: string) {
    const d = new Date(t);
    return isNaN(d.getTime()) ? t : d.toLocaleString();
  }

  const hours = Array.from({ length: 24 }, (_, h) => h);
  const hourLabel = (h: number) => `${h % 12 || 12}${h < 12 ? 'am' : 'pm'}`;

  onMount(load);
</script>

<h1>Backups</h1>
<p class="muted">
  A backup holds every database, Honeycomb's settings, the signing key and each bridge's files, so a fresh Honeycomb can be
  restored from it. Keep the backup folder on a different disk, or copy it somewhere else (an Unraid share synced off-site works well).
</p>

{#if error}<div class="notice bad">{error}</div>{/if}

{#if info && form}
  {#if info.settings.lastError}
    <div class="notice bad">The last backup, {when(info.settings.lastRun ?? '')}, failed: {info.settings.lastError}</div>
  {:else if info.settings.lastRun}
    <div class="notice good">Last backup: {when(info.settings.lastRun)}.</div>
  {/if}

  <div class="card">
    <h2>Schedule</h2>
    <div class="grid">
      <label>
        How often
        <select bind:value={form.schedule}>
          <option value="daily">Every day</option>
          <option value="weekly">Every Sunday</option>
          <option value="off">Off (back up by hand)</option>
        </select>
      </label>
      <label>
        At
        <select bind:value={form.hour} disabled={form.schedule === 'off'}>
          {#each hours as h}<option value={h}>{hourLabel(h)}</option>{/each}
        </select>
      </label>
      <label>
        Backups to keep
        <input type="number" min="1" max="365" bind:value={form.keep} />
      </label>
    </div>
    <label>
      Backup folder on the server
      <input type="text" placeholder={info.folder} bind:value={form.folder} />
      <span class="muted small">A host path, such as <code>/mnt/user/backups/honeycomb</code>. Empty means <code>{info.folder}</code>.</span>
    </label>
    <label class="check">
      <input type="checkbox" bind:checked={form.media} />
      Include uploaded files (photos, videos and voice messages). These can be large, and every backup holds a full copy.
    </label>
    <h3>Backup password</h3>
    <p class="muted small">
      {#if info.password}
        New backups are encrypted.
      {:else}
        Backups aren't encrypted. Whoever can open one can read the server's keys and unencrypted messages.
      {/if}
      Keep the password somewhere other than this server: without it, nobody can restore an encrypted backup, and Honeycomb
      can't show it to you again. A change applies to new backups only.
    </p>
    {#if exposed}
      <div class="notice bad">
        Your backups go to a folder outside Honeycomb's own, without a password. Set one, or make sure that nobody else can
        open that folder over the network.
      </div>
    {/if}
    <div class="grid">
      <label>
        {info.password ? 'New backup password' : 'Backup password'}
        <input type="password" bind:value={password} disabled={noPassword} autocomplete="new-password" />
      </label>
      <label>
        Enter it again
        <input type="password" bind:value={repeat} disabled={noPassword} autocomplete="new-password" />
      </label>
    </div>
    {#if info.password}
      <label class="check"><input type="checkbox" bind:checked={noPassword} /> Stop encrypting backups</label>
    {/if}
    <p class="muted small">Times are the server's local time (the TZ variable). Old backups beyond the number to keep are deleted after each new one. The quick ones made before an update are extra: Honeycomb keeps the last three.</p>
    <div class="row">
      <button class="primary" onclick={save}>Save</button>
      <button onclick={backupNow} disabled={job?.state === 'running'}>Back up now</button>
      {#if saved}<span class="muted">{saved}</span>{/if}
    </div>
  </div>

  {#if job}<JobLog {job} />{/if}

  <div class="card">
    <h2>Backups in {info.folder}</h2>
    {#if info.error}<div class="notice bad">{info.error}</div>{/if}
    {#if !info.backups?.length}
      <p class="muted">No backups yet.</p>
    {:else}
      <table>
        <thead><tr><th>When</th><th>Size</th><th>Holds</th><th>Made</th></tr></thead>
        <tbody>
          {#each info.backups as b}
            <tr>
              <td>{when(b.time)}<div class="muted small"><code>{b.name}</code></div></td>
              <td>{bytes(b.bytes)}</td>
              <td>{(b.databases ?? []).length} database{(b.databases ?? []).length === 1 ? '' : 's'}{b.media ? ', uploads' : ''}{b.encrypted ? ', encrypted' : ''}</td>
              <td>{b.reason || '—'}{#if b.version}<div class="muted small">Honeycomb {b.version}</div>{/if}</td>
            </tr>
          {/each}
        </tbody>
      </table>
      <p class="muted small">To restore, start a fresh Honeycomb with an empty data folder and pick "Restore a backup" on its setup page.</p>
    {/if}
  </div>
{/if}

<style>
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 12px; }
  label { display: flex; flex-direction: column; gap: 4px; margin: 8px 0; }
  label.check { flex-direction: row; align-items: center; gap: 8px; }
  .row { display: flex; gap: 8px; align-items: center; margin-top: 8px; }
  table { width: 100%; border-collapse: collapse; }
  th, td { text-align: left; padding: 6px 8px; border-bottom: 1px solid var(--line, #333); vertical-align: top; }
</style>
