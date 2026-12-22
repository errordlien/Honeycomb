<script lang="ts">
  import { ApiError, bytes, followJob, post, type BackupInfo, type Job } from './api';
  import JobLog from './JobLog.svelte';

  let { onchange }: { onchange: () => void } = $props();

  let folder = $state('');
  let list = $state<BackupInfo[] | null>(null);
  let picked = $state('');
  let password = $state('');
  const encrypted = $derived(!!list?.find((b) => b.name === picked)?.encrypted);
  let error = $state('');
  let busy = $state(false);
  let job = $state<Job | null>(null);
  // Once the backup's settings are in, its admin password (and a new
  // session) apply, so this page loses sight of the job.
  let signedOut = $state(false);

  async function look(e: SubmitEvent) {
    e.preventDefault();
    error = '';
    busy = true;
    try {
      const res = await post<{ backups: BackupInfo[] | null }>('/api/restore/list', { folder: folder.trim() });
      list = res.backups ?? [];
      picked = list[0]?.name ?? '';
    } catch (err) {
      error = (err as Error).message;
      list = null;
    } finally {
      busy = false;
    }
  }

  async function restore() {
    error = '';
    let started = false;
    try {
      const res = await post<{ job: Job }>('/api/restore', { folder: folder.trim(), name: picked, password });
      started = true;
      const done = await followJob(res.job.id, (j) => (job = j));
      if (done.state === 'succeeded') signedOut = true;
    } catch (err) {
      if (started && err instanceof ApiError && err.status === 401) signedOut = true;
      else error = (err as Error).message;
    }
  }
</script>

<form onsubmit={look}>
  <label>
    <span>Backup folder on the server</span>
    <input type="text" placeholder="/mnt/user/backups/honeycomb" bind:value={folder} required />
  </label>
  <p class="muted small">The folder that holds the <code>honeycomb-…</code> backups, as a path on this machine (not inside the container).</p>
  <button disabled={busy || !folder.trim()}>Look for backups</button>
</form>

{#if list}
  {#if list.length === 0}
    <p class="muted">No Honeycomb backups in that folder.</p>
  {:else}
    <div class="list">
      {#each list as b}
        <label class="pick">
          <input type="radio" bind:group={picked} value={b.name} />
          <span>
            <strong>{new Date(b.time).toLocaleString()}</strong> · {b.serverName} · {bytes(b.bytes)}
            <span class="muted small">{(b.databases ?? []).length} databases{b.media ? ', uploads' : ', no uploads'}{b.encrypted ? ', encrypted' : ''}{b.version ? `, Honeycomb ${b.version}` : ''}</span>
          </span>
        </label>
      {/each}
    </div>
    <div class="notice">
      Restoring brings back the server exactly as it was in the backup, including its admin password: sign in with that
      password afterwards. If the backup has no uploads, old photos and files show as missing until you copy
      <code>synapse/media_store</code> back yourself.
    </div>
    {#if encrypted}
      <label>
        <span>Backup password</span>
        <input type="password" bind:value={password} autocomplete="off" />
      </label>
    {/if}
    <button class="primary" onclick={restore} disabled={!picked || (encrypted && !password) || job?.state === 'running'}>Restore this backup</button>
  {/if}
{/if}

{#if error}<p class="error">{error}</p>{/if}
{#if signedOut}
  <div class="notice good">
    The backup is being restored. Honeycomb now uses the admin password from the backup: sign in with it to follow
    the rest. Starting every service can take a few minutes.
  </div>
  <button class="primary" onclick={onchange}>Sign in</button>
{/if}
{#if job}<JobLog {job} />{/if}

<style>
  label { display: grid; gap: 4px; margin: 8px 0; }
  .list { display: grid; gap: 6px; margin: 12px 0; }
  .pick { display: flex; gap: 10px; align-items: flex-start; grid-template-columns: none; }
  .pick span { display: grid; gap: 2px; }
  .small { font-size: 13px; }
</style>
